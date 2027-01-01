package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab/internal/tooltest"
)

func (w *world) deployCommit(commit string) error {
	return w.d.DeployCommit(context.Background(), w.key, w.appsFile, commit)
}

func (w *world) follow() error {
	return w.d.FollowOn(context.Background(), w.key, w.appsFile, func(context.Context, string) (string, string, error) {
		return w.git("rev-parse", "HEAD"), "com CI verde", nil
	})
}

func TestNothingIsTurnedOnByItself(t *testing.T) {
	w := newWorld(t)
	w.first()
	b, err := os.ReadFile(filepath.Join(w.d.stateDir(), w.key+".json"))
	w.must(err)
	if strings.Contains(string(b), `"follow"`) {
		t.Fatalf("the state of a new app already has it: %s", b)
	}
	v2 := w.commit(map[string]string{"version": "v2"})
	if err := w.deployCommit(v2); !errors.Is(err, ErrNotFollowed) {
		t.Errorf("err = %v", err)
	}
	w.list(", deploy: auto")
	w.must(w.d.Note(w.key, v2, "x"))
	if err := w.deployCommit(v2); !errors.Is(err, ErrNotFollowed) {
		t.Errorf("err = %v", err)
	}
	if on, err := w.d.Following(); err != nil || len(on) != 0 {
		t.Errorf("on = %+v, %v", on, err)
	}
	w.equal("version", w.cat("app", "/version"), "v1")
}

func TestTurningItOnAndOff(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.compose(""), "conf/text": "one"})
	w.fails(w.follow(), "nunca subiu nesta maquina")
	w.must(w.deploy())
	w.list(", deploy: manual")
	w.fails(w.follow(), "deploy: manual")
	w.list("")
	v1 := w.state().current().Commit
	v2 := w.commit(map[string]string{"version": "v2"})
	w.must(w.follow())
	out := w.out.String()
	for _, part := range []string{"no ar: " + short(v1), "viria agora: " + short(v2) + ", com CI verde", "homelab rollback " + w.key + " volta para " + short(v1), "homelab follow " + w.key + " --off", "ligado"} {
		if !strings.Contains(out, part) {
			t.Errorf("no %q in\n%s", part, out)
		}
	}
	w.equal("version after follow", w.cat("app", "/version"), "v1")

	w.must(w.deployCommit(v2))
	w.equal("version", w.cat("app", "/version"), "v2")
	w.must(w.rollback())
	w.fails(w.deployCommit(v2), "homelab resume")
	w.fails(w.follow(), "homelab resume "+w.key)
	w.must(w.d.FollowOff(w.key))
	w.must(w.d.Resume(w.key))
	if on, _ := w.d.Following(); len(on) != 0 {
		t.Error("resume turned it on")
	}
	if err := w.deployCommit(v2); !errors.Is(err, ErrNotFollowed) {
		t.Errorf("err = %v", err)
	}
	w.must(w.follow())
	w.list(", deploy: manual")
	if err := w.deployCommit(v2); !errors.Is(err, ErrNotFollowed) {
		t.Errorf("err = %v", err)
	}
	w.equal("version at the end", w.cat("app", "/version"), "v1")

	w.out.Reset()
	w.must(w.d.Note(w.key, v2, "o CI falhou:\n  lint"))
	w.must(w.d.ListFollowed(w.appsFile))
	if out := w.out.String(); !strings.HasPrefix(out, w.key+": ligado, no ar "+short(v1)+", ultima tentativa "+short(v2)) || !strings.HasSuffix(out, "o CI falhou: lint\n") {
		t.Errorf("list:\n%s", out)
	}
}

// settingsThat runs something in the middle of a deploy, after the commit was
// brought and before it is built.
type settingsThat func()

func (f settingsThat) Fetch(context.Context, string, []string) (map[string]string, error) {
	f()
	return map[string]string{"MODE": "x"}, nil
}

func TestOnlyTheCommitThatPassedGoesUp(t *testing.T) {
	w := newWorld(t)
	w.d.Config = settingsThat(func() {})
	v1 := w.commit(map[string]string{"compose.yaml": w.with("config: [MODE]", "MODE"), "conf/text": "one"})
	w.must(w.deploy())
	w.must(w.follow())
	v2 := w.commit(map[string]string{"version": "v2"})
	v3 := w.commit(map[string]string{"version": "v3"})
	if err := w.deployCommit(v2); !errors.Is(err, ErrMoved) {
		t.Errorf("err = %v", err)
	}
	var v4 string
	w.d.Config = settingsThat(func() { v4 = w.commit(map[string]string{"version": "v4"}) })
	id := w.id("app")
	if err := w.deployCommit(v3); !errors.Is(err, ErrMoved) {
		t.Errorf("err = %v", err)
	}
	w.equal("container", w.id("app"), id)
	if s := w.state(); s.current().Commit != v1 || s.Failure != nil || s.Swap != nil || len(w.images()) != 1 {
		t.Errorf("state = %+v, images = %v", s, w.images())
	}
	w.d.Config = settingsThat(func() {})
	w.must(w.deployCommit(v4))
	w.equal("version", w.cat("app", "/version"), "v4")
}

func TestWhichFailuresAreFinal(t *testing.T) {
	w := newWorld(t)
	fake := w.bitwarden()
	fake.HasSecrets(w.secret("A", "a"))
	good := map[string]string{"compose.yaml": w.with("secrets: [A]", "A"), "conf/text": "one", "version": "v1", "Dockerfile": dockerfile}
	w.commit(good)
	w.must(w.deploy())
	w.must(w.follow())
	for _, c := range []struct {
		name   string
		files  map[string]string
		reason string
	}{
		{"registration", map[string]string{"compose.yaml": strings.Replace(good["compose.yaml"], "title: Demo", "title: 3", 1)}, "nao passou na conferencia"},
		{"value", map[string]string{"compose.yaml": strings.ReplaceAll(good["compose.yaml"], "[A]", "[B]")}, "faltam segredos"},
		{"mount", map[string]string{"compose.yaml": strings.Replace(good["compose.yaml"], "./conf", "./gone", 1)}, "gone nao esta no commit"},
		{"build", map[string]string{"Dockerfile": "FROM scratch\nCOPY missing /missing\n"}, "nao foi construida"},
		{"health", map[string]string{"version": "broken"}, "o service app nao ficou saudavel"},
	} {
		files := maps.Clone(good)
		maps.Copy(files, c.files)
		commit := w.commit(files)
		err := w.deployCommit(commit)
		var final *Final
		if !errors.As(err, &final) {
			t.Errorf("%s: not final: %v", c.name, err)
		}
		on, err := w.d.Following()
		w.must(err)
		if len(on) != 1 || !on[0].GaveUp(commit, ListID(w.appsFile)) || !strings.Contains(on[0].Failure.Reason, c.reason) {
			t.Errorf("%s: %+v", c.name, on[0].Failure)
		}
		if on[0].GaveUp(commit, "another list") || on[0].GaveUp("another commit", ListID(w.appsFile)) {
			t.Errorf("%s: another list or commit is given up too", c.name)
		}
	}

	good["version"] = "v2"
	next := w.commit(good)
	origin := w.d.GitBase
	for name, out := range map[string]func(){
		"bws": func() { fake.Answers(tooltest.Answer{Stderr: "Error: no network", Exit: 1}) },
		"git": func() { w.d.GitBase = "/nowhere" },
	} {
		out()
		err := w.deployCommit(next)
		var final *Final
		if err == nil || errors.As(err, &final) {
			t.Errorf("%s: %v", name, err)
		}
		if on, _ := w.d.Following(); on[0].GaveUp(next, ListID(w.appsFile)) {
			t.Errorf("%s: gave up", name)
		}
		fake.HasSecrets(w.secret("A", "a"))
		w.d.GitBase = origin
	}
	w.must(w.deployCommit(next))
	if s := w.state(); s.Failure != nil {
		t.Errorf("failure = %+v", s.Failure)
	}
}

// A refusal that left a state behind would make the next deploy take over an
// app that somebody runs by hand.
func TestRefusedFirstDeployLeavesNoState(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": strings.Replace(w.compose(""), "title: Demo", "title: 3", 1), "conf/text": "one"})
	w.fails(w.deploy(), "nao passou na conferencia")
	w.fails(w.d.Note(w.key, "x", "y"), "nunca subiu")
	docker("volume", "create", "--label", projectLabel+"="+w.key, w.key+"_data")
	w.commit(map[string]string{"compose.yaml": w.compose("")})
	w.fails(w.deploy(), "ja existe container ou volume")
}

func TestStoppedDeployIsNotGivenUp(t *testing.T) {
	w := newWorld(t)
	w.first()
	w.must(w.follow())
	v2 := w.commit(map[string]string{"compose.yaml": strings.Replace(w.compose(""), "retries: 2", "retries: 1000", 1), "version": "broken"})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for w.state().Swap == nil {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(time.Second)
		cancel()
	}()
	err := w.d.DeployCommit(ctx, w.key, w.appsFile, v2)
	var final *Final
	if w.fails(err, "o comando foi interrompido", "Voltou para a versao"); errors.As(err, &final) {
		t.Errorf("final: %v", err)
	}
	if on, _ := w.d.Following(); on[0].GaveUp(v2, ListID(w.appsFile)) {
		t.Error("gave up")
	}
}

func TestCommitThatTheMachineDoesNotSurvive(t *testing.T) {
	w := newWorld(t)
	w.first()
	w.must(w.follow())
	v2 := w.commit(map[string]string{"version": "v2"})
	interrupt := func() {
		a, err := w.d.openListed(w.key, w.appsFile)
		w.must(err)
		_, err = a.fetch(context.Background(), a.listed.Repo)
		w.must(err)
		w.must(a.begin(Version{Commit: v2}, ""))
		a.close()
	}
	interrupt()
	if halfway, _ := w.d.Interrupted(); len(halfway) != 1 {
		t.Error("nobody knows that it is halfway")
	}
	w.must(w.d.Recover(context.Background(), w.key, w.appsFile))
	w.must(w.d.Recover(context.Background(), w.key, w.appsFile))
	if s := w.state(); s.Swap != nil || s.Failure.Interrupted != 1 || s.Failure.Final {
		t.Errorf("state = %+v, failure = %+v", s, s.Failure)
	}
	interrupt()
	w.fails(w.deployCommit(v2), "interrompida duas vezes")
	if on, _ := w.d.Following(); !on[0].GaveUp(v2, ListID(w.appsFile)) {
		t.Errorf("failure = %+v", on[0].Failure)
	}
	w.equal("version", w.cat("app", "/version"), "v1")
	w.must(w.deploy()) // by hand it is always worth a try
	w.equal("version", w.cat("app", "/version"), "v2")
}

func TestQuietHoldsEveryApp(t *testing.T) {
	d := &Deployer{Root: t.TempDir()}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	quiet := func(want string) {
		t.Helper()
		release, err := d.Quiet()
		if want == "" {
			must(err)
			release()
		} else if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q", err, want)
		}
	}
	quiet("") // before the first app

	must(os.MkdirAll(d.stateDir(), 0o700))
	write := func(name, content string) {
		must(os.WriteFile(filepath.Join(d.stateDir(), name), []byte(content), 0o600))
	}
	write("one.json", `{"versions":[],"current":0}`)
	write("newer.json", `{"format":99,"versions":"something else"}`)
	write(".hosts.lock", "")
	quiet("")

	release, err := d.Quiet()
	must(err)
	var busy *Busy
	for _, key := range []string{"one", "newer"} {
		if _, err := d.open(key); !errors.As(err, &busy) {
			t.Errorf("%s was not held: %v", key, err)
		}
	}
	release()

	deploying, err := lock(filepath.Join(d.stateDir(), "two.lock"), false) // the first deploy of an app
	must(err)
	quiet("two")
	unlock(deploying)
	quiet("")
	write("two.json", `{"versions":[],"swap":{"commit":"x"}}`)
	quiet("troca pela metade")
	a, err := d.open("one") // and nothing stays held by a refusal
	must(err)
	a.close()
}

func TestStateOfANewerHomelabIsNotTouched(t *testing.T) {
	d := &Deployer{Root: t.TempDir(), Out: &strings.Builder{}}
	if err := os.MkdirAll(d.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(d.stateDir(), "demo.json")
	content := `{"format": 2, "versions": {"of": "another type"}, "restoring": "halfway" }` + "\n\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(d.Root, "apps.yml")
	if err := os.WriteFile(list, []byte("domain: example.test\napps:\n  demo: { repo: someone/demo }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for name, run := range map[string]func() error{
		"deploy":        func() error { return d.Deploy(ctx, "demo", list) },
		"deploy commit": func() error { return d.DeployCommit(ctx, "demo", list, "x") },
		"rollback":      func() error { return d.Rollback(ctx, "demo", list) },
		"resume":        func() error { return d.Resume("demo") },
		"restore":       func() error { return d.Restore(ctx, "demo", list, "x", true) },
		"recover":       func() error { return d.Recover(ctx, "demo", list) },
		"note":          func() error { return d.Note("demo", "x", "y") },
		"unfollow":      func() error { return d.Unfollow("demo") },
		"following":     func() error { _, err := d.Following(); return err },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "mais novo que este") {
			t.Errorf("%s: %v", name, err)
		}
		if b, err := os.ReadFile(file); err != nil || string(b) != content {
			t.Fatalf("%s changed the file: %q, %v", name, b, err)
		}
	}
}

func TestStateWithoutTheNumberIsReadAndGetsIt(t *testing.T) {
	d := &Deployer{Root: t.TempDir(), Out: &strings.Builder{}}
	if err := os.MkdirAll(d.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(d.stateDir(), "demo.json")
	if err := os.WriteFile(file, []byte(`{"versions":[{"commit":"x"}],"current":0,"paused":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Resume("demo"); err != nil {
		t.Fatal(err)
	}
	s, _, err := readState(file)
	if err != nil || s.Format != stateFormat || s.Paused || len(s.Versions) != 1 {
		t.Errorf("%+v, %v", s, err)
	}
}

func TestVersionThatFellIsNotTriedAgain(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.compose("") + "x-nothing: 0\n", "conf/text": "one"})
	w.must(w.deploy())
	w.must(w.follow())
	ids := func() string {
		return docker("ps", "--all", "--no-trunc", "--filter", "label="+projectLabel+"="+w.key, "--format", "{{.ID}} {{.CreatedAt}}")
	}
	swaps := func() int { return strings.Count(w.out.String(), ": subindo ") }

	fell := w.commit(map[string]string{"version": "broken"})
	w.fails(w.deployCommit(fell), "Voltou para a versao")
	if f := w.state().Failure; f.Fell == nil || f.Fell.Commit != fell || f.Same || f.ByHand {
		t.Fatalf("failure = %+v", f)
	}
	before, tried, images := ids(), swaps(), len(w.images())
	for _, text := range []string{"one", "two"} {
		same := w.commit(map[string]string{"notes.md": text})
		err := w.deployCommit(same)
		var final *Final
		if w.fails(err, "e a mesma versao que falhou em "+short(fell)); !errors.As(err, &final) {
			t.Errorf("not final: %v", err)
		}
		if f := w.state().Failure; f.Commit != same || !f.Same || f.Fell.Commit != fell {
			t.Errorf("failure = %+v", f)
		}
		if on, _ := w.d.Following(); !on[0].GaveUp(same, ListID(w.appsFile)) {
			t.Error("would be tried again")
		}
	}
	if ids() != before || swaps() != tried || len(w.images()) != images {
		t.Errorf("something changed: %s, %d swaps, images %q", ids(), swaps(), w.images())
	}

	// A commit that is not even built does not make it forget.
	w.commit(map[string]string{"Dockerfile": dockerfile + "COPY missing /missing\n"})
	w.fails(w.deployCommit(w.git("rev-parse", "HEAD")), "nao foi construida")
	w.fails(w.deployCommit(w.commit(map[string]string{"Dockerfile": dockerfile})), "e a mesma versao")

	w.fails(w.deploy(), "Voltou para a versao") // by hand it is always worth a try
	if f := w.state().Failure; swaps() != tried+1 || !f.ByHand || f.Same {
		t.Errorf("%d swaps, failure = %+v", swaps()-tried, f)
	}
	w.list(", deploy: auto") // and so it is with another list
	w.fails(w.deployCommit(w.git("rev-parse", "HEAD")), "Voltou para a versao")

	w.must(w.deployCommit(w.commit(map[string]string{"version": "v2"})))
	if f := w.state().Failure; f != nil {
		t.Errorf("failure = %+v", f)
	}
	// It is only the last failure that counts: this one went up since.
	w.fails(w.deployCommit(w.commit(map[string]string{"version": "broken"})), "Voltou para a versao")
}

func TestSettingThatChangedIsWorthATry(t *testing.T) {
	v := Version{Fingerprint: "x", Config: map[string]string{"A": "1"}}
	fell := &Fell{Fingerprint: "x", Config: map[string]string{"A": "1"}, List: "l"}
	if !fell.is(v, "l") {
		t.Error("the same is not the same")
	}
	other := v
	other.Config = map[string]string{"A": "2"}
	if fell.is(other, "l") || fell.is(v, "m") || (*Fell)(nil).is(v, "l") || (&Fell{}).is(Version{}, "") {
		t.Error("something else is the same")
	}
}

func TestStateFromBeforeTheIssues(t *testing.T) {
	d := &Deployer{Root: t.TempDir(), Out: &strings.Builder{}}
	if err := os.MkdirAll(d.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(d.stateDir(), "demo.json")
	old := `{"format":1,"versions":[{"commit":"x","compose":"compose.yaml","images":{"app":"i"},"override":"o","fingerprint":"f","hosts":{},"deployed_at":"2026-01-01T00:00:00Z"}],"current":0,"paused":false,` +
		`"failure":{"commit":"y","reason":"r","at":"2026-01-02T00:00:00Z","final":true,"list":"l","interrupted":1},"follow":{"on":true,"commit":"y","reason":"s","at":"2026-01-02T00:00:00Z"}}`
	if err := os.WriteFile(file, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	compact := func() string {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := json.Compact(&out, b); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	all, err := d.Reports()
	if err != nil || len(all) != 1 || !all[0].On || all[0].Failure.Fell != nil || all[0].Issue != nil {
		t.Errorf("reports = %+v, %v", all, err)
	}
	for _, issue := range []*Issue{{Number: 1, Commit: "y"}, nil} {
		if err := d.SetIssue("demo", issue); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(compact(), `"issue":{"number":1,"commit":"y"}`); got != (issue != nil) {
			t.Errorf("state = %s", compact())
		}
	}
	if compact() != old {
		t.Errorf("state = %s\nwant    %s", compact(), old)
	}
}
