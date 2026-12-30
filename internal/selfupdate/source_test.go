package selfupdate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"homelab/internal/follow"
)

func TestOnlyWhatIsInTheMainAndPassedTheCI(t *testing.T) {
	origin := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", origin, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--quiet", "--initial-branch=main")
	add := func() string {
		git("commit", "--quiet", "--allow-empty", "--message", "change")
		return git("rev-parse", "HEAD")
	}
	first, red, last := add(), add(), add()
	git("checkout", "--quiet", "-b", "other")
	other := add()
	git("checkout", "--quiet", "main")

	g := FromEnvironment(filepath.Join(t.TempDir(), "source.git"))
	g.Address = origin
	g.CI = func(_ context.Context, repo, commit string) (follow.CI, error) {
		if repo != Repo {
			t.Errorf("asked for the CI of %s", repo)
		}
		if commit == red {
			return follow.CI{Reason: "o CI falhou: test"}, nil
		}
		return follow.CI{}, nil
	}
	for asked, want := range map[string]string{"": last, last: last, first: first, first[:10]: first} {
		if got, err := g.Pick(context.Background(), asked); err != nil || got != want {
			t.Errorf("Pick(%q) = %q, %v; want %q", asked, got, err, want)
		}
	}
	for asked, want := range map[string]string{
		red: "o CI falhou: test", other: "nao e um commit da main", commit("f"): "nao e um commit da main",
		"main": "nao e um commit", "--all": "nao e um commit", "abc": "nao e um commit",
	} {
		if got, err := g.Pick(context.Background(), asked); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Pick(%q) = %q, %v; want an error with %q", asked, got, err, want)
		}
	}

	// The main was rewritten, and this machine still has the commit that left it.
	git("reset", "--quiet", "--hard", first)
	add()
	if got, err := g.Pick(context.Background(), last); err == nil {
		t.Errorf("Pick of a commit that left the main = %q", got)
	}

	g.Address = filepath.Join(origin, "missing")
	if _, err := g.Pick(context.Background(), ""); err == nil {
		t.Error("no error with the repo out, though an older main is here")
	}
}

func TestBuildThatFailsLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho the reason >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(fake)+":"+os.Getenv("PATH"))
	g := FromEnvironment(filepath.Join(dir, "source.git"))
	if out, err := exec.Command("git", "clone", "--quiet", "--bare", "../..", g.Dir).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	fails(t, g.Build(context.Background(), "HEAD", filepath.Join(dir, "homelab-x")), "the reason")
	left, err := os.ReadDir(dir)
	if err != nil || len(left) != 1 {
		t.Errorf("left %v, %v", left, err)
	}
}
