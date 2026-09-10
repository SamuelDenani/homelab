// Package portal serves the homelab's front door and is, at the same time, the
// forward-auth endpoint the proxy calls before every request.
//
// It never reads homelab.yml or secrets.yml, and never touches the Docker
// socket: it consumes the resolved view that homelabd writes, and talks to
// homelabd over a unix socket for runtime state. That is the whole reason the
// two are separate processes.
package portal

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	"homelab/internal/portalview"
	"homelab/internal/session"
)

//go:embed templates/*.html
var templatesFS embed.FS

// CookieName is also the name the proxy's forward_auth flow relies on.
const CookieName = "homelab_session"

// decoyPassword backs decoyHash. It is never a real credential — it exists
// only so decoyHash is a genuine bcrypt digest instead of a hand-written
// literal. See newServer and the D1 note on decoyHash.
const decoyPassword = "senha-descartavel-so-para-gerar-o-hash-de-decoy"

type Options struct {
	ViewPath string
	Sessions *session.Manager
	Limiter  *Limiter
	Now      func() time.Time

	// HomelabdSocket is the path to the unix socket homelabd's API
	// (internal/api) listens on. The diagnostics page (diag.go) is the only
	// consumer: it is how the portal reaches live service status and
	// container logs without ever touching Docker itself. Left empty (or
	// pointing at a socket nobody is listening on), every call through it
	// simply fails — the diagnostics page is built to degrade instead of
	// erroring out when that happens, see diag.go's fetchStatuses.
	HomelabdSocket string

	// TrustedProxies lists, as CIDRs, the addresses allowed to set
	// X-Forwarded-For and be believed. The portal sits on a Compose network
	// shared with every other service, not only behind Caddy — any other
	// container that can reach it directly would otherwise control the
	// rate-limiter key by forging the header: rotate it for unlimited
	// bcrypt guessing, or pin it to a victim's address to lock that person
	// out. An empty list means trust nothing: every request is keyed on its
	// own RemoteAddr, never on a header. See clientIP in login.go.
	TrustedProxies []string
}

type Server struct {
	opts  Options
	pages map[string]*template.Template

	// decoyHash is a real bcrypt hash, generated once here at the same cost
	// real user hashes use, over a throwaway password nobody will ever type.
	// loginSubmit compares against it when the submitted user does not
	// exist, so an unknown user costs exactly as much CPU as a known one and
	// the response time cannot be used to enumerate accounts. A fixed
	// string literal cannot do this job unless it happens to be a
	// well-formed bcrypt hash of the right length: anything else fails
	// CompareHashAndPassword on FORMAT and returns instantly, doing none of
	// bcrypt's work — which is the exact channel this field exists to close.
	decoyHash []byte

	// trustedProxies is opts.TrustedProxies, parsed once here so a
	// malformed CIDR fails the server's construction instead of being
	// discovered per request inside clientIP.
	trustedProxies []*net.IPNet

	// homelabd is built once, here, not per request: the log stream
	// (diag.go's logs handler) is long-lived on purpose, so this client
	// carries no request Timeout of its own — the incoming request's
	// context is what bounds each call. See newHomelabdClient in diag.go.
	homelabd *http.Client

	// logWriteDeadline bounds a single chunk write inside logs (diag.go),
	// reset right before every write so an active tail never expires. It is
	// a field, not a literal constant, only so a test can inject an
	// already-past duration and observe the handler return instead of
	// hanging — production always gets defaultLogWriteDeadline, assigned
	// once below, and nothing in the request path ever changes it.
	logWriteDeadline time.Duration

	mu    sync.RWMutex
	cache *portalview.View
	mtime time.Time
	// size is compared alongside mtime in reload. A filesystem's mtime
	// resolution can be coarser than the time between two writes — two
	// `homelab apply` runs close together can land inside the same tick —
	// and a second write that does would otherwise look unchanged to
	// reload and pin a stale cache, silently swallowing a session_epoch
	// bump, which is the mechanism sessions are revoked through.
	size int64
}

// loadPages builds one template set per page, each pairing layout.html with
// exactly one other file from the embedded templates directory, keyed by
// that file's base name. Enumerating the directory — instead of a hardcoded
// list of page names — means a later task that adds catalog.html or
// diag.html needs to add only the file: nothing here has to change.
//
// This exists because template.ParseFS(templatesFS, "templates/*.html")
// parses every file into ONE set. Every page template defines
// {{define "body"}}, so in a single set the last file parsed silently wins
// and replaces every other page's body — the login page would end up
// rendering, say, the diagnostics body. Keeping one set per page makes that
// collision structurally impossible instead of relying on file-parsing
// order.
func loadPages(fsys embed.FS) (map[string]*template.Template, error) {
	entries, err := fs.ReadDir(fsys, "templates")
	if err != nil {
		return nil, fmt.Errorf("lendo o diretorio de templates: %w", err)
	}
	pages := make(map[string]*template.Template)
	for _, e := range entries {
		if e.IsDir() || e.Name() == "layout.html" {
			continue
		}
		t, err := template.ParseFS(fsys, "templates/layout.html", "templates/"+e.Name())
		if err != nil {
			return nil, fmt.Errorf("compilando %s: %w", e.Name(), err)
		}
		pages[e.Name()] = t
	}
	return pages, nil
}

// render executes the named page's own template set. page must be a key
// present in s.pages — every caller passes a literal page name, never one
// derived from a request, so a miss here is a programming error, not a user
// condition. It panics instead of rendering a blank body: net/http recovers
// the panic per request and logs it, which is loud and gets noticed, where a
// silently empty page would not be.
//
// Execution renders into a buffer before anything is written to w. Tasks 8
// and 9 add data-driven pages, and ExecuteTemplate can fail partway through
// on bad input; writing straight to w would already have sent the status
// header and some bytes by the time that happens, turning a render failure
// into a truncated 200 instead of a real error response.
func (s *Server) render(w http.ResponseWriter, code int, page string, data any) {
	t, ok := s.pages[page]
	if !ok {
		panic(fmt.Sprintf("portal: pagina desconhecida %q", page))
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", data); err != nil {
		http.Error(w, "erro ao renderizar a pagina", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = buf.WriteTo(w)
}

// newServer builds the Server value without wiring HTTP routes, so tests in
// this package can reach fields like pages and decoyHash directly. NewServer
// is the public constructor and adds the routing on top.
func newServer(opts Options) (*Server, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	pages, err := loadPages(templatesFS)
	if err != nil {
		return nil, fmt.Errorf("carregando templates: %w", err)
	}
	trusted, err := parseTrustedProxies(opts.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("TrustedProxies invalido: %w", err)
	}
	// D1: generated once, here, at construction — never per request. bcrypt
	// is expensive on purpose, and recomputing the decoy on every login
	// attempt would burn exactly the CPU budget the rate limiter exists to
	// protect. bcrypt.DefaultCost is 10, the same cost real user hashes use
	// (see the spec's section 7.2), so the two comparisons cost the
	// same.
	decoy, err := bcrypt.GenerateFromPassword([]byte(decoyPassword), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("gerando o hash de decoy: %w", err)
	}
	s := &Server{
		opts:             opts,
		pages:            pages,
		decoyHash:        decoy,
		trustedProxies:   trusted,
		homelabd:         newHomelabdClient(opts.HomelabdSocket),
		logWriteDeadline: defaultLogWriteDeadline,
	}
	// Fail closed at startup: without a view the portal knows neither who
	// exists nor what is routed, and serving a login that can never
	// authenticate is worse than not starting.
	if _, err := s.reload(); err != nil {
		return nil, fmt.Errorf("view do portal indisponivel: %w", err)
	}
	return s, nil
}

// parseTrustedProxies parses every CIDR once, at construction, so a
// malformed entry in configuration fails the server's startup — the same
// fail-closed posture as the view check right after this runs — instead of
// surfacing per request deep inside clientIP.
func parseTrustedProxies(cidrs []string) ([]*net.IPNet, error) {
	nets := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", c, err)
		}
		nets = append(nets, n)
	}
	return nets, nil
}

// isTrustedProxy reports whether host — already stripped of any port — is
// inside one of s.trustedProxies. An empty s.trustedProxies (the zero value
// of Options.TrustedProxies) always returns false: fail closed, so a
// deployment that forgets to configure it over-counts distinct clients under
// one rate-limit key rather than letting anyone on the network forge it.
func (s *Server) isTrustedProxy(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, n := range s.trustedProxies {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func NewServer(opts Options) (http.Handler, error) {
	s, err := newServer(opts)
	if err != nil {
		return nil, err
	}
	return s.routes(), nil
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.catalog)
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.loginSubmit)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /auth/verify", s.verify)
	mux.HandleFunc("GET /diag", s.diag)
	mux.HandleFunc("GET /diag/logs/{service}", s.logs)
	return mux
}

// reload re-reads the view when homelabd has replaced it. Cheap enough to do
// per request: one Stat, and a parse only when the mtime or the size moved.
func (s *Server) reload() (*portalview.View, error) {
	info, err := os.Stat(s.opts.ViewPath)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	if s.cache != nil && info.ModTime().Equal(s.mtime) && info.Size() == s.size {
		v := s.cache
		s.mu.RUnlock()
		return v, nil
	}
	s.mu.RUnlock()

	v, err := portalview.Load(s.opts.ViewPath)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.cache, s.mtime, s.size = v, info.ModTime(), info.Size()
	s.mu.Unlock()
	return v, nil
}

// view returns nil when the view cannot be read. Every caller treats nil as
// deny — authz.Decide does exactly that. A view that becomes unreadable after
// a successful start must keep failing closed, never fall back to the last
// good cache silently past the point where the cache itself is suspect: here
// that means reload's error simply propagates as nil, not as s.cache.
func (s *Server) view() *portalview.View {
	v, err := s.reload()
	if err != nil {
		return nil
	}
	return v
}

// domain returns the last known-good domain, even when the current reload
// attempt fails. logout uses this, never view(): a session cookie was set
// under a real domain at login time, and it has to be clearable under that
// same domain even if the view is only momentarily unavailable (disk full,
// mid-write, deleted) at the moment of logout. reload only ever assigns
// s.cache on success, so once a server has started — which requires one
// successful reload, see newServer's fail-closed check — s.cache keeps the
// last good value forever, regardless of how many later reload attempts
// fail.
func (s *Server) domain() string {
	s.reload() // best effort: pick up a newer domain if the file happens to be readable right now
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cache == nil {
		return ""
	}
	return s.cache.Domain
}
