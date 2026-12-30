// Package hostconfig reads the settings of an app from the variables of the
// `homelab` environment of its repo on GitHub, through the `gh` CLI. It only
// ever reads.
package hostconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"homelab/internal/tool"
)

const (
	// Environment is the one that each app's repo has.
	Environment = "homelab"
	// Off is a variable that is empty on purpose: GitHub keeps no empty ones.
	Off = "off"
)

// ErrNoEnvironment also comes up when the login may not see the environment,
// because GitHub answers both the same way.
var ErrNoEnvironment = errors.New("o environment nao existe")

// login is all that gh looks at to find who is signed in.
var login = []string{"HOME", "PATH", "XDG_CONFIG_HOME", "GH_CONFIG_DIR", "GH_TOKEN", "GITHUB_TOKEN", "DBUS_SESSION_BUS_ADDRESS"}

type GitHub struct {
	Path    string   // where to look for gh
	Env     []string // all that gh gets to see
	Timeout time.Duration
}

func FromEnvironment() GitHub {
	env := []string{"GH_PROMPT_DISABLED=1"}
	for _, name := range login {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return GitHub{Path: os.Getenv("PATH"), Env: env, Timeout: 20 * time.Second}
}

// Fetch returns the value of each variable that the repo has. Case makes no
// difference, because GitHub keeps every name in capitals.
func (g GitHub) Fetch(ctx context.Context, repo string, variables []string) (map[string]string, error) {
	out, err := tool.Run(ctx, g.Path, g.Timeout, g.Env, "gh", "api", "--paginate",
		"repos/"+repo+"/environments/"+Environment+"/variables?per_page=30",
		"--jq", ".variables[] | {name, value}")
	var failed *tool.Failed
	if errors.As(err, &failed) {
		if strings.HasSuffix(failed.Reason, "(HTTP 404)") {
			return nil, ErrNoEnvironment
		}
		return nil, fmt.Errorf("o gh nao leu a configuracao de %s: %w", repo, failed)
	}
	if err != nil {
		return nil, err
	}

	values := map[string]string{}
	lines := json.NewDecoder(bytes.NewReader(out))
	for {
		var v struct{ Name, Value *string }
		err := lines.Decode(&v)
		if errors.Is(err, io.EOF) {
			return values, nil
		}
		if err != nil || v.Name == nil || v.Value == nil {
			return nil, fmt.Errorf("a resposta do gh para %s nao e uma lista de variaveis", repo)
		}
		for _, name := range variables {
			if strings.EqualFold(name, *v.Name) {
				values[name] = *v.Value
			}
		}
	}
}
