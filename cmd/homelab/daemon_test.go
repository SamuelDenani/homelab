package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"homelab/internal/config"
	"homelab/internal/dockerevents"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestWatchEventsWithRetryReconnectsAfterAnError is CRITICO 1 pinned at the
// unit level: before this fix, runDaemon called dockerevents.Watch exactly
// once, in a goroutine that just logged and exited on any return. Anything
// that killed the underlying `docker events` subprocess — an ErrTooLong
// scanner error, a dockerd restart — permanently disabled the
// unhealthy-restart path for the rest of the process's life, with nothing
// else in the daemon (API, apply) showing any sign of it. This asserts the
// replacement actually calls watch again after a failure, with the attempt
// number logged.
func TestWatchEventsWithRetryReconnectsAfterAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	w := &dockerevents.Watcher{Backoff: dockerevents.Backoff{Min: time.Millisecond, Max: time.Millisecond}, Log: log}

	calls := 0
	watchEventsWithRetry(ctx, w, log, func(ctx context.Context, w *dockerevents.Watcher) error {
		calls++
		if calls >= 3 {
			cancel()
			return ctx.Err()
		}
		return errors.New("stream de eventos do docker morreu")
	})

	if calls < 3 {
		t.Fatalf("watch foi chamado %d vez(es), queria pelo menos 3: uma falha do stream tem que ser reconectada, nao encerrar o watcher para sempre", calls)
	}
	if !strings.Contains(buf.String(), "tentativa=2") {
		t.Errorf("log nao registrou a segunda tentativa de reconexao: %s", buf.String())
	}
}

// TestWatchEventsWithRetryReconnectsOnCleanExit locks in the second half of
// CRITICO 1: `docker events` exiting on its own with status 0 makes Watch
// return a nil error, and a nil error is not a success state here — nothing
// else reads the stream either way. This proves a nil return keeps the loop
// going instead of being (mis)treated as "nothing more to do".
func TestWatchEventsWithRetryReconnectsOnCleanExit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	log := discardLogger()
	w := &dockerevents.Watcher{Backoff: dockerevents.Backoff{Min: time.Millisecond, Max: time.Millisecond}, Log: log}

	calls := 0
	watchEventsWithRetry(ctx, w, log, func(ctx context.Context, w *dockerevents.Watcher) error {
		calls++
		if calls >= 2 {
			cancel()
		}
		return nil // `docker events` exited by itself, exit code 0
	})

	if calls < 2 {
		t.Errorf("watch foi chamado %d vez(es), queria pelo menos 2: retorno nil (saida limpa) nao pode ser tratado como parada definitiva", calls)
	}
}

// TestWatchEventsWithRetryStopsOnContextCancellation confirms ctx
// cancellation is the only thing that ends the loop for good: with the
// context already done, a single attempt runs, sees ctx.Err() != nil, and
// returns without waiting out any backoff.
func TestWatchEventsWithRetryStopsOnContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	log := discardLogger()
	w := &dockerevents.Watcher{Backoff: dockerevents.Backoff{Min: time.Millisecond, Max: time.Millisecond}, Log: log}

	calls := 0
	done := make(chan struct{})
	go func() {
		watchEventsWithRetry(ctx, w, log, func(ctx context.Context, w *dockerevents.Watcher) error {
			calls++
			return ctx.Err()
		})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchEventsWithRetry nao retornou com o contexto ja cancelado")
	}
	if calls != 1 {
		t.Errorf("watch foi chamado %d vez(es), queria exatamente 1", calls)
	}
}

// TestShouldSkipAutoApplyWhenFalse is CRITICO 2: auto_apply is parsed, has a
// test, is written in deploy/homelab.yml — and before this fix nothing read
// the field, so `auto_apply: false` changed nothing about the watcher loop.
func TestShouldSkipAutoApplyWhenFalse(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	load := func(string) (*config.Identity, error) { return &config.Identity{AutoApply: false}, nil }

	if !shouldSkipAutoApply(log, load) {
		t.Error("esperava pular o apply com auto_apply=false")
	}
	if !strings.Contains(buf.String(), "auto_apply=false") {
		t.Errorf("um knob silencioso e quase tao ruim quanto um knob morto: esperava log avisando o operador, log=%s", buf.String())
	}
}

func TestShouldNotSkipAutoApplyWhenTrue(t *testing.T) {
	load := func(string) (*config.Identity, error) { return &config.Identity{AutoApply: true}, nil }
	if shouldSkipAutoApply(discardLogger(), load) {
		t.Error("auto_apply=true nao deveria pular nada")
	}
}

// TestShouldNotSkipAutoApplyWhenIdentityFailsToLoad locks in the fail-open
// choice: a homelab.yml that does not even parse must not be silently
// treated as auto_apply=false here. Applier.Apply loads the identity again
// right after and reports the same error through its normal, visible path.
func TestShouldNotSkipAutoApplyWhenIdentityFailsToLoad(t *testing.T) {
	load := func(string) (*config.Identity, error) { return nil, errors.New("yaml invalido") }
	if shouldSkipAutoApply(discardLogger(), load) {
		t.Error("identidade ilegivel nao pode virar um auto_apply=false silencioso")
	}
}
