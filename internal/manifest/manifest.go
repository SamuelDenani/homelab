// Package manifest reads and validates the registration an app carries in the
// `x-homelab` block of its own compose.yaml.
//
// It needs neither the Docker daemon, nor homelab.yml, nor any secret, so it
// runs the same on a laptop and on CI.
package manifest

import (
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

// Load reads the app in dir and reports every problem found, in a stable order.
// The app is ready only when there are none; otherwise the manifest holds what
// could be read, and is nil when Compose could not read the folder at all.
//
// No problem ever carries the value of a variable.
func Load(ctx context.Context, dir string) (*Manifest, []Problem) {
	file, err := composeFile(dir)
	if err != nil {
		return nil, []Problem{{"compose", err.Error()}}
	}

	// Compose makes a name up from the folder when `name:` is absent, so its
	// output cannot show that it is missing.
	r := &report{}
	name, readable := topLevelName(file)
	if readable && name == "" {
		r.add("name", "falta o `name:` no topo do compose")
	}

	project, err := readCompose(ctx, file)
	if err != nil {
		r.add("compose", "%s", err)
		return nil, r.problems
	}
	if !readable {
		r.add("name", "nao foi possivel ler o `name:` do compose")
	}

	m := r.validate(project)
	m.Name = name
	return m, r.problems
}

func composeFile(dir string) (string, error) {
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
