package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"

	"homelab/internal/api"
	"homelab/internal/apply"
	"homelab/internal/compose"
	"homelab/internal/paths"
	"homelab/internal/secrets"
	"homelab/internal/version"
)

type dockerState struct {
	applier *apply.Applier
	log     *slog.Logger
}

func newDockerState(a *apply.Applier, log *slog.Logger) *dockerState {
	return &dockerState{applier: a, log: log}
}

func (d *dockerState) Version() api.Version {
	return api.Version{Commit: version.Commit, Credential: secrets.FromEnvironment().Ready() == nil, Root: paths.VarDir()}
}

func (d *dockerState) Services() ([]compose.Managed, error) {
	res, err := d.applier.Validate(context.Background())
	if err != nil {
		d.log.Error("nao consegui resolver a config para listar servicos", "erro", err)
		return nil, err
	}
	return res.Managed, nil
}

// find returns the container id Compose created for a service, or ErrNotFound.
func (d *dockerState) find(ctx context.Context, name string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", "ps", "-a", "-q",
		"--filter", "label=com.docker.compose.project="+paths.ComposeProject,
		"--filter", "label=com.docker.compose.service="+name,
	).Output()
	if err != nil {
		return "", fmt.Errorf("docker ps: %w", err)
	}
	id := strings.TrimSpace(string(out))
	if id == "" {
		return "", api.ErrNotFound
	}
	if i := strings.IndexByte(id, '\n'); i >= 0 {
		id = id[:i]
	}
	return id, nil
}

func (d *dockerState) Status(name string) (api.Status, error) {
	ctx := context.Background()
	id, err := d.find(ctx, name)
	if err != nil {
		return api.Status{}, err
	}
	const format = "{{.State.Status}}|{{if .State.Health}}{{.State.Health.Status}}{{end}}"
	out, err := exec.CommandContext(ctx, "docker", "inspect", id, "--format", format).Output()
	if err != nil {
		return api.Status{}, fmt.Errorf("docker inspect %s: %w", name, err)
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "|", 2)
	if len(parts) != 2 {
		return api.Status{}, fmt.Errorf("saida inesperada de docker inspect: %q", out)
	}
	return api.Status{Name: name, State: parts[0], Health: parts[1]}, nil
}

// Logs streams through the docker CLI, which already demultiplexes stdout and
// stderr — the Engine API would deliver them interleaved behind an 8-byte
// frame header, needing stdcopy to be readable.
func (d *dockerState) Logs(ctx context.Context, name string, tail int, follow bool) (io.ReadCloser, error) {
	id, err := d.find(ctx, name)
	if err != nil {
		return nil, err
	}
	args := []string{"logs", "--tail", strconv.Itoa(tail)}
	if follow {
		args = append(args, "--follow")
	}
	args = append(args, id)

	cmd := exec.CommandContext(ctx, "docker", args...)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		pw.Close()
		return nil, fmt.Errorf("docker logs %s: %w", name, err)
	}
	go func() { pw.CloseWithError(cmd.Wait()) }()
	return pr, nil
}

func (d *dockerState) Restart(ctx context.Context, name string) error {
	id, err := d.find(ctx, name)
	if err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "docker", "restart", id).CombinedOutput(); err != nil {
		return fmt.Errorf("docker restart %s: %w\n%s", name, err, out)
	}
	return nil
}

func (d *dockerState) Redeploy(ctx context.Context, name string) error {
	_, err := d.applier.Apply(ctx)
	return err
}
