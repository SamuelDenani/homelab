// Package api exposes homelabd over a unix socket. The surface is deliberately
// tiny: reads, plus restart and redeploy. No exec, no container creation from
// user input, no arbitrary Docker access — a fully compromised portal (the
// future, network-facing client of this socket) can cause unavailability, not
// remote code execution on the host.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"homelab/internal/compose"
)

var ErrNotFound = errors.New("servico nao encontrado")

type Status struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Health string `json:"health"`
}

// State is everything the API needs from the rest of homelabd. It is an
// interface, not a concrete type, so tests can fake it without a real Docker
// socket.
type State interface {
	Services() ([]compose.Managed, error)
	Status(name string) (Status, error)
	Logs(ctx context.Context, name string, tail int, follow bool) (io.ReadCloser, error)
	Restart(ctx context.Context, name string) error
	Redeploy(ctx context.Context, name string) error
}

// maxConcurrentDockerShellouts bounds how many goroutines may be inside
// state.Status at once — which, on the real State (dockerState in
// cmd/homelab/state.go), is exactly how many `docker ps`/`docker inspect`
// child processes homelabd will have resident at once. This applies across
// every client of this socket, not just the portal — the portal is only
// the client that happened to reproduce the problem.
//
// homelabd runs under deploy/homelabd.service's MemoryMax=64M
// (67,108,864 bytes). Measured on the reproduction VM, idle, `systemctl
// show homelabd -p MemoryPeak` already reads 34,881,536 — leaving roughly
// 30.7MB of headroom before the cgroup's hard ceiling for homelabd's own Go
// heap PLUS every docker CLI child process combined. Firing five concurrent
// GET /services/<name>/status requests at this exact handler (three times
// over, on the same VM) drove MemoryPeak to exactly 67,108,864 and got the
// unit OOM-killed by systemd — proof that these short-lived subprocesses
// are not free, and that the daemon cannot assume a well-behaved caller.
//
// This is deliberately a SEPARATE number from maxConcurrentStatusFetches in
// internal/portal/diag.go, not the same constant reused: the portal's cap
// is about being a good citizen; this one is the real ceiling, because
// anything with access to this unix socket can fan out, and homelabd is the
// only party that owns the 64M cgroup budget being spent. 2 is deliberately
// tighter than the portal's 3: with headroom this thin, and each docker CLI
// invocation itself plausibly costing "tens of megabytes" (not confirmed
// against a real per-process measurement on this hardware — see
// task-12-report.md for exactly what to measure on the VM to pin this
// down), even 2 resident subprocesses at once is a considered risk, not a
// comfortable number, and MemoryMax itself may need to move rather than
// this cap alone carrying the whole fix.
//
// Update: it did. Real VM measurement after this cap shipped showed 64M was
// too tight independent of concurrency — even a SERIALIZED round of five
// status calls (no overlap at all) peaked at 87% of the old ceiling.
// deploy/homelabd.service now sets MemoryMax=128M (see that file's comment,
// and task-12-report.md under "Teto de memoria do homelabd", for the
// numbers). This constant did not change and does not need to: it bounds
// concurrent docker CLI subprocesses, which is orthogonal to how much
// headroom the cgroup gives each one — 2 was chosen as a conservative,
// defense-in-depth number given "no client, however rude, gets to fan out
// unboundedly," not as a value derived from fitting exactly under 64M.
//
// Scope: this only guards GET /services/{name}/status, the route the
// incident above actually exercised and the one a page like /diag fans out
// across every service. /logs is deliberately excluded from this same
// semaphore — it is long-lived (follow=1 keeps `docker logs -f` running for
// as long as a client keeps reading), and holding one of only 2 shared
// slots for an indefinite tail would starve every other status check on the
// box for no bounded amount of time. restart/redeploy are single,
// operator-triggered actions that no current client fans out.
const maxConcurrentDockerShellouts = 2

// NewServer builds the full API surface. Every route is listed here, in one
// place, on purpose: that makes "what can a portal do to this host" a
// one-screen answer. Do not add a route that runs arbitrary commands, spawns
// a shell in a container, or otherwise turns this into a general Docker
// proxy — that is precisely the surface this package exists to deny.
func NewServer(state State, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	// See maxConcurrentDockerShellouts above for why this exists and why 2.
	dockerSem := make(chan struct{}, maxConcurrentDockerShellouts)

	mux.HandleFunc("GET /services", func(w http.ResponseWriter, r *http.Request) {
		// Services re-resolves the config from disk (it calls
		// applier.Validate). A broken compose.yml/homelab.yml must surface as
		// a real error here, not as an empty 200: an operator who just typo'd
		// a label needs `homelab status` to say so, especially since that is
		// precisely the moment the diagnosis matters most.
		services, err := state.Services()
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, services)
	})

	mux.HandleFunc("GET /services/{name}/status", func(w http.ResponseWriter, r *http.Request) {
		// Wait for a slot before ever calling state.Status. The ctx.Done()
		// case matters here specifically because this handler has no
		// request-scoped budget of its own to fall back on — state.Status
		// does not even take a context (see the State interface above) — so
		// without it, a client that gave up while queued would otherwise
		// pin this goroutine (and its place in line) until it finally got a
		// turn, instead of freeing it the moment there is nobody left to
		// answer.
		select {
		case dockerSem <- struct{}{}:
			defer func() { <-dockerSem }()
		case <-r.Context().Done():
			http.Error(w, "requisicao cancelada esperando vaga para consultar o docker", http.StatusServiceUnavailable)
			return
		}
		st, err := state.Status(r.PathValue("name"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("GET /services/{name}/logs", func(w http.ResponseWriter, r *http.Request) {
		tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
		if tail <= 0 {
			tail = 500
		}
		follow := r.URL.Query().Has("follow")

		rc, err := state.Logs(r.Context(), r.PathValue("name"), tail, follow)
		if err != nil {
			writeErr(w, err)
			return
		}
		// rc must be closed on every exit path from here on: a normal EOF, a
		// read error, a write error (the client went away mid-stream), or the
		// request context being canceled. Wrapping the whole copy loop in this
		// one defer, right after the only point that can return early before
		// it, is what guarantees that.
		defer rc.Close()

		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		buf := make([]byte, 4096)
		for {
			n, rerr := rc.Read(buf)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					// Client disconnected (broken pipe, reset, etc). Nothing
					// more to write to, so stop reading too.
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			if rerr != nil {
				// io.EOF ends a non-follow stream normally; any other error
				// (including the underlying process dying because the request
				// context was canceled) also just ends the stream here. Either
				// way we stop, and the deferred rc.Close() above runs.
				return
			}
		}
	})

	mux.HandleFunc("POST /services/{name}/restart", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if err := state.Restart(r.Context(), name); err != nil {
			log.Error("restart falhou", "servico", name, "erro", err)
			writeErr(w, err)
			return
		}
		log.Info("servico reiniciado via api", "servico", name)
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /services/{name}/redeploy", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if err := state.Redeploy(r.Context(), name); err != nil {
			log.Error("redeploy falhou", "servico", name, "erro", err)
			writeErr(w, err)
			return
		}
		log.Info("redeploy disparado via api", "servico", name)
		w.WriteHeader(http.StatusNoContent)
	})

	// Go's net/http.ServeMux (1.22+) already answers 405 for a request whose
	// path matches a registered pattern but whose method does not, as long as
	// some pattern is registered for that exact path. Registering these two
	// GET handlers explicitly does not change behavior for the tests in this
	// package, but it removes any dependence on that inference: the 405 here
	// is produced by a handler this file owns, not by a mux fallback whose
	// trigger condition (another pattern registered on the identical path
	// string) is easy to break by refactoring the path later without
	// noticing. It also lets the response carry a correct Allow header.
	mux.HandleFunc("GET /services/{name}/restart", methodNotAllowed("POST"))
	mux.HandleFunc("GET /services/{name}/redeploy", methodNotAllowed("POST"))

	return mux
}

func methodNotAllowed(allowed string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", allowed)
		http.Error(w, "metodo nao permitido", http.StatusMethodNotAllowed)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNotFound) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

// Listen creates the unix socket homelabd serves the API on, replacing a
// stale socket file left behind by a previous run (otherwise net.Listen
// fails with "address already in use" on every restart). Mode is 0660: the
// owner (homelabd, running as root for the Docker socket) and its group can
// use it, nobody else can — the portal process is expected to run as a
// member of that group, never as root itself.
//
// It creates socketPath's parent directory first (0750, matching
// RuntimeDirectoryMode in homelabd.service), the same defensive MkdirAll
// lockApply (internal/apply/apply.go) and Materialize
// (internal/config/secrets.go) already do for their own paths under RunDir,
// and for the same two reasons: RuntimeDirectory only exists once systemd
// has started homelabd, so a manual `homelab daemon` during bootstrap needs
// to be able to create it; and paths.SocketDir is its own subdirectory of
// RunDir (see that constant's comment) precisely so the portal container can
// bind-mount the DIRECTORY instead of the socket file — unlinking and
// recreating the socket here, as this function does on every start, would
// otherwise pin a dead inode into any container that mounted the file
// directly.
//
// Listen does not serve: the caller owns the *http.Server (Handler: h,
// Serve(l)) and its shutdown sequence. An earlier version of this function
// took a http.Handler parameter it never used — a trap for the caller, who
// could plausibly assume passing a handler here was enough and end up
// serving http.DefaultServeMux instead. The signature no longer allows that
// mistake.
func Listen(socketPath string) (net.Listener, error) {
	if dir := filepath.Dir(socketPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, err
		}
	}
	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	l, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socketPath, 0o660); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
