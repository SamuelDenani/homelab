// Command portal serves the homelab's front door and answers the proxy's
// forward-auth calls. It runs in a container with no Docker socket: the only
// things it can reach are the resolved view and the daemon's unix socket.
package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"homelab/internal/paths"
	"homelab/internal/portal"
	"homelab/internal/session"
)

const (
	sessionTTL = 7 * 24 * time.Hour
	listenAddr = ":8080"

	// trustedProxiesEnv names the environment variable that supplies
	// Options.TrustedProxies: a comma-separated list of CIDRs allowed to
	// set X-Forwarded-For and be believed for the login rate limiter's key
	// (see the TrustedProxies field doc in internal/portal/server.go). This
	// is read from the environment, not a secret file, because it is not
	// sensitive — it is a list of network ranges, not a credential — and
	// docker-compose.yml (the next task) sets it to the portal's own
	// Compose network subnet, the only place Caddy's forward_auth call can
	// originate from.
	//
	// Left unset, TrustedProxies is nil: the safe default (nobody is
	// trusted, X-Forwarded-For is ignored, every request is keyed on its
	// own RemoteAddr), but a degraded one — every container on the shared
	// Compose network then shares the RemoteAddr the proxy connects
	// through, so every login on the box falls into one rate-limit bucket
	// instead of one per real client. See the startup log line below,
	// which states which case is in effect and what it costs.
	trustedProxiesEnv = "HOMELAB_TRUSTED_PROXIES"
)

func sessionKey(raw string) ([]byte, error) {
	if len(raw) < 32 {
		return nil, fmt.Errorf("chave de sessao tem %d bytes, o minimo e 32", len(raw))
	}
	return []byte(raw), nil
}

// trustedProxies parses HOMELAB_TRUSTED_PROXIES' raw value into the CIDR
// list portal.Options.TrustedProxies expects. An empty or all-whitespace
// value — including an unset variable, which os.Getenv reports as "" —
// yields nil, Options.TrustedProxies' own zero value and the fail-closed
// default described on trustedProxiesEnv above.
func trustedProxies(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var cidrs []string
	for _, c := range strings.Split(raw, ",") {
		c = strings.TrimSpace(c)
		if c != "" {
			cidrs = append(cidrs, c)
		}
	}
	return cidrs
}

// statusWriter records the status code a handler wrote, so withAccessLog
// can log it after the fact — http.ResponseWriter itself exposes no way to
// read that back once WriteHeader has been called.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap exposes the wrapped http.ResponseWriter so http.ResponseController
// can see past this wrapper to the real connection underneath. Without this,
// ResponseController's own lookup (a type switch on http.ResponseWriter,
// falling back to an optional Unwrap() http.ResponseWriter method) stops at
// statusWriter -- which implements neither Flusher nor the deadline setters
// itself -- and every call through it fails with http.ErrNotSupported, even
// though the real *http.response one layer down supports all of them fine.
// That is exactly what silently defeated internal/portal/diag.go's log
// stream once withAccessLog started wrapping every handler: no flush ever
// reached the client, and the sliding write deadline that is supposed to
// reap a stalled reader never armed. A bare type assertion (w.(http.Flusher))
// would NOT be fixed by this alone -- Go's type assertions do not traverse
// Unwrap, only http.ResponseController does -- which is why diag.go also had
// to move off that assertion and onto http.NewResponseController(w).Flush().
func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// withAccessLog logs one line per request: method, path, remote address,
// status and duration. This is the only logging added to the portal's
// request path by this task — see the task-10 report for what is
// deliberately left for later (per-event logging of things like a forged
// session signature, a rate-limited login, or a view that failed to
// reload, all of which happen inside internal/portal's handlers and would
// need a logger threaded into that package to report on individually).
// Wrapping the handler here, in main, keeps this a binary-level concern
// instead of a change to the portal package's structure.
func withAccessLog(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		log.Info("requisicao",
			"metodo", r.Method,
			"caminho", r.URL.Path,
			"remoto", r.RemoteAddr,
			"status", sw.status,
			"duracao_ms", time.Since(start).Milliseconds(),
		)
	})
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	// The key arrives as a file mounted by Compose secrets, never as an env
	// var: docker inspect shows .Config.Env in plain text, and a leaked
	// signing key means forged login sessions.
	raw, err := os.ReadFile(paths.SessionKeyFile)
	if err != nil {
		log.Error("nao consegui ler a chave de sessao", "arquivo", paths.SessionKeyFile, "erro", err)
		os.Exit(1)
	}
	key, err := sessionKey(string(raw))
	if err != nil {
		log.Error("chave de sessao invalida", "erro", err)
		os.Exit(1)
	}

	proxies := trustedProxies(os.Getenv(trustedProxiesEnv))
	if len(proxies) == 0 {
		log.Warn(
			"variavel de CIDRs confiaveis vazia ou ausente: X-Forwarded-For nao e confiavel, "+
				"cada requisicao usa o proprio RemoteAddr como chave do rate limiter -- "+
				"todo login na rede compartilhada do Compose cai no mesmo balde ate essa variavel ser configurada",
			"variavel", trustedProxiesEnv,
		)
	} else {
		log.Info(
			"confiando em X-Forwarded-For vindo destes CIDRs para a chave do rate limiter de login",
			"variavel", trustedProxiesEnv, "cidrs", proxies,
		)
	}

	h, err := portal.NewServer(portal.Options{
		ViewPath:       paths.PortalView,
		HomelabdSocket: paths.Socket,
		Sessions:       session.NewManager(key, sessionTTL),
		Limiter:        portal.NewLimiter(10, time.Minute),
		TrustedProxies: proxies,
	})
	if err != nil {
		log.Error("portal nao subiu", "erro", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:    listenAddr,
		Handler: withAccessLog(log, h),

		// ReadHeaderTimeout bounds a client that trickles request headers
		// in slowly -- the classic slowloris shape.
		ReadHeaderTimeout: 10 * time.Second,
		// ReadTimeout bounds the rest of the request (here, POST /login's
		// small form body) against the same attack shape applied to the
		// body instead of the headers. It only ever gates *reading* a
		// request: GET /diag/logs/{service} has no body, so its read
		// finishes immediately and this never touches the long-lived
		// response that follows.
		ReadTimeout: 30 * time.Second,
		// IdleTimeout bounds a keep-alive connection sitting between
		// requests with nothing in flight. net/http applies it only once a
		// response has fully finished (after (*conn).serve's
		// w.finishRequest), so it cannot fire while
		// GET /diag/logs/{service} is actively streaming -- only after
		// that connection later goes idle for real.
		IdleTimeout: 60 * time.Second,

		// WriteTimeout is deliberately left unset (zero: no timeout).
		// net/http resets it only when the *next* request's headers are
		// read on a connection, never per Write -- so any nonzero value
		// here would silently cut off GET /diag/logs/{service} (diag.go's
		// logs handler), which holds its connection open on purpose to
		// follow a container's log. That handler is not unbounded in
		// practice: it already stops as soon as a write to the client
		// fails, which is how a reader that goes away is noticed.
	}

	log.Info("portal ouvindo", "endereco", listenAddr)
	if err := srv.ListenAndServe(); err != nil {
		log.Error("portal encerrou", "erro", err)
		os.Exit(1)
	}
}
