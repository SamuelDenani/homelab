// Package portal serves the homelab's front door and is, at the same time, the
// forward-auth endpoint the proxy calls before every request.
//
// It never reads homelab.yml or secrets.yml, and never touches the Docker
// socket: it consumes the resolved view that homelabd writes, and talks to
// homelabd over a unix socket for runtime state. That is the whole reason the
// two are separate processes.
package portal

import (
	"embed"
	"fmt"
	"html/template"
	"io/fs"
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

	mu    sync.RWMutex
	cache *portalview.View
	mtime time.Time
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
func (s *Server) render(w http.ResponseWriter, code int, page string, data any) {
	t, ok := s.pages[page]
	if !ok {
		panic(fmt.Sprintf("portal: pagina desconhecida %q", page))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = t.ExecuteTemplate(w, "layout", data)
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
	s := &Server{opts: opts, pages: pages, decoyHash: decoy}
	// Fail closed at startup: without a view the portal knows neither who
	// exists nor what is routed, and serving a login that can never
	// authenticate is worse than not starting.
	if _, err := s.reload(); err != nil {
		return nil, fmt.Errorf("view do portal indisponivel: %w", err)
	}
	return s, nil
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
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.loginSubmit)
	mux.HandleFunc("POST /logout", s.logout)
	return mux
}

// reload re-reads the view when homelabd has replaced it. Cheap enough to do
// per request: one Stat, and a parse only when the mtime moved.
func (s *Server) reload() (*portalview.View, error) {
	info, err := os.Stat(s.opts.ViewPath)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	if s.cache != nil && info.ModTime().Equal(s.mtime) {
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
	s.cache, s.mtime = v, info.ModTime()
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
