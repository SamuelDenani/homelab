package apply

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"

	"homelab/internal/compose"
	"homelab/internal/paths"
)

// ExecRunner is the production Runner: it shells out to the docker CLI.
type ExecRunner struct{}

func (ExecRunner) Up(ctx context.Context, files []string) error {
	args := []string{"compose", "-p", paths.ComposeProject}
	for _, f := range files {
		args = append(args, "-f", f)
	}
	// --wait-timeout has no default: without it, --wait blocks forever on a
	// service that never becomes healthy. Neither caddy nor zot declares a
	// healthcheck today, so this is latent in Marco 1 — it bites the moment
	// Marco 2's pilot service adds one, and the symptom would be the worst
	// kind: boot stuck AND homelab status/logs unavailable to explain why
	// (mitigated separately by starting the API before this call runs).
	args = append(args, "up", "-d", "--wait", "--wait-timeout", "120", "--remove-orphans")
	return run(ctx, "docker", args...)
}

func (ExecRunner) ReloadCaddy(ctx context.Context) error {
	return run(ctx, "docker", "compose", "-p", paths.ComposeProject,
		"exec", "-T", compose.CaddyService, "caddy", "reload", "--config", "/etc/caddy/Caddyfile")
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
