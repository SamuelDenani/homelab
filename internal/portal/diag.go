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
// view. This is the one place the diagnostics page depends on homelabd being
// up, and homelabd being down is exactly the situation this page exists to
// survive: the moment any call comes back with a transport-level error, the
// whole block is reported unavailable and the loop stops — every remaining
// call would fail identically, so there is nothing to gain by making them.
// An HTTP-level error for a single service (it answered, just not with a
// 200) only leaves that one service's entry out of the map; it does not
// mark the whole daemon unreachable.
//
// A 3s budget bounds the whole loop, not each call: a homelabd that is up
// but wedged must not be able to hang a superuser's page load indefinitely.
func (s *Server) fetchStatuses(ctx context.Context, services []portalview.Service) (map[string]*api.Status, bool) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	out := make(map[string]*api.Status, len(services))
	for _, svc := range services {
		st, err := s.fetchStatus(ctx, svc.Name)
		if err != nil {
			if errors.Is(err, errHomelabdUnreachable) {
				return out, false
			}
			continue
		}
		out[svc.Name] = st
	}
	return out, true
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
	flusher, _ := w.(http.Flusher)

	// Fixed-size buffer, read-escape-write-flush per chunk: at no point does
	// this loop hold more than one buffer's worth of log in memory. That
	// matters here specifically — the box this runs on has 1GB of RAM, and
	// a `--tail` of a chatty container's log must not become an
	// unbounded read into a []byte that grows with the log.
	buf := make([]byte, 4096)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := io.WriteString(w, escapeForPre(string(buf[:n]))); werr != nil {
				// The browser went away mid-stream. Nothing left to write
				// to, so stop reading too.
				return
			}
			if flusher != nil {
				flusher.Flush()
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
