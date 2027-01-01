package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab/internal/deploy"
)

// machine has the apps as the test says, and writes down what was asked of it.
type machine struct {
	containers []deploy.Container
	untitled   []string
	lookErr    error
	writeErr   error
	titleErr   error
	heal       func(key string) error
	written    int
	described  []string
	healed     []string
}

func (m *machine) LookAt(context.Context, string) (*deploy.Look, error) {
	return &deploy.Look{Containers: m.containers, Untitled: m.untitled}, m.lookErr
}

func (m *machine) WriteCatalog([]deploy.Entry, time.Time) error {
	m.written++
	return m.writeErr
}

func (m *machine) Describe(_ context.Context, key, _ string) error {
	m.described = append(m.described, key)
	return m.titleErr
}

func (m *machine) Heal(_ context.Context, key string, ids []string) ([]string, error) {
	if m.heal != nil {
		if err := m.heal(key); err != nil {
			return nil, err
		}
	}
	m.healed = append(m.healed, key+" "+strings.Join(ids, ","))
	return ids, nil
}

type clock struct {
	*Keeper
	now time.Time
	log *bytes.Buffer
}

func newClock(m *machine) *clock {
	c := &clock{now: time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC), log: &bytes.Buffer{}}
	c.Keeper = &Keeper{Machine: m, Log: slog.New(slog.NewTextHandler(c.log, nil)), Now: func() time.Time { return c.now }}
	return c
}

// minute does a turn, waits for what it started, and lets a minute go by.
func (c *clock) minute() {
	c.Turn(context.Background())
	c.healing.Wait()
	c.now = c.now.Add(time.Minute)
}

func sick(id string) deploy.Container {
	return deploy.Container{ID: id, App: "demo", Service: id, State: "running", Sick: true}
}

func well(id string) deploy.Container {
	return deploy.Container{ID: id, App: "demo", Service: id, State: "running", Healthy: true}
}

func TestSickIsRestartedLessAndLess(t *testing.T) {
	m := &machine{containers: []deploy.Container{sick("web"), well("db")}}
	c := newClock(m)
	var at []int
	for minute := range 130 {
		before := len(m.healed)
		c.minute()
		if len(m.healed) > before {
			at = append(at, minute)
		}
	}
	if want := []int{0, 1, 3, 7, 15, 31, 61, 91, 121}; !slices.Equal(at, want) {
		t.Errorf("restarted at %v, want %v", at, want)
	}
	if m.healed[0] != "demo web" {
		t.Errorf("restarted %q", m.healed[0])
	}

	// Coming back is not being well yet.
	m.healed, m.containers = nil, []deploy.Container{{ID: "web", App: "demo", State: "running"}}
	c.minute()
	m.containers = []deploy.Container{sick("web")}
	c.minute()
	if m.healed != nil {
		t.Errorf("restarted %v before its time", m.healed)
	}
	m.containers = []deploy.Container{well("web")}
	c.minute()
	m.containers = []deploy.Container{sick("web")}
	c.minute()
	c.minute()
	if len(m.healed) != 2 {
		t.Errorf("after it was well, restarted %v", m.healed)
	}
}

func TestAppThatIsTakenIsTriedEachMinute(t *testing.T) {
	tries := 0
	m := &machine{containers: []deploy.Container{sick("web")}, heal: func(key string) error {
		if tries++; tries < 6 {
			return &deploy.Busy{Key: key}
		}
		return nil
	}}
	c := newClock(m)
	for range 6 {
		c.minute()
	}
	if len(m.healed) != 1 || strings.Contains(c.log.String(), "nao deu certo") {
		t.Errorf("restarted %v\n%s", m.healed, c.log)
	}
}

// A container that takes long to stop holds neither the catalog nor another app.
func TestARestartHoldsNothing(t *testing.T) {
	stopping := make(chan struct{})
	slow := make(chan struct{}, 10)
	other := sick("x")
	other.App = "other"
	m := &machine{containers: []deploy.Container{sick("web")}, heal: func(key string) error {
		if key == "demo" {
			slow <- struct{}{}
			<-stopping
		}
		return nil
	}}
	c := newClock(m)
	for range 5 {
		c.Turn(context.Background())
		c.now = c.now.Add(time.Minute)
	}
	<-slow
	if m.written != 5 || len(slow) != 0 {
		t.Errorf("written %d times, %d restarts at the same time", m.written, len(slow)+1)
	}
	close(stopping)
	c.healing.Wait()
	m.containers = []deploy.Container{other}
	c.minute()
	if !slices.Contains(m.healed, "other x") {
		t.Errorf("restarted %v", m.healed)
	}
}

func TestAnErrorIsSaidOnce(t *testing.T) {
	m := &machine{writeErr: errors.New("disco cheio"), untitled: []string{"demo"}, titleErr: errors.New("sem cadastro")}
	c := newClock(m)
	said := func(what string, want int) {
		t.Helper()
		if got := strings.Count(c.log.String(), what); got != want {
			t.Errorf("%q was said %d times, want %d\n%s", what, got, want, c.log)
		}
	}
	for range 3 {
		c.minute()
	}
	said("disco cheio", 1)
	said("sem cadastro", 1)
	m.writeErr = nil
	c.minute()
	m.writeErr = errors.New("disco cheio")
	c.minute()
	said("disco cheio", 2)

	written := m.written
	m.lookErr = errors.New("o docker nao respondeu")
	c.minute()
	c.minute()
	said("o docker nao respondeu", 1)
	if m.written != written {
		t.Error("a catalog was written without looking")
	}
	m.lookErr, m.titleErr = nil, fmt.Errorf("x: %w", &deploy.Busy{Key: "demo"})
	c.minute()
	said("outro comando", 0)
}

func TestItEndsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	healed := false
	m := &machine{containers: []deploy.Container{sick("web")}, heal: func(string) error {
		cancel()
		time.Sleep(50 * time.Millisecond)
		healed = true
		return nil
	}}
	newClock(m).Run(ctx, nil)
	if !healed {
		t.Error("it left in the middle of a restart")
	}
}
