package portal

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"homelab/internal/authz"
)

// serviceFromHost maps a Host — or an X-Forwarded-Host, which carries the
// same shape — to a service name. Only a single label under the domain
// counts: "a.b.denanis.lan" is not a service, and treating it as one would
// let a crafted Host reach a decision it should not.
//
// The bare domain and "portal.<domain>" both mean the portal — the two names
// it answers on, per the generated Caddyfile (internal/caddy/generate.go).
//
// This is the one place host parsing happens for the package: isPortalHost,
// in login.go, is defined directly in terms of this function instead of
// repeating the analysis, so a port or a trailing dot only has to be handled
// here, once, for both call sites.
func serviceFromHost(host, domain string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	domain = strings.ToLower(domain)
	if host == domain {
		return "portal"
	}
	sub, ok := strings.CutSuffix(host, "."+domain)
	if !ok || sub == "" || strings.Contains(sub, ".") {
		return ""
	}
	return sub
}

// returnURL builds the absolute URL the request was actually headed to, from
// X-Forwarded-Host and X-Forwarded-Uri together, so the login page can send
// the user back to the SERVICE they wanted — not to the portal's own root. A
// bare X-Forwarded-Uri ("/imagens") means nothing on its own: the browser
// that follows the eventual redirect resolves a relative URL against
// whatever host it is currently on, which after landing on /login is the
// portal itself, so "/imagens" would become "https://<domain>/imagens", a
// page that does not exist on the portal.
//
// safeRedirect (login.go) both validates and provides the fallback here: it
// already knows exactly which absolute hosts the login flow may return to —
// the domain itself or one label under it — so a missing or forged
// X-Forwarded-Host collapses to "/" the same way any other rejected
// safeRedirect input does, with no separate check needed in this function. A
// malformed or absent X-Forwarded-Host can therefore never turn this into an
// open redirect: the worst it can do is send the user to the portal root.
func returnURL(r *http.Request, domain string) string {
	uri := r.Header.Get("X-Forwarded-Uri")
	if !strings.HasPrefix(uri, "/") {
		uri = "/" + uri
	}
	return safeRedirect("https://"+r.Header.Get("X-Forwarded-Host")+uri, domain)
}

// wantsHTML reports whether the request is asking for an HTML response —
// the signal DenyNoSession uses to choose between a redirect (right for a
// browser navigating to a protected page) and a 401 (right for a script or
// a CLI hitting this endpoint directly). A followed redirect lands on a 200
// whose body happens to be an HTML login page, which a caller that only
// checks the status code reads as success, and on a POST the original
// request is gone once the redirect is followed as a GET. Every real
// browser's default Accept header includes the literal token "text/html";
// a bare request with no Accept header at all, or one asking for
// application/json, does not.
func wantsHTML(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// loginRedirectURL builds the absolute URL of the login page carrying
// returnURL's redirect target. Both DenyNoSession responses — the 302
// Location header and the 401's X-Homelab-Login header — point at this
// exact same URL; only the delivery mechanism differs by audience.
func loginRedirectURL(r *http.Request, domain string) string {
	u := url.URL{
		Scheme:   "https",
		Host:     domain,
		Path:     "/login",
		RawQuery: url.Values{"redirect": {returnURL(r, domain)}}.Encode(),
	}
	return u.String()
}

// verify is what the proxy calls before letting any request through. 200
// means allow, and the identity headers it sets here are the only ones a
// service ever sees: they are always assigned fresh, never appended to,
// so a header the client sent cannot survive even if the proxy ever stopped
// stripping it first. internal/caddy/generate.go already strips any
// client-supplied X-Homelab-User and X-Homelab-Roles before the route does
// anything else, including before forward_auth runs — what happens below is
// defense in depth on top of that, not a substitute for it.
//
// Authorization is resolved from the view on every call, never from the
// token: the token (internal/session) carries identity only, so a role
// change or a revocation (bumping session_epoch) takes effect on the very
// next request instead of the next login.
func (s *Server) verify(w http.ResponseWriter, r *http.Request) {
	v := s.view()
	if v == nil {
		// No view means we know neither who exists nor what is routed.
		// Fail closed: 503, never 200.
		http.Error(w, "configuracao indisponivel", http.StatusServiceUnavailable)
		return
	}
	service := serviceFromHost(r.Header.Get("X-Forwarded-Host"), v.Domain)
	if service == "" {
		// Fail closed structurally here, not as a side effect of nothing in
		// the view happening to be named "" (the zero value of
		// portalview.Service.Name). Without this guard, a Host that
		// resolves to no service at all would still be handed to
		// authz.Decide, which would grant it whatever an empty-named
		// service in the view grants — safe today only because no real
		// service is ever named that, an assumption this endpoint should
		// not depend on.
		http.Error(w, "voce nao tem acesso a este servico", http.StatusForbidden)
		return
	}

	user, epoch, hasSession := "", 0, false
	if c, err := r.Cookie(CookieName); err == nil {
		if u, e, err := s.opts.Sessions.Verify(c.Value); err == nil {
			user, epoch, hasSession = u, e, true
		}
		// ErrExpired and ErrTampered both leave hasSession false: a session
		// that is expired or does not verify is not a partial session, it
		// is no session at all.
	}

	decision, roles := authz.Decide(v, user, epoch, hasSession, service)
	switch decision {
	case authz.Allow:
		// user is empty here exactly when no session was established at
		// all — the only way Allow reaches this branch without one is
		// auth: none. An absent header in that case is the honest signal
		// ("no identity was established for this request"); setting it to
		// the empty string instead would assert that a blank identity WAS
		// authenticated, which a downstream service that only checks for
		// the header's presence could mistake for a real one. When a
		// session was established the header is always set, even on the
		// rare service configured with zero roles: presence of
		// X-Homelab-User is what "identity known" means here, independent
		// of how many roles that identity has.
		if user != "" {
			w.Header().Set("X-Homelab-User", user)
			// Comma-joined: a role name containing a comma would silently
			// split into two roles on the far side of this header. Role
			// names are operator input from homelab.yml, not attacker
			// input, and today nothing validates their character set the
			// way validHostname (internal/config/identity.go) validates a
			// domain or a service name — this comment documents the
			// constraint at the point it would bite, rather than adding a
			// check here: the request-handling hot path of a forward-auth
			// endpoint is not the right place to reject a configuration
			// problem that internal/config should catch at `homelab apply`
			// time instead.
			w.Header().Set("X-Homelab-Roles", strings.Join(roles, ","))
		}
		w.WriteHeader(http.StatusOK)
	case authz.DenyNoSession:
		loginURL := loginRedirectURL(r, v.Domain)
		if wantsHTML(r) {
			http.Redirect(w, r, loginURL, http.StatusFound)
			return
		}
		// A CLI or a script hitting this endpoint directly is exactly what
		// homelab's local APIs are for, and a 302 is the wrong answer for
		// it: curl -L follows the redirect straight into a 200 whose body
		// happens to be an HTML login page, and on a POST the redirect is
		// followed as a GET, so the original request is simply gone.
		// X-Homelab-Login carries the same URL a browser would have been
		// sent to, in the same X-Homelab- family as the identity headers so
		// a caller already grepping for those has one more header to check
		// rather than a new naming scheme to learn. Deliberately not
		// Location (implies a redirect target, and this is not a 3xx) and
		// not WWW-Authenticate (RFC 7235's value is a challenge scheme like
		// `Basic realm="..."`, not a bare URL — reusing it here would be
		// non-standard in the other direction).
		w.Header().Set("X-Homelab-Login", loginURL)
		http.Error(w, "autenticacao necessaria, veja o header X-Homelab-Login", http.StatusUnauthorized)
	default:
		// DenyForbidden and DenyUnknownService both answer the same way:
		// no. Telling them apart in the response would let a client learn,
		// by watching for the difference, whether a Host it guessed names a
		// real service — exactly the enumeration that DenyUnknownService
		// being the fail-closed default (the zero value of authz.Decision)
		// exists to avoid encouraging.
		http.Error(w, "voce nao tem acesso a este servico", http.StatusForbidden)
	}
}
