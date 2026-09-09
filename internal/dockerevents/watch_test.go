package dockerevents

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

type fakeRestarter struct {
	calls []string
	err   error
}

func (f *fakeRestarter) Restart(_ context.Context, id string) error {
	f.calls = append(f.calls, id)
	return f.err
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestOnUnhealthyRestartsTheContainer(t *testing.T) {
	r := &fakeRestarter{}
	w := &Watcher{Restarter: r, Backoff: Backoff{Min: time.Millisecond, Max: time.Millisecond}, Log: discardLogger()}
	if err := w.OnUnhealthy(context.Background(), "abc123", "relatorios"); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if len(r.calls) != 1 || r.calls[0] != "abc123" {
		t.Errorf("chamadas = %v, quer um restart de abc123 — nem o Docker nem o Compose reiniciam por healthcheck", r.calls)
	}
}

func TestBackoffGrowsAndIsCapped(t *testing.T) {
	b := Backoff{Min: time.Second, Max: 30 * time.Second}
	if got := b.After(0); got != time.Second {
		t.Errorf("After(0) = %v, quer 1s", got)
	}
	if got := b.After(2); got != 4*time.Second {
		t.Errorf("After(2) = %v, quer 4s", got)
	}
	if got := b.After(20); got != 30*time.Second {
		t.Errorf("After(20) = %v, quer o teto de 30s", got)
	}
}

// TestBackoffDoesNotOverflowOnManyAttempts pins the teto DENTRO do laco, que
// After(20) sozinho nao prova: sem ele, d *= 2 continua dobrando a cada
// iteracao do laco e estoura o int64 muito antes de chegar no teto de fora,
// e o backoff zera. Na pratica isso vira loop apertado de restart contra o
// daemon do Docker bem quando a maquina ja esta mal — um servico travado em
// unhealthy por meia hora (~64 tentativas com Min=1s) chegaria la.
func TestBackoffDoesNotOverflowOnManyAttempts(t *testing.T) {
	b := Backoff{Min: time.Second, Max: 30 * time.Second}
	for _, attempt := range []int{64, 128, 1000} {
		if got := b.After(attempt); got != b.Max {
			t.Errorf("After(%d) = %v, quer o teto de %v", attempt, got, b.Max)
		}
	}
}

func TestOnUnhealthyReturnsRestartFailure(t *testing.T) {
	r := &fakeRestarter{err: errors.New("sem permissao")}
	w := &Watcher{Restarter: r, Backoff: Backoff{Min: time.Millisecond, Max: time.Millisecond}, Log: discardLogger()}
	if err := w.OnUnhealthy(context.Background(), "abc", "s"); err == nil {
		t.Fatal("esperava propagar a falha do restart")
	}
}

// TestOnUnhealthyRestartFailureWrapsTheOriginalError pins two things the
// happy-path test above cannot: that the underlying restart error survives
// (via %w, so errors.Is still works for callers upstream) instead of being
// replaced by a generic message, and that the restart is attempted exactly
// once even when it fails — not zero times (error fabricated without ever
// calling Restart) and not retried inline (that is the caller loop's job in
// Task 13, not OnUnhealthy's).
func TestOnUnhealthyRestartFailureWrapsTheOriginalError(t *testing.T) {
	cause := errors.New("sem permissao")
	r := &fakeRestarter{err: cause}
	w := &Watcher{Restarter: r, Backoff: Backoff{Min: time.Millisecond, Max: time.Millisecond}, Log: discardLogger()}

	err := w.OnUnhealthy(context.Background(), "abc", "s")
	if !errors.Is(err, cause) {
		t.Errorf("erro = %v, quer que envolva %v via %%w para dar pra inspecionar a causa original", err, cause)
	}
	if len(r.calls) != 1 || r.calls[0] != "abc" {
		t.Errorf("chamadas = %v, quer exatamente um restart de abc mesmo com falha", r.calls)
	}
}

// TestOnUnhealthyBackoffGrowsPerServiceAndResetClearsIt exercises the part of
// OnUnhealthy that TestBackoffGrowsAndIsCapped cannot: that repeated failures
// for the same service actually advance the attempt counter fed into
// Backoff.After, and that ResetAttempts (called when a container reports
// healthy again) brings that counter back to zero instead of leaving a stale,
// ever-growing backoff on a service that has since recovered. Min == Max
// keeps the wait itself negligible and non-flaky; the assertion is on the
// structured "tentativa" log field, not on wall-clock timing.
func TestOnUnhealthyBackoffGrowsPerServiceAndResetClearsIt(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	r := &fakeRestarter{}
	w := &Watcher{Restarter: r, Backoff: Backoff{Min: time.Nanosecond, Max: time.Nanosecond}, Log: log}

	if err := w.OnUnhealthy(context.Background(), "c1", "relatorios"); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if err := w.OnUnhealthy(context.Background(), "c1", "relatorios"); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if !strings.Contains(buf.String(), "tentativa=2") {
		t.Errorf("esperava a segunda falha do mesmo servico contar como tentativa=2, log: %s", buf.String())
	}

	w.ResetAttempts("relatorios")
	buf.Reset()
	if err := w.OnUnhealthy(context.Background(), "c1", "relatorios"); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if !strings.Contains(buf.String(), "tentativa=1") {
		t.Errorf("apos ResetAttempts a contagem devia voltar a tentativa=1, log: %s", buf.String())
	}
}

func TestMemoryTrackerWarnsAboveEightyPercent(t *testing.T) {
	m := &MemoryTracker{}
	if warn := m.Observe("s", 50, 100); warn {
		t.Error("50% nao deveria avisar")
	}
	if warn := m.Observe("s", 81, 100); !warn {
		t.Error("81% deveria avisar — limite baixo demais tem que virar aviso, nao crash misterioso")
	}
}

// TestMemoryTrackerWarnsAtExactlyEightyPercent pins the boundary itself. The
// 50%/81% cases above both stay on the same side of 80% whether the
// comparison is ">" or ">=", so neither one would catch that mutation; this
// test forces the threshold to be inclusive.
func TestMemoryTrackerWarnsAtExactlyEightyPercent(t *testing.T) {
	m := &MemoryTracker{}
	if warn := m.Observe("s", 80, 100); !warn {
		t.Error("80% exatos devem contar como aviso: o limiar e >= 80%, nao so estritamente acima")
	}
}

func TestMemoryTrackerKeepsThePeak(t *testing.T) {
	m := &MemoryTracker{}
	m.Observe("s", 90, 100)
	m.Observe("s", 10, 100)
	if got := m.Peak("s"); got != 90 {
		t.Errorf("Peak = %d, quer 90: amostragem periodica so serve se guardar o maximo", got)
	}
}

func TestMemoryTrackerIgnoresZeroLimit(t *testing.T) {
	// No Pi OS de fabrica o cgroup de memoria vem desligado e o limite chega
	// como zero. Avisar 100% para todo container seria ruido inutil.
	m := &MemoryTracker{}
	if warn := m.Observe("s", 500, 0); warn {
		t.Error("limite zero nao deve gerar aviso")
	}
}
