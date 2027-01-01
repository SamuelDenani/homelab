package follow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"homelab/internal/deploy"
)

// issueOf sets the waits of an issue apart from the ones of its app, whose key
// never has a space.
const issueOf = "issue of "

// reports keeps one open issue, in the repo of the list, for each followed app
// whose `main` failed for good, because nobody sees the error of a deploy that
// nobody asked for. Each round compares what the state says with what the issue
// tells, so a round that is missed changes nothing.
func (f *Follower) reports(ctx context.Context) {
	all, err := f.Machine.Reports()
	if err != nil {
		return // the round has said what is wrong with the state
	}
	for _, r := range all {
		key := issueOf + r.Key
		if ctx.Err() != nil || f.waiting(key) {
			continue
		}
		err := f.report(ctx, r)
		var busy *deploy.Busy
		switch {
		case ctx.Err() != nil, errors.As(err, &busy): // the next round keeps what is unsaved
		case err != nil:
			f.later(key)
			f.warn(key, "a issue do app nao foi atualizada, e isso nao muda o que esta no ar", err.Error())
		default:
			delete(f.waits, key)
			delete(f.said, key)
		}
	}
}

var errPublic = errors.New("o repo da lista de apps e publico, e o motivo de uma falha so e escrito em repo privado")

func (f *Follower) report(ctx context.Context, r deploy.Report) error {
	if issue, ok := f.unsaved[r.Key]; ok {
		if err := f.keep(r.Key, issue); err != nil {
			return err
		}
		r.Issue = issue
	}
	failed, up := r.Failure != nil && r.Failure.Final, r.Failure == nil
	switch {
	case up && r.Issue != nil:
	case failed && r.On && r.Issue == nil && !r.Failure.ByHand:
	case failed && r.On && r.Issue != nil && !r.Failure.ByHand && !r.Failure.Same && r.Issue.Commit != r.Failure.Commit:
	default:
		return nil
	}

	private, err := f.GitHub.Private(ctx, f.Repo)
	if err != nil {
		return err
	}
	if !private {
		return errPublic
	}
	open, err := f.GitHub.OpenIssues(ctx, f.Repo)
	if err != nil {
		return err
	}
	title := "Homelab: deploy de " + r.Key + " falhou"
	// By the title too, because the daemon may have died before it kept the
	// number. An issue that somebody closed is not in the list.
	at := slices.IndexFunc(open, func(i Issue) bool { return r.Issue != nil && i.Number == r.Issue.Number })
	if at < 0 {
		at = slices.IndexFunc(open, func(i Issue) bool { return i.Title == title })
	}

	if up {
		if at < 0 {
			return f.keep(r.Key, nil)
		}
		number := open[at].Number
		if !r.Issue.Up || r.Issue.Commit != r.Commit {
			if err := f.GitHub.Comment(ctx, f.Repo, number, "A versao "+r.Commit+" esta no ar."); err != nil {
				return err
			}
			// So that the comment is not repeated if closing fails.
			if err := f.keep(r.Key, &deploy.Issue{Number: number, Commit: r.Commit, Up: true}); err != nil {
				return err
			}
		}
		if err := f.GitHub.Close(ctx, f.Repo, number); err != nil {
			return err
		}
		f.Log.Info("issue fechada", "app", r.Key, "issue", number)
		return f.keep(r.Key, nil)
	}

	number := 0
	switch {
	case at < 0:
		if number, err = f.GitHub.Open(ctx, f.Repo, title, text(r)); err != nil {
			return err
		}
		f.Log.Info("issue aberta", "app", r.Key, "issue", number)
	case r.Issue == nil && strings.Contains(open[at].Body, r.Failure.Commit):
		number = open[at].Number
	default:
		number = open[at].Number
		if err := f.GitHub.Comment(ctx, f.Repo, number, text(r)); err != nil {
			return err
		}
	}
	return f.keep(r.Key, &deploy.Issue{Number: number, Commit: r.Failure.Commit})
}

// keep writes the issue in the state of the app. While a command has the app,
// it cannot, and the next round has to know what was already said.
func (f *Follower) keep(key string, issue *deploy.Issue) error {
	if f.unsaved == nil {
		f.unsaved = map[string]*deploy.Issue{}
	}
	f.unsaved[key] = issue
	if err := f.Machine.SetIssue(key, issue); err != nil {
		return err
	}
	delete(f.unsaved, key)
	return nil
}

// text is the same for the issue and for a comment in it. Of the reason, only
// the first line goes: the others may be the output of a build.
func text(r deploy.Report) string {
	reason, _, _ := strings.Cut(strings.TrimSpace(r.Failure.Reason), "\n")
	reason = strings.TrimSuffix(strings.TrimSpace(strings.ReplaceAll(reason, "`", "'")), ":")
	if long := []rune(reason); len(long) > 300 {
		reason = string(long[:300]) + "..."
	}
	state := "No ar continua a versao " + r.Commit + "."
	if r.Halfway {
		state = "A volta para a versao " + r.Commit + " ainda nao terminou, entao o app pode estar fora do ar. O homelab tenta de novo a cada rodada."
	}
	return fmt.Sprintf("A versao %s nao subiu.\n\n- Motivo: `%s`\n- %s\n\nEla nao sera tentada de novo sozinha. O proximo commit sera, e esta issue se fecha quando um subir. Para tentar este mesmo commit, na maquina: `homelab deploy %s`\n",
		r.Failure.Commit, reason, state, r.Key)
}

// Issue is one of GitHub.
type Issue struct {
	Number      int
	Title, Body string
}

// Private says whether only who was let in reads the repo.
func (g GitHub) Private(ctx context.Context, repo string) (bool, error) {
	out, err := g.api(ctx, "repos/"+repo)
	if err != nil {
		return false, err
	}
	var is struct{ Private *bool }
	if err := json.Unmarshal(out, &is); err != nil || is.Private == nil {
		return false, errOdd
	}
	return *is.Private, nil
}

// OpenIssues lists the issues, without the pull requests that GitHub puts among
// them.
func (g GitHub) OpenIssues(ctx context.Context, repo string) ([]Issue, error) {
	out, err := g.api(ctx, "--paginate", "repos/"+repo+"/issues?state=open&per_page=100")
	if err != nil {
		return nil, err
	}
	var open []Issue
	for all, read := json.NewDecoder(bytes.NewReader(out)), 0; ; read++ {
		var page []struct {
			Issue
			PullRequest json.RawMessage `json:"pull_request"`
		}
		err := all.Decode(&page)
		if errors.Is(err, io.EOF) && read > 0 {
			return open, nil
		}
		if err != nil || page == nil {
			return nil, errOdd
		}
		for _, i := range page {
			if i.Number == 0 {
				return nil, errOdd
			}
			if i.PullRequest == nil {
				open = append(open, i.Issue)
			}
		}
	}
}

// Open makes an issue and gives its number.
func (g GitHub) Open(ctx context.Context, repo, title, body string) (int, error) {
	// With --raw-field nothing in the text is taken for the name of a file.
	out, err := g.call(ctx, "POST", "repos/"+repo+"/issues", "--raw-field", "title="+title, "--raw-field", "body="+g.hide(body))
	if err != nil {
		return 0, err
	}
	var made Issue
	if err := json.Unmarshal(out, &made); err != nil || made.Number == 0 {
		return 0, errOdd
	}
	return made.Number, nil
}

func (g GitHub) Comment(ctx context.Context, repo string, number int, body string) error {
	_, err := g.call(ctx, "POST", "repos/"+repo+"/issues/"+strconv.Itoa(number)+"/comments", "--raw-field", "body="+g.hide(body))
	return err
}

func (g GitHub) Close(ctx context.Context, repo string, number int) error {
	_, err := g.call(ctx, "PATCH", "repos/"+repo+"/issues/"+strconv.Itoa(number), "--raw-field", "state=closed")
	return err
}
