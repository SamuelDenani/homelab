// Package caddy turns the validated service list into a Caddyfile.
//
// Two invariants carry the security of the whole system, and both live here:
// the proxy always rewrites X-Forwarded-* itself, and it always discards
// X-Homelab-* arriving from the client. Header spoofing through forward-auth
// is a class defect — it hit tinyauth, Traefik, oauth2-proxy and authentik in
// 2026 — so buying a different product would not have bought immunity.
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

// Generate renders a Caddyfile from the validated managed service list.
//
// Every emitted site block strips any client-supplied X-Homelab-* header
// before doing anything else, regardless of the service's auth mode: those
// headers only carry meaning when set by our own forward_auth response, and
// a client supplying them itself is attempting the exact header-spoof class
// of bug that hit tinyauth, Traefik, oauth2-proxy and authentik in 2026. The
// proxy also never trusts a client's X-Forwarded-* values: reverse_proxy
// rewrites them unconditionally on every hop because trusted_proxies is
// never configured here, so there is nothing upstream of us to trust yet.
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
		b.WriteString("\t\trequest_header -X-Homelab-User\n")
		b.WriteString("\t\trequest_header -X-Homelab-Roles\n")
		b.WriteString("\t\trespond @fora 403\n")
		if opts.IncludeForwardAuth && !m.Reserved && m.Auth == compose.AuthSession {
			fmt.Fprintf(&b, "\t\tforward_auth %s {\n", opts.PortalUpstream)
			b.WriteString("\t\t\turi /auth/verify\n")
			b.WriteString("\t\t\tcopy_headers X-Homelab-User X-Homelab-Roles\n")
			b.WriteString("\t\t}\n")
		}
		fmt.Fprintf(&b, "\t\treverse_proxy %s:%d\n", m.Name, m.Port)
		b.WriteString("\t}\n}\n")
	}
	return b.String(), nil
}
