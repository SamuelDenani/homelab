package dockerevents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"

	"homelab/internal/paths"
)

// CLIRestarter restarts through the docker CLI. The whole control plane
// talks to Docker by subprocess (docker compose config, docker compose up,
// caddy validate, regctl); a typed SDK client would be the only exception.
// The github.com/docker/docker/client module also does not resolve cleanly
// as a dependency, and a typed client would cost roughly 15 transitive
// modules on a static binary built for a 1GB Pi.
type CLIRestarter struct{}

func (CLIRestarter) Restart(ctx context.Context, containerID string) error {
	cmd := exec.CommandContext(ctx, "docker", "restart", containerID)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker restart %s: %w\n%s", containerID, err, out)
	}
	return nil
}

// event mirrors the shape of `docker events --format '{{json .}}'`:
//
//	{"Type":"container","Action":"health_status: unhealthy","Actor":{"ID":"...","Attributes":{"com.docker.compose.service":"..."}}}
type event struct {
	Action string `json:"Action"`
	Actor  struct {
		ID         string            `json:"ID"`
		Attributes map[string]string `json:"Attributes"`
	} `json:"Actor"`
}

// Watch blocks until ctx is cancelled OR the `docker events` stream ends for
// any other reason (subprocess exit, scanner error), feeding health_status
// events for the homelab compose project to w: unhealthy containers get
// restarted through w.OnUnhealthy, and containers that report healthy again
// have their backoff cleared through w.ResetAttempts.
//
// Watch itself does not reconnect: a single call is exactly one attempt at
// the stream. The caller (runDaemon, in cmd/homelab/daemon.go) is
// responsible for calling Watch again after any non-ctx return — including a
// nil error, which here means `docker events` exited on its own with status
// 0, a condition just as fatal to the unhealthy-restart path as a scanner
// error, since nothing is left reading the stream either way.
//
// It runs `docker events` as a subprocess rather than a typed SDK client —
// see CLIRestarter's doc comment for why. Cancelling ctx makes
// exec.CommandContext kill the subprocess, which closes its stdout and
// unblocks the scanner below; Watch always reaps the subprocess afterwards
// with cmd.Wait so a daemon that reconnects after a stream error does not
// accumulate zombie processes or leak the exec package's context-watchdog
// goroutine, both of which matter on a box with 1GB of RAM.
func Watch(ctx context.Context, w *Watcher) error {
	cmd := exec.CommandContext(ctx, "docker", "events",
		"--format", "{{json .}}",
		"--filter", "type=container",
		"--filter", "event=health_status",
		"--filter", "label=com.docker.compose.project="+paths.ComposeProject,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("abrindo stdout de `docker events`: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("iniciando `docker events`: %w", err)
	}
	// Safety net only: exec.CommandContext already kills the process when
	// ctx is done, and the normal path below always calls cmd.Wait. This
	// guards a future early return that forgets to reap the process; Kill
	// after the process has already exited just returns an error we ignore.
	defer func() { _ = cmd.Process.Kill() }()

	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		var ev event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			w.Log.Warn("evento do Docker ilegivel", "linha", scanner.Text())
			continue
		}
		service := ev.Actor.Attributes["com.docker.compose.service"]
		switch ev.Action {
		case "health_status: unhealthy":
			// Dispatched in a goroutine so one service's backoff does not
			// block reading the other services' events. In a correlated
			// incident — several services going unhealthy together under
			// memory pressure, exactly the scenario this package exists to
			// handle — a serial version would delay the others' restart by
			// up to Max. OnUnhealthy has its own per-service lock (inflight),
			// so a second unhealthy event for the same container before the
			// first finishes does not trigger a concurrent restart.
			go func(id, svc string) {
				if err := w.OnUnhealthy(ctx, id, svc); err != nil {
					w.Log.Error("falha ao reiniciar", "servico", svc, "erro", err)
				}
			}(ev.Actor.ID, service)
		case "health_status: healthy":
			w.ResetAttempts(service)
		}
	}
	scanErr := scanner.Err()

	// Always reap the subprocess before returning: without Wait a killed
	// `docker events` becomes a zombie and the internal watchdog goroutine
	// that exec.CommandContext started never returns.
	waitErr := cmd.Wait()

	if ctx.Err() != nil {
		// Normal shutdown: ctx cancellation is what stopped the loop above,
		// so a "signal: killed" error from waitErr is expected, not a
		// failure worth surfacing.
		return ctx.Err()
	}
	if scanErr != nil {
		// This message must not claim anything about reconnection: Watch
		// itself never retries, and whether the caller does is the caller's
		// business, not something this error should promise or deny.
		return fmt.Errorf("stream de eventos do docker morreu: %w", scanErr)
	}
	if waitErr != nil {
		return fmt.Errorf("`docker events` encerrou sozinho: %w\n%s", waitErr, stderr.String())
	}
	return nil
}
