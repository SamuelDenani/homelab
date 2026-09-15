// Package caddy turns the validated service list into a Caddyfile.
//
// Two invariants carry the security of the whole system, and both live here:
// the proxy always rewrites X-Forwarded-* itself, and it always discards the
// client-identity headers listed in identityHeaders below (X-Homelab-User,
// X-Homelab-Roles) arriving from the client. That is an enumerated list, not
// a prefix match on "X-Homelab-*" — Caddy's request_header directive strips
// by exact name, so a future header that some downstream service is meant to
// trust has to be added to identityHeaders by hand, or a client can smuggle
// its own copy straight through to whatever it was addressed to. Header
// spoofing through forward-auth is a class defect — it hit tinyauth, Traefik,
// oauth2-proxy and authentik in 2026 — so buying a different product would
// not have bought immunity, and neither does this package unless the list
// stays complete. See identityHeaders' own comment for why X-Homelab-Login
// is not on it today.
package caddy

import (
	"fmt"
	"sort"
	"strings"

	"homelab/internal/compose"
	"homelab/internal/config"
)

// Options controls how Generate renders the Caddyfile.
type Options struct {
	// IncludeForwardAuth is false in Marco 1, where no portal exists yet:
	// pointing forward_auth at a missing service would 502 every route.
	IncludeForwardAuth bool
	PortalUpstream     string
}

// identityHeaders names, exactly, the client-identity headers forward_auth's
// response carries into the proxied request (copy_headers in Generate below
// uses this same slice) — precisely the two portal/verify.go sets on a
// successful /auth/verify. Every route strips a client-supplied copy of
// these same names before anything else, because they only carry meaning
// when set by our own forward_auth response, and a client sending them
// itself is attempting the header-spoof class of bug that hit tinyauth,
// Traefik, oauth2-proxy and authentik in 2026.
//
// This is an enumerated list, not a wildcard on "X-Homelab-*": Caddy's
// request_header directive strips by exact name, and copy_headers copies by
// exact name too, so there is no directive here that a comment claiming
// "the whole family" could make true by itself. A header added to this list
// gets both protections (stripped on the way in, copied on forward_auth
// success) for free; a header left out of it gets neither.
//
// X-Homelab-Login is deliberately NOT here: verify.go only ever sets it on
// a 401 response going straight back to the client (never something
// forward_auth's copy_headers moves into the proxied request), so there is
// nothing downstream that trusts it and nothing here for a client-supplied
// copy to spoof. If a later task makes some service trust X-Homelab-Login
// the way routed services already trust X-Homelab-User and
// X-Homelab-Roles, it has to be added to this list by hand at that time —
// that is the whole point of this comment.
var identityHeaders = []string{"X-Homelab-User", "X-Homelab-Roles"}

// Generate renders a Caddyfile from the validated managed service list.
//
// Every emitted site block strips each client-supplied header named in
// identityHeaders before doing anything else, regardless of the service's
// auth mode: those headers only carry meaning when set by our own
// forward_auth response, and a client supplying them itself is attempting
// the exact header-spoof class of bug that hit tinyauth, Traefik,
// oauth2-proxy and authentik in 2026. The proxy also never trusts a
// client's X-Forwarded-* values: reverse_proxy rewrites them
// unconditionally on every hop because trusted_proxies is never configured
// here, so there is nothing upstream of us to trust yet.
func Generate(id *config.Identity, managed []compose.Managed, opts Options) (string, error) {
	if id.Domain == "" {
		return "", fmt.Errorf("dominio vazio")
	}
	sorted := append([]compose.Managed(nil), managed...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	var b strings.Builder
	b.WriteString("# Gerado por homelabd. Nao edite: suas mudancas serao sobrescritas.\n\n")
	b.WriteString("{\n\tauto_https disable_redirects\n}\n\n")

	// Catch-all: an unknown Host must not reach any backend. This is also what
	// blunts DNS rebinding, where the request arrives from a legitimate LAN IP
	// but carries the attacker's Host header.
	b.WriteString(":443 {\n\ttls internal\n\trespond \"host desconhecido\" 421\n}\n")

	allow := strings.Join(id.LANCIDRs, " ")

	for _, m := range sorted {
		// A reserved entry (the portal itself) is always routed: it is the
		// entry point forward_auth depends on, so it can never be treated as
		// internal-only. In practice compose.Validate never sets Exposure for
		// the portal (it returns early with Reserved=true), so this guard is
		// belt-and-suspenders against that zero value ever colliding with
		// ExposureInternal.
		if !m.Reserved && m.Exposure == compose.ExposureInternal {
			continue
		}
		host := m.Name + "." + id.Domain
		if m.Reserved {
			host = id.Domain + ", portal." + id.Domain
		}
		fmt.Fprintf(&b, "\n%s {\n", host)
		b.WriteString("\ttls internal\n")
		fmt.Fprintf(&b, "\t@fora not remote_ip %s\n", allow)
		b.WriteString("\troute {\n")
		// Strip client-supplied identity headers before anything else in the
		// route: this must happen even when the request is about to be
		// rejected by the LAN allowlist below, and even for services that
		// have no forward_auth at all (auth=none, or the portal itself).
		for _, h := range identityHeaders {
			fmt.Fprintf(&b, "\t\trequest_header -%s\n", h)
		}
		b.WriteString("\t\trespond @fora 403\n")
		if opts.IncludeForwardAuth && !m.Reserved && m.Auth == compose.AuthSession {
			fmt.Fprintf(&b, "\t\tforward_auth %s {\n", opts.PortalUpstream)
			b.WriteString("\t\t\turi /auth/verify\n")
			fmt.Fprintf(&b, "\t\t\tcopy_headers %s\n", strings.Join(identityHeaders, " "))
			b.WriteString("\t\t}\n")
		}
		fmt.Fprintf(&b, "\t\treverse_proxy %s:%d\n", m.Name, m.Port)
		b.WriteString("\t}\n}\n")
	}
	return b.String(), nil
}
