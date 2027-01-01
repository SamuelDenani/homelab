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
	Domain          string
	SecretsProjects map[string]SecretsProject
	Gateway         *Gateway // nil when nothing here gives an app its address
	Apps            map[string]App
}

// Gateway is the container of the Caddy that opens the apps, by what Compose
// calls it, and the port where it answers on the loopback.
type Gateway struct {
	Project string
	Service string
	Port    int
}

// SecretsProject is a place in the secret manager that apps read from.
type SecretsProject struct {
	Name     string // what the list calls it, which is what messages show
	ID       string // empty when the list says how the manager calls it instead
	Title    string // what the manager calls it, empty when the list has the ID
	Prefixed bool   // shared by several apps, each name starting with its owner
}

type App struct {
	Repo           string          // owner/name
	Path           string          // folder of the compose file, "." for the root
	SecretsProject *SecretsProject // nil when the app has no secret
	Manual         bool            // deploys only when asked to
	Allow          manifest.Allow
}

// SecretName is how the secret manager calls a variable of the app. The key of
// an app in a shared project never has `--`, so two apps never meet.
func (p SecretsProject) SecretName(key, variable string) string {
	if !p.Prefixed {
		return variable
	}
	return strings.ToUpper(strings.ReplaceAll(key, "-", "_")) + "__" + variable
}

var (
	projectID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	// RepoName is owner/name, as GitHub writes it.
	RepoName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	plainKey  = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	labelText = "precisa ser um rotulo so: minusculas, numeros e hifen no meio, ate 63 caracteres, sem ponto"
)

// Load reads the list and reports every problem found, in a stable order. The
// list comes back even with problems, holding what could be read.
func Load(file string) (*List, []manifest.Problem) {
	r := &reader{}
	list := &List{SecretsProjects: map[string]SecretsProject{}, Apps: map[string]App{}}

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

	top, ok := r.block("lista", "", doc, "domain", "secrets_projects", "gateway", "apps")
	if !ok {
		return list, r.problems
	}
	list.Domain = r.required(top, "", "domain")
	if list.Domain != "" && !isDomain(list.Domain) {
		r.add("domain", "precisa ser um dominio, como example.test")
	}
	if v, ok := top["secrets_projects"]; ok {
		r.secretsProjects(v, list.SecretsProjects)
	}
	if v, ok := top["gateway"]; ok {
		list.Gateway = r.gateway(v)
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
		list.Apps[key] = r.app("apps."+plain(key), apps[key], list.SecretsProjects)
	}
	r.sharing(list.Apps)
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

func (r *reader) gateway(v any) *Gateway {
	block, ok := r.block("gateway", "gateway.", v, "project", "service", "port")
	if !ok {
		return nil
	}
	g := &Gateway{Project: r.composeName(block, "project"), Service: r.composeName(block, "service")}
	switch port, ok := block["port"].(int); {
	case block["port"] == nil:
		r.add("gateway.port", "obrigatorio")
	case !ok || port < 1 || port > 65535:
		r.add("gateway.port", "precisa ser um numero de 1 a 65535")
	default:
		g.Port = port
	}
	return g
}

func (r *reader) composeName(block map[string]any, key string) string {
	s := r.required(block, "gateway.", key)
	if s != "" && !plainKey.MatchString(s) {
		r.add("gateway."+key, "precisa ser o nome que o Compose usa: letras, numeros, ponto, hifen e _")
	}
	return s
}

func (r *reader) secretsProjects(v any, out map[string]SecretsProject) {
	block, ok := v.(map[string]any)
	if !ok {
		r.add("secrets_projects", "precisa ser um bloco de campos")
		return
	}
	first := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(block)) {
		field := "secrets_projects." + plain(name)
		project := SecretsProject{Name: name}
		fields, ok := r.block(field, field+".", block[name], "id", "name", "prefixed")
		if ok {
			_, byID := fields["id"]
			_, byTitle := fields["name"]
			same, by := "", "id"
			switch {
			case byID == byTitle:
				r.add(field, "precisa de id ou de name, um so")
			case byTitle:
				by = "name"
				project.Title = r.text(field+".name", fields["name"])
				same = project.Title
			default:
				project.ID = strings.ToLower(r.text(field+".id", fields["id"]))
				same = project.ID
				if same != "" && !projectID.MatchString(same) {
					r.add(field+".id", "precisa ser um UUID")
					same = ""
				}
			}
			if other, repeated := first[by+same]; repeated && same != "" {
				r.add(field+"."+by, "repetido, ja esta em %s", other)
			} else {
				first[by+same] = field
			}
			if v, ok := fields["prefixed"]; ok {
				if project.Prefixed, ok = v.(bool); !ok {
					r.add(field+".prefixed", "precisa ser true ou false")
				}
			}
		}
		// Kept even with a problem, so that the apps that use it do not get
		// another one for the same mistake.
		out[name] = project
	}
}

// sharing refuses the ways one app could read the secrets of another.
func (r *reader) sharing(apps map[string]App) {
	first := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(apps)) {
		p := apps[key].SecretsProject
		if p == nil {
			continue
		}
		field := "apps." + plain(key) + ".secrets_project"
		if p.Prefixed {
			if strings.Contains(key, "--") {
				r.add(field, "a chave do app nao pode ter -- num projeto com prefixed, porque o nome dos segredos seria igual ao de outro app")
			}
			continue
		}
		if other, taken := first[p.Name]; taken {
			r.add(field, "%s ja e do app %s. Um projeto de varios apps precisa de prefixed: true", plain(p.Name), plain(other))
			continue
		}
		first[p.Name] = key
	}
}

func (r *reader) app(field string, v any, projects map[string]SecretsProject) App {
	app := App{Path: "."}
	prefix := field + "."
	block, ok := r.block(field, prefix, v, "repo", "path", "secrets_project", "deploy", "allow")
	if !ok {
		return app
	}
	app.Repo = r.required(block, prefix, "repo")
	if _, name, _ := strings.Cut(app.Repo, "/"); app.Repo != "" && (!RepoName.MatchString(app.Repo) || name == "." || name == "..") {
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
		if name := r.text(prefix+"secrets_project", v); name != "" {
			if project, ok := projects[name]; ok {
				app.SecretsProject = &project
			} else {
				r.add(prefix+"secrets_project", "%s nao esta em secrets_projects", plain(name))
			}
		}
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
	block, ok := r.block(field, prefix, v, "lan_ports", "host_paths", "devices", "cap_add", "gpu", "names", "public", "catalog")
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
	allow.GPU = r.flag(block, prefix, "gpu")
	allow.Catalog = r.flag(block, prefix, "catalog")
	return allow
}

func (r *reader) flag(block map[string]any, prefix, key string) bool {
	v, ok := block[key]
	if !ok {
		return false
	}
	on, ok := v.(bool)
	if !ok {
		r.add(prefix+key, "precisa ser true ou false")
	}
	return on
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
