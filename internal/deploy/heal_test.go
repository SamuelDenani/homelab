package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func started(id string) string { return docker("inspect", "--format", "{{.State.StartedAt}}", id) }

// shared is an app whose second service lives in the network of the first.
func (w *world) shared() string {
	return strings.Replace(w.compose("  beside: { build: ., command: [serve], network_mode: \"service:app\", stop_grace_period: 0s }\n  apart: { build: ., command: [serve], stop_grace_period: 0s }\n"),
		"command: [serve]\n", "command: [web, \":80\"]\n", 1)
}

func (w *world) getsSick() []string {
	w.Helper()
	docker("exec", w.id("app"), "/app", "write", "/data/sick", "x")
	for range 100 {
		for _, c := range w.look().Containers {
			if c.Sick && c.Service == "app" {
				return []string{c.ID}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	w.Fatal("the container does not get sick")
	return nil
}

func TestSickContainerComesBack(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.shared(), "conf/text": "one"})
	w.must(w.deploy())
	reach := func() string { return docker("exec", w.id("beside"), "/app", "reach", "127.0.0.1:80") }
	w.equal("the one beside", reach(), "")
	ctx := context.Background()

	ids := w.getsSick()
	apart, beside := started(w.id("apart")), started(w.id("beside"))

	// While a command has the app, nothing is touched.
	a, err := w.d.open(w.key)
	w.must(err)
	was := started(ids[0])
	var busy *Busy
	if _, err := w.d.Heal(ctx, w.key, ids); !errors.As(err, &busy) {
		t.Errorf("err = %v", err)
	}
	a.close()
	if started(ids[0]) != was {
		t.Error("it was restarted in the middle of a command")
	}

	services, err := w.d.Heal(ctx, w.key, ids)
	w.must(err)
	if !slices.Equal(services, []string{"app", "beside"}) {
		t.Errorf("restarted = %v", services)
	}
	if started(w.id("beside")) == beside || started(w.id("apart")) != apart {
		t.Error("only what shares the network was to be restarted")
	}
	for limit := time.Now().Add(10 * time.Second); reach() != "" && time.Now().Before(limit); {
		time.Sleep(100 * time.Millisecond)
	}
	w.equal("the one beside, after it", reach(), "")
	for limit := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if all := w.look().Containers; slices.ContainsFunc(all, func(c Container) bool { return c.Healthy }) {
			break
		} else if time.Now().After(limit) {
			t.Fatalf("it is not healthy: %+v", all)
		}
	}
}

func TestWhatIsStoppedStaysStopped(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.shared(), "conf/text": "one"})
	w.must(w.deploy())
	ids := w.getsSick()
	docker("stop", w.id("beside"))
	if services, err := w.d.Heal(context.Background(), w.key, ids); err != nil || !slices.Equal(services, []string{"app"}) {
		t.Errorf("restarted = %v, %v", services, err)
	}
	ids = w.getsSick()
	docker("stop", ids[0])
	if services, err := w.d.Heal(context.Background(), w.key, ids); err != nil || services != nil {
		t.Errorf("restarted = %v, %v", services, err)
	}
	for _, service := range []string{"app", "beside"} {
		w.equal(service, docker("inspect", "--format", "{{.State.Running}}", w.id(service)), "false")
	}
	if e := w.entry(); e.State != Failed || e.Up || !strings.Contains(e.Reason, "o service app esta parado") {
		t.Errorf("entry = %+v", e)
	}
}

// With no time at all to stop, most restarts left a container that runs and
// that nobody can enter.
func TestRestartWithNoTimeToStop(t *testing.T) {
	w := newWorld(t)
	w.first()
	a, err := w.d.open(w.key)
	w.must(err)
	defer a.close()
	all, err := a.containers(context.Background())
	w.must(err)
	for try := range 10 {
		docker(all[0].restart()...)
		if got := w.cat("app", "/conf/text"); got != "one" {
			t.Fatalf("after restart %d: %s", try+1, got)
		}
	}
}
