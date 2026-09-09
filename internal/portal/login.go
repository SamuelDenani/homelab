package portal

import (
	"net"
	"net/http"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// mensagemGenerica is deliberately the same for a wrong password and an unknown
// user: distinct messages would enumerate accounts.
const mensagemGenerica = "usuario ou senha invalidos"

type pageData struct {
	Title string
	Erro  string
}

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	s.renderLogin(w, http.StatusOK, "")
}

func (s *Server) renderLogin(w http.ResponseWriter, code int, erro string) {
	s.render(w, code, "login.html", pageData{Title: "entrar", Erro: erro})
}

// clientIP is the address the rate limiter keys on. In production this
// handler sits behind Caddy, so r.RemoteAddr is always the proxy container's
// address, never the real client's — keying on it would put every login on
// the network in one bucket, and a single attacker could lock out every user
// at once.
//
// Caddy's forward_auth sets X-Forwarded-For to its own observation of the
// peer. This reads the LAST entry deliberately, not the first: if Caddy
// overwrites the header outright, there is exactly one entry and it is the
// true peer; if Caddy appends its own view of the peer to whatever arrived,
// the appended value lands last and any attacker-forged prefix sits before
// it, never after. Either way the last entry is the proxy's own observation,
// and a client cannot push a forged address past it — it can only add noise
// in front.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		last := strings.TrimSpace(parts[len(parts)-1])
		if last != "" {
			return last
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.opts.Limiter.Allow(clientIP(r)) {
		s.renderLogin(w, http.StatusTooManyRequests, "tentativas demais, espere um pouco")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderLogin(w, http.StatusBadRequest, mensagemGenerica)
		return
	}
	user := r.PostFormValue("user")
	pass := r.PostFormValue("password")

	v := s.view()
	if v == nil {
		s.renderLogin(w, http.StatusServiceUnavailable, "configuracao indisponivel, tente de novo")
		return
	}
	u, ok := v.Users[user]

	// Compare even when the user does not exist, against a real bcrypt hash
	// generated at construction (see Server.decoyHash), so the response time
	// does not reveal which usernames are real.
	hash := []byte(u.PasswordHash)
	if !ok {
		hash = s.decoyHash
	}
	if err := bcrypt.CompareHashAndPassword(hash, []byte(pass)); !ok || err != nil {
		s.renderLogin(w, http.StatusUnauthorized, mensagemGenerica)
		return
	}

	tok, err := s.opts.Sessions.Issue(user, u.SessionEpoch)
	if err != nil {
		s.renderLogin(w, http.StatusInternalServerError, "nao consegui abrir a sessao")
		return
	}
	http.SetCookie(w, s.cookie(v.Domain, tok, 0))
	http.Redirect(w, r, safeRedirect(r.URL.Query().Get("redirect")), http.StatusSeeOther)
}

// safeRedirect only allows same-site paths, never a full URL. dest[0] != '/'
// rejects an absolute URL like "https://evil.example.com" — but that check
// alone is not enough: "//evil.example.com" also starts with '/'. It is a
// protocol-relative URL, and a browser resolves it as absolute, to another
// host entirely. "/\evil.example.com" is rejected for the same reason: some
// browsers normalize a leading backslash to a slash, turning it into the
// same protocol-relative form. Both are caught here alongside the plain
// absolute-URL case.
func safeRedirect(dest string) string {
	if dest == "" || dest[0] != '/' {
		return "/"
	}
	if len(dest) > 1 && (dest[1] == '/' || dest[1] == '\\') {
		return "/"
	}
	return dest
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	v := s.view()
	domain := ""
	if v != nil {
		domain = v.Domain
	}
	http.SetCookie(w, s.cookie(domain, "", -1))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// cookie carries identity across every subdomain, which is what makes SSO work
// without any service knowing about authentication.
func (s *Server) cookie(domain, value string, maxAge int) *http.Cookie {
	d := ""
	if domain != "" {
		// A bare "." is not a valid Domain attribute — it only makes sense as
		// a prefix on a real domain. Leaving it empty when domain is unknown
		// (the view is unavailable) means the browser treats this as a
		// host-only cookie for the current host instead of a malformed one,
		// so logout can still clear it.
		d = "." + domain
	}
	return &http.Cookie{
		Name:     CookieName,
		Value:    value,
		Path:     "/",
		Domain:   d,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}
