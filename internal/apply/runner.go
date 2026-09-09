package apply

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"

	"homelab/internal/paths"
)

// ExecRunner is the production Runner: it shells out to the docker CLI.
type ExecRunner struct{}

func (ExecRunner) Up(ctx context.Context, files []string) error {
	args := []string{"compose", "-p", paths.ComposeProject}
	for _, f := range files {
		args = append(args, "-f", f)
	}
	args = append(args, "up", "-d", "--wait", "--remove-orphans")
	return run(ctx, "docker", args...)
}

func (ExecRunner) ReloadCaddy(ctx context.Context) error {
	return run(ctx, "docker", "compose", "-p", paths.ComposeProject,
		"exec", "-T", "caddy", "caddy", "reload", "--config", "/etc/caddy/Caddyfile")
}

// ValidateCaddyfile refuses a generated file before it can be installed. A bug
// in the generator must never be able to take down routing for everything.
func ValidateCaddyfile(ctx context.Context, path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	return run(ctx, "docker", "run", "--rm",
		"-v", abs+":/tmp/Caddyfile:ro",
		"caddy:2-alpine", "caddy", "validate",
		"--config", "/tmp/Caddyfile", "--adapter", "caddyfile")
}

func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %v: %w\n%s", name, args, err, stderr.String())
	}
	return nil
}
