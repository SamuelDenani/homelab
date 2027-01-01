package manifest

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	hostIDVariable   = "HOMELAB_HOST_ID"  // provided by the homelab itself, like the next one
	webHostVariable  = "HOMELAB_WEB_HOST" // the whole address of the app, or nothing without one
	catalogVariable  = "HOMELAB_CATALOG"  // the folder of the catalog, only for an app that may read it
	profilesVariable = "COMPOSE_PROFILES" // read by Compose, never by the file
)

var (
	// HostLabel is one part of a host name, which is also what an app's key is.
	HostLabel    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	plainKey     = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// report collects problems. Messages quote names (fields, services, volumes,
// variables), never what a field was filled with.
type report struct {
	entry    *Entry // nil when there is no app list
	problems []Problem
	needs    []Need
}

func (r *report) add(field, format string, a ...any) {
	r.problems = append(r.problems, Problem{field, fmt.Sprintf(format, a...)})
}

// validate checks the x-homelab block. It also returns the first list that has
// each variable name.
func (r *report) validate(p *project) (*Manifest, map[string]string) {
	m := &Manifest{}
	var block map[string]any
	if !p.HasBlock {
		r.add("x-homelab", "falta o bloco")
	} else {
		block, _ = r.mapping("x-homelab", "", p.Block,
			"version", "title", "about", "web",
			"secrets", "optional_secrets", "config", "optional_config",
			"snapshot", "checks", "front")
	}

	if block != nil {
		m.Version = r.version(block)
		m.Title = r.required(block, "", "title")
		if v, ok := block["about"]; ok {
			m.About = r.text("about", v)
		}
		if v, ok := block["web"]; ok {
			m.Web = r.web(v, p.Services)
		}
	}

	// listed maps each variable name to the first list that has it.
	listed := map[string]string{}
	lists := []struct {
		field string
		dst   *[]string
	}{
		{"secrets", &m.Secrets},
		{"optional_secrets", &m.OptionalSecrets},
		{"config", &m.Config},
		{"optional_config", &m.OptionalConfig},
	}
	for _, l := range lists {
		for i, name := range r.list(block, "", l.field) {
			if !variableName.MatchString(name) {
				r.add(fmt.Sprintf("%s[%d]", l.field, i), "nao e um nome de variavel (o arquivo traz so o nome, nunca o valor)")
				continue
			}
			if first, dup := listed[name]; dup {
				r.add(l.field, "%q repetido, ja esta em %s", name, first)
				continue
			}
			listed[name] = l.field
			if name == profilesVariable {
				if l.field != "optional_config" {
					r.add(l.field, "%q so pode ficar em optional_config", name)
				}
			} else if reservedVariable(name) {
				r.add(l.field, "%q e reservado, porque muda o proprio docker compose ou e do homelab", name)
			}
			*l.dst = append(*l.dst, name)
		}
	}

	for i, volume := range r.list(block, "", "snapshot") {
		if volume == "" {
			r.add(fmt.Sprintf("snapshot[%d]", i), "precisa ser o nome de um volume")
			continue
		}
		if slices.Contains(m.Snapshot, volume) {
			r.add("snapshot", "%q repetido", volume)
			continue
		}
		if _, ok := p.Volumes[volume]; !ok {
			r.add("snapshot", "o volume %q nao existe no compose", volume)
		}
		m.Snapshot = append(m.Snapshot, volume)
	}

	for i, check := range r.list(block, "", "checks") {
		if u, err := url.Parse(check); err != nil || u.Scheme != "https" || u.Hostname() == "" {
			r.add(fmt.Sprintf("checks[%d]", i), "precisa ser um endereco https://")
			continue
		} else if u.User != nil {
			r.add(fmt.Sprintf("checks[%d]", i), "nao pode ter usuario nem senha, porque o endereco aparece na saida")
			continue
		}
		m.Checks = append(m.Checks, check)
	}

	if v, ok := block["front"]; ok {
		m.Front = r.front(v)
	}
	if m.Front != nil && m.Front.Host != "" {
		host := m.Front.Host
		r.need(func(a Allow) bool { return slices.Contains(a.Public, host) },
			"public: "+inList(host), "front.host", "%s vai para a internet", host)
	}

	for _, l := range lists {
		for _, name := range *l.dst {
			if _, used := p.Used[name]; !used && name != profilesVariable {
				r.add(l.field, "%q esta na lista, mas o compose nao usa", name)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Used)) {
		if _, ok := listed[name]; ok || name == hostIDVariable || name == webHostVariable {
			continue
		}
		if !p.Used[name] {
			if slices.Contains(dockerEnv, name) {
				r.add("variaveis", "%q vem da maquina onde o comando roda, entao o compose nao pode usar", name)
			}
			continue
		}
		r.add("variaveis", "%q e usada sem valor padrao e nao esta em secrets, optional_secrets, config nem optional_config", name)
	}
	return m, listed
}

func (r *report) version(block map[string]any) int {
	v, ok := block["version"]
	if !ok {
		r.add("version", "obrigatorio")
		return 0
	}
	if n, ok := v.(json.Number); !ok || n.String() != "1" {
		r.add("version", "precisa ser o numero 1")
		return 0
	}
	return 1
}

func (r *report) web(v any, services map[string]service) *Web {
	block, ok := r.mapping("web", "web.", v, "service", "host", "port", "socket")
	if !ok {
		return nil
	}
	w := &Web{Service: r.required(block, "web.", "service")}
	if w.Service != "" {
		if s, ok := services[w.Service]; !ok {
			r.add("web.service", "o service %q nao existe no compose", w.Service)
		} else if !hasHealthcheck(s) {
			r.add("web.service", "o service %q nao tem healthcheck", w.Service)
		}
	}
	w.Host = r.host(block, "web.")

	port, hasPort := block["port"]
	socket, hasSocket := block["socket"]
	switch {
	case hasPort && hasSocket:
		r.add("web", "use `port` ou `socket`, nao os dois")
	case !hasPort && !hasSocket:
		r.add("web", "falta `port` ou `socket`")
	}
	if hasPort {
		n, _ := port.(json.Number)
		if i, err := strconv.Atoi(n.String()); err != nil || i < 1 || i > 65535 {
			r.add("web.port", "precisa ser um numero de 1 a 65535")
		} else {
			w.Port = i
		}
	}
	if hasSocket {
		s := r.text("web.socket", socket)
		if strings.ContainsAny(s, `/\`) || s == "." || s == ".." {
			r.add("web.socket", "precisa ser um nome de arquivo, sem caminho")
		} else {
			w.Socket = s
		}
	}
	return w
}

// hasHealthcheck only counts a check the compose file declares: one inherited
// from the image cannot be seen without the daemon.
func hasHealthcheck(s service) bool {
	h := s.Healthcheck
	if h == nil || h.Disable == true {
		return false
	}
	switch test := h.Test.(type) {
	case string:
		return test != "" && test != "NONE"
	case []any:
		return len(test) > 0 && test[0] != "NONE"
	}
	return false
}

func (r *report) front(v any) *Front {
	block, ok := r.mapping("front", "front.", v, "host", "target", "back_paths")
	if !ok {
		return nil
	}
	f := &Front{Host: r.host(block, "front."), Target: r.required(block, "front.", "target")}
	for i, path := range r.list(block, "front.", "back_paths") {
		if !strings.HasPrefix(path, "/") {
			r.add(fmt.Sprintf("front.back_paths[%d]", i), "precisa comecar com /")
			continue
		}
		f.BackPaths = append(f.BackPaths, path)
	}
	return f
}

// mapping checks that v is a block and reports the keys it does not know.
func (r *report) mapping(field, prefix string, v any, known ...string) (map[string]any, bool) {
	block, ok := v.(map[string]any)
	if !ok {
		r.add(field, "precisa ser um bloco de campos")
		return nil, false
	}
	for _, key := range slices.Sorted(maps.Keys(block)) {
		if slices.Contains(known, key) {
			continue
		}
		if !plainKey.MatchString(key) {
			key = strconv.Quote(key)
		}
		r.add(prefix+key, "campo desconhecido")
	}
	return block, true
}

func (r *report) text(field string, v any) string {
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" {
		r.add(field, "precisa ser um texto")
		return ""
	}
	return s
}

func (r *report) required(block map[string]any, prefix, key string) string {
	v, ok := block[key]
	if !ok {
		r.add(prefix+key, "obrigatorio")
		return ""
	}
	return r.text(prefix+key, v)
}

func (r *report) host(block map[string]any, prefix string) string {
	s := r.required(block, prefix, "host")
	if s != "" && !HostLabel.MatchString(s) {
		r.add(prefix+"host", "precisa ser um rotulo so: minusculas, numeros e hifen no meio, ate 63 caracteres, sem ponto")
		return ""
	}
	return s
}

// list reads an optional list of texts. An item that is not a text comes back
// empty, so that the positions reported stay those of the file.
func (r *report) list(block map[string]any, prefix, key string) []string {
	v, ok := block[key]
	if !ok {
		return nil
	}
	items, ok := v.([]any)
	if !ok {
		r.add(prefix+key, "precisa ser uma lista")
		return nil
	}
	out := make([]string, len(items))
	for i, item := range items {
		out[i], _ = item.(string)
	}
	return out
}
