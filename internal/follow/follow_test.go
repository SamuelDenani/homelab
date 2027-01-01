package follow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab/internal/deploy"
	"homelab/internal/tooltest"
)

func TestMain(m *testing.M) {
	tooltest.Main()
	os.Exit(m.Run())
}

// check is one line of what GitHub says of a commit.
type check struct {
	name, status, conclusion string
	app                      string // empty for a run of Actions, started by the push
}

var green = []check{{name: "ci", status: "completed", conclusion: "success"}}

const (
	statusOf  = "a status" // instead of an app
	inActions = "a check of Actions that no push started"
)

// hub is a GitHub that answers through a fake gh.
type hub struct {
	*testing.T
	fake   *tooltest.Fake
	main   map[string]string  // commit, by repo
	checks map[string][]check // by commit
	files  map[string]string  // by repo, path and commit
	extra  map[string]tooltest.Answer
}

func newHub(t *testing.T) *hub {
	return &hub{T: t, fake: tooltest.New(t, "gh"), main: map[string]string{}, checks: map[string][]check{}, files: map[string]string{}, extra: map[string]tooltest.Answer{}}
}

func (h *hub) client() GitHub {
	return GitHub{Path: h.fake.Dir, Env: []string{"GH_TOKEN=" + marked}, Timeout: 20 * time.Second}
}

const marked = "m4rk3d-token"

// open makes gh answer with what the hub has now.
func (h *hub) open() {
	h.Helper()
	routes := map[string]tooltest.Answer{}
	add := func(path string, body any) {
		b, err := json.Marshal(body)
		if err != nil {
			h.Fatal(err)
		}
		routes[path] = tooltest.Answer{Stdout: string(b)}
	}
	for repo, commit := range h.main {
		add("repos/"+repo+"/git/ref/heads/main", map[string]any{"ref": "refs/heads/main", "object": map[string]any{"type": "commit", "sha": commit}})
		runs, others, statuses := []any{}, []any{}, []any{}
		for _, c := range h.checks[commit] {
			run := map[string]any{"name": c.name, "status": c.status, "conclusion": nil}
			if c.conclusion != "" {
				run["conclusion"] = c.conclusion
			}
			switch c.app {
			case "":
				runs = append(runs, run)
			case statusOf:
				statuses = append(statuses, map[string]any{"context": c.name, "state": c.status})
			case inActions:
				run["app"] = map[string]any{"slug": "github-actions"}
				others = append(others, run)
			default:
				run["app"] = map[string]any{"slug": c.app}
				others = append(others, run)
			}
		}
		add("repos/"+repo+"/actions/runs?event=push&per_page=100&head_sha="+commit, map[string]any{"total_count": len(runs), "workflow_runs": runs})
		add("repos/"+repo+"/commits/"+commit+"/check-runs", map[string]any{"total_count": len(others), "check_runs": others})
		add("repos/"+repo+"/commits/"+commit+"/status", map[string]any{"state": "pending", "statuses": statuses})
	}
	for path, content := range h.files {
		routes[path] = tooltest.Answer{Stdout: content}
	}
	for path, answer := range h.extra {
		routes[path] = answer
	}
	h.fake.Answers(tooltest.Answer{Routes: routes})
}

func (h *hub) down() {
	h.fake.Answers(tooltest.Answer{Stderr: "error connecting with " + marked + " to api.example.test", Exit: 1})
}

func commit(c string) string { return strings.Repeat(c, 40) }

func TestRuleOfTheCI(t *testing.T) {
	h := newHub(t)
	for name, c := range map[string]struct {
		checks []check
		reason string // empty is green
	}{
		"green":                      {green, ""},
		"running":                    {append([]check{{name: "slow", status: "in_progress"}}, green...), "o CI ainda roda: slow"},
		"queued":                     {[]check{{name: "ci", status: "queued"}}, "o CI ainda roda: ci"},
		"red":                        {append([]check{{name: "lint", status: "completed", conclusion: "failure"}, {name: "slow", status: "queued"}}, green...), "o CI falhou: lint"},
		"cancelled":                  {append([]check{{name: "lint", status: "completed", conclusion: "cancelled"}}, green...), "o CI falhou: lint"},
		"timed out":                  {append([]check{{name: "lint", status: "completed", conclusion: "timed_out"}}, green...), "o CI falhou: lint"},
		"no check at all":            {nil, "o commit nao tem nenhum check"},
		"only skipped":               {[]check{{name: "ci", status: "completed", conclusion: "skipped"}, {name: "b", status: "completed", conclusion: "neutral"}}, "nenhum check do commit terminou com sucesso"},
		"skipped and green":          {append([]check{{name: "docs", status: "completed", conclusion: "skipped"}, {name: "b", status: "completed", conclusion: "neutral"}}, green...), ""},
		"another app running":        {append([]check{{name: "scan", status: "in_progress", app: "scanner"}}, green...), "o CI ainda roda: scan"},
		"another app red":            {append([]check{{name: "scan", status: "completed", conclusion: "failure", app: "scanner"}}, green...), "o CI falhou: scan"},
		"only another app":           {[]check{{name: "scan", status: "completed", conclusion: "success", app: "scanner"}}, ""},
		"red status":                 {append([]check{{name: "deploy", status: "failure", app: statusOf}}, green...), "o CI falhou: deploy"},
		"status with an error":       {append([]check{{name: "deploy", status: "error", app: statusOf}}, green...), "o CI falhou: deploy"},
		"pending status":             {append([]check{{name: "deploy", status: "pending", app: statusOf}}, green...), "o CI ainda roda: deploy"},
		"only a green status":        {[]check{{name: "deploy", status: "success", app: statusOf}}, ""},
		"red check of another event": {append([]check{{name: "of the pull request", status: "completed", conclusion: "failure", app: inActions}}, green...), ""},
	} {
		h.main["someone/demo"] = commit("a")
		h.checks[commit("a")] = c.checks
		h.open()
		ci, err := h.client().CI(context.Background(), "someone/demo", commit("a"))
		if err != nil || !strings.HasPrefix(ci.Reason, c.reason) || ci.Green() != (c.reason == "") {
			t.Errorf("%s: %+v, %v", name, ci, err)
		}
	}
}

func TestEveryPageOfTheCICounts(t *testing.T) {
	h := newHub(t)
	h.main["someone/demo"] = commit("a")
	page := func(conclusion string) string {
		return `{"workflow_runs":[{"name":"` + conclusion + `","status":"completed","conclusion":"` + conclusion + `"}]}`
	}
	h.extra["repos/someone/demo/actions/runs"] = tooltest.Answer{Pages: []string{page("success"), page("failure")}}
	h.extra["repos/someone/demo/actions/runs?event=push&per_page=100&head_sha="+commit("a")] = h.extra["repos/someone/demo/actions/runs"]
	h.open()
	if ci, err := h.client().CI(context.Background(), "someone/demo", commit("a")); err != nil || ci.Reason != "o CI falhou: failure" {
		t.Errorf("%+v, %v", ci, err)
	}
}

// What is not understood is never green.
func TestOddAnswersOfGitHub(t *testing.T) {
	h := newHub(t)
	for _, body := range []string{"", "{}", "[]", "null", "<html>", `{"workflow_runs":null,"check_runs":null,"statuses":null}`, `{"workflow_runs":[],"check_runs":[],"statuses":[]} {}`, `{"message":"x"}`} {
		for _, path := range []string{"actions/runs?event=push&per_page=100&head_sha=" + commit("a"), "commits/" + commit("a") + "/check-runs", "commits/" + commit("a") + "/status"} {
			h.main["someone/demo"], h.checks[commit("a")] = commit("a"), green
			h.extra = map[string]tooltest.Answer{"repos/someone/demo/" + path: {Stdout: body}}
			h.open()
			ci, err := h.client().CI(context.Background(), "someone/demo", commit("a"))
			if err == nil {
				t.Errorf("%s with %q: %+v", path, body, ci)
			}
		}
	}
	h.extra = map[string]tooltest.Answer{"repos/someone/demo/git/ref/heads/main": {Stdout: `{"object":{"sha":"--upload-pack=x"}}`}}
	h.open()
	if got, err := h.client().Main(context.Background(), "someone/demo"); err == nil {
		t.Errorf("main = %q", got)
	}
}

// machine stands in for the deploy.
type machine struct {
	apps     []deploy.Followed
	halfway  []string
	result   func(key, commit string) error
	deployed []string
	notes    []string
	off      []string
	recovers int
	recover  error
	issue    *deploy.Issue // of the first app
	quiet    bool          // the first app is not followed
	save     error
	unrouted []string
	routed   []string
	routing  map[string]error
}

// Reports tells of the first app what the deploy would.
func (m *machine) Reports() ([]deploy.Report, error) {
	if len(m.apps) == 0 || m.quiet && m.issue == nil {
		return nil, nil
	}
	a := m.apps[0]
	return []deploy.Report{{Key: a.Key, On: !m.quiet, Commit: a.Commit, Failure: a.Failure, Issue: m.issue}}, nil
}

func (m *machine) Unrouted(context.Context, string) ([]string, error) { return m.unrouted, nil }

func (m *machine) Route(_ context.Context, key, _ string) error {
	m.routed = append(m.routed, key)
	return m.routing[key]
}

func (m *machine) SetIssue(_ string, issue *deploy.Issue) error {
	if m.save != nil {
		return m.save
	}
	m.issue = issue
	return nil
}

func (m *machine) Following() ([]deploy.Followed, error) {
	if m.quiet {
		return nil, nil
	}
	return slices.Clone(m.apps), nil
}
func (m *machine) Interrupted() ([]string, error) { return slices.Clone(m.halfway), nil }
func (m *machine) Recover(_ context.Context, key, _ string) error {
	m.recovers++
	if m.recover == nil {
		m.halfway = slices.DeleteFunc(m.halfway, func(k string) bool { return k == key })
	}
	return m.recover
}
func (m *machine) DeployCommit(_ context.Context, key, _, commit string) error {
	m.deployed = append(m.deployed, key+" "+commit[:1])
	if m.result != nil {
		if err := m.result(key, commit); err != nil {
			return err
		}
	}
	for i := range m.apps {
		if m.apps[i].Key == key {
			m.apps[i].Commit = commit
		}
	}
	return nil
}
func (m *machine) Note(_, commit, reason string) error {
	m.notes = append(m.notes, strings.TrimSpace(commit[:1]+" "+reason))
	return nil
}
func (m *machine) Unfollow(key string) error {
	m.off = append(m.off, key)
	m.apps = slices.DeleteFunc(m.apps, func(a deploy.Followed) bool { return a.Key == key })
	return nil
}

type round struct {
	*hub
	m   *machine
	f   *Follower
	now time.Time
	log bytes.Buffer
}

const head = "domain: example.test\napps:\n"

func newRound(t *testing.T, list string, apps ...deploy.Followed) *round {
	t.Helper()
	r := &round{hub: newHub(t), m: &machine{apps: apps}, now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	r.f = &Follower{Machine: r.m, GitHub: r.client(), AppsFile: filepath.Join(t.TempDir(), "root", "apps.yml"), Now: func() time.Time { return r.now }, Log: slog.New(slog.NewJSONHandler(&r.log, nil))}
	if list != "" {
		if err := os.MkdirAll(filepath.Dir(r.f.AppsFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.f.AppsFile, []byte(head+list), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if strings.Contains(r.log.String(), marked) {
			t.Error("the token is in the log")
		}
		if t.Failed() {
			t.Logf("log:\n%s", &r.log)
		}
	})
	return r
}

// after does the round of so many minutes later.
func (r *round) after(minutes int) {
	r.now = r.now.Add(time.Duration(minutes) * time.Minute)
	r.f.Round(context.Background())
}

func (r *round) went(what string, want ...string) {
	r.Helper()
	if !slices.Equal(r.m.deployed, want) {
		r.Errorf("%s: deployed %q, want %q", what, r.m.deployed, want)
	}
	r.m.deployed = nil
}

const demo = "  demo: { repo: someone/demo }\n"

func demoAt(c string) deploy.Followed { return deploy.Followed{Key: "demo", Commit: commit(c)} }

func TestRound(t *testing.T) {
	r := newRound(t, demo, demoAt("a"))
	r.main["someone/demo"] = commit("a")
	r.open()
	r.after(0)
	r.went("nothing new")
	if calls := len(r.fake.Calls()); calls != 1 {
		t.Errorf("gh ran %d times for nothing new", calls)
	}

	r.main["someone/demo"], r.checks[commit("b")] = commit("b"), []check{{name: "ci", status: "in_progress"}}
	r.open()
	r.after(2)
	r.went("running")
	r.checks[commit("b")] = []check{{name: "ci", status: "completed", conclusion: "failure"}}
	r.open()
	r.after(2)
	r.went("red")
	r.after(2)
	if n := strings.Count(r.log.String(), "o CI falhou: ci"); n != 1 {
		t.Errorf("the same was logged %d times", n)
	}
	// Somebody ran it again.
	r.checks[commit("b")] = green
	r.open()
	r.after(2)
	r.went("green", "demo b")
	r.after(2)
	r.went("already up")
	if want := []string{"b o CI ainda roda: ci", "b o CI falhou: ci"}; !slices.Equal(r.m.notes[1:3], want) {
		t.Errorf("notes = %q", r.m.notes)
	}
}

func TestGitHubOut(t *testing.T) {
	r := newRound(t, demo, demoAt("a"))
	r.main["someone/demo"], r.checks[commit("b")] = commit("b"), green
	r.down()
	var tries []int
	before := 0
	for minute := 0; minute <= 130; minute += 2 {
		r.after(min(minute, 2))
		if n := len(r.fake.Calls()); n > before {
			tries, before = append(tries, minute), n
		}
	}
	if want := []int{0, 2, 6, 14, 30, 60, 90, 120}; !slices.Equal(tries, want) {
		t.Errorf("tries at minutes %v, want %v", tries, want)
	}
	r.went("nothing")
	r.open()
	r.after(30)
	r.went("back", "demo b")
}

func TestFailuresOfTheDeploy(t *testing.T) {
	for name, c := range map[string]struct {
		err   error
		tries []int // minutes, up to 10
	}{
		"passing":      {errors.New("o bws nao leu"), []int{0, 2, 6}},
		"busy":         {&deploy.Busy{Key: "demo"}, []int{0, 2, 4, 6, 8, 10}},
		"main moved":   {deploy.ErrMoved, []int{0, 2, 4, 6, 8, 10}},
		"turned off":   {deploy.ErrNotFollowed, []int{0, 2, 4, 6, 8, 10}},
		"final, twice": {fmt.Errorf("x: %w", &deploy.Final{Err: errors.New("nao foi construida")}), []int{0}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRound(t, demo, demoAt("a"))
			r.main["someone/demo"], r.checks[commit("b")] = commit("b"), green
			r.open()
			r.m.result = func(key, commit string) error {
				var final *deploy.Final
				if errors.As(c.err, &final) { // as the deploy does
					r.m.apps[0].Failure = &deploy.Failure{Commit: commit, Reason: "x", Final: true, List: deploy.ListID(r.f.AppsFile)}
				}
				return c.err
			}
			var tries []int
			for minute := 0; minute <= 10; minute += 2 {
				r.after(min(minute, 2))
				if len(r.m.deployed) > 0 {
					tries = append(tries, minute)
				}
				r.m.deployed = nil
			}
			if !slices.Equal(tries, c.tries) {
				t.Errorf("tries at minutes %v, want %v", tries, c.tries)
			}
		})
	}
}

func TestWhatFailedForGood(t *testing.T) {
	broken := demoAt("a")
	r := newRound(t, demo, broken)
	r.m.apps[0].Failure = &deploy.Failure{Commit: commit("b"), Reason: "nao foi construida", Final: true, List: deploy.ListID(r.f.AppsFile)}
	r.main["someone/demo"], r.checks[commit("b")], r.checks[commit("c")] = commit("b"), green, green
	r.open()
	r.after(0) // a daemon that just started knows only what the state says
	r.went("the same commit")
	if calls := len(r.fake.Calls()); calls != 1 {
		t.Errorf("gh ran %d times", calls)
	}

	r.main["someone/demo"] = commit("c")
	r.open()
	r.after(2)
	r.went("another commit", "demo c")

	r.m.apps[0] = broken
	r.m.apps[0].Failure = &deploy.Failure{Commit: commit("c"), Final: true, List: deploy.ListID(r.f.AppsFile)}
	if err := os.WriteFile(r.f.AppsFile, []byte(head+demo+"  other: { repo: someone/other }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.after(2)
	r.went("another list", "demo c")

	r.m.apps[0] = broken
	r.m.apps[0].Failure = &deploy.Failure{Commit: commit("c"), Reason: "o comando foi interrompido", List: deploy.ListID(r.f.AppsFile)}
	r.after(2)
	r.went("one that was only stopped", "demo c")
}

func TestAppsThatStayAsTheyAre(t *testing.T) {
	paused := deploy.Followed{Key: "paused", Commit: commit("a"), Paused: true}
	r := newRound(t, "  paused: { repo: someone/demo }\n  manual: { repo: someone/demo, deploy: manual }\n",
		paused, deploy.Followed{Key: "manual", Commit: commit("a")}, deploy.Followed{Key: "gone", Commit: commit("a")})
	r.main["someone/demo"], r.checks[commit("b")] = commit("b"), green
	r.open()
	r.after(0)
	r.after(2)
	r.went("none")
	if !slices.Equal(r.m.off, []string{"gone"}) || strings.Count(r.log.String(), "o app saiu da lista") != 1 {
		t.Errorf("turned off = %q", r.m.off)
	}
}

func TestInterruptedSwapIsFinishedEvenWithGitHubOut(t *testing.T) {
	r := newRound(t, demo, demoAt("a"))
	r.m.halfway = []string{"demo"}
	r.down()
	r.after(0)
	if r.m.recovers != 1 {
		t.Errorf("recovered %d times", r.m.recovers)
	}
}

// An app that nobody follows would stay down until somebody ran a command.
func TestInterruptedSwapOfAnAppThatIsNotFollowed(t *testing.T) {
	r := newRound(t, demo)
	r.main["someone/demo"], r.checks[commit("b")] = commit("b"), green
	r.open()
	r.m.halfway, r.m.recover = []string{"demo", "gone"}, errors.New("bws is out")
	r.after(0)
	r.after(1) // too soon
	r.m.recover = nil
	r.after(2)
	r.after(2)
	r.went("a new version of what is not followed")
	if r.m.recovers != 2 || !slices.Equal(r.m.halfway, []string{"gone"}) {
		t.Errorf("tried %d times, left %q", r.m.recovers, r.m.halfway)
	}
	if n := strings.Count(r.log.String(), "nao esta na lista"); n != 1 {
		t.Errorf("said %d times that an app left the list", n)
	}
}

func TestListFromARepo(t *testing.T) {
	r := newRound(t, demo, demoAt("a"))
	r.f.Repo, r.f.Path = "someone/lists", "machines/apps.yml"
	r.main["someone/demo"], r.checks[commit("b")] = commit("b"), green
	put := func(c, list string, checks []check) {
		r.main["someone/lists"], r.checks[commit(c)] = commit(c), checks
		r.files["repos/someone/lists/contents/machines/apps.yml?ref="+commit(c)] = list
		r.open()
	}
	content := func() string {
		b, err := os.ReadFile(r.f.AppsFile)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	manual := head + "  demo: { repo: someone/demo, deploy: manual }\n"

	put("1", manual, []check{{name: "ci", status: "completed", conclusion: "failure"}})
	r.after(0)
	r.went("red list, so the one that is here counts", "demo b")
	r.main["someone/demo"], r.checks[commit("c")] = commit("c"), green
	put("2", "apps: [", green)
	r.after(2)
	r.went("broken list, so the one that is here counts", "demo c")
	if content() != head+demo || !strings.Contains(r.log.String(), "a lista tem erro") {
		t.Errorf("list = %q", content())
	}

	r.main["someone/demo"], r.checks[commit("d")] = commit("d"), green
	put("3", manual, green)
	r.after(2)
	r.went("the new list says manual")
	old, err := os.ReadFile(r.f.AppsFile + ".old")
	if content() != manual || err != nil || string(old) != head+demo {
		t.Errorf("list = %q, old = %q, %v", content(), old, err)
	}
	before := len(r.fake.Calls())
	r.after(2)
	if calls := len(r.fake.Calls()) - before; calls != 1 {
		t.Errorf("gh ran %d times for the same list", calls)
	}

	// The list out does not stop the apps, and is not asked for every time.
	r.extra["repos/someone/lists/git/ref/heads/main"] = tooltest.Answer{Stderr: "gh: Bad gateway (HTTP 502)", Exit: 1}
	put("4", head+demo, green)
	r.after(2)
	r.after(2)
	before = len(r.fake.Calls())
	r.after(2)
	if calls := len(r.fake.Calls()) - before; calls != 0 {
		t.Errorf("gh ran %d times while it should wait", calls)
	}
}

func TestFirstListOfAMachine(t *testing.T) {
	r := newRound(t, "", demoAt("a"))
	r.f.Repo, r.f.Path = "someone/lists", "apps.yml"
	r.main["someone/lists"], r.checks[commit("1")] = commit("1"), green
	r.main["someone/demo"], r.checks[commit("b")] = commit("b"), green
	r.files["repos/someone/lists/contents/apps.yml?ref="+commit("1")] = head + demo
	r.open()
	r.after(0)
	r.went("with the new list", "demo b")
}

func TestPanicDoesNotEndTheDaemon(t *testing.T) {
	r := newRound(t, demo, demoAt("a"))
	r.main["someone/demo"], r.checks[commit("b")] = commit("b"), green
	r.open()
	ctx, cancel := context.WithCancel(context.Background())
	tries := 0
	r.m.result = func(string, string) error {
		if tries++; tries == 2 {
			cancel()
			return nil
		}
		panic("boom")
	}
	r.f.Run(ctx, time.Millisecond)
	if tries != 2 || !strings.Contains(r.log.String(), "boom") {
		t.Errorf("%d tries", tries)
	}
}

// The address of an app has a wait of its own, and is looked at whether or not
// the app is followed, or the list comes from anywhere.
func TestAddressesThatAreNotRight(t *testing.T) {
	r := newRound(t, "  demo: { repo: someone/demo }\n")
	routed := func(what string, want ...string) {
		t.Helper()
		if !slices.Equal(r.m.routed, want) {
			t.Errorf("%s: %q, want %q", what, r.m.routed, want)
		}
		r.m.routed = nil
	}
	r.after(0)
	routed("nothing wrong")
	r.m.unrouted = []string{"demo", "gone"}
	r.m.routing = map[string]error{"demo": errors.New("o nome nao existe"), "gone": &deploy.Busy{Key: "gone"}}
	r.after(2)
	routed("the first time", "demo", "gone")
	r.after(2)
	routed("two minutes later", "demo", "gone")
	r.after(2)
	routed("waiting", "gone")
	r.after(2)
	routed("four minutes later", "demo", "gone")
	if said := strings.Count(r.log.String(), "o endereco dele nao"); said != 1 {
		t.Errorf("said %d times:\n%s", said, &r.log)
	}
	if strings.Contains(r.log.String(), routeOf) {
		t.Error("the log has a key that is not one of an app")
	}
	r.m.unrouted = nil // a deploy by hand fixed it
	r.after(2)
	routed("nothing wrong again")
	r.m.unrouted = []string{"demo"}
	r.after(2)
	routed("wrong once more", "demo")
}
