// Package manifest reads and validates the registration an app carries in the
// `x-homelab` block of its own compose.yaml.
//
// It needs neither the Docker daemon, nor homelab.yml, nor any secret, so it
// runs the same on a laptop and on CI.
package manifest

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
)

type Manifest struct {
	Name            string // top-level `name:` of the compose file
	Version         int
	Title           string
	About           string
	Web             *Web
	Secrets         []string // variable names, never values
	OptionalSecrets []string
	Config          []string
	OptionalConfig  []string
	Snapshot        []string // named volumes of the compose file
	Checks          []string
	Front           *Front
}

// Web has exactly one of Port and Socket set.
type Web struct {
	Service string
	Host    string
	Port    int
	Socket  string
}

type Front struct {
	Host      string
	Target    string
	BackPaths []string
}

type Problem struct {
	Field   string
	Message string
}

func (p Problem) String() string { return p.Field + ": " + p.Message }

func (p Problem) compare(q Problem) int {
	return cmp.Or(cmp.Compare(p.Field, q.Field), cmp.Compare(p.Message, q.Message))
}

// Load reads the app in dir and reports every problem found, in a stable order.
// The app is ready only when there are none; otherwise the manifest holds what
// could be read, and is nil when Compose could not read the folder at all.
//
// entry is what the app list says about the app. Without one (nil), whatever
// the list could grant comes back as needs, which do not make the app unready.
//
// No problem ever carries the value of a variable.
func Load(ctx context.Context, dir string, entry *Entry) (*Manifest, []Problem, []Need) {
	r := &report{entry: entry}
	m := r.load(ctx, dir)
	return m, r.problems, r.needs
}

func (r *report) load(ctx context.Context, dir string) *Manifest {
	file, err := ComposeFile(dir)
	if err != nil {
		r.add("compose", "%s", err)
		return nil
	}
	root, err := repoRoot(filepath.Dir(file))
	if err != nil {
		r.add("compose", "nao foi possivel ler a pasta")
		return nil
	}
	if !inRepo(root, file) {
		r.add("compose", "o arquivo do compose e um link para fora do repo")
		return nil
	}

	source, err := readSource(file)
	if err != nil {
		r.add("compose", "%s", oneLine(err.Error()))
		return nil
	}
	// Compose makes a name up from the folder when `name:` is absent, so its
	// output cannot show that it is missing.
	if source.Name == "" {
		r.add("name", "falta o `name:` no topo do compose")
	} else if r.entry != nil && source.Name != r.entry.Key {
		r.add("name", "precisa ser %q, a chave do app na lista", r.entry.Key)
	}
	if source.Include {
		r.add("include", "nao e aceito, porque traz outro arquivo para dentro do compose")
	}
	for _, service := range source.Extends {
		r.add("services."+plain(service)+".extends", "so pode apontar para um service do mesmo arquivo, sem `file`")
	}
	if source.Include || len(source.Extends) > 0 {
		return nil // Compose would open, or download, the other file
	}

	project, err := readCompose(ctx, file)
	if err != nil {
		r.add("compose", "%s", err)
		return nil
	}
	m, listed := r.validate(project)
	m.Name = source.Name
	if r.entry != nil && !r.entry.SecretsProject && len(m.Secrets)+len(m.OptionalSecrets) > 0 {
		r.add("secrets", "o app lista segredo, mas a lista de apps nao tem o secrets_project dele")
	}
	r.refusals(ctx, file, root, project, listed, m.Web)
	return m
}

// ComposeFile returns the absolute path of the compose file of the app in dir.
func ComposeFile(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for _, name := range []string{"compose.yaml", "compose.yml"} {
		path := filepath.Join(abs, name)
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return "", errNoComposeFile
}
