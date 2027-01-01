package follow

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab/internal/apps"
	"homelab/internal/deploy"
	"homelab/internal/hostconfig"
)

// These tests use Docker and git for real, with a fake GitHub.

// journal is a log that may be read while it is written.
type journal struct {
	sync.Mutex
	bytes.Buffer
}

func (j *journal) Write(p []byte) (int, error) {
	j.Lock()
	defer j.Unlock()
	return j.Buffer.Write(p)
}

func (j *journal) text() string {
	j.Lock()
	defer j.Unlock()
	return j.Buffer.String()
}

type secretsOf map[string]string

func (s secretsOf) Fetch(context.Context, string, apps.SecretsProject, []string, func(string)) (map[string]string, error) {
	return s, nil
}

type stage struct {
	*hub
	key, repo, origin string
	d                 *deploy.Deployer
	f                 *Follower
	log               *journal
}

func newStage(t *testing.T) *stage {
	t.Helper()
	if exec.Command("docker", "info").Run() != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("docker is required on CI")
		}
		t.Skip("docker not available")
	}
	t.Parallel()
	random := make([]byte, 5)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	root, key := t.TempDir(), "test-"+hex.EncodeToString(random)
	s := &stage{hub: newHub(t), key: key, repo: "someone/" + key, origin: filepath.Join(root, "origin/someone", key+".git"), log: &journal{}}
	log := slog.New(slog.NewJSONHandler(s.log, nil))
	s.d = &deploy.Deployer{Root: filepath.Join(root, "var"), GitBase: filepath.Join(root, "origin"), Hostname: "test", Out: Lines(log),
		Secrets: secretsOf{"DEMO": marked + "-secret"}, Config: hostconfig.GitHub{Path: s.fake.Dir, Timeout: 20 * time.Second}, Settle: 500 * time.Millisecond}
	s.f = &Follower{Machine: s.d, GitHub: s.client(), AppsFile: filepath.Join(s.d.Root, "apps.yml"), Now: time.Now, Log: log}

	s.must(os.MkdirAll(s.origin, 0o755))
	s.must(os.MkdirAll(s.d.Root, 0o755))
	s.list("deploy: auto")
	build := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", filepath.Join(s.origin, "app"), "../deploy/testdata/app")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	s.git("init", "--quiet", "--initial-branch=main")
	s.write("Dockerfile", "FROM scratch\nCOPY --chmod=755 app /app\nCOPY version /version\nENTRYPOINT [\"/app\"]\n")
	s.write("compose.yaml", "name: "+key+`
x-homelab: { version: 1, title: Demo, secrets: [DEMO] }
services:
  app:
    build: .
    command: [serve]
    environment: [DEMO]
    stop_grace_period: 0s
    healthcheck: { test: [CMD, /app, healthy], interval: 200ms, retries: 2 }
`)
	t.Cleanup(func() {
		if strings.Contains(s.log.text(), marked) {
			t.Error("a secret or the token is in the log")
		}
		for _, line := range strings.Split(strings.TrimSpace(s.log.text()), "\n") {
			if line != "" && !json.Valid([]byte(line)) {
				t.Errorf("not JSON: %s", line)
			}
		}
		if t.Failed() {
			t.Logf("log:\n%s", s.log.text())
		}
		_ = exec.Command("docker", "compose", "-p", key, "down", "--volumes", "--remove-orphans", "--timeout", "0").Run()
		if images := strings.Fields(docker("image", "ls", "--quiet", "--filter", "reference=homelab/"+key+"/*")); len(images) > 0 {
			docker(append([]string{"image", "rm", "--force"}, images...)...)
		}
	})
	return s
}

func (s *stage) must(err error) {
	s.Helper()
	if err != nil {
		s.Fatal(err)
	}
}

func (s *stage) list(more string) {
	s.Helper()
	s.must(os.WriteFile(s.f.AppsFile, []byte("domain: example.test\nsecrets_projects: { core: { id: 00000000-0000-0000-0000-000000000001 } }\napps:\n  "+s.key+": { repo: "+s.repo+", secrets_project: core, "+more+" }\n"), 0o644))
}

func (s *stage) write(name, content string) {
	s.Helper()
	s.must(os.WriteFile(filepath.Join(s.origin, name), []byte(content), 0o644))
}

func (s *stage) git(args ...string) string {
	s.Helper()
	out, err := exec.Command("git", append([]string{"-C", s.origin, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
	if err != nil {
		s.Fatalf("git %v: %s", args, out)
	}
	return strings.TrimSpace(string(out))
}

// merge puts a version on the `main`, with what the CI says of it.
func (s *stage) merge(version string, checks []check) string {
	s.Helper()
	s.write("version", version)
	s.git("add", "--all")
	s.git("commit", "--quiet", "--message", "change")
	commit := s.git("rev-parse", "HEAD")
	s.main[s.repo], s.checks[commit] = commit, checks
	s.open()
	return commit
}

func docker(args ...string) string {
	out, _ := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out))
}

func (s *stage) up() string { return docker("exec", s.key+"-app-1", "/app", "cat", "/version") }

func (s *stage) isUp(what, version string) {
	s.Helper()
	if got := s.up(); got != version {
		s.Errorf("%s: %q is up, want %q", what, got, version)
	}
}

func (s *stage) turnOn() {
	s.Helper()
	s.must(s.d.FollowOn(context.Background(), s.key, s.f.AppsFile, func(context.Context, string) (string, string, error) { return "", "", nil }))
}

func (s *stage) round() { s.f.Round(context.Background()) }

func TestNothingGoesUpUntilSomebodyTurnsItOn(t *testing.T) {
	s := newStage(t)
	s.merge("v1", green)
	s.must(s.d.Deploy(context.Background(), s.key, s.f.AppsFile))
	b, err := os.ReadFile(filepath.Join(s.d.Root, "state", s.key+".json"))
	s.must(err)
	if strings.Contains(string(b), "follow") {
		t.Fatalf("state = %s", b)
	}

	s.merge("v2", green)
	run := func(until func() bool) {
		ctx, cancel := context.WithCancel(context.Background())
		over := make(chan struct{})
		go func() { s.f.Run(ctx, 50*time.Millisecond); close(over) }()
		for limit := time.Now().Add(40 * time.Second); !until() && time.Now().Before(limit); {
			time.Sleep(50 * time.Millisecond)
		}
		cancel()
		<-over
	}
	start := time.Now()
	run(func() bool { return time.Since(start) > 2*time.Second })
	s.isUp("deploy: auto, a green merge and the daemon", "v1")
	if calls := len(s.fake.Calls()); calls != 0 {
		t.Errorf("GitHub was asked %d times", calls)
	}

	s.turnOn()
	run(func() bool { return strings.Contains(s.log.text(), "versao no ar") })
	s.isUp("after follow", "v2")
}

func TestVersionThatBreaksIsTriedOnce(t *testing.T) {
	s := newStage(t)
	s.merge("v1", green)
	s.must(s.d.Deploy(context.Background(), s.key, s.f.AppsFile))
	s.turnOn()
	s.merge("broken", green)
	s.round()
	s.isUp("after a broken version", "v1")
	tries := strings.Count(s.log.text(), "voltou") + strings.Count(s.log.text(), "Voltou")
	built := strings.Count(s.log.text(), "construindo")
	s.round()
	s.f.waits, s.f.said = nil, nil // what a restart forgets
	s.round()
	if again := strings.Count(s.log.text(), "construindo"); tries != 1 || again != built {
		t.Errorf("went back %d times, built %d times and then %d", tries, built, again)
	}

	s.merge("v3", []check{{name: "ci", status: "in_progress"}})
	s.round()
	s.isUp("with the CI running", "v1")
	s.checks[s.main[s.repo]] = green
	s.open()
	s.round()
	s.isUp("another commit", "v3")
}

func TestSecondMergeDuringTheBuildWins(t *testing.T) {
	s := newStage(t)
	s.merge("v1", green)
	s.must(s.d.Deploy(context.Background(), s.key, s.f.AppsFile))
	s.turnOn()
	s.merge("v2", green)
	out := s.d.Out
	s.d.Out = writerThat(func(line string) {
		if strings.Contains(line, "construindo") && s.git("log", "--format=%s", "-1") != "" && s.up() == "v1" && !strings.Contains(s.git("show", "HEAD:version"), "v3") {
			s.merge("v3", []check{{name: "ci", status: "queued"}})
		}
		_, _ = io.WriteString(out, line)
	})
	s.round()
	s.isUp("v2 was built, but is not the main anymore", "v1")
	s.round()
	s.isUp("v3 has not passed yet", "v1")
	s.checks[s.main[s.repo]] = green
	s.open()
	s.round()
	s.isUp("the last one", "v3")
}

type writerThat func(string)

func (f writerThat) Write(p []byte) (int, error) { f(string(p)); return len(p), nil }

// The daemon only leaves when the previous version is back.
func TestStoppingInTheMiddleOfASwap(t *testing.T) {
	s := newStage(t)
	s.merge("v1", green)
	s.must(s.d.Deploy(context.Background(), s.key, s.f.AppsFile))
	s.turnOn()
	compose, err := os.ReadFile(filepath.Join(s.origin, "compose.yaml"))
	s.must(err)
	s.write("compose.yaml", strings.Replace(string(compose), "retries: 2", "retries: 1000", 1))
	s.merge("broken", green)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for limit := time.Now().Add(40 * time.Second); s.up() != "broken" && time.Now().Before(limit); {
			time.Sleep(50 * time.Millisecond)
		}
		cancel()
	}()
	s.f.Run(ctx, time.Hour)
	s.isUp("after the daemon left", "v1")
	on, err := s.d.Following()
	s.must(err)
	if len(on) != 1 || on[0].GaveUp(s.main[s.repo], deploy.ListID(s.f.AppsFile)) {
		t.Errorf("following = %+v", on)
	}
	if halfway, err := s.d.Interrupted(); err != nil || len(halfway) > 0 {
		t.Errorf("halfway = %v, %v", halfway, err)
	}
}

// The daemon tells of a version that falls, leaves alone one that is the same,
// and closes the issue with the one that goes up.
func TestIssueFromTheFirstFailureToTheFix(t *testing.T) {
	s := newStage(t)
	s.f.Repo, s.f.Path = lists, "apps.yml"
	content, err := os.ReadFile(s.f.AppsFile)
	s.must(err)
	s.main[lists], s.checks[commit("1")] = commit("1"), green
	s.files["repos/"+lists+"/contents/apps.yml?ref="+commit("1")] = string(content)
	i := &issues{round: &round{hub: s.hub, m: &machine{}}, repo: `{"private":true}`}
	writes := func(what, version string, want ...string) {
		t.Helper()
		i.answers()
		s.round()
		if got := i.done(); !slices.Equal(got, want) {
			t.Errorf("%s: wrote %q, want %q", what, got, want)
		}
		s.isUp(what, version)
	}
	containers := func() string {
		return docker("ps", "--all", "--no-trunc", "--filter", "label=com.docker.compose.project="+s.key, "--format", "{{.ID}}")
	}

	s.merge("v1", green)
	s.must(s.d.Deploy(context.Background(), s.key, s.f.AppsFile))
	s.turnOn()
	first := s.main[s.repo]
	writes("nothing new", "v1")
	fell := s.merge("broken", green)
	writes("a version that falls", "v1", "open")
	body := i.open[0]["body"].(string)
	if !strings.Contains(body, fell) || !strings.Contains(body, first) || !strings.Contains(body, "o service app nao ficou saudavel") || strings.Contains(body, "Voltou") {
		t.Errorf("issue:\n%s", body)
	}

	before := containers()
	s.write("notes.md", "text")
	s.merge("broken", green)
	writes("a text over it", "v1")
	s.f.waits, s.f.said = nil, nil // what a restart forgets
	writes("and after a restart", "v1")
	if after := containers(); after != before || !strings.Contains(s.log.text(), "e a mesma versao que falhou em "+fell[:12]) {
		t.Errorf("containers went from %q to %q", before, after)
	}

	// A build that prints a value, and something else that is nobody's business.
	dockerfile, err := os.ReadFile(filepath.Join(s.origin, "Dockerfile"))
	s.must(err)
	s.write("Dockerfile", string(dockerfile)+`RUN ["/app", "cat", "/`+marked+`-secret-of-the-build"]`+"\n")
	unbuilt := s.merge("v2", green)
	writes("a version that is not built", "v1", "comment 10")
	if c := i.comments[0]; !strings.Contains(c, unbuilt) || !strings.Contains(c, "nao foi construida") || strings.Contains(c, "of-the-build") || strings.Contains(c, "***") {
		t.Errorf("comment:\n%s", c)
	}

	s.write("Dockerfile", string(dockerfile))
	fixed := s.merge("v3", green)
	writes("the fix", "v3", "comment 10", "close 10")
	if c := i.comments[1]; !strings.Contains(c, fixed) {
		t.Errorf("comment:\n%s", c)
	}
	writes("nothing new again", "v3")
}
