// Package dockerevents watches the Docker event stream so drift is noticed
// without polling, and restarts containers that go unhealthy — neither Docker
// nor Compose does that, they only react to exit codes, so a service that
// hangs without dying would stay unhealthy forever.
package dockerevents

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Restarter restarts a single container. Production code satisfies this with
// the docker CLI (see CLIRestarter in docker.go); tests use a fake.
type Restarter interface {
	Restart(ctx context.Context, containerID string) error
}

// Backoff computes the wait before a restart attempt, doubling from Min and
// capped at Max.
type Backoff struct {
	Min, Max time.Duration
}

// After returns the wait before the (attempt+1)-th restart try: it starts at
// Min, doubles each subsequent attempt, and the result is always capped at
// Max (including when Max < Min).
func (b Backoff) After(attempt int) time.Duration {
	if b.Min <= 0 {
		// d *= 2 never leaves zero, so a non-positive Min would return 0 on
		// every attempt forever — a tight restart loop with no wait at all.
		// Fail to the safe side instead: back off the full Max.
		return b.Max
	}
	d := b.Min
	for i := 0; i < attempt; i++ {
		d *= 2
		if d >= b.Max {
			return b.Max
		}
	}
	if d > b.Max {
		return b.Max
	}
	return d
}

// Watcher reacts to health_status events from the Docker event stream.
type Watcher struct {
	Restarter Restarter
	Backoff   Backoff
	Log       *slog.Logger

	mu       sync.Mutex
	attempts map[string]int
	inflight map[string]bool
}

// OnUnhealthy waits out the backoff for this service's current attempt count
// and then restarts the container. It is the only place in the control plane
// that reacts to a container going unhealthy — Docker and Compose only watch
// exit codes.
//
// The caller (Watch, in docker.go) dispatches this concurrently per event so
// that one service's backoff does not stall the reading of every other
// service's events — the scenario this matters most for is exactly what
// MemoryTracker exists to catch: memory pressure taking down several
// services at once. Concurrent dispatch means a service already backing off
// can receive a second unhealthy event before the first finishes; the
// inflight guard below drops that second call instead of racing a second
// restart of the same container.
func (w *Watcher) OnUnhealthy(ctx context.Context, containerID, service string) error {
	w.mu.Lock()
	if w.inflight == nil {
		w.inflight = map[string]bool{}
	}
	if w.inflight[service] {
		// Already backing off this service; a second event must not queue a
		// concurrent restart of the same container.
		w.mu.Unlock()
		return nil
	}
	w.inflight[service] = true
	if w.attempts == nil {
		w.attempts = map[string]int{}
	}
	n := w.attempts[service]
	w.attempts[service] = n + 1
	w.mu.Unlock()

	defer func() {
		w.mu.Lock()
		delete(w.inflight, service)
		w.mu.Unlock()
	}()

	wait := w.Backoff.After(n)
	w.Log.Warn("servico unhealthy, reiniciando",
		"servico", service, "tentativa", n+1, "espera", wait)

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
	}

	if err := w.Restarter.Restart(ctx, containerID); err != nil {
		return fmt.Errorf("reiniciando %q: %w", service, err)
	}
	return nil
}

// ResetAttempts clears the backoff for a service that became healthy again,
// so a service that recovers does not carry a stale, ever-growing backoff
// into its next failure.
func (w *Watcher) ResetAttempts(service string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.attempts, service)
}

const memoryWarnRatio = 0.8

// MemoryTracker samples container memory. Sampling can miss a spike between
// polls: it exists to turn a too-tight limit into a visible warning, not to
// be an accurate profiler.
type MemoryTracker struct {
	mu    sync.Mutex
	peaks map[string]uint64
}

// Observe records a usage sample for service and reports whether usage has
// crossed 80% of limit. A limit of zero means the memory cgroup is disabled
// (the default on a stock Raspberry Pi OS image) — every container would
// otherwise report 100% of a zero limit, so a zero limit never warns.
func (m *MemoryTracker) Observe(service string, usage, limit uint64) (warn bool) {
	m.mu.Lock()
	if m.peaks == nil {
		m.peaks = map[string]uint64{}
	}
	if usage > m.peaks[service] {
		m.peaks[service] = usage
	}
	m.mu.Unlock()

	if limit == 0 {
		return false
	}
	return float64(usage) >= memoryWarnRatio*float64(limit)
}

// Peak returns the highest usage ever observed for service.
func (m *MemoryTracker) Peak(service string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.peaks[service]
}
