// Package follow puts up by itself the `main` of the apps that the owner of the
// machine turned on, once the CI of the commit is green.
package follow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"homelab/internal/apps"
	"homelab/internal/deploy"
)

const (
	// Every is the time between two rounds.
	Every   = 2 * time.Minute
	maxWait = 30 * time.Minute
)

// Machine is the part of the deploy that a round needs.
type Machine interface {
	Following() ([]deploy.Followed, error)
	Interrupted() ([]string, error)
	Recover(ctx context.Context, key, appsFile string) error
	DeployCommit(ctx context.Context, key, appsFile, commit string) error
	Note(key, commit, reason string) error
	Unfollow(key string) error
	Reports() ([]deploy.Report, error)
	SetIssue(key string, issue *deploy.Issue) error
	Unrouted(ctx context.Context, appsFile string) ([]string, error)
	Route(ctx context.Context, key, appsFile string) error
}

type Follower struct {
	Machine  Machine
	GitHub   GitHub
	AppsFile string // the list in this machine, which is the last good one
	Repo     string // where the list comes from; empty to use the one that is here
	Path     string // of the list in the repo
	Log      *slog.Logger
	Now      func() time.Time

	mu         sync.Mutex // of the list, which a command asked for by hand refreshes too
	listCommit string     // what AppsFile was last taken from
	waits      map[string]wait
	said       map[string]string
	unsaved    map[string]*deploy.Issue // what GitHub has, and the state does not say yet
}

// wait is how long something that is out is left alone.
type wait struct {
	until time.Time
	last  time.Duration
}

// listKey keeps what is about the list apart from what is about an app, whose
// key is never empty.
const listKey = ""

// Run does a round now and then one every so often, until ctx ends. It only
// returns with the round over: a deploy that was cut short has put the previous
// version back.
func (f *Follower) Run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for ctx.Err() == nil {
		f.safely(ctx)
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

// safely keeps a panic from taking down everything else the daemon does.
func (f *Follower) safely(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			f.Log.Error("panico na rodada, a proxima tenta de novo", "panico", r, "stack", string(debug.Stack()))
		}
	}()
	f.Round(ctx)
}

// Round looks once at the list and at each app that is turned on, one at a time,
// and then at the address of every app that is up, followed or not. What there is to tell about them comes last, so that it never holds a deploy.
func (f *Follower) Round(ctx context.Context) {
	if f.waits == nil {
		f.waits, f.said = map[string]wait{}, map[string]string{}
	}
	f.deploys(ctx)
	if ctx.Err() == nil {
		f.routes(ctx)
	}
	if f.Repo != "" && ctx.Err() == nil {
		f.reports(ctx)
	}
}

func (f *Follower) deploys(ctx context.Context) {
	f.goBack(ctx)
	if f.Repo != "" && !f.waiting(listKey) {
		switch reason, err := f.refresh(ctx); {
		case ctx.Err() != nil:
			return
		case err != nil:
			f.later(listKey)
			f.warn(listKey, "a lista de apps nao foi atualizada, e vale a ultima boa", err.Error())
		case reason != "":
			delete(f.waits, listKey)
			f.warn(listKey, "a lista de apps nao foi atualizada, e vale a ultima boa", reason)
		default:
			delete(f.waits, listKey)
			delete(f.said, listKey)
		}
	}
	list, problems := apps.Load(f.AppsFile)
	if len(problems) > 0 {
		f.Log.Error("a lista de apps nao pode ser usada, e nada foi conferido", "motivo", problems[0].String())
		return
	}
	id := deploy.ListID(f.AppsFile)
	following, err := f.Machine.Following()
	if err != nil {
		f.Log.Error("o estado dos apps nao pode ser lido", "erro", err.Error())
		return
	}
	for _, app := range following {
		if ctx.Err() != nil {
			return
		}
		if !f.waiting(app.Key) {
			f.one(ctx, app, list, id)
		}
	}
}

// goBack finishes going back in every app whose swap was cut short, followed or
// not: nobody else would do it before the next command on that app. It comes
// before anything that needs GitHub, and never puts a new version up.
func (f *Follower) goBack(ctx context.Context) {
	halfway, err := f.Machine.Interrupted()
	if err != nil || len(halfway) == 0 {
		return // the round says what is wrong with the state
	}
	list, _ := apps.Load(f.AppsFile)
	for _, key := range halfway {
		if _, ok := list.Apps[key]; !ok {
			f.warn(key, "o app ficou com uma troca pela metade, mas nao esta na lista", "sem a lista nao ha como voltar")
			continue
		}
		if ctx.Err() != nil || f.waiting(key) {
			continue
		}
		if err := f.Machine.Recover(ctx, key, f.AppsFile); err != nil {
			f.failed(ctx, key, "", err)
			continue
		}
		delete(f.waits, key)
		f.Log.Info("a troca que tinha parado no meio foi desfeita", "app", key)
	}
}

// routeOf goes before the key of an app for what is about its address, which has
// a wait of its own.
const routeOf = "route of "

// routes fixes each address that is not what it should be. Most rounds find
// none, and do not get near Caddy.
func (f *Follower) routes(ctx context.Context) {
	wrong, err := f.Machine.Unrouted(ctx, f.AppsFile)
	if err != nil {
		if ctx.Err() == nil {
			f.warn(routeOf, "os enderecos dos apps nao foram conferidos", err.Error())
		}
		return
	}
	delete(f.said, routeOf)
	for key := range f.waits {
		if app, ok := strings.CutPrefix(key, routeOf); ok && !slices.Contains(wrong, app) {
			delete(f.waits, key)
			delete(f.said, key)
		}
	}
	for _, key := range wrong {
		if ctx.Err() != nil {
			return
		}
		if f.waiting(routeOf + key) {
			continue
		}
		var busy *deploy.Busy
		switch err := f.Machine.Route(ctx, key, f.AppsFile); {
		case errors.As(err, &busy), ctx.Err() != nil: // the next round looks again
		case err != nil:
			f.later(routeOf + key)
			f.warn(routeOf+key, "o app esta no ar, mas o endereco dele nao", err.Error())
		default:
			delete(f.waits, routeOf+key)
			delete(f.said, routeOf+key)
		}
	}
}

// one looks at one app.
func (f *Follower) one(ctx context.Context, app deploy.Followed, list *apps.List, id string) {
	listed, ok := list.Apps[app.Key]
	if !ok {
		if err := f.Machine.Unfollow(app.Key); err != nil {
			f.failed(ctx, app.Key, "", err)
			return
		}
		f.Log.Warn("o app saiu da lista: deixou de ser seguido, e o que esta no ar continua", "app", app.Key)
		return
	}
	if app.Paused || listed.Manual {
		return
	}
	commit, err := f.GitHub.Main(ctx, listed.Repo)
	if err != nil {
		f.failed(ctx, app.Key, "", err)
		return
	}
	if commit == app.Commit {
		f.done(app.Key, commit)
		return
	}
	if app.GaveUp(commit, id) {
		f.warn(app.Key, "a main ja falhou aqui, e so um commit novo, uma lista nova ou um homelab deploy tentam de novo", app.Failure.Reason, "commit", commit)
		delete(f.waits, app.Key)
		return
	}
	ci, err := f.GitHub.CI(ctx, listed.Repo, commit)
	if err != nil {
		f.failed(ctx, app.Key, commit, err)
		return
	}
	if !ci.Green() {
		delete(f.waits, app.Key)
		f.note(app.Key, commit, ci.Reason)
		f.warn(app.Key, "a main nao sobe agora", ci.Reason, "commit", commit)
		return
	}
	f.Log.Info("subindo a main, com CI verde", "app", app.Key, "commit", commit)
	if err := f.Machine.DeployCommit(ctx, app.Key, f.AppsFile, commit); err != nil {
		f.failed(ctx, app.Key, commit, err)
		return
	}
	f.done(app.Key, commit)
	f.Log.Info("versao no ar", "app", app.Key, "commit", commit)
}

// failed decides when to try again, by the kind of the error.
func (f *Follower) failed(ctx context.Context, key, commit string, err error) {
	var busy *deploy.Busy
	var final *deploy.Final
	switch {
	case ctx.Err() != nil:
		f.Log.Warn("parando, e a troca em curso foi desfeita", "app", key)
	case errors.As(err, &busy), errors.Is(err, deploy.ErrMoved), errors.Is(err, deploy.ErrNotFollowed):
		f.Log.Info("fica para a proxima rodada", "app", key, "motivo", err.Error())
	case errors.As(err, &final):
		delete(f.waits, key) // the state keeps the reason, and Failure says it
		f.said[key] = commit + err.Error()
		f.Log.Error("a main falhou, e este commit nao sera tentado de novo", "app", key, "commit", commit, "erro", err.Error())
	default:
		wait := f.later(key)
		if commit != "" {
			f.note(key, commit, err.Error())
		}
		f.Log.Warn("nao deu agora, e nada mudou no que esta no ar", "app", key, "commit", commit, "erro", err.Error(), "tenta_em", wait.String())
	}
}

func (f *Follower) done(key, commit string) {
	delete(f.waits, key)
	delete(f.said, key)
	f.note(key, commit, "")
}

// note is for `homelab follow` to show, so missing one does no harm.
func (f *Follower) note(key, commit, reason string) {
	if err := f.Machine.Note(key, commit, reason); err != nil {
		f.Log.Warn("a ultima tentativa nao foi anotada", "app", key, "erro", err.Error())
	}
}

// warn says something only when it is not what was last said of the app.
func (f *Follower) warn(key, message, reason string, more ...any) {
	text := fmt.Sprint(append([]any{message, reason}, more...)...)
	if f.said[key] == text {
		return
	}
	f.said[key] = text
	args := []any{"motivo", reason}
	if key != listKey {
		args = append(args, "app", strings.TrimPrefix(strings.TrimPrefix(key, issueOf), routeOf))
	}
	f.Log.Warn(message, append(args, more...)...)
}

func (f *Follower) waiting(key string) bool { return f.Now().Before(f.waits[key].until) }

// later doubles the wait: 2, 4, 8 minutes, up to 30.
func (f *Follower) later(key string) time.Duration {
	last := min(max(2*f.waits[key].last, Every), maxWait)
	// A bit less, so that the round of that minute is not the one that waits.
	f.waits[key] = wait{until: f.Now().Add(last - Every/4), last: last}
	return last
}

// Refresh brings the list now, for a command asked for by hand, and says why
// the one that is here is not the last one, if so.
func (f *Follower) Refresh(ctx context.Context) (warning string) {
	if f.Repo == "" {
		return ""
	}
	reason, err := f.refresh(ctx)
	if err != nil {
		reason = err.Error()
	}
	return reason
}

// refresh brings the list of the `main` of its repo, if it passes the same rule
// as the apps and can be read. The reason is why it did not come.
func (f *Follower) refresh(ctx context.Context) (reason string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	commit, err := f.GitHub.Main(ctx, f.Repo)
	if err != nil {
		return "", err
	}
	if commit == f.listCommit {
		return "", nil
	}
	ci, err := f.GitHub.CI(ctx, f.Repo, commit)
	if err != nil {
		return "", err
	}
	if !ci.Green() {
		return ci.Reason, nil
	}
	content, err := f.GitHub.File(ctx, f.Repo, f.Path, commit)
	if err != nil {
		return "", err
	}
	if problem, err := install(f.AppsFile, content); problem != "" || err != nil {
		return problem, err
	}
	f.listCommit = commit
	f.Log.Info("lista de apps em dia", "commit", commit)
	return "", nil
}

// install puts the list in its place in one step, if it has no problem. The
// one that was there is kept beside it.
func install(file string, content []byte) (problem string, err error) {
	before, err := os.ReadFile(file)
	if err == nil && bytes.Equal(before, content) {
		return "", nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".apps-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(content)
	if err := errors.Join(err, tmp.Chmod(0o644), tmp.Sync(), tmp.Close()); err != nil {
		return "", err
	}
	if _, problems := apps.Load(tmp.Name()); len(problems) > 0 {
		return "a lista tem erro: " + problems[0].String(), nil
	}
	if before != nil {
		if err := os.WriteFile(file+".old", before, 0o644); err != nil {
			return "", err
		}
	}
	return "", os.Rename(tmp.Name(), file)
}

// Lines is where the deploy writes, turned into the log of the daemon.
func Lines(log *slog.Logger) io.Writer { return lines{log} }

type lines struct{ log *slog.Logger }

func (l lines) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		l.log.Info(line)
	}
	return len(p), nil
}
