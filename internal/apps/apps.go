// Package apps reads the list of apps the machine runs, and what each one may
// reach outside its own folder. The list lives apart from the apps' repos, so
// that no app can grant itself anything.
package apps

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"homelab/internal/manifest"
)

type List struct {
	Domain string
	Apps   map[string]App
}

type App struct {
	Repo           string // owner/name
	Path           string // folder of the compose file, "." for the root
	SecretsProject string
	Manual         bool // deploys only when asked to
	Allow          manifest.Allow
}

var (
	repoName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	plainKey  = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	labelText = "precisa ser um rotulo so: minusculas, numeros e hifen no meio, ate 63 caracteres, sem ponto"
)

// Load reads the list and reports every problem found, in a stable order. The
// list comes back even with problems, holding what could be read.
func Load(file string) (*List, []manifest.Problem) {
	r := &reader{}
	list := &List{Apps: map[string]App{}}

	b, err := os.ReadFile(file)
	if err != nil {
		r.add("apps", "nao foi possivel ler o arquivo da lista")
		return list, r.problems
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var doc any
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		r.add("apps", "%s", strings.Join(strings.Fields(err.Error()), " "))
		return list, r.problems
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		r.add("apps", "o arquivo precisa ter um documento so")
	}

	top, ok := r.block("lista", "", doc, "domain", "apps")
	if !ok {
		return list, r.problems
	}
	list.Domain = r.required(top, "", "domain")
	if list.Domain != "" && !isDomain(list.Domain) {
		r.add("domain", "precisa ser um dominio, como example.test")
	}
	entries, ok := top["apps"]
	if !ok {
		r.add("apps", "obrigatorio")
		return list, r.problems
	}
	apps, ok := entries.(map[string]any)
	if !ok {
		r.add("apps", "precisa ser um bloco de campos")
		return list, r.problems
	}
	for _, key := range slices.Sorted(maps.Keys(apps)) {
		if !manifest.HostLabel.MatchString(key) {
			r.add("apps."+plain(key), "a chave %s", labelText)
		}
		list.Apps[key] = r.app("apps."+plain(key), apps[key])
	}
	return list, r.problems
}

func isDomain(s string) bool {
	labels := strings.Split(s, ".")
	return len(labels) > 1 && !slices.ContainsFunc(labels, func(l string) bool { return !manifest.HostLabel.MatchString(l) })
}

type reader struct{ problems []manifest.Problem }

func (r *reader) add(field, format string, a ...any) {
	r.problems = append(r.problems, manifest.Problem{Field: field, Message: fmt.Sprintf(format, a...)})
}

func (r *reader) app(field string, v any) App {
	app := App{Path: "."}
	prefix := field + "."
	block, ok := r.block(field, prefix, v, "repo", "path", "secrets_project", "deploy", "allow")
	if !ok {
		return app
	}
	app.Repo = r.required(block, prefix, "repo")
	if _, name, _ := strings.Cut(app.Repo, "/"); app.Repo != "" && (!repoName.MatchString(app.Repo) || name == "." || name == "..") {
		r.add(prefix+"repo", "precisa ser dono/nome")
	}
	if v, ok := block["path"]; ok {
		p := r.text(prefix+"path", v)
		if path.IsAbs(p) || slices.Contains(strings.FieldsFunc(p, func(c rune) bool { return c == '/' || c == '\\' }), "..") {
			r.add(prefix+"path", "precisa ser uma pasta dentro do repo, sem / no comeco e sem ..")
		} else {
			app.Path = path.Clean(p)
		}
	}
	if v, ok := block["secrets_project"]; ok {
		app.SecretsProject = r.text(prefix+"secrets_project", v)
	}
	if v, ok := block["deploy"]; ok {
		switch v {
		case "auto":
		case "manual":
			app.Manual = true
		default:
			r.add(prefix+"deploy", "precisa ser auto ou manual")
		}
	}
	if v, ok := block["allow"]; ok {
		app.Allow = r.allow(prefix+"allow", v)
	}
	return app
}

func (r *reader) allow(field string, v any) manifest.Allow {
	var allow manifest.Allow
	prefix := field + "."
	block, ok := r.block(field, prefix, v, "lan_ports", "host_paths", "devices", "cap_add", "gpu", "names", "public")
	if !ok {
		return allow
	}
	for i, v := range r.items(block, prefix, "lan_ports") {
		if port, ok := v.(int); !ok || port < 1 || port > 65535 {
			r.add(fmt.Sprintf("%slan_ports[%d]", prefix, i), "precisa ser um numero de 1 a 65535")
		} else {
			allow.LANPorts = append(allow.LANPorts, port)
		}
	}
	allow.HostPaths = r.texts(block, prefix, "host_paths", func(p string) string {
		if !path.IsAbs(p) {
			return "precisa ser um caminho absoluto"
		}
		if manifest.Protected(p) {
			return "da acesso a maquina inteira e nunca pode ser liberado"
		}
		return ""
	})
	allow.Devices = r.texts(block, prefix, "devices", func(p string) string {
		if !path.IsAbs(p) {
			return "precisa ser um caminho absoluto"
		}
		return ""
	})
	allow.CapAdd = r.texts(block, prefix, "cap_add", nil)
	allow.Names = r.texts(block, prefix, "names", nil)
	allow.Public = r.texts(block, prefix, "public", func(host string) string {
		if !manifest.HostLabel.MatchString(host) {
			return labelText
		}
		return ""
	})
	if v, ok := block["gpu"]; ok {
		if allow.GPU, ok = v.(bool); !ok {
			r.add(prefix+"gpu", "precisa ser true ou false")
		}
	}
	return allow
}

// block checks that v is a block and reports the keys it does not know.
func (r *reader) block(field, prefix string, v any, known ...string) (map[string]any, bool) {
	block, ok := v.(map[string]any)
	if !ok {
		r.add(field, "precisa ser um bloco de campos")
		return nil, false
	}
	for _, key := range slices.Sorted(maps.Keys(block)) {
		if !slices.Contains(known, key) {
			r.add(prefix+plain(key), "campo desconhecido")
		}
	}
	return block, true
}

func (r *reader) required(block map[string]any, prefix, key string) string {
	v, ok := block[key]
	if !ok {
		r.add(prefix+key, "obrigatorio")
		return ""
	}
	return r.text(prefix+key, v)
}

func (r *reader) text(field string, v any) string {
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" {
		r.add(field, "precisa ser um texto")
		return ""
	}
	return s
}

func (r *reader) items(block map[string]any, prefix, key string) []any {
	v, ok := block[key]
	if !ok {
		return nil
	}
	items, ok := v.([]any)
	if !ok {
		r.add(prefix+key, "precisa ser uma lista")
	}
	return items
}

// texts reads a list of texts. wrong says what is wrong with one, if anything,
// and what is wrong stays out of the list.
func (r *reader) texts(block map[string]any, prefix, key string, wrong func(string) string) []string {
	var out []string
	for i, v := range r.items(block, prefix, key) {
		field := fmt.Sprintf("%s%s[%d]", prefix, key, i)
		s := r.text(field, v)
		if s == "" {
			continue
		}
		if wrong != nil {
			if message := wrong(s); message != "" {
				r.add(field, "%s", message)
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

func plain(key string) string {
	if plainKey.MatchString(key) {
		return key
	}
	return strconv.Quote(key)
}
