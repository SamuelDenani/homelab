// Command relatorios lists and serves the weekly report files.
//
// It has no authentication code, on purpose, and that is the whole point of the
// homelab's design: the proxy validated the session before this process saw the
// request, and always overwrites X-Homelab-User. Reading that header is safe
// precisely because a client cannot set it — internal/caddy/generate.go strips
// any client-supplied copy before forward_auth even runs, and the portal's
// /auth/verify sets it fresh on every request it allows through. This service
// never sees a password, a cookie, or a role check; it only ever sees the
// header the proxy already vouched for.
package main

import (
	"embed"
	"flag"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"time"
)

//go:embed templates/lista.html
var templatesFS embed.FS

var tmpl = template.Must(template.ParseFS(templatesFS, "templates/lista.html"))

// extensaoRelatorio decides which entries in DATA_DIR are shown in the list
// and can be downloaded. It constrains only the extension, not the rest of
// the name: the weekly job's naming scheme is not this service's business to
// assume or enforce, and a filter that required e.g. a "YYYY-wNN" prefix
// would silently hide a legitimately-dropped report the day the job's naming
// convention changed. The filter exists to keep incidental non-report files
// (a ".tmp" the job left mid-write, a dotfile, an editor swap file) out of
// the list, nothing more.
//
// This regex is not the path-traversal defense. That job belongs entirely to
// os.Root (see abrirDataDir): a name can match this pattern exactly and still
// be refused by Root if it would leave dir, which is what happens to a name
// like "../segredo.pdf" that slips past routing still carrying two dots.
var extensaoRelatorio = regexp.MustCompile(`(?i)\.(pdf|csv|xlsx|xls|docx|doc|txt|zip|ods|json)$`)

type arquivo struct {
	Nome    string
	Tamanho string
}

type dados struct {
	Usuario  string
	Arquivos []arquivo
}

// abrirDataDir opens dir as an os.Root, the standard library's directory
// confinement primitive (Go 1.24+). Every filesystem access this service
// makes on user-influenced input goes through the returned Root, never
// through a bare os.Open plus a filepath.Join: Root refuses, structurally,
// any name whose resolution — including through a symlink found inside dir —
// would land outside dir. A hand-rolled check for ".." substrings or a
// filepath.Clean comparison cannot make that same promise about a symlink;
// Root can, because it resolves and checks on the actual filesystem, not on
// the string.
//
// Opening it fresh per request (rather than once at startup and held) means
// a DATA_DIR that is a mount point which is not yet mounted, or that
// disappears later, is reported to that request rather than baked in as a
// permanent failure for the life of the process.
func abrirDataDir(dir string) (*os.Root, error) {
	return os.OpenRoot(dir)
}

// statusRecorder wraps http.ResponseWriter to capture the status code a
// handler wrote, so logMiddleware can log it after the handler runs without
// altering what the client received. Both WriteHeader and Write need to set
// status: the list and download handlers both reach 200 by calling Write
// without ever calling WriteHeader first (the net/http contract implies 200
// on the first Write when WriteHeader was never called), so recording only
// inside WriteHeader would silently log status 0 for every such request.
type statusRecorder struct {
	http.ResponseWriter
	status  int
	written bool
}

func (w *statusRecorder) WriteHeader(status int) {
	if !w.written {
		w.status = status
		w.written = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if !w.written {
		w.status = http.StatusOK
		w.written = true
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap exposes the wrapped http.ResponseWriter to http.ResponseController.
// Harmless as a no-op today: this service serves no streams, http.ServeContent
// (the download handler, below) does its own thing entirely through the
// http.ResponseWriter interface, and nothing here ever reaches for a Flusher
// or a per-write deadline. It is added anyway, for symmetry with
// cmd/portal's statusWriter (cmd/portal/main.go) and as a preemptive fix: a
// review of that wrapper found that wrapping a ResponseWriter without an
// Unwrap method silently breaks http.ResponseController for any handler
// underneath it -- Flush and the deadline setters all report
// http.ErrNotSupported instead of reaching the real connection, because a
// type switch (which is how ResponseController finds them) does not see past
// a wrapper the way a type assertion superficially might. That defect went
// unnoticed in cmd/portal for a whole review cycle because nothing there
// streamed a response at the time. The day this service grows a streaming
// response of its own (a live tail, a chunked report generator), this method
// is what stops that exact defect from repeating here.
func (w *statusRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// logMiddleware logs exactly one line per request, after the handler
// finishes, so the pilot's request pattern is visible in `docker logs`
// without any individual handler needing to know about logging. Before
// this, the process logged exactly two lines in its entire life (startup,
// and on fatal error, shutdown) — a service with no per-request log is
// undiagnosable, and this homelab has a diagnostics page built specifically
// on container logs (internal/portal/diag.go).
//
// This logs the identity the proxy already vouched for (X-Homelab-User); it
// does not read it to decide anything, the same way the list handler only
// ever displays it. Adding this line does not give the service a single
// line of authentication or authorization logic — see the package doc
// comment at the top of this file.
func logMiddleware(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		args := []any{"metodo", r.Method, "caminho", r.URL.Path, "status", rec.status}
		// X-Homelab-User is absent, never empty, on any request this
		// process did not receive through the proxy — notably the
		// -healthcheck flag's own GET to /healthz, made over loopback with
		// no headers at all (see doHealthcheck below). Omitting the field
		// entirely when absent, rather than logging an empty string, keeps
		// a header-less request from reading as "an anonymous user was
		// granted access": presence of the field is what "identity known"
		// means here, the same convention internal/portal/verify.go already
		// uses for the header itself.
		if u := r.Header.Get("X-Homelab-User"); u != "" {
			args = append(args, "usuario", u)
		}
		log.Info("requisicao", args...)
	})
}

func newServer(log *slog.Logger, dir string, reter int) http.Handler {
	mux := http.NewServeMux()

	// Liveness only: this endpoint answers as soon as the HTTP server is
	// accepting connections, independent of whether DATA_DIR is currently
	// readable. That split is deliberate — see the -healthcheck flag in
	// main, which polls exactly this endpoint. DATA_DIR going away is a
	// data-availability problem, reported honestly on "/" (a 500, not an
	// empty list) and in the startup/request logs; it is not a reason to
	// have Docker's restart-on-unhealthy policy cycle a container that a
	// restart cannot fix, because the missing mount is outside the
	// process's control either way.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		root, err := abrirDataDir(dir)
		if err != nil {
			// Missing or unreadable DATA_DIR is a deployment mistake, not a
			// quiet Sunday. Saying so with a 500 and a specific message
			// keeps it from looking like "no reports this week" (that case
			// is the empty-lista branch below, which renders 200).
			http.Error(w, "DATA_DIR indisponivel: verifique se o diretorio existe e pode ser lido", http.StatusInternalServerError)
			return
		}
		defer root.Close()

		// fs.ReadDir over Root.FS reads directory entries only — names,
		// modes, sizes via each entry's lazy Info() — never file content.
		// That holds regardless of how large the files in dir are or how
		// many of them there are, which matters on a box with 1GiB of
		// memory.
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			http.Error(w, "nao consegui listar o diretorio de relatorios", http.StatusInternalServerError)
			return
		}
		var lista []arquivo
		for _, e := range entries {
			if e.IsDir() || !extensaoRelatorio.MatchString(e.Name()) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			lista = append(lista, arquivo{Nome: e.Name(), Tamanho: humano(info.Size())})
		}
		// Newest first: the name sorts lexicographically by year and week
		// for names that follow that convention; for anything else this is
		// simply a stable, deterministic order.
		sort.Slice(lista, func(i, j int) bool { return lista[i].Nome > lista[j].Nome })
		if reter > 0 && len(lista) > reter {
			// Display retention only. Nothing here ever unlinks a file: a
			// report the operator needs is still on disk after this trims
			// what the page shows, only a click on its exact URL away.
			lista = lista[:reter]
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// html/template escapes every field contextually as it is written:
		// Nome inside the <a href> gets URL-escaped, the same Nome as link
		// text gets HTML-escaped. A file named with markup in it renders as
		// inert text, not as markup, without this handler doing anything
		// about it beyond using html/template instead of text/template.
		_ = tmpl.Execute(w, dados{Usuario: r.Header.Get("X-Homelab-User"), Arquivos: lista})
	})

	mux.HandleFunc("GET /arquivo/{nome}", func(w http.ResponseWriter, r *http.Request) {
		nome := r.PathValue("nome")
		if !extensaoRelatorio.MatchString(nome) {
			http.Error(w, "nome de arquivo invalido", http.StatusBadRequest)
			return
		}
		root, err := abrirDataDir(dir)
		if err != nil {
			http.Error(w, "DATA_DIR indisponivel", http.StatusInternalServerError)
			return
		}
		defer root.Close()

		// The mux already turns most traversal attempts into a redirect or a
		// 404 of its own (cleanPath collapses a literal ".." or "//" before
		// routing ever reaches this handler), but a percent-encoded segment
		// like "..%2Fsegredo.pdf" survives that step: PathValue decodes it
		// to "../segredo.pdf" and hands it to this handler intact. Root.Open
		// is what refuses that name, and it refuses it the same way whether
		// it arrived as literal dots, a decoded-late "../", an absolute
		// path, or a symlink sitting inside dir whose target points outside
		// it — Root checks the resolved location on the real filesystem,
		// not the spelling of the string.
		f, err := root.Open(nome)
		if err != nil {
			// "does not exist" and "exists but escapes the root" both land
			// here as 404. Answering them differently would hand a prober a
			// way to tell the two apart, which is not information this
			// endpoint owes anyone.
			http.Error(w, "relatorio nao encontrado", http.StatusNotFound)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.Error(w, "relatorio nao encontrado", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", nome))
		// http.ServeContent streams from f — an io.ReadSeeker backed by a
		// real file descriptor — straight to the response. The file's
		// content is never buffered whole in memory, which is what makes
		// this safe on a box with 1GiB of RAM regardless of report size.
		http.ServeContent(w, r, nome, info.ModTime(), f)
	})

	return logMiddleware(log, mux)
}

func humano(n int64) string {
	const unidade = 1024
	if n < unidade {
		return strconv.FormatInt(n, 10) + " B"
	}
	div, exp := int64(unidade), 0
	for n/div >= unidade {
		div *= unidade
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGT"[exp])
}

const (
	listenAddr = ":8080"
	// healthcheckURL targets the process's own listener on localhost. The
	// image is FROM scratch: no shell, no wget, no curl — the only thing
	// that can make this request is the binary itself, over plain HTTP
	// (there is no CA bundle in the image either, so this deliberately never
	// uses TLS).
	healthcheckURL = "http://127.0.0.1:8080/healthz"
)

// doHealthcheck is the testable core of the -healthcheck flag: it performs a
// GET against url and reports success or failure as an error, so main can
// turn that into the process exit code Docker's HEALTHCHECK reads (0 or
// non-zero) without any of this logic living somewhere only reachable via
// os.Exit.
func doHealthcheck(url string) error {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck: status %d", resp.StatusCode)
	}
	return nil
}

func main() {
	healthcheck := flag.Bool("healthcheck", false, "verifica se o processo esta respondendo em localhost e sai com o codigo apropriado para o HEALTHCHECK do container")
	flag.Parse()

	if *healthcheck {
		if err := doHealthcheck(healthcheckURL); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		log.Error("DATA_DIR nao definido")
		os.Exit(1)
	}
	// Fail fast and loud at startup rather than boot a process that will
	// 500 on every single request forever. A missing or unreadable DATA_DIR
	// is a deployment mistake (a bind mount typo'd, a permission left wrong)
	// and belongs in the container's exit status and logs, not discovered
	// one confused user at a time. An *empty* DATA_DIR does not hit this
	// check at all — OpenRoot succeeds on an empty directory, because an
	// empty directory is a normal Sunday, not an error.
	if root, err := abrirDataDir(dir); err != nil {
		log.Error("DATA_DIR invalido", "dir", dir, "erro", err)
		os.Exit(1)
	} else {
		root.Close()
	}
	// RETENTION_WEEKS unset (or not a number) yields reter=0, meaning "no
	// display limit" — the same default as leaving it out entirely.
	reter, _ := strconv.Atoi(os.Getenv("RETENTION_WEEKS"))

	srv := &http.Server{Addr: listenAddr, Handler: newServer(log, dir, reter)}
	log.Info("relatorios ouvindo", "addr", listenAddr, "dir", dir, "reter", reter)
	if err := srv.ListenAndServe(); err != nil {
		log.Error("encerrou", "erro", err)
		os.Exit(1)
	}
}
