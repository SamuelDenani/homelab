package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab/internal/deploy"
	"homelab/internal/follow"
)

func TestListSource(t *testing.T) {
	for args, want := range map[string]listSource{
		"":                               {},
		"--list a/b --list-path x.yml":   {"a/b", "x.yml"},
		"--list-path d/x.yml --list a/b": {"a/b", "d/x.yml"},
	} {
		if from, rest, err := parseListSource(strings.Fields(args)); err != nil || from != want || len(rest) != 0 {
			t.Errorf("%q = %+v, %q, %v", args, from, rest, err)
		}
	}
	for _, args := range []string{"--list a/b", "--list-path x", "--list", "--list a/b --list-path", "--list ab --list-path x", "--list a/b/c --list-path x",
		"--list a/b --list c/d --list-path x", "--list a/b --list-path /x", "--list a/b --list-path ../x", "--list a/b --list-path a/../../x", "--list a/b --list-path a//x"} {
		if err := dispatch(append([]string{"daemon"}, strings.Fields(args)...)); err == nil || !strings.Contains(err.Error(), "--list") {
			t.Errorf("daemon %q: err = %v", args, err)
		}
	}
	if err := dispatch([]string{"daemon", "extra"}); err == nil || !strings.Contains(err.Error(), "extra") {
		t.Errorf("err = %v", err)
	}
}

func TestFollowArguments(t *testing.T) {
	for _, args := range []string{"--off", "a b", "a --other", "a --once", "--once --off", "--once --apps x", "a --list a/b --list-path x", "--apps", "a --off --off"} {
		if err := dispatch(append([]string{"follow"}, strings.Fields(args)...)); err == nil || !strings.Contains(err.Error(), "uso: homelab follow") {
			t.Errorf("follow %q: err = %v", args, err)
		}
	}
	t.Setenv("HOMELAB_ROOT", t.TempDir())
	for _, args := range []string{"", "demo --off"} { // nothing here yet, and nothing to ask GitHub
		if err := dispatch(append([]string{"follow"}, strings.Fields(args)...)); err != nil {
			t.Errorf("follow %q: err = %v", args, err)
		}
	}
}

// slow is a machine where a round takes a while to stop.
type slow struct {
	started chan struct{}
	over    bool
}

func (*slow) Interrupted() ([]string, error) { return nil, nil }
func (s *slow) Following() ([]deploy.Followed, error) {
	close(s.started)
	time.Sleep(200 * time.Millisecond)
	s.over = true
	return nil, nil
}
func (s *slow) Recover(context.Context, string, string) error              { return nil }
func (s *slow) DeployCommit(context.Context, string, string, string) error { return nil }
func (s *slow) Note(string, string, string) error                          { return nil }
func (s *slow) Unfollow(string) error                                      { return nil }
func (*slow) Reports() ([]deploy.Report, error)                            { return nil, nil }
func (*slow) Unrouted(context.Context, string) ([]string, error)           { return nil, nil }
func (*slow) Route(context.Context, string, string) error                  { return nil }
func (*slow) SetIssue(string, *deploy.Issue) error                         { return nil }

// Whatever ends the daemon, the round in course ends first.
func TestTheDaemonWaitsForTheRound(t *testing.T) {
	list := filepath.Join(t.TempDir(), "apps.yml")
	if err := os.WriteFile(list, []byte("domain: example.test\napps: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := errors.New("o socket nao abriu")
	for _, want := range []error{nil, broken} {
		m := &slow{started: make(chan struct{})}
		f := &follow.Follower{Machine: m, AppsFile: list, Now: time.Now, Log: discardLogger()}
		err := alongside(context.Background(), []func(context.Context){func(ctx context.Context) { f.Run(ctx, follow.Every) }}, func(context.Context) error {
			<-m.started
			return want
		})
		if err != want || !m.over {
			t.Errorf("err = %v, round over = %v", err, m.over)
		}
	}
}

func TestUsageListsFollow(t *testing.T) {
	lines := strings.Split(usage(), "\n")
	for _, want := range []string{"  homelab follow <app> [--off]", "  homelab follow --once", "  homelab daemon [--list"} {
		if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, want) }) {
			t.Errorf("usage does not mention %q", want)
		}
	}
}

func TestRouteArguments(t *testing.T) {
	for _, args := range []string{"--off", "a b", "a --other", "a --off --off", "--apps", "a --apps --off"} {
		if err := dispatch(append([]string{"route"}, strings.Fields(args)...)); err == nil || !strings.Contains(err.Error(), "uso: homelab route") {
			t.Errorf("route %q: err = %v", args, err)
		}
	}
	root := t.TempDir()
	t.Setenv("HOMELAB_ROOT", root)
	if err := os.WriteFile(filepath.Join(root, "apps.yml"), []byte("domain: example.test\napps: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{"": "nao diz qual e o Caddy", "demo": "nao diz qual e o Caddy", "demo --off": "nao tem endereco nesta maquina", "demo --apps /nowhere": "a lista de apps tem erro"} {
		if err := dispatch(append([]string{"route"}, strings.Fields(args)...)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("route %q: err = %v", args, err)
		}
	}
}
