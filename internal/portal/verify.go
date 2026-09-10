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
		u := url.URL{
			Scheme:   "https",
			Host:     v.Domain,
			Path:     "/login",
			RawQuery: url.Values{"redirect": {returnURL(r, v.Domain)}}.Encode(),
		}
		http.Redirect(w, r, u.String(), http.StatusFound)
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
