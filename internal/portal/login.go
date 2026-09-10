package portal

import (
	"net"
	"net/http"
	"net/url"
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
	// Every response this page can produce carries a password field (or is
	// one submission away from having just carried one): a cache or a
	// browser's back-forward store must never replay it, and nosniff keeps
	// a browser from ever guessing this HTML is something other than what
	// it says it is. renderLogin is the one choke point every GET /login
	// and POST /login response passes through, success or failure alike.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	s.render(w, code, "login.html", pageData{Title: "entrar", Erro: erro})
}

// clientIP is the address the rate limiter keys on. In production this
// handler sits behind Caddy, so a request that actually came through Caddy
// has RemoteAddr set to the proxy container's address — but the portal also
// listens on a Compose network shared with every other service, where any
// other container that can reach it directly controls X-Forwarded-For
// outright: rotate the header for unlimited bcrypt guessing, or pin it to a
// victim's address to lock that person out. The header is honored only when
// RemoteAddr itself falls inside s.trustedProxies; an empty list (the zero
// value of Options.TrustedProxies) trusts nothing, so every request is keyed
// on its own RemoteAddr.
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !s.isTrustedProxy(host) {
		return host
	}
	if last := lastForwardedFor(r); last != "" {
		return last
	}
	return host
}

// lastForwardedFor returns the last entry of X-Forwarded-For, or "" when the
// header is absent or empty. The LAST entry is read deliberately, not the
// first: a trusted proxy either overwrites the header outright, leaving
// exactly one entry that is the true peer, or appends its own observation of
// the peer to whatever arrived, landing that observation last with any
// forged prefix sitting before it, never after. Either way the last entry is
// the proxy's own observation, and a forged prefix cannot displace it.
func lastForwardedFor(r *http.Request) string {
	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		return ""
	}
	parts := strings.Split(xff, ",")
	return strings.TrimSpace(parts[len(parts)-1])
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.opts.Limiter.Allow(s.clientIP(r)) {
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
	// MaxAge matches the session's own TTL (session.Manager.TTL — sessionTTL,
	// 7 days, in cmd/portal/main.go). This was an oversight, not a decision:
	// a literal 0 here makes MaxAge unset, which is Set-Cookie's syntax for
	// "no Max-Age attribute at all" — a browser-session cookie, gone the
	// moment the browser closes, regardless of how much of the week-long TTL
	// the token underneath it still has left. Nothing else in this codebase
	// argues for that: the TTL exists to bound how long a token is good for,
	// session_epoch exists to revoke it early, and both assume the token
	// outlives a single browser session, not that closing a tab is itself a
	// logout.
	http.SetCookie(w, s.cookie(v.Domain, tok, int(s.opts.Sessions.TTL.Seconds())))
	http.Redirect(w, r, safeRedirect(r.URL.Query().Get("redirect"), v.Domain), http.StatusSeeOther)
}

// safeRedirect validates the "redirect" query parameter against domain, the
// portal's own domain from the view. A same-site path is always allowed
// (still guarded against the protocol-relative and backslash forms — see
// D2). An absolute URL is also allowed, but only when it is exactly the kind
// the proxy's forward-auth flow (a later task) legitimately sends: an
// unauthenticated request for https://zot.denanis.lan/x arrives here as
// redirect=https://zot.denanis.lan/x — a different subdomain than the
// portal itself — so a same-site-path-only guard would strand every user on
// the portal root instead of where they were going.
//
// Parsed with net/url, never string prefixes, so scheme, userinfo and host
// are each checked as their own field — a host that merely ENDS WITH domain
// ("evildenanis.lan") or contains it as a prefix of an unrelated domain
// ("denanis.lan.evil.com") is rejected exactly like any other unrelated
// host.
func safeRedirect(dest, domain string) string {
	if dest == "" {
		return "/"
	}
	if dest[0] == '/' {
		// Same-site path form. "//evil.example.com" also starts with '/'
		// but is a protocol-relative URL that a browser resolves as
		// absolute, to another host; "/\evil.example.com" is the same
		// trick, since some browsers normalize a leading backslash to a
		// slash. Both are rejected here.
		if len(dest) > 1 && (dest[1] == '/' || dest[1] == '\\') {
			return "/"
		}
		return dest
	}

	u, err := url.Parse(dest)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return "/"
	}
	if !isPortalHost(u.Hostname(), domain) {
		return "/"
	}
	return dest
}

// isPortalHost reports whether host is domain itself or exactly one label
// under it ("zot.denanis.lan" under "denanis.lan") — never two labels under
// it ("a.b.denanis.lan"), never a lookalike host that merely ends with the
// same characters without a label boundary ("evildenanis.lan"), and never an
// empty label from a leading dot ("[.]denanis.lan" has label "" and is
// rejected, not treated as a subdomain).
//
// This is exactly serviceFromHost(host, domain) != "" — verify.go (T7) needs
// the same "one label under the domain" analysis to turn a Host into a
// service name, so isPortalHost is defined in terms of it instead of
// repeating the parsing here. That also means this function inherits
// serviceFromHost's port and trailing-dot handling for free: both sides are
// lowercased and a trailing dot is trimmed before the comparison, and a
// ":port" suffix is stripped first, all in the one place that does it for
// the whole package.
//
// Both host and domain are folded case-insensitively inside serviceFromHost,
// and both sides need it independently: host comes from the request (a
// browser can send Host in any casing, which Caddy carries straight into the
// redirect), and domain comes from homelab.yml's homelab.domain —
// validHostname in internal/config/identity.go explicitly accepts A-Z in
// every label, so "domain: Denanis.LAN" is a configuration the control plane
// validates and passes through unchanged, not something this function can
// assume is already lowercase.
func isPortalHost(host, domain string) bool {
	return serviceFromHost(host, domain) != ""
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	domain := s.domain()
	// The browser's cookie store keys on (name, domain, host-only flag,
	// path): a domain-scoped cookie and a host-only cookie sharing the same
	// name are different entries. login always sets the domain-scoped form
	// when it succeeds (see D4), so that is the entry that matters in the
	// common case — but logout cannot be sure that is the only form a
	// client is holding, so it clears the host-only form too.
	http.SetCookie(w, s.cookie(domain, "", -1))
	if domain != "" {
		http.SetCookie(w, s.cookie("", "", -1))
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// cookie carries identity across every subdomain, which is what makes SSO work
// without any service knowing about authentication.
func (s *Server) cookie(domain, value string, maxAge int) *http.Cookie {
	d := ""
	if domain != "" {
		// A bare "." is not a valid Domain attribute — it only makes sense as
		// a prefix on a real domain. Leaving it empty when domain is unknown
		// means the browser treats this as a host-only cookie for the
		// current host instead of a malformed one.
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
