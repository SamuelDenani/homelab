package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"homelab/internal/deploy"
	"homelab/internal/follow"
	"homelab/internal/keeper"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

// stuck is a round whose build takes as long as it likes.
type stuck struct {
	slow
	building chan struct{}
}

func (s *stuck) Following() ([]deploy.Followed, error) {
	close(s.started)
	<-s.building
	return nil, nil
}

// looks is the deploy of this machine, with no Docker to ask.
type looks struct{ *deploy.Deployer }

func (looks) LookAt(context.Context, string) (*deploy.Look, error) {
	return &deploy.Look{Entries: []deploy.Entry{{Name: "demo"}}}, nil
}

// Following the apps stops for as long as a build takes, and what tells how they
// are cannot get old because of it.
func TestCatalogIsFreshDuringALongBuild(t *testing.T) {
	root := t.TempDir()
	list := filepath.Join(root, "apps.yml")
	if err := os.WriteFile(list, []byte("domain: example.test\napps: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64 // minutes
	now := func() time.Time { return time.Unix(0, 0).Add(time.Duration(clock.Load()) * time.Minute) }
	tick := make(chan time.Time)
	m := &stuck{slow{started: make(chan struct{})}, make(chan struct{})}
	f := &follow.Follower{Machine: m, AppsFile: list, Now: now, Log: discardLogger()}
	k := &keeper.Keeper{Machine: looks{&deploy.Deployer{Root: root}}, AppsFile: list, Now: now, Log: discardLogger()}
	err := alongside(context.Background(), []func(context.Context){
		func(ctx context.Context) { f.Run(ctx, follow.Every) },
		func(ctx context.Context) { k.Run(ctx, tick) },
	}, func(context.Context) error {
		defer close(m.building)
		<-m.started
		for range 12 {
			tick <- now() // is only taken once the turn before is over
			b, err := os.ReadFile(filepath.Join(root, "catalog", "catalog.json"))
			if err != nil {
				return err
			}
			var c deploy.Catalog
			if err := json.Unmarshal(b, &c); err != nil {
				return err
			}
			if age := now().Sub(c.UpdatedAt); age > 2*time.Minute || len(c.Apps) != 1 {
				t.Errorf("at minute %d the catalog is %s old: %s", clock.Load(), age, b)
			}
			clock.Add(1)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}
