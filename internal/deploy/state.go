package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"homelab/internal/manifest"
)

const keptVersions = 3

// stateFormat goes up only when an older homelab would lose something by reading
// the state without knowing what is new in it, like a restore that is halfway. A
// state without the number is 0.
const stateFormat = 1

// State is what is remembered about one app. Of the values an app gets, it
// holds only the settings, never a secret.
type State struct {
	Format   int       `json:"format"`
	Versions []Version `json:"versions"` // newest first
	Current  int       `json:"current"`  // the one that is up; more than 0 after a rollback
	Paused   bool      `json:"paused"`   // set by rollback, cleared by resume
	Swap     *Swap     `json:"swap,omitempty"`
	Failure  *Failure  `json:"failure,omitempty"`
	// Unanswered are the addresses that were out after the last swap that
	// checked them, and did not make it fail.
	Unanswered []Unanswered `json:"unanswered,omitempty"`
	Follow     *Follow      `json:"follow,omitempty"`
	Route      *Route       `json:"route,omitempty"`
	Removal    *Removal     `json:"removal,omitempty"`
}

// Version is all it takes to put a version back up.
type Version struct {
	Commit  string            `json:"commit"`
	Compose string            `json:"compose"` // compose file, from the root of the repo
	Images  map[string]string `json:"images"`  // by service
	// Mounts are the files of the repo each service sees, from its root.
	Mounts map[string][]string `json:"mounts,omitempty"`
	// Config has the settings it went up with, by variable, so that going back
	// to it neither asks GitHub nor gets a value that was changed since.
	Config      map[string]string `json:"config,omitempty"`
	Override    string            `json:"override"`
	Fingerprint string            `json:"fingerprint"`
	Hosts       Hosts             `json:"hosts"`
	Web         *Web              `json:"web,omitempty"` // missing in what an older homelab put up
	DeployedAt  time.Time         `json:"deployed_at"`
	// Title and About are what the app calls itself. Missing, like Web.
	Title string `json:"title,omitempty"`
	About string `json:"about,omitempty"`
}

// Removal is there from the moment somebody takes the app out until a version
// goes up again. Until it is Done the versions are still written down, and only
// then are their hosts free.
type Removal struct {
	At    time.Time `json:"at"`
	Done  bool      `json:"done,omitempty"`
	Title string    `json:"title,omitempty"`
	About string    `json:"about,omitempty"`
}

// Web is who answers for Hosts.Web, with one of Port and Socket.
type Web struct {
	Service string `json:"service"`
	Port    int    `json:"port,omitempty"` // in the container
	Socket  string `json:"socket,omitempty"`
}

type Hosts struct {
	Web   string `json:"web,omitempty"`
	Front string `json:"front,omitempty"`
}

// Swap is there from just before the running version is touched until either
// version is known to be up. Finding one means the machine stopped halfway.
type Swap struct {
	Commit    string            `json:"commit"`
	Images    map[string]string `json:"images"`
	Hosts     Hosts             `json:"hosts"`
	StartedAt time.Time         `json:"started_at"`
	// Snapshot is the copy of the data from before the swap. It may be missing,
	// when the machine stopped while it was made.
	Snapshot string   `json:"snapshot,omitempty"`
	Restore  *Restore `json:"restore,omitempty"`
	Restored bool     `json:"restored,omitempty"` // the data are the ones of Snapshot
	LeftOut  string   `json:"left_out,omitempty"` // the copy of what was in their place
	ByHand   bool     `json:"by_hand,omitempty"`  // only the data change, not the version
}

// Restore is there while the volumes trade what they hold for a copy.
type Restore struct {
	From string `json:"from"`
	// Replaced is the copy that gets what they held. It is empty when that is
	// already in another one.
	Replaced string `json:"replaced,omitempty"`
}

// Failure is why the last commit that was tried is not up.
type Failure struct {
	Commit string    `json:"commit"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
	// Final is set when only another commit, another list of apps or somebody
	// asking for it is worth a new try. List is the list of back then.
	Final bool   `json:"final,omitempty"`
	List  string `json:"list,omitempty"`
	// Interrupted counts the swaps to this commit that the machine stopped.
	Interrupted int `json:"interrupted,omitempty"`
	// ByHand is set when somebody asked for it, and saw the error.
	ByHand bool `json:"by_hand,omitempty"`
	// Fell is the last version that fell in the swap, which may be from before
	// this commit. Same says that this commit is that version again, so it was
	// not tried.
	Fell *Fell `json:"fell,omitempty"`
	Same bool  `json:"same,omitempty"`
}

// Fell is what tells a version that fell in the swap from others.
type Fell struct {
	Commit      string            `json:"commit"`
	Reason      string            `json:"reason"`
	Fingerprint string            `json:"fingerprint"`
	Config      map[string]string `json:"config,omitempty"`
	List        string            `json:"list,omitempty"`
}

// is tells whether the version is the one that fell, with the same settings and
// the same list of apps.
func (f *Fell) is(v Version, list string) bool {
	return f != nil && f.Fingerprint != "" && f.Fingerprint == v.Fingerprint && f.List == list && maps.Equal(f.Config, v.Config)
}

// failed writes down why the commit is not up. What fell before is kept until
// some version goes up.
func (a *app) failed(commit, reason string, final bool) *Failure {
	f := &Failure{Commit: commit, Reason: reason, At: time.Now().UTC(), Final: final, List: a.list, ByHand: a.byHand}
	if before := a.state.Failure; before != nil {
		f.Fell = before.Fell
	}
	a.state.Failure = f
	return f
}

// current is the version that is up, or nil.
func (s *State) current() *Version {
	if s.Current >= len(s.Versions) {
		return nil
	}
	return &s.Versions[s.Current]
}

func (d *Deployer) stateDir() string { return filepath.Join(d.Root, "state") }

func readState(file string) (state *State, exists bool, err error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return &State{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	// Alone and first: what comes after it may not even be of the same type.
	var written struct{ Format int }
	if err := json.Unmarshal(b, &written); err != nil {
		return nil, false, fmt.Errorf("o estado em %s nao pode ser lido: %w", file, err)
	}
	if written.Format > stateFormat {
		return nil, false, fmt.Errorf("o estado em %s foi escrito por um homelab mais novo que este, e nada foi mexido. Atualize com: homelab self-update", file)
	}
	state = &State{}
	if err := json.Unmarshal(b, state); err != nil {
		return nil, false, fmt.Errorf("o estado em %s nao pode ser lido: %w", file, err)
	}
	if state.Current < 0 || (state.Current > 0 && state.Current >= len(state.Versions)) {
		return nil, false, fmt.Errorf("o estado em %s aponta para uma versao que nao existe", file)
	}
	return state, true, nil
}

// save replaces the file in one step, and only after it reached the disk: this
// is what gets read after a power cut.
func (a *app) save() error {
	a.state.Format = stateFormat
	b, err := json.MarshalIndent(a.state, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(a.stateDir(), ".tmp-*") // always 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(b, '\n'))
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), a.stateFile()); err != nil {
		return err
	}
	a.known = true
	dir, err := os.Open(a.stateDir())
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (a *app) stateFile() string { return filepath.Join(a.stateDir(), a.key+".json") }

// lock takes an exclusive lock that ends with the process, whatever ends it.
func lock(file string, wait bool) (*os.File, error) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// unlock lets go at once. Closing alone would not, while a child process that
// is just starting still has a copy of the file.
func unlock(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	f.Close()
}

// freeHosts refuses a host that another app has, or is about to have.
func (a *app) freeHosts(hosts Hosts) error {
	files, err := filepath.Glob(filepath.Join(a.stateDir(), "*.json"))
	if err != nil {
		return err
	}
	claims := func(h Hosts) *manifest.Manifest {
		return &manifest.Manifest{Web: &manifest.Web{Host: h.Web}, Front: &manifest.Front{Host: h.Front}}
	}
	repeated := manifest.RepeatedHosts(map[string]*manifest.Manifest{a.key: claims(hosts)})
	for _, file := range files {
		other := strings.TrimSuffix(filepath.Base(file), ".json")
		if other == a.key {
			continue
		}
		state, _, err := readState(file)
		if err != nil {
			return err
		}
		var taken []Hosts
		if v := state.current(); v != nil {
			taken = append(taken, v.Hosts)
		}
		if state.Swap != nil {
			taken = append(taken, state.Swap.Hosts)
		}
		for _, h := range taken {
			repeated = append(repeated, manifest.RepeatedHosts(map[string]*manifest.Manifest{a.key: claims(hosts), other: claims(h)})...)
		}
	}
	if len(repeated) > 0 {
		return final(refusal("o endereco ja tem dono", repeated))
	}
	return nil
}

// begin writes down that the swap started. The check of the hosts is repeated
// under a lock that all apps share, because another one may have taken them
// during the build. snapshot is the name of the copy that is about to be made.
func (a *app) begin(v Version, snapshot string) error {
	// The dot keeps it apart from the lock of an app called hosts.
	shared, err := lock(filepath.Join(a.stateDir(), ".hosts.lock"), true)
	if err != nil {
		return err
	}
	defer unlock(shared)
	if err := a.freeHosts(v.Hosts); err != nil {
		return err
	}
	a.state.Swap = &Swap{Commit: v.Commit, Images: v.Images, Hosts: v.Hosts, StartedAt: time.Now().UTC(), Snapshot: snapshot}
	a.state.Removal = nil // somebody wants it back
	a.swapped = true
	return a.save()
}

func refusal(title string, problems []manifest.Problem) error {
	lines := []string{title + ":"}
	for _, p := range problems {
		lines = append(lines, "  "+p.String())
	}
	return errors.New(strings.Join(lines, "\n"))
}
