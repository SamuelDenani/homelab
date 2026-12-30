package control

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab/internal/api"
)

// machine stands in for the deploy. A deploy goes on until it is cut short, and
// then takes a while to go back.
type machine struct {
	out  io.Writer
	busy error
	log  *calls
	long bool
}

type calls struct {
	sync.Mutex
	list []string
}

func (c *calls) add(format string, a ...any) {
	c.Lock()
	defer c.Unlock()
	c.list = append(c.list, fmt.Sprintf(format, a...))
}

func (c *calls) all() []string {
	c.Lock()
	defer c.Unlock()
	return slices.Clone(c.list)
}

func (m machine) Available(string) error { return m.busy }
func (m machine) Deploy(ctx context.Context, key, list string) error {
	m.log.add("deploy %s %s", key, list)
	fmt.Fprintf(m.out, "%s: one\n%s: two\n", key, key)
	if key == "panics" {
		panic("on purpose")
	}
	if !m.long {
		return nil
	}
	<-ctx.Done()
	time.Sleep(30 * time.Millisecond)
	m.log.add("back %s", key)
	return errors.New("voltou")
}
func (m machine) Rollback(_ context.Context, key, list string) error {
	m.log.add("rollback %s %s", key, list)
	return nil
}
func (m machine) Adopt(_ context.Context, key, list, commit string, yes bool) error {
	m.log.add("adopt %s %s %s %v", key, list, commit, yes)
	return nil
}
func (m machine) Resume(key string) error { m.log.add("resume %s", key); return nil }
func (m machine) Restore(_ context.Context, key, list, name string, yes bool) error {
	m.log.add("restore %s %s %s %v", key, list, name, yes)
	return context.Canceled
}

type stage struct {
	*testing.T
	c     *Control
	m     machine
	why   string // the list was not refreshed
	calls *calls
	log   *bytes.Buffer
}

func newStage(t *testing.T) *stage {
	s := &stage{T: t, calls: &calls{}, log: &bytes.Buffer{}}
	s.m.log = s.calls
	s.c = &Control{
		Machine:  func(out io.Writer) Machine { m := s.m; m.out = out; return m },
		AppsFile: "/list",
		Refresh:  func(context.Context) string { s.calls.add("refresh"); return s.why },
		Log:      slog.New(slog.NewJSONHandler(s.log, nil)),
	}
	return s
}

func (s *stage) run(command, app string, ask api.Ask) (said []string, err error) {
	s.Helper()
	_, run, err := s.c.Start(command, app, ask)
	if err != nil {
		s.Fatal(err)
	}
	err = run(func(line string) { said = append(said, line) })
	return said, err
}

func (s *stage) equal(what string, got, want []string) {
	s.Helper()
	if !slices.Equal(got, want) {
		s.Errorf("%s = %q, want %q", what, got, want)
	}
}

func TestCommands(t *testing.T) {
	s := newStage(t)
	said, err := s.run("deploy", "demo", api.Ask{})
	if err != nil {
		t.Fatal(err)
	}
	s.equal("said", said, []string{"demo: one", "demo: two"})
	s.why = "o CI falhou: ci"
	said, err = s.run("rollback", "demo", api.Ask{})
	if err != nil {
		t.Fatal(err)
	}
	s.equal("said", said, []string{"aviso: a lista de apps nao foi atualizada, e vale a ultima boa: o CI falhou: ci"})
	if _, err := s.run("resume", "demo", api.Ask{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.run("adopt", "demo", api.Ask{Commit: "abc", Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.run("restore", "demo", api.Ask{Snapshot: "x", Yes: true}); err == nil || !strings.Contains(err.Error(), "interrompido") {
		t.Errorf("err = %v", err)
	}
	s.equal("calls", s.calls.all(), []string{"refresh", "deploy demo /list", "refresh", "rollback demo /list", "resume demo", "refresh", "adopt demo /list abc true", "refresh", "restore demo /list x true"})
	for _, part := range []string{`"msg":"demo: two","app":"demo","comando":"deploy"`, `"msg":"comando terminado"`} {
		if !strings.Contains(s.log.String(), part) {
			t.Errorf("no %s in the log:\n%s", part, s.log)
		}
	}
}

func TestBusyAppIsSaidAtOnce(t *testing.T) {
	s := newStage(t)
	s.m.busy = errors.New("ocupado")
	if _, err := s.run("deploy", "demo", api.Ask{}); err == nil || err.Error() != "ocupado" {
		t.Errorf("err = %v", err)
	}
	s.equal("calls", s.calls.all(), nil)
}

func TestPanicEndsOnlyTheCommand(t *testing.T) {
	s := newStage(t)
	if _, err := s.run("deploy", "panics", api.Ask{}); err == nil || strings.Contains(err.Error(), "on purpose") {
		t.Errorf("err = %v", err)
	}
	s.c.Close() // does not wait for it forever
}

func TestCancelAndClose(t *testing.T) {
	s := newStage(t)
	s.m.long = true
	ended := make(chan string, 2)
	ids := map[string]string{}
	for _, app := range []string{"one", "two"} {
		id, run, err := s.c.Start("deploy", app, api.Ask{})
		if err != nil {
			t.Fatal(err)
		}
		ids[app] = id
		go func() { ended <- app + " " + run(func(string) {}).Error() }()
	}
	for len(s.calls.all()) < 4 {
		time.Sleep(time.Millisecond)
	}
	if s.c.Cancel("other") || !s.c.Cancel(ids["one"]) {
		t.Error("Cancel is wrong about which run there is")
	}
	if got := <-ended; got != "one voltou" {
		t.Errorf("ended = %q", got)
	}
	if s.c.Cancel(ids["one"]) {
		t.Error("a run that ended can be cancelled")
	}
	select {
	case got := <-ended:
		t.Fatalf("the other one ended too: %s", got)
	case <-time.After(50 * time.Millisecond):
	}
	s.c.Close()
	if calls := s.calls.all(); calls[len(calls)-1] != "back two" {
		t.Errorf("Close did not wait: %q", calls)
	}
	if _, _, err := s.c.Start("deploy", "one", api.Ask{}); !errors.Is(err, api.ErrStopping) {
		t.Errorf("err = %v", err)
	}
}

func TestCancelledBeforeAnythingStarted(t *testing.T) {
	s := newStage(t)
	id, run, err := s.c.Start("deploy", "demo", api.Ask{})
	if err != nil {
		t.Fatal(err)
	}
	s.c.Cancel(id)
	if err := run(func(string) {}); err == nil || !strings.Contains(err.Error(), "nada mudou") {
		t.Errorf("err = %v", err)
	}
	s.equal("calls", s.calls.all(), []string{"refresh"})
}
