package compose

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"homelab/internal/config"
)

type Exposure string

const (
	ExposureInternal Exposure = "internal"
	ExposurePrivate  Exposure = "private"
	ExposurePublic   Exposure = "public"
)

type Auth string

const (
	AuthSession Auth = "session"
	AuthNone    Auth = "none"
)

const (
	CaddyService  = "caddy"
	PortalService = "portal"

	labelPrefix      = "homelab."
	labelExposure    = "homelab.exposure"
	labelAuth        = "homelab.auth"
	labelRoles       = "homelab.roles"
	labelPort        = "homelab.port"
	labelTitle       = "homelab.title"
	labelIcon        = "homelab.icon"
	labelDescription = "homelab.description"
)

var knownLabels = map[string]bool{
	labelExposure: true, labelAuth: true, labelRoles: true,
	labelPort: true, labelTitle: true, labelIcon: true, labelDescription: true,
}

// Managed is a service the homelab routes and shows. Services carrying no
// homelab.* label at all are infrastructure and never appear here.
type Managed struct {
	Name        string   `json:"name"`
	Exposure    Exposure `json:"exposure"`
	Auth        Auth     `json:"auth"`
	Roles       []string `json:"roles"`
	Port        int      `json:"port"`
	Title       string   `json:"title"`
	Icon        string   `json:"icon,omitempty"`
	Description string   `json:"description,omitempty"`
	Networks    []string `json:"networks"`
	Reserved    bool     `json:"reserved"` // the reserved `portal` service
}

// Validate reports every problem it finds, not just the first, so one edit
// round fixes everything. Any error means the whole apply is refused: even
// services that are individually well-formed are dropped from the result,
// because the previous, still-running configuration must stay authoritative
// until every service in the new one checks out.
func Validate(c *Config, id *config.Identity, devMode bool) ([]Managed, error) {
	caddyNets := c.Services[CaddyService].Networks

	names := make([]string, 0, len(c.Services))
	for n := range c.Services {
		names = append(names, n)
	}
	sort.Strings(names)

	var managed []Managed
	var errs []error

	for _, name := range names {
		s := c.Services[name]
		if !hasHomelabLabel(s.Labels) {
			continue
		}
		m, serviceErrs := validateService(s, id, caddyNets, devMode)
		errs = append(errs, serviceErrs...)
		if len(serviceErrs) == 0 {
			managed = append(managed, m)
		}
	}
	// Names that differ only in case produce distinct-looking hosts in the
	// Caddyfile but collide at runtime: HTTP Host matching is
	// case-insensitive. caddy validate accepts both blocks, so only a
	// cross-check here catches it.
	seen := map[string]string{}
	for _, m := range managed {
		if m.Exposure == ExposureInternal {
			continue
		}
		key := strings.ToLower(m.Name)
		if other, dup := seen[key]; dup {
			errs = append(errs, fmt.Errorf("servicos %q e %q geram o mesmo host: nome de servico difere so na caixa, e matching de Host HTTP e case-insensitive", other, m.Name))
			continue
		}
		seen[key] = m.Name
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return managed, nil
}

// hasHomelabLabel decides whether a service opted into homelab management at
// all. It matches on the bare "homelab." prefix, not on knownLabels, on
// purpose: a service that carries only a mistyped label such as
// homelab.exposue must still be treated as "opted in but broken", not as
// unmanaged infrastructure that gets silently ignored.
func hasHomelabLabel(labels map[string]string) bool {
	for k := range labels {
		if strings.HasPrefix(k, labelPrefix) {
			return true
		}
	}
	return false
}

func validateService(s Service, id *config.Identity, caddyNets []string, devMode bool) (Managed, []error) {
	var errs []error
	fail := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("servico %q: "+format, append([]any{s.Name}, a...)...))
	}

	for k := range s.Labels {
		if strings.HasPrefix(k, labelPrefix) && !knownLabels[k] {
			fail("label desconhecida %q - verifique se e um erro de digitacao", k)
		}
	}

	if s.Build != nil && !devMode {
		fail("tem `build:`, que so e permitido no modo dev. No Pi nunca se builda imagem")
	}

	m := Managed{Name: s.Name, Networks: s.Networks, Auth: AuthSession}

	// portal is reserved: homelabd emits its route without forward_auth,
	// because putting the portal itself behind forward-auth would send
	// /login into a redirect loop. It still gets a port and a title.
	if s.Name == PortalService {
		m.Reserved = true
		if _, ok := s.Labels[labelExposure]; ok {
			fail("%s e um nome reservado e nao leva %s: o homelabd emite o bloco dele sem forward_auth, porque submeter o portal ao proprio forward-auth poria /login num loop", PortalService, labelExposure)
		}
		if _, ok := s.Labels[labelRoles]; ok {
			fail("%s e um nome reservado e nao leva %s", PortalService, labelRoles)
		}
		m.Port, m.Title = requirePortAndTitle(s, fail)
		m.Icon, m.Description = s.Labels[labelIcon], s.Labels[labelDescription]
		if !sharesNetwork(s.Networks, caddyNets) {
			fail("tem rota mas nao compartilha rede com o servico %q (redes do servico: %v, redes do caddy: %v). O resultado em runtime seria 502",
				CaddyService, s.Networks, caddyNets)
		}
		return m, errs
	}

	switch e := Exposure(s.Labels[labelExposure]); e {
	case ExposureInternal, ExposurePrivate:
		m.Exposure = e
	case ExposurePublic:
		// Exposure is still recorded even though it is rejected below: the
		// auth+exposure combination check right after this switch needs to
		// see the real declared value, not the zero value, or that check
		// becomes dead code that can never fire.
		m.Exposure = e
		fail("%s: `public` ainda nao e suportado. Falta dominio publico, tunel ou port forward, certificado real e rate limiting", labelExposure)
	case "":
		fail("%s e obrigatoria", labelExposure)
	default:
		fail("%s = %q, valores validos: internal, private", labelExposure, e)
	}

	if v, ok := s.Labels[labelAuth]; ok {
		switch Auth(v) {
		case AuthSession, AuthNone:
			m.Auth = Auth(v)
		default:
			fail("%s = %q, valores validos: session, none", labelAuth, v)
		}
	}
	if m.Auth == AuthNone && m.Exposure == ExposurePublic {
		fail("%s=none com %s=public nao e permitido: um servico alcancavel da internet sem identidade nao tem controle nenhum", labelAuth, labelExposure)
	}

	if m.Exposure == ExposureInternal {
		// internal has no Caddy route at all, so it needs none of port,
		// title, roles, or the shares-a-network-with-caddy check below.
		m.Icon, m.Description = s.Labels[labelIcon], s.Labels[labelDescription]
		return m, errs
	}

	m.Port, m.Title = requirePortAndTitle(s, fail)
	m.Icon, m.Description = s.Labels[labelIcon], s.Labels[labelDescription]

	// homelab.roles is only REQUIRED when auth=session (the label rules in
	// §6.3 say so explicitly: "sim, salvo internal e auth: none"), but if the
	// label is present its content is validated regardless of auth — a
	// nonexistent role must never pass quietly just because auth: none also
	// happens to be set. An earlier version gated both requiredness and
	// content-checking behind auth=session, which let a typo'd or
	// nonexistent role through unnoticed on any auth: none service.
	if v, ok := s.Labels[labelRoles]; ok {
		if v != "" {
			for _, r := range strings.Split(v, ",") {
				r = strings.TrimSpace(r)
				if _, exists := id.Roles[r]; !exists {
					fail("%s cita a role %q, que nao existe em homelab.yml", labelRoles, r)
				}
				m.Roles = append(m.Roles, r)
			}
		}
	} else if m.Auth == AuthSession {
		fail("%s e obrigatoria quando %s=session", labelRoles, labelAuth)
	}

	if !sharesNetwork(s.Networks, caddyNets) {
		fail("tem rota mas nao compartilha rede com o servico %q (redes do servico: %v, redes do caddy: %v). O resultado em runtime seria 502",
			CaddyService, s.Networks, caddyNets)
	}
	return m, errs
}

func requirePortAndTitle(s Service, fail func(string, ...any)) (int, string) {
	var port int
	v, ok := s.Labels[labelPort]
	if !ok {
		fail("%s e obrigatoria", labelPort)
	} else {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 65535 {
			fail("%s = %q, quer um numero de porta entre 1 e 65535", labelPort, v)
		} else {
			port = n
		}
	}
	title := s.Labels[labelTitle]
	if title == "" {
		fail("%s e obrigatoria", labelTitle)
	}
	return port, title
}

func sharesNetwork(a, b []string) bool {
	for _, n := range a {
		if slices.Contains(b, n) {
			return true
		}
	}
	return false
}
