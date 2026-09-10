package portal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"homelab/internal/api"
	"homelab/internal/authz"
	"homelab/internal/portalview"
)

// diagData feeds templates/diag.html. Status is keyed by service name and
// holds a pointer, not a value: html/template's {{with}} treats the zero
// value of a struct as non-empty (structs are always "true"), so a missing
// entry has to read as nil to fall through to the template's {{else}}
// branch instead of silently rendering blank State/Health cells.
type diagData struct {
	Title               string
	Dominio             string
	Usuario             string
	Servicos            []portalview.Service
	Status              map[string]*api.Status
	RuntimeIndisponivel bool
}

// newHomelabdClient builds the client the portal uses to reach homelabd over
// its unix socket. Built once, at server construction (see newServer in
// server.go), never per request — recreating a Transport on every call would
// throw away connection reuse for no reason on a box this small. Timeout is
// left at zero deliberately: the log stream (logs, below) is long-lived on
// purpose, so the caller's request context is what has to bound each call,
// not a client-wide deadline that would cut a live tail off after N seconds.
func newHomelabdClient(socket string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
			},
		},
	}
}

// isSuperuser reports whether user holds a role marked Superuser in v.Roles.
// Resolved fresh from the view on every call, never cached: the same reason
// authz.Decide never caches a role decision on the session token — a role
// change or a revocation has to take effect on the very next request.
func isSuperuser(v *portalview.View, user string) bool {
	for _, r := range v.Users[user].Roles {
		if v.Roles[r].Superuser {
			return true
		}
	}
	return false
}

// diag serves "/diag": the page an operator opens when something on the
// homelab is broken and there is no monitor attached to find out why. It
// requires a superuser role — the full tab shows the log of every service,
// not just the ones the caller's own roles reach, so opening it at all is
// itself an elevated action. (Whether *reading a single service's log*
// should also require superuser is a separate question; see logs, below.)
//
// The page must render even when homelabd is unreachable — that is the
// entire point of a diagnostics page on a Pi with no monitor attached, see
// fetchStatuses — so a homelabd outage degrades this handler, it never
// fails it.
func (s *Server) diag(w http.ResponseWriter, r *http.Request) {
	v, user, _, ok := s.sessionUser(w, r)
	if !ok {
		return
	}
	if !isSuperuser(v, user) {
		http.Error(w, "o diagnostico completo exige uma role superuser", http.StatusForbidden)
		return
	}
	status, available := s.fetchStatuses(r.Context(), v.Services)
	s.render(w, http.StatusOK, "diag.html", diagData{
		Title:               "diagnostico",
		Dominio:             v.Domain,
		Usuario:             user,
		Servicos:            v.Services,
		Status:              status,
		RuntimeIndisponivel: !available,
	})
}

// errHomelabdUnreachable marks a transport-level failure talking to
// homelabd (socket missing, daemon not answering, timed out) — as opposed to
// an HTTP-level error answered by a live daemon, which only means the one
// service being asked about had a problem.
var errHomelabdUnreachable = errors.New("homelabd nao respondeu")

// fetchStatuses asks homelabd for the live state of every service in the
// view, concurrently — not one call after another. On the real homelabd
// (cmd/homelab/state.go), a single Status() call shells out to `docker`
// twice (`ps -a`, then `inspect`), each taking a few hundred milliseconds on
// a Raspberry Pi 3. A sequential loop with one shared deadline for the whole
// pass used to mean that past roughly six services the shared budget ran out
// mid-loop, and every call after that failed with a deadline error — which
// this function then reported as "homelabd did not respond" even though the
// first six calls had just proven it was up and answering fine. Fanning the
// calls out with their own goroutine and their own 3s timeout each fixes
// both problems at once: total wall-clock stops growing with the number of
// services, and one slow or timed-out service can no longer make the ones
// that already succeeded look like they never happened.
//
// The two failure kinds are deliberately NOT treated the same:
//   - A dial-level failure (fetchStatus's errHomelabdUnreachable — socket
//     missing, connection refused) is systemic: every goroutine here dials
//     the exact same socket, so one such failure is every such failure, and
//     it means the daemon itself is unreachable.
//   - A context.DeadlineExceeded for one particular service does not mean
//     that: it means homelabd took too long answering THAT question, which
//     on a Pi 3 doing two docker shellouts per service is an ordinary,
//     expected thing to happen occasionally, not proof of an outage.
//
// The page is marked unavailable when a dial failure was seen, or when
// nothing at all came back (every call failed, whatever the reason) — never
// merely because some subset of calls, among others that succeeded, ran
// out of time.
// maxConcurrentStatusFetches bounds how many of fetchStatuses's goroutines
// may be calling homelabd at once, regardless of how many services the view
// lists.
//
// Measured on the reproduction VM: deploy/homelabd.service sets
// MemoryMax=64M (67,108,864 bytes). Idle, `systemctl show homelabd -p
// MemoryPeak` already reads 34,881,536. Firing five concurrent GET
// /services/<name>/status requests at homelabd's socket - exactly what an
// unbounded fetchStatuses does for a five-service view - three times over,
// drove MemoryPeak to 67,108,864, the ceiling exactly, and got the unit
// OOM-killed by systemd. Every one of those calls makes homelabd shell out
// to the docker CLI (cmd/homelab/state.go: `docker ps -a`, then `docker
// inspect`), and those subprocesses live in homelabd's own cgroup, not the
// portal's - an unbounded fan-out here spends a budget this process does
// not own.
//
// 3, not some other small number, because it is the exact concurrency
// TestFetchStatusesRunsCallsConcurrently already exercises and depends on:
// it keeps today's common case (a personal homelab with three or fewer
// services) exactly as concurrent as before this fix, and only changes
// behavior once a view has MORE services than that - precisely the
// five-service case that killed the VM. This cap is the portal being a good
// citizen of homelabd's memory budget; homelabd also caps its own
// concurrent docker shell-outs independently (see
// maxConcurrentDockerShellouts in internal/api/server.go), because the
// portal is not the only possible client of that socket and the daemon is
// the only party that actually owns the cgroup.
//
// Update: MemoryMax has since moved to 128M (deploy/homelabd.service; see
// that file's comment and task-12-report.md under "Teto de memoria do
// homelabd") — real VM measurement showed 64M was too tight even without
// any concurrency at all. This constant is unaffected and did not change:
// it is about the portal being a good citizen of homelabd's socket, not a
// value fitted to any specific ceiling, and 3 still keeps
// TestFetchStatusesRunsCallsConcurrently's existing assumption intact.
const maxConcurrentStatusFetches = 3

func (s *Server) fetchStatuses(ctx context.Context, services []portalview.Service) (map[string]*api.Status, bool) {
	type outcome struct {
		name string
		st   *api.Status
		err  error
	}
	results := make(chan outcome, len(services))
	sem := make(chan struct{}, maxConcurrentStatusFetches)
	var wg sync.WaitGroup
	for _, svc := range services {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			// Acquire a slot before doing anything else. Waiting here is
			// bounded by construction, not by a timer: at most
			// maxConcurrentStatusFetches calls are ever running at once,
			// and each of those holds its slot for at most its own 3s
			// budget below (see fetchStatus), so a goroutine can never wait
			// longer than roughly ceil(len(services)/maxConcurrentStatusFetches)
			// times that. The ctx.Done() case exists so a goroutine that is
			// still queued when the page's own request context ends (the
			// browser navigated away) does not leak instead of exiting.
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results <- outcome{name: name, err: ctx.Err()}
				return
			}
			callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			st, err := s.fetchStatus(callCtx, name)
			results <- outcome{name: name, st: st, err: err}
		}(svc.Name)
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	out := make(map[string]*api.Status, len(services))
	sawDialFailure := false
	sawSuccess := false
	for r := range results {
		switch {
		case r.err == nil:
			out[r.name] = r.st
			sawSuccess = true
		case errors.Is(r.err, errHomelabdUnreachable):
			sawDialFailure = true
		default:
			// A single service's HTTP-level error (answered, just not 200)
			// or its own deadline running out. Neither says anything about
			// the other services or about the daemon as a whole — the entry
			// is simply left out of out, and the row renders "desconhecido".
		}
	}

	available := true
	if sawDialFailure || (len(services) > 0 && !sawSuccess) {
		available = false
	}
	return out, available
}

func (s *Server) fetchStatus(ctx context.Context, service string) (*api.Status, error) {
	// url.PathEscape here is defense in depth, not the guard: service names
	// in this loop come from v.Services, the resolved view, never from a
	// request — there is nothing client-controlled to escape on this path.
	// The escape stays anyway so this call shares the exact same URL
	// construction as logs, below, where the name IS client-controlled.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://homelabd/services/"+url.PathEscape(service)+"/status", nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.homelabd.Do(req)
	if err != nil {
		// Deliberately NOT collapsed into errHomelabdUnreachable: a
		// context.DeadlineExceeded here means this one call's own 3s budget
		// (see fetchStatuses) ran out, which on a Pi 3 doing two docker
		// shellouts per service is an ordinary slow answer, not proof the
		// daemon is gone. errHomelabdUnreachable is reserved for a real
		// transport failure — dial refused, socket missing — which, because
		// every call dials the identical socket, really does mean the whole
		// daemon is unreachable.
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("tempo esgotado consultando %q: %w", service, err)
		}
		return nil, errHomelabdUnreachable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("homelabd respondeu %d para %q", resp.StatusCode, service)
	}
	var st api.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return nil, err
	}
	return &st, nil
}

// defaultLogWriteDeadline is the production value of Server.logWriteDeadline
// (see server.go). Tens of seconds is the target scale: long enough that no
// legitimate write to a client that is actually reading ever takes this
// long on a local network, short enough that a stalled reader on a 1GB box
// is reaped well within a minute rather than pinning a goroutine, a unix
// connection to homelabd, and an upstream `docker logs -f` indefinitely.
// See the comment on logs, below, for why this is reset before every write
// instead of being a one-shot timer, and why no keepalive write accompanies
// it.
const defaultLogWriteDeadline = 30 * time.Second

var preEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// escapeForPre neutralizes a raw container log line for the exact context it
// lands in: text appended into a <pre> element in the browser. A log line is
// untrusted text — it can contain anything a request handler, a crash
// dump, or an attacker probing the service chose to print — and it must
// come through as literal characters, never as markup that could execute.
func escapeForPre(s string) string { return preEscaper.Replace(s) }

// logs serves "/diag/logs/{service}", streaming (not buffering) a tail of a
// single container's log to the browser.
//
// Design note on the response shape: this route is NOT Server-Sent Events,
// despite "live log stream" being the kind of thing SSE gets reached for by
// habit. There is exactly one event type here (a chunk of log text) and
// exactly one consumer (the <pre> on this same page) — SSE's framing
// (event:/data: lines, a blank-line separator) and reconnection semantics
// buy nothing for that. Instead this is a plain chunked response the page's
// own script reads incrementally and appends into the <pre> as bytes
// arrive (see templates/diag.html). The body is HTML-escaped by
// escapeForPre because it is inserted as innerHTML on the client, so the
// Content-Type below is text/html to match: serving escaped content as
// text/plain would make the browser render the escaped entities themselves
// ("&lt;script&gt;") instead of decoding them back to the literal characters
// they stand for.
//
// Authorization: this now requires the SAME superuser role /diag itself
// requires, not merely "reaches the service" (what authz.Decide alone would
// grant). A raw container log routinely says more than the service exposes
// over HTTP — a connection string in a startup error, a token in a request
// trace — so treating "can reach the service" as "may read its log" would
// let anyone who can reach a service curl secrets out of its log that the
// service itself never shows them. Reading logs is a diagnostics action,
// same as opening the page that lists them.
//
// cmd/portal deliberately leaves the server-wide WriteTimeout unset: Go's
// net/http arms that timeout once per request right after headers parse and
// only re-arms it on the NEXT request's headers, never per Write, so any
// nonzero value would silently truncate a live tail partway through. That
// makes this handler responsible for its own protection: with no deadline
// anywhere, a client that stops reading WITHOUT closing the connection
// (a network drop, a laptop put to sleep, a half-open TCP session a NAT
// silently dropped) makes a Write to it block forever. It never returns an
// error, so the "stop as soon as a write fails" logic below never
// triggers — the goroutine, the unix connection to homelabd, and the
// upstream `docker logs -f` process all stay pinned. One client can hold
// many of those open on a box with 1GB of RAM. See the write loop below for
// the fix (a sliding per-write deadline via http.NewResponseController) and
// why it does not also need a keepalive write.
func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	v, user, epoch, ok := s.sessionUser(w, r)
	if !ok {
		return
	}
	if !isSuperuser(v, user) {
		http.Error(w, "o diagnostico completo exige uma role superuser", http.StatusForbidden)
		return
	}
	service := r.PathValue("service")
	// authz.Decide is still worth calling even though every caller here is
	// already a superuser: it is what rejects a service name absent from
	// the view (DenyUnknownService), keeping "unknown service" a 403
	// instead of a request forwarded to homelabd for a name that names
	// nothing.
	if d, _ := authz.Decide(v, user, epoch, true, service); d != authz.Allow {
		http.Error(w, "voce nao tem acesso ao log deste servico", http.StatusForbidden)
		return
	}

	// url.PathEscape is defense in depth here, not the primary guard: the
	// real guard is the authz.Decide call above, which already refuses any
	// service name that is not a literal entry in the view. This escape
	// protects the upstream request line itself, so a name that somehow
	// passed that check can never be split into extra path segments or
	// otherwise reshape which homelabd route actually gets hit.
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet,
		"http://homelabd/services/"+url.PathEscape(service)+"/logs?tail=200&follow=1", nil)
	if err != nil {
		http.Error(w, "nao consegui montar a requisicao", http.StatusInternalServerError)
		return
	}
	resp, err := s.homelabd.Do(req)
	if err != nil {
		http.Error(w, "o homelabd nao respondeu", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		http.Error(w, "nao consegui ler o log deste servico", http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)

	// Fixed-size buffer, read-escape-write-flush per chunk: at no point does
	// this loop hold more than one buffer's worth of log in memory. That
	// matters here specifically — the box this runs on has 1GB of RAM, and
	// a `--tail` of a chatty container's log must not become an
	// unbounded read into a []byte that grows with the log.
	buf := make([]byte, 4096)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			// Sliding write deadline: reset immediately before this write,
			// not once at the top of the handler. That is what makes it
			// safe for a genuinely quiet container — no line for minutes or
			// hours — to keep a legitimate tail alive: the deadline only
			// governs how long THIS write attempt may take to reach the
			// client, and no write is even attempted while we are simply
			// waiting on resp.Body.Read for the next line upstream. Every
			// successful write pushes a fresh s.logWriteDeadline window
			// forward; a client that has stopped reading fails the very
			// next write attempt once the window closes.
			//
			// ErrNotSupported from SetWriteDeadline is tolerated, not
			// fatal: httptest.ResponseRecorder (used throughout this
			// package's tests) does not implement the optional deadline
			// interface ResponseController needs, and a deployment behind
			// some unusual proxy might not either. In both cases the
			// honest response is "no deadline enforcement is possible on
			// this connection", not "abort a stream that is otherwise
			// fine" — so the write proceeds without one. Any OTHER error
			// means the connection is in a state this handler no longer
			// understands, and is treated exactly like a failed write,
			// below: the stream ends here.
			if err := rc.SetWriteDeadline(time.Now().Add(s.logWriteDeadline)); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return
			}
			if _, werr := io.WriteString(w, escapeForPre(string(buf[:n]))); werr != nil {
				// The browser went away mid-stream, or the deadline above
				// just expired against a reader that stopped without
				// closing — either way this is a real, intentional end of
				// the stream: return here, rather than looping back to
				// read more from homelabd and quietly drop it, which would
				// leave the goroutine and the upstream connection pinned
				// behind what would look, from the outside, like a log
				// that simply stopped producing output.
				return
			}
			// rc.Flush(), never a raw w.(http.Flusher) type assertion: cmd/portal
			// wraps every handler's ResponseWriter in its own statusWriter
			// (withAccessLog, cmd/portal/main.go), and a type assertion sees only
			// the concrete type sitting directly in the interface value -- it
			// does not look past a wrapper the way http.ResponseController does
			// (it follows an optional Unwrap() http.ResponseWriter method).
			// Before statusWriter grew that method, w.(http.Flusher) here
			// silently yielded false in production, forever: nothing ever
			// flushed, so a quiet container's tail sat in net/http's own buffer
			// until it filled (roughly 2KB) instead of reaching the browser as
			// each chunk arrived. Tolerated the same way SetWriteDeadline's
			// error is tolerated just above: http.ErrNotSupported means this
			// particular connection cannot flush (httptest.ResponseRecorder in
			// this package's own tests has no Unwrap chain to walk and no
			// FlushError, so it hits this case too, though it happens to
			// implement Flush() directly and never reaches ErrNotSupported) --
			// proceed without one. Any OTHER error means the connection is in a
			// state this handler no longer understands, and ends the stream
			// exactly like a failed write does.
			if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return
			}
		}
		if rerr != nil {
			// io.EOF ends the stream normally; any other error (including
			// the request context being canceled because the browser
			// navigated away) also just ends it here.
			return
		}
	}
}
