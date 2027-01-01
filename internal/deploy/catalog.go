package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"homelab/internal/apps"
	"homelab/internal/manifest"
)

// How an app is, in the words that the catalog uses.
const (
	Deploying = "deploying" // a swap is going on
	Failed    = "failed"    // it is not up, or the last version that was tried failed for good
	Waiting   = "waiting"   // it never went up, or was taken out
	Paused    = "paused"    // kept at an older version by a rollback
	Running   = "running"
)

const (
	catalogVersion = 1 // goes up when who reads the file has to know something new
	catalogFile    = "catalog.json"
)

// Catalog is what an app with `allow.catalog` reads. No secret gets in: the
// reasons were written with every value hidden, and only their first line goes.
type Catalog struct {
	SchemaVersion int       `json:"schema_version"`
	UpdatedAt     time.Time `json:"updated_at"`
	Apps          []Entry   `json:"apps"`
}

// Entry is one app of the catalog.
type Entry struct {
	Name       string     `json:"name"`
	Title      string     `json:"title"`
	About      string     `json:"about"`
	URL        string     `json:"url"` // proven, or empty
	State      string     `json:"state"`
	Up         bool       `json:"up"` // every container of it runs, and none is unhealthy
	Version    string     `json:"version"`
	DeployedAt *time.Time `json:"deployed_at"`
	Reason     string     `json:"reason"`
}

// Container is one of an app, as the last look saw it.
type Container struct {
	ID, App, Service string
	State            string // what Docker calls it: running, exited...
	Status           string // the same with more words, like the code it ended with
	Healthy, Sick    bool   // neither, without a healthcheck or before its first answer
}

// Look is how everything is at one moment.
type Look struct {
	Entries    []Entry
	Containers []Container // of the apps that the homelab put up
	Untitled   []string    // apps whose version was written down before its title was
}

func (d *Deployer) catalogDir() string { return filepath.Join(d.Root, "catalog") }

// makeCatalogDir never changes one that is there: who mounted it would go on
// looking at the old one. Docker would make a missing one, and as root.
func (d *Deployer) makeCatalogDir() error {
	err := os.Mkdir(d.catalogDir(), 0o755)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.Chmod(d.catalogDir(), 0o755) // whatever the umask is, who reads it is another user
}

// WriteCatalog trades the file in one step. Only the service does it, so the
// name of the new one is always the same and a cut leaves nothing behind.
func (d *Deployer) WriteCatalog(entries []Entry, now time.Time) error {
	if err := errors.Join(os.MkdirAll(d.Root, 0o755), d.makeCatalogDir()); err != nil {
		return err
	}
	if entries == nil {
		entries = []Entry{}
	}
	b, err := json.MarshalIndent(Catalog{SchemaVersion: catalogVersion, UpdatedAt: now.UTC().Truncate(time.Second), Apps: entries}, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(d.catalogDir(), ".new")
	if err := errors.Join(os.WriteFile(tmp, append(b, '\n'), 0o644), os.Chmod(tmp, 0o644)); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(d.catalogDir(), catalogFile))
}

// LookAt tells how every app is, of the list and of the machine. It asks Docker
// once for all of them, and takes no lock.
func (d *Deployer) LookAt(ctx context.Context, appsFile string) (*Look, error) {
	list, _ := apps.Load(appsFile) // with a mistake in it, what could be read will do
	states, _ := d.eachState()
	for try := 1; ; try++ {
		all, err := d.everyContainer(ctx)
		if err != nil {
			return nil, err
		}
		before := states
		var broken []string
		states, broken = d.eachState()
		// A swap that began or ended meanwhile would show its containers coming
		// and going as an app that fell.
		if try == 3 || maps.Equal(swaps(before), swaps(states)) {
			return d.describeAll(list, states, broken, all), nil
		}
	}
}

// eachState is states, without one that cannot be read hiding the others.
func (d *Deployer) eachState() (good map[string]*State, broken []string) {
	good = map[string]*State{}
	files, _ := filepath.Glob(filepath.Join(d.stateDir(), "*.json"))
	for _, file := range files {
		key := strings.TrimSuffix(filepath.Base(file), ".json")
		if state, exists, err := readState(file); err != nil {
			broken = append(broken, key)
		} else if exists {
			good[key] = state
		}
	}
	return good, broken
}

func swaps(states map[string]*State) map[string]time.Time {
	going := map[string]time.Time{}
	for key, s := range states {
		if s.Swap != nil {
			going[key] = s.Swap.StartedAt
		}
	}
	return going
}

// everyContainer lists those of all Compose projects, stopped ones included.
func (d *Deployer) everyContainer(ctx context.Context) ([]Container, error) {
	format := `{{.ID}}{{"\t"}}{{.Label "` + projectLabel + `"}}{{"\t"}}{{.Label "` + serviceLabel + `"}}{{"\t"}}{{.Label "` + oneOffLabel + `"}}{{"\t"}}{{.State}}{{"\t"}}{{.Status}}`
	out, err := (&app{Deployer: d}).docker(ctx, nil, "ps", "--all", "--no-trunc", "--filter", "label="+projectLabel, "--format", format)
	if err != nil {
		return nil, err
	}
	var all []Container
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 6 || f[3] == "True" {
			continue
		}
		all = append(all, Container{ID: f[0], App: f[1], Service: f[2], State: f[4], Status: f[5],
			Healthy: strings.Contains(f[5], "(healthy)"), Sick: strings.Contains(f[5], "(unhealthy)")})
	}
	slices.SortFunc(all, func(x, y Container) int { return strings.Compare(x.Service+"\x00"+x.ID, y.Service+"\x00"+y.ID) })
	return all, nil
}

func (d *Deployer) describeAll(list *apps.List, states map[string]*State, broken []string, all []Container) *Look {
	look := &Look{}
	of := map[string][]Container{}
	for _, c := range all {
		of[c.App] = append(of[c.App], c)
	}
	keys := slices.Concat(slices.Collect(maps.Keys(list.Apps)), slices.Collect(maps.Keys(states)), broken)
	slices.Sort(keys)
	for _, key := range slices.Compact(keys) {
		if slices.Contains(broken, key) {
			up, _ := well(nil, of[key])
			look.Entries = append(look.Entries, Entry{Name: key, Title: key, State: Failed, Up: up, Reason: "o que o homelab guarda deste app nao pode ser lido"})
			continue
		}
		s := states[key]
		if s == nil {
			s = &State{}
		}
		look.Entries = append(look.Entries, d.entryOf(key, s, list, of[key]))
		if v := s.current(); v != nil && s.Removal == nil {
			look.Containers = append(look.Containers, of[key]...)
			if v.Title == "" && s.Swap == nil {
				look.Untitled = append(look.Untitled, key)
			}
		}
	}
	return look
}

func (d *Deployer) entryOf(key string, s *State, list *apps.List, mine []Container) Entry {
	e := Entry{Name: key, Title: key}
	v := s.current()
	down := ""
	switch {
	case v != nil:
		e.Title, e.About = v.Title, v.About
		e.Version, e.DeployedAt = short(v.Commit), &v.DeployedAt
		e.Up, down = well(v, mine)
		if r := s.Route; r != nil && r.Text != "" {
			e.URL = "https://" + r.Name
		}
	case s.Removal != nil:
		e.Title, e.About = s.Removal.Title, s.Removal.About
	}
	// A title like ":" has nothing left in it, and who reads the catalog wants one.
	e.Title, e.About = orElse(firstLine(e.Title), key), firstLine(e.About)

	var busy *Busy
	tried := ""
	if f := s.Failure; f != nil {
		tried = f.Reason
		if about := "a versao " + short(f.Commit); !strings.HasPrefix(tried, about) {
			tried = about + " nao subiu: " + tried
		}
	}
	reasons := []string{""}
	switch {
	case s.Swap != nil && errors.As(d.Available(key), &busy):
		e.State = Deploying
	case s.Swap != nil:
		e.State, reasons[0] = Failed, "a troca para "+short(s.Swap.Commit)+" parou no meio, e ainda nao foi desfeita"
	case s.Removal != nil:
		e.State = Waiting
		if !s.Removal.Done {
			reasons[0] = "parou no meio de sair. Para terminar: homelab remove " + key + " --yes"
		}
	case v != nil && !e.Up:
		e.State, reasons[0] = Failed, down
	case s.Failure != nil && s.Failure.Final:
		e.State, reasons[0] = Failed, tried
	case v == nil:
		e.State, reasons[0] = Waiting, tried
	case s.Paused:
		e.State = Paused
	default:
		e.State = Running
	}
	if v != nil && s.Removal == nil {
		reasons = append(reasons, noAddress(key, s, v, list.Gateway != nil))
	}
	for i := range reasons {
		reasons[i] = firstLine(reasons[i])
	}
	e.Reason = firstLine(strings.Join(slices.DeleteFunc(reasons, func(r string) bool { return r == "" }), "; "))
	return e
}

// noAddress says why an app that wants an address has none, or what is wrong
// with the one it has.
func noAddress(key string, s *State, v *Version, gateway bool) string {
	r := s.Route
	if r == nil {
		r = &Route{}
	}
	switch {
	case v.Hosts.Web == "":
		return ""
	case r.Off:
		return "sem endereco: desligado por homelab route " + key + " --off"
	case r.Text != "" && r.Reason == "":
		return ""
	case r.Text != "":
		return "o endereco esta com problema: " + r.Reason
	case !gateway:
		return "sem endereco: a lista de apps nao diz qual e o Caddy"
	case r.Reason != "":
		return "sem endereco: " + r.Reason
	}
	return "sem endereco: ainda nao conferido"
}

var exitCode = regexp.MustCompile(`^Exited \((\d+)\)`)

// well tells whether the app is up, and if not, why. A nil version is one that
// cannot be read, and then only the containers count.
func well(v *Version, mine []Container) (up bool, why string) {
	var reasons []string
	there := map[string]bool{}
	for _, c := range mine {
		there[c.Service] = true
		reason := ""
		switch exit := exitCode.FindStringSubmatch(c.Status); {
		case c.Sick:
			reason = "nao esta saudavel"
		case c.State == "running":
			continue
		case c.State == "restarting":
			reason = "cai e religa sem parar"
		case c.State == "paused":
			reason = "esta pausado"
		case exit != nil:
			reason = "esta parado, e terminou com codigo " + exit[1]
		default:
			reason = "esta parado"
		}
		reasons = append(reasons, "o service "+c.Service+" "+reason)
	}
	if v != nil {
		for _, service := range slices.Sorted(maps.Keys(v.Images)) {
			if !there[service] {
				reasons = append(reasons, "o service "+service+" esta sem container")
			}
		}
	}
	if len(mine) == 0 {
		return false, "nenhum container dele existe"
	}
	return len(reasons) == 0, strings.Join(reasons, "; ")
}

const longest = 200 // letters, of anything that gets in the catalog

// firstLine keeps only that of a text: what comes after may be what a build
// said. It ends in a colon when the rest was a list.
func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.TrimSuffix(strings.Join(strings.Fields(line), " "), ":")
	if letters := []rune(line); len(letters) > longest {
		line = string(letters[:longest-3]) + "..."
	}
	return line
}

// Describe reads once the title of a version that an older homelab wrote down.
func (d *Deployer) Describe(ctx context.Context, key, appsFile string) error {
	a, err := d.open(key)
	if err != nil {
		return err
	}
	defer a.close()
	v := a.state.current()
	if v == nil || v.Title != "" || a.state.Swap != nil || a.state.Removal != nil {
		return nil
	}
	list, _ := apps.Load(appsFile)
	a.listed = list.Apps[key]
	m, _, _ := manifest.Load(ctx, filepath.Dir(filepath.Join(a.dir, src, v.Compose)), a.entry())
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if m == nil || m.Title == "" {
		return fmt.Errorf("o cadastro da versao %s nao pode ser lido", short(v.Commit))
	}
	v.Title, v.About = m.Title, m.About
	return a.save()
}

// PrintStatus says in the terminal what the catalog tells, as it is now.
func (d *Deployer) PrintStatus(ctx context.Context, appsFile string) error {
	look, err := d.LookAt(ctx, appsFile)
	if err != nil {
		return err
	}
	for _, e := range look.Entries {
		fmt.Fprintln(d.Out, e.line())
	}
	return nil
}

func (e Entry) line() string {
	parts := []string{map[string]string{
		Deploying: "trocando de versao",
		Failed:    "fora do ar",
		Waiting:   "ainda nao subiu",
		Paused:    "no ar, parado numa versao antiga por rollback",
		Running:   "no ar",
	}[e.State]}
	if e.State == Failed && e.Up {
		parts[0] = "no ar, mas algo falhou"
	}
	if e.Version != "" {
		parts = append(parts, e.Version+" desde "+e.DeployedAt.Local().Format("2006-01-02 15:04"))
	}
	if e.URL != "" {
		parts = append(parts, e.URL)
	}
	line := e.Name + ": " + strings.Join(parts, ", ")
	if e.Reason != "" {
		line += ". " + e.Reason
	}
	return line
}
