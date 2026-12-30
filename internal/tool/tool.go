// Package tool runs the command line tools the deploy reads values with.
package tool

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Failed is a tool that ran and did not work.
type Failed struct{ Reason string }

func (f *Failed) Error() string { return f.Reason }

// Run looks for the tool in path and returns what it printed. It sees no more
// than env, and is stopped after limit. When it runs and does not work, the
// error is a *Failed with its own words on a single line.
func Run(ctx context.Context, path string, limit time.Duration, env []string, name string, args ...string) ([]byte, error) {
	file, err := find(path, name)
	if err != nil {
		return nil, err
	}
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(limited, file, args...)
	cmd.Env = env
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case limited.Err() != nil:
			return nil, fmt.Errorf("o %s nao respondeu em %s", name, limit)
		}
		reason := strings.Join(strings.Fields(stderr.String()), " ")
		if reason == "" {
			reason = err.Error()
		}
		return nil, &Failed{Reason: reason}
	}
	return stdout.Bytes(), nil
}

func find(path, name string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if file, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return file, nil
		}
	}
	return "", fmt.Errorf("o %s nao esta instalado", name)
}

// GitHubLogin is all that gh looks at to find who is signed in.
var GitHubLogin = []string{"HOME", "PATH", "XDG_CONFIG_HOME", "GH_CONFIG_DIR", "GH_TOKEN", "GITHUB_TOKEN", "DBUS_SESSION_BUS_ADDRESS"}

// GitHubEnv is all that gh gets to see.
func GitHubEnv() []string {
	env := []string{"GH_PROMPT_DISABLED=1"}
	for _, name := range GitHubLogin {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}
