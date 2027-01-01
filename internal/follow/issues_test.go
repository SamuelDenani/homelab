package follow

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"homelab/internal/deploy"
	"homelab/internal/tooltest"
)

const lists = "someone/lists"

// issues is the part of GitHub that is written to. The fake gh only answers, so
// what each round wrote is done here after it.
type issues struct {
	*round
	repo     string // what GitHub says of the repo of the list
	open     []map[string]any
	comments []string
	titles   []string // of each one that was made
	closed   int
	seen     int // calls already done here
}

func newIssues(t *testing.T) *issues {
	i := &issues{round: newRound(t, demo, demoAt("a")), repo: `{"private":true}`}
	i.f.Repo, i.f.Path = lists, "apps.yml"
	i.main["someone/demo"], i.main[lists], i.checks[commit("1")] = commit("a"), commit("1"), green
	i.files["repos/"+lists+"/contents/apps.yml?ref="+commit("1")] = head + demo
	i.m.result = func(_, c string) error {
		if i.m.apps[0].Failure = nil; c == commit("f") || c == commit("e") {
			i.fails(c, "o service app nao ficou saudavel")
			return &deploy.Final{Err: errors.New("x")}
		}
		return nil
	}
	return i
}

func (i *issues) fails(c, reason string) *deploy.Failure {
	f := &deploy.Failure{Commit: c, Reason: reason, Final: true, List: deploy.ListID(i.f.AppsFile)}
	i.m.apps[0].Failure = f
	return f
}

func (i *issues) answers() {
	i.Helper()
	list, err := json.Marshal(append([]map[string]any{{"number": 3, "title": "Homelab: deploy de demo falhou", "body": "", "pull_request": map[string]any{}}}, i.open...))
	if err != nil {
		i.Fatal(err)
	}
	at := "repos/" + lists
	i.extra[at] = tooltest.Answer{Stdout: i.repo}
	i.extra[at+"/issues?state=open&per_page=100"] = tooltest.Answer{Stdout: string(list)}
	i.extra[at+"/issues"] = tooltest.Answer{Stdout: fmt.Sprintf(`{"number":%d}`, 10+len(i.titles))}
	for n := range 5 {
		i.extra[fmt.Sprintf("%s/issues/%d", at, 10+n)] = tooltest.Answer{Stdout: `{}`}
		i.extra[fmt.Sprintf("%s/issues/%d/comments", at, 10+n)] = tooltest.Answer{Stdout: `{}`}
	}
	i.round.open()
}

// done does what gh was asked to write, and gives each write in short.
func (i *issues) done() (writes []string) {
	i.Helper()
	calls := i.fake.Calls()
	for _, c := range calls[i.seen:] {
		method, path, fields := c.Args[2], "", map[string]string{}
		for n, arg := range c.Args {
			if strings.HasPrefix(arg, "repos/") {
				path = strings.TrimPrefix(arg, "repos/"+lists+"/issues")
			}
			if arg == "--raw-field" {
				name, value, _ := strings.Cut(c.Args[n+1], "=")
				fields[name] = value
			}
		}
		if text := fields["title"] + fields["body"]; strings.Contains(text, marked) {
			i.Errorf("the token was written: %s", text)
		}
		var number int
		_, _ = fmt.Sscanf(path, "/%d", &number)
		switch {
		case method == "GET":
			continue
		case path == "":
			i.open = append(i.open, map[string]any{"number": 10 + len(i.titles), "title": fields["title"], "body": fields["body"]})
			i.titles = append(i.titles, fields["title"])
			writes = append(writes, "open")
		case strings.HasSuffix(path, "/comments"):
			i.comments = append(i.comments, fields["body"])
			writes = append(writes, fmt.Sprintf("comment %d", number))
		case method == "PATCH" && fields["state"] == "closed":
			i.open = slices.DeleteFunc(i.open, func(o map[string]any) bool { return o["number"] == number })
			writes = append(writes, fmt.Sprintf("close %d", number))
		default:
			i.Errorf("unexpected write: %q", c.Args)
		}
	}
	i.seen = len(calls)
	return writes
}

func (i *issues) tells(what string, want ...string) {
	i.Helper()
	i.answers()
	i.after(2)
	if got := i.done(); !slices.Equal(got, want) {
		i.Errorf("%s: wrote %q, want %q", what, got, want)
	}
}

func (i *issues) merge(c string) {
	i.main["someone/demo"], i.checks[commit(c)] = commit(c), green
}

func TestIssueOfAVersionThatDoesNotGoUp(t *testing.T) {
	i := newIssues(t)
	i.tells("nothing wrong")
	i.merge("f")
	i.tells("failed", "open")
	if i.titles[0] != "Homelab: deploy de demo falhou" {
		t.Errorf("title = %q", i.titles[0])
	}
	body := i.open[0]["body"].(string)
	for _, part := range []string{commit("f"), commit("a"), "`o service app nao ficou saudavel`", "`homelab deploy demo`"} {
		if !strings.Contains(body, part) {
			t.Errorf("the issue does not say %q:\n%s", part, body)
		}
	}
	i.tells("the same commit")
	i.f.waits, i.f.said, i.f.unsaved = nil, nil, nil
	i.tells("the same commit, after a restart")
	i.merge("e")
	i.tells("another commit", "comment 10")
	if !strings.Contains(i.comments[0], commit("e")) {
		t.Errorf("comment = %q", i.comments[0])
	}
	i.merge("b")
	i.tells("good", "comment 10", "close 10")
	if last := i.comments[1]; !strings.Contains(last, commit("b")) || i.m.issue != nil {
		t.Errorf("comment = %q, issue = %+v", last, i.m.issue)
	}
	i.tells("still good")
	i.merge("f")
	i.tells("failed again", "open")
}

func TestIssueFollowsWhatWasDoneByHand(t *testing.T) {
	i := newIssues(t)
	i.merge("f")
	i.tells("failed", "open")
	i.fails(commit("f"), "x").ByHand = true
	i.tells("failed by hand too")
	i.m.apps[0].Commit, i.m.apps[0].Failure = commit("f"), nil
	i.tells("the same commit went up by hand", "comment 10", "close 10")

	i.fails(commit("e"), "x").ByHand = true
	i.m.apps[0].Commit = commit("a")
	i.merge("e")
	i.tells("failed only by hand")

	// Turned off with an issue open: nothing is added, but it still gets closed.
	i.m.issue = &deploy.Issue{Number: 11, Commit: commit("f")}
	i.open = []map[string]any{{"number": 11, "title": "Homelab: deploy de demo falhou", "body": ""}}
	i.fails(commit("e"), "x")
	i.m.quiet = true
	i.tells("not followed")
	i.m.apps[0].Failure = nil
	i.tells("not followed, and up by hand", "comment 11", "close 11")
}

func TestVersionThatFellBeforeAddsNothing(t *testing.T) {
	i := newIssues(t)
	i.merge("f")
	i.tells("failed", "open")
	i.merge("c")
	i.fails(commit("c"), "e a mesma versao").Same = true
	i.tells("the same version")
	i.m.issue, i.open = nil, nil
	i.tells("the same version, when the first try never got its issue", "open")
}

func TestWhatIsNotWorthAnIssue(t *testing.T) {
	i := newIssues(t)
	i.merge("b")
	i.checks[commit("b")] = []check{{name: "ci", status: "completed", conclusion: "failure"}}
	i.tells("red CI")
	i.checks[commit("b")] = green
	i.m.result = func(string, string) error { return errors.New("o bws nao leu") }
	i.tells("something passing")
	i.m.apps[0].Failure = &deploy.Failure{Commit: commit("b"), Reason: "a troca foi interrompida"}
	i.tells("cut short")
	i.fails(commit("b"), "x")
	i.m.quiet = true
	i.tells("not followed")
	i.m.quiet, i.f.Repo = false, ""
	i.tells("no repo for the list")
}

// The daemon died after one write and before it kept that.
func TestIssueIsNotMadeTwice(t *testing.T) {
	i := newIssues(t)
	i.merge("f")
	i.tells("failed", "open")
	i.m.issue, i.f.unsaved = nil, nil
	i.tells("the number was lost")
	if i.m.issue == nil || i.m.issue.Number != 10 {
		t.Errorf("issue = %+v", i.m.issue)
	}
	i.m.issue = nil
	i.merge("e")
	i.tells("the number was lost, and another commit failed", "comment 10")

	// While a command has the app, the state cannot be written.
	i.m.save = &deploy.Busy{Key: "demo"}
	i.merge("f")
	i.tells("busy", "comment 10")
	i.tells("still busy")
	i.m.save = nil
	i.tells("free")
	if i.m.issue.Commit != commit("f") {
		t.Errorf("issue = %+v", i.m.issue)
	}
}

func TestIssueThatSomebodyClosed(t *testing.T) {
	i := newIssues(t)
	i.merge("f")
	i.tells("failed", "open")
	i.open = nil
	i.tells("closed by somebody")
	i.merge("e")
	i.tells("another commit", "open")
	i.open = nil
	i.merge("b")
	i.tells("up, with nothing to close")
	if i.m.issue != nil {
		t.Errorf("issue = %+v", i.m.issue)
	}
}

func TestOnlyAPrivateRepoIsWrittenTo(t *testing.T) {
	for _, repo := range []string{`{"private":false}`, `{}`, `{"private":null}`, `{"private":"true"}`, `[]`, `null`, ``, `<html>`} {
		i := newIssues(t)
		i.repo = repo
		i.merge("f")
		i.tells(repo)
		i.m.issue, i.m.apps[0].Failure = &deploy.Issue{Number: 10}, nil
		i.now = i.now.Add(maxWait)
		i.tells(repo + ", to close")
		if n := strings.Count(i.log.String(), "a issue do app nao foi atualizada"); n != 1 {
			t.Errorf("%s: said %d times", repo, n)
		}
	}
}

func TestOddListOfIssues(t *testing.T) {
	for _, list := range []string{``, `{}`, `null`, `[{"title":"x"}]`, `[] {}`, `<html>`} {
		i := newIssues(t)
		i.merge("f")
		i.answers()
		i.extra["repos/"+lists+"/issues?state=open&per_page=100"] = tooltest.Answer{Stdout: list}
		i.round.open()
		i.after(2)
		if got := i.done(); len(got) > 0 {
			t.Errorf("%q: wrote %q", list, got)
		}
	}
}

func TestGitHubOutWhenThereIsSomethingToTell(t *testing.T) {
	i := newIssues(t)
	i.merge("f")
	i.answers()
	out := tooltest.Answer{Stderr: "gh: Bad gateway for " + marked + " (HTTP 502)", Exit: 1}
	i.extra["repos/"+lists] = out
	i.round.open()
	i.after(2)
	i.went("the deploy is not held", "demo f")
	i.after(2)
	before := len(i.fake.Calls())
	i.after(2) // of the issue, nothing is asked while it waits
	for _, c := range i.fake.Calls()[before:] {
		if slices.Contains(c.Args, "repos/"+lists) {
			t.Error("asked again too soon")
		}
	}
	i.merge("b")
	i.round.open()
	i.after(2)
	i.went("and neither is the next one", "demo b")

	i.m.apps[0].Commit = commit("a")
	i.fails(commit("f"), "x")
	i.merge("f")
	i.now = i.now.Add(maxWait)
	i.done()
	i.tells("back", "open")

	// Closing fails after the comment: it is not said again.
	i.m.apps[0].Failure = nil
	i.merge("b")
	i.answers()
	i.extra["repos/"+lists+"/issues/10"] = out
	i.round.open()
	i.after(2)
	i.seen = len(i.fake.Calls()) // the comment went, the close did not
	i.now = i.now.Add(maxWait)
	i.tells("closed later", "close 10")
}

func TestTextOfAnIssue(t *testing.T) {
	r := deploy.Report{Key: "demo", Commit: commit("a"), Failure: &deploy.Failure{Commit: commit("f"), Reason: "a versao nao foi construida, com `x`:\nRUN echo " + marked}}
	if got := text(r); strings.Contains(got, marked) || strings.Contains(got, "RUN") || !strings.Contains(got, "`a versao nao foi construida, com 'x'`") {
		t.Errorf("text = %s", got)
	}
	r.Failure.Reason = strings.Repeat("é", 400)
	if got := text(r); !strings.Contains(got, strings.Repeat("é", 300)+"...`") {
		t.Errorf("text = %s", got)
	}
	r.Halfway = true
	if got := text(r); strings.Contains(got, "No ar continua") || !strings.Contains(got, "pode estar fora do ar") {
		t.Errorf("text = %s", got)
	}
	// What is written is never read from a file, and never has the token.
	h := newHub(t)
	h.extra["repos/"+lists+"/issues"] = tooltest.Answer{Stdout: `{"number":1}`}
	h.open()
	if _, err := h.client().Open(t.Context(), lists, "x", "@"+os.Args[0]+" "+marked); err != nil {
		t.Fatal(err)
	}
	if args := strings.Join(h.fake.Calls()[0].Args, " "); !strings.Contains(args, "--raw-field body=@"+os.Args[0]+" ***") {
		t.Errorf("args = %s", args)
	}
}
