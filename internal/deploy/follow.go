package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"homelab/internal/apps"
)

// Final is a failure of the commit itself: trying it again changes nothing.
// Any other error may go away alone, like GitHub being out.
type Final struct{ Err error }

func (f *Final) Error() string { return f.Err.Error() }
func (f *Final) Unwrap() error { return f.Err }

// final marks the error, unless it only says that the command was stopped.
func final(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	return &Final{err}
}

// Busy is another command working on the app right now.
type Busy struct{ Key string }

func (b *Busy) Error() string {
	return fmt.Sprintf("outro comando ja esta mexendo no app %s", b.Key)
}

var (
	// ErrMoved is the `main` not being the commit that was asked for anymore.
	ErrMoved = errors.New("a main ja e outro commit, que ainda precisa passar pelo CI")
	// ErrNotFollowed keeps anything from going up alone unless the owner of
	// the machine turned it on for that app.
	ErrNotFollowed = errors.New("o app nao e seguido: homelab follow nunca foi rodado para ele, ou foi desligado")
)

// Follow is whether the `main` of the app goes up by itself, and what came of
// it. A state without one, like those of older commands, is off.
type Follow struct {
	On     bool      `json:"on"`
	Commit string    `json:"commit,omitempty"` // the last one that was looked at
	Reason string    `json:"reason,omitempty"` // why it is not up; empty when it is
	At     time.Time `json:"at,omitzero"`
	Issue  *Issue    `json:"issue,omitempty"`
}

// Issue is the one that is open because of a version that did not go up.
type Issue struct {
	Number int    `json:"number"`
	Commit string `json:"commit"`       // the last one it tells about
	Up     bool   `json:"up,omitempty"` // it tells that the commit is up, and is about to be closed
}

// Report is what an issue may have to tell about an app.
type Report struct {
	Key     string
	On      bool   // followed: only then does a failure become an issue
	Commit  string // that is up
	Halfway bool   // going back to it is not over
	Failure *Failure
	Issue   *Issue
}

// Followed is what a round has to know about an app.
type Followed struct {
	Key     string
	Commit  string // that is up
	Paused  bool
	Failure *Failure
}

// GaveUp tells whether the commit already failed for good, with the same list
// of apps.
func (f Followed) GaveUp(commit, list string) bool {
	return f.Failure != nil && f.Failure.Final && f.Failure.Commit == commit && f.Failure.List == list
}

// ListID tells one content of the list of apps from another.
func ListID(appsFile string) string {
	b, err := os.ReadFile(appsFile)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// states reads what is remembered of every app of the machine.
func (d *Deployer) states() (map[string]*State, error) {
	files, err := filepath.Glob(filepath.Join(d.stateDir(), "*.json"))
	if err != nil {
		return nil, err
	}
	all := map[string]*State{}
	for _, file := range files {
		state, _, err := readState(file)
		if err != nil {
			return nil, err
		}
		all[strings.TrimSuffix(filepath.Base(file), ".json")] = state
	}
	return all, nil
}

// Available says at once whether a command could work on the app now. It changes
// nothing, not even for an app that does not exist.
func (d *Deployer) Available(key string) error {
	if err := validKey(key); err != nil {
		return err
	}
	file := filepath.Join(d.stateDir(), key+".lock")
	if _, err := os.Stat(file); err != nil {
		return nil // nobody ever worked on it
	}
	l, err := lock(file, false)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return &Busy{key}
	}
	if err != nil {
		return err
	}
	unlock(l)
	return nil
}

// Quiet makes sure that no app is being changed, and keeps it that way until
// release is called. It only looks at what it needs, so that a state written by
// a newer homelab does not stand in the way of going to that one.
func (d *Deployer) Quiet() (release func(), err error) {
	var locks []*os.File
	letGo := func() {
		for _, l := range locks {
			unlock(l)
		}
	}
	defer func() {
		if err != nil {
			letGo()
		}
	}()
	files, err := filepath.Glob(filepath.Join(d.stateDir(), "*"))
	if err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	for _, file := range files {
		key, kind, _ := strings.Cut(filepath.Base(file), ".")
		if key != "" && (kind == "json" || kind == "lock") {
			keys[key] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		l, err := lock(filepath.Join(d.stateDir(), key+".lock"), false)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, &Busy{key}
		}
		if err != nil {
			return nil, err
		}
		locks = append(locks, l)
		var state struct{ Swap *struct{} }
		b, err := os.ReadFile(filepath.Join(d.stateDir(), key+".json"))
		if err == nil && json.Unmarshal(b, &state) == nil && state.Swap != nil {
			return nil, fmt.Errorf("o app %s ficou com uma troca pela metade. Resolva antes com: homelab deploy %s", key, key)
		}
	}
	return letGo, nil
}

// Following lists the apps that were turned on in this machine.
func (d *Deployer) Following() ([]Followed, error) {
	states, err := d.states()
	if err != nil {
		return nil, err
	}
	var on []Followed
	for _, key := range slices.Sorted(maps.Keys(states)) {
		s := states[key]
		if s.Follow == nil || !s.Follow.On || s.current() == nil {
			continue
		}
		on = append(on, Followed{Key: key, Commit: s.current().Commit, Paused: s.Paused, Failure: s.Failure})
	}
	return on, nil
}

// Reports lists the apps that are followed, and those that left an issue behind.
func (d *Deployer) Reports() ([]Report, error) {
	states, err := d.states()
	if err != nil {
		return nil, err
	}
	var reports []Report
	for _, key := range slices.Sorted(maps.Keys(states)) {
		s := states[key]
		if s.Follow == nil || !s.Follow.On && s.Follow.Issue == nil || s.current() == nil {
			continue
		}
		reports = append(reports, Report{Key: key, On: s.Follow.On, Commit: s.current().Commit, Halfway: s.Swap != nil, Failure: s.Failure, Issue: s.Follow.Issue})
	}
	return reports, nil
}

// SetIssue keeps which issue is open about the app, or nil for none.
func (d *Deployer) SetIssue(key string, issue *Issue) error {
	return d.follow(key, func(f *Follow) bool {
		f.Issue = issue
		return true
	})
}

// Interrupted lists the apps with a swap that did not get to its end, followed
// or not. They may be down.
func (d *Deployer) Interrupted() ([]string, error) {
	states, err := d.states()
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, key := range slices.Sorted(maps.Keys(states)) {
		if states[key].Swap != nil {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// DeployCommit is Deploy for a commit that passed the CI, in an app that is
// followed. It puts up that commit or none.
func (d *Deployer) DeployCommit(ctx context.Context, key, appsFile, commit string) error {
	return d.deploy(ctx, key, appsFile, commit)
}

// Recover finishes going back from an interrupted swap, and does nothing else.
func (d *Deployer) Recover(ctx context.Context, key, appsFile string) error {
	a, err := d.openListed(key, appsFile)
	if err != nil {
		return err
	}
	defer a.close()
	return a.undoInterrupted(ctx)
}

// Note keeps what the last round saw. Nothing is written when it is the same.
func (d *Deployer) Note(key, commit, reason string) error {
	return d.follow(key, func(f *Follow) bool {
		if f.Commit == commit && f.Reason == reason {
			return false
		}
		f.Commit, f.Reason, f.At = commit, reason, time.Now().UTC()
		return true
	})
}

// Unfollow turns the app off. What is up stays up.
func (d *Deployer) Unfollow(key string) error {
	return d.follow(key, func(f *Follow) bool {
		was := f.On
		f.On = false
		return was
	})
}

func (d *Deployer) follow(key string, change func(*Follow) bool) error {
	a, err := d.open(key)
	if err != nil {
		return err
	}
	defer a.close()
	if !a.known {
		return fmt.Errorf("o app %s nunca subiu nesta maquina", key)
	}
	if a.state.Follow == nil {
		a.state.Follow = &Follow{}
	}
	if !change(a.state.Follow) {
		return nil
	}
	return a.save()
}

// FollowOn turns the app on, after showing what that brings. next says which
// commit would go up now, and how its CI is.
func (d *Deployer) FollowOn(ctx context.Context, key, appsFile string, next func(ctx context.Context, repo string) (commit, ci string, err error)) error {
	a, err := d.openListed(key, appsFile)
	if err != nil {
		return err
	}
	defer a.close()
	current := a.state.current()
	switch {
	case a.state.Removal != nil:
		return fmt.Errorf("o app foi tirado desta maquina. Para por de volta: homelab deploy %s", key)
	case current == nil:
		return fmt.Errorf("o app nunca subiu nesta maquina. Suba a primeira versao com: homelab deploy %s", key)
	case a.listed.Manual:
		return errors.New("a lista de apps diz `deploy: manual` para ele")
	case a.state.Paused:
		return fmt.Errorf("o app esta parado numa versao antiga. Para liberar: homelab resume %s", key)
	}
	commit, ci, err := next(ctx, a.listed.Repo)
	if err != nil {
		return err
	}
	a.say("no ar: %s, desde %s", short(current.Commit), current.DeployedAt.Local().Format("2006-01-02 15:04"))
	if commit == current.Commit {
		a.say("viria agora: nada, a main e essa mesma versao")
	} else {
		a.say("viria agora: %s, %s", short(commit), ci)
	}
	a.say("volta atras: depois da proxima troca, homelab rollback %s volta para %s. Para desligar: homelab follow %s --off", key, short(current.Commit), key)
	if a.state.Follow == nil {
		a.state.Follow = &Follow{}
	}
	a.state.Follow.On = true
	if err := a.save(); err != nil {
		return err
	}
	a.say("ligado. Quem sobe as versoes e o homelab daemon")
	return nil
}

// FollowOff turns it off by hand.
func (d *Deployer) FollowOff(key string) error {
	states, err := d.states()
	if err != nil {
		return err
	}
	if s := states[key]; s == nil || s.Follow == nil || !s.Follow.On {
		fmt.Fprintf(d.Out, "%s: ja estava desligado\n", key)
		return nil
	}
	if err := d.Unfollow(key); err != nil {
		return err
	}
	fmt.Fprintf(d.Out, "%s: desligado. O que esta no ar continua\n", key)
	return nil
}

// ListFollowed shows every app, of the machine and of the list.
func (d *Deployer) ListFollowed(appsFile string) error {
	states, err := d.states()
	if err != nil {
		return err
	}
	list, problems := apps.Load(appsFile)
	if len(problems) > 0 {
		fmt.Fprintf(d.Out, "aviso: a lista de apps em %s nao pode ser usada\n", appsFile)
	}
	for key := range list.Apps {
		if states[key] == nil {
			states[key] = &State{}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(states)) {
		s := states[key]
		parts := []string{"desligado"}
		if s.Follow != nil && s.Follow.On {
			parts[0] = "ligado"
		}
		if current := s.current(); s.Removal != nil {
			parts = append(parts, "tirado desta maquina")
		} else if current == nil {
			parts = append(parts, "nunca subiu")
		} else {
			parts = append(parts, "no ar "+short(current.Commit))
			if s.Paused {
				parts = append(parts, "parado por rollback")
			}
			if last := lastTry(s); last != "" {
				parts = append(parts, last)
			}
			if r := s.Route; r != nil && r.Reason != "" {
				parts = append(parts, r.trouble())
			}
		}
		fmt.Fprintf(d.Out, "%s: %s\n", key, strings.Join(parts, ", "))
	}
	return nil
}

// lastTry tells of the newest thing that did not go up, if any.
func lastTry(s *State) string {
	commit, reason, at := "", "", time.Time{}
	if s.Failure != nil {
		commit, reason, at = s.Failure.Commit, s.Failure.Reason, s.Failure.At
	}
	if f := s.Follow; f != nil && f.At.After(at) {
		commit, reason, at = f.Commit, f.Reason, f.At
	}
	if reason == "" {
		return ""
	}
	return fmt.Sprintf("ultima tentativa %s em %s: %s", short(commit), at.Local().Format("2006-01-02 15:04"), oneLine(reason))
}

// oneLine keeps a reason short enough for a list.
func oneLine(reason string) string {
	reason = strings.Join(strings.Fields(reason), " ")
	if text := []rune(reason); len(text) > 200 {
		reason = string(text[:200]) + "..."
	}
	return reason
}
