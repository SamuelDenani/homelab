// Package deploy puts the `main` of an app's repo up, and puts the previous
// version back when the new one does not get healthy.
//
// Every step up to the swap leaves the running version alone, files included:
// the new one is checked and built in a folder of its own.
package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"homelab/internal/apps"
	"homelab/internal/manifest"
	"homelab/internal/paths"
)

// Values finds what the variables an app declares are worth. A name it does
// not know is left out of the result.
type Values interface {
	Fetch(ctx context.Context, m *manifest.Manifest) (map[string]string, error)
}

// NoValues knows none, so only an app that needs none can go up.
type NoValues struct{}

func (NoValues) Fetch(context.Context, *manifest.Manifest) (map[string]string, error) {
	return nil, nil
}

type Deployer struct {
	Root     string // where everything about the apps is kept
	GitBase  string // what comes before owner/name.git
	Hostname string
	Values   Values
	Out      io.Writer
	Settle   time.Duration // how long a version that came up is watched
}

func New(out io.Writer) (*Deployer, error) {
	hostname, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	root := paths.VarDir()
	if !filepath.IsAbs(root) {
		// Docker takes a relative path as the name of a volume.
		return nil, errors.New("HOMELAB_ROOT precisa ser um caminho absoluto")
	}
	return &Deployer{
		Root:     root,
		GitBase:  "https://github.com",
		Hostname: hostname,
		Values:   NoValues{},
		Out:      out,
		Settle:   10 * time.Second,
	}, nil
}

// app is one app while a command holds its lock.
type app struct {
	*Deployer
	key    string
	allow  manifest.Allow // what the app list grants today
	dir    string         // apps/<key>
	state  *State
	known  bool     // the state file exists
	values []string // to hide from what Docker says
	lock   *os.File
}

const (
	running = "src"  // the worktree the containers use; its path never changes
	next    = "next" // the one where a version is checked and built
)

// openListed opens an app that is in the list, with what the list says of it.
func (d *Deployer) openListed(key, appsFile string) (*app, apps.App, error) {
	list, problems := apps.Load(appsFile)
	if len(problems) > 0 {
		return nil, apps.App{}, refusal("a lista de apps tem erro", problems)
	}
	listed, ok := list.Apps[key]
	if !ok {
		return nil, apps.App{}, fmt.Errorf("o app %q nao esta na lista", key)
	}
	a, err := d.open(key)
	if err != nil {
		return nil, apps.App{}, err
	}
	a.allow = listed.Allow
	return a, listed, nil
}

func (d *Deployer) open(key string) (*app, error) {
	if !manifest.HostLabel.MatchString(key) {
		return nil, fmt.Errorf("%q nao e a chave de um app", key)
	}
	a := &app{Deployer: d, key: key, dir: filepath.Join(d.Root, "apps", key)}
	if err := errors.Join(os.MkdirAll(a.dir, 0o755), os.MkdirAll(d.stateDir(), 0o700)); err != nil {
		return nil, err
	}
	var err error
	a.lock, err = lock(filepath.Join(d.stateDir(), key+".lock"), false)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, fmt.Errorf("outro comando ja esta mexendo no app %s", key)
	}
	if err != nil {
		return nil, err
	}
	if a.state, a.known, err = readState(a.stateFile()); err != nil {
		a.close()
		return nil, err
	}
	return a, nil
}

func (a *app) close() { unlock(a.lock) }

func (a *app) say(format string, args ...any) {
	fmt.Fprintf(a.Out, a.key+": "+format+"\n", args...)
}

// Deploy puts the `main` of the app up. appsFile is the list of apps.
func (d *Deployer) Deploy(ctx context.Context, key, appsFile string) error {
	a, listed, err := d.openListed(key, appsFile)
	if err != nil {
		return err
	}
	defer a.close()
	if err := a.undoInterrupted(ctx); err != nil {
		return err
	}
	if a.state.Paused {
		return fmt.Errorf("o app esta parado numa versao antiga. Para voltar a atualizar: homelab resume %s", key)
	}

	a.say("buscando a main de %s", listed.Repo)
	commit, err := a.fetch(ctx, listed.Repo)
	if err != nil {
		return err
	}
	r, err := a.build(ctx, commit, listed)
	if err != nil {
		return err
	}
	current := a.state.current()
	same := current != nil && current.Fingerprint == r.Fingerprint
	if err := a.swap(ctx, r); err != nil {
		if a.state.Swap == nil {
			a.dropImages(context.WithoutCancel(ctx), r.Images)
		}
		return err
	}

	before := slices.Clone(a.state.Versions)
	if same {
		// Only what the app does not use changed. Counting it as a version
		// would push out the one to go back to.
		a.state.Versions[a.state.Current].Commit = commit
	} else {
		// What is newer than the current version was left behind by a rollback.
		older := before[min(a.state.Current, len(before)):]
		r.DeployedAt = time.Now().UTC()
		a.state.Versions = append([]Version{r.Version}, older[:min(len(older), keptVersions-1)]...)
		a.state.Current = 0
	}
	a.state.Failure = nil
	if err := a.finish(ctx, before); err != nil {
		return err
	}
	a.say("versao %s no ar", short(commit))
	return nil
}

// Rollback puts up the version stored right before the current one, and stops
// Deploy from undoing it. The version has to fit what the list grants today,
// which may be less than when it first went up.
func (d *Deployer) Rollback(ctx context.Context, key, appsFile string) error {
	a, _, err := d.openListed(key, appsFile)
	if err != nil {
		return err
	}
	defer a.close()
	if err := a.undoInterrupted(ctx); err != nil {
		return err
	}
	target := a.state.Current + 1
	if target >= len(a.state.Versions) {
		return errors.New("nao ha versao anterior guardada")
	}
	v := a.state.Versions[target]
	if err := a.checkout(ctx, next, v.Commit); err != nil {
		return err
	}
	r, err := a.stored(ctx, next, v)
	if err != nil {
		return err
	}
	if len(r.refused) > 0 {
		return refusal("a versao "+short(v.Commit)+" nao passa mais na conferencia, e nada mudou no que esta no ar", r.refused)
	}
	if err := a.swap(ctx, r); err != nil {
		return err
	}
	a.state.Current, a.state.Paused = target, true
	if err := a.finish(ctx, nil); err != nil {
		return err
	}
	a.say("versao %s no ar. O app fica nela ate voce rodar: homelab resume %s", short(v.Commit), key)
	return nil
}

// Resume lets Deploy work again after a rollback. It changes nothing that runs.
func (d *Deployer) Resume(key string) error {
	a, err := d.open(key)
	if err != nil {
		return err
	}
	defer a.close()
	if !a.state.Paused {
		a.say("o app nao estava parado")
		return nil
	}
	a.state.Paused = false
	if err := a.save(); err != nil {
		return err
	}
	a.say("liberado. Para subir a main: homelab deploy %s", key)
	return nil
}

// release is a version ready to go up.
type release struct {
	Version
	env     []string
	timeout time.Duration
	idle    []string           // services in the file that no active profile turns on
	refused []manifest.Problem // only in a stored version: what the check says of it today
}

// build checks the commit and leaves its images ready, all of it in `next`.
func (a *app) build(ctx context.Context, commit string, listed apps.App) (*release, error) {
	if err := a.checkout(ctx, next, commit); err != nil {
		return nil, err
	}
	root := filepath.Join(a.dir, next)
	dir := filepath.Join(root, filepath.FromSlash(listed.Path))
	m, problems, _ := manifest.Load(ctx, dir, a.entry())
	if len(problems) > 0 {
		return nil, refusal("a versao "+short(commit)+" nao passou na conferencia", problems)
	}
	file, err := manifest.ComposeFile(dir)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(root, file)
	if err != nil {
		return nil, err
	}
	v := Version{Commit: commit, Compose: rel, Images: map[string]string{}}
	if m.Web != nil {
		v.Hosts.Web = m.Web.Host
	}
	if m.Front != nil {
		v.Hosts.Front = m.Front.Host
	}
	if err := a.freeHosts(v.Hosts); err != nil {
		return nil, err
	}
	if !a.known {
		if err := a.notRunningYet(ctx); err != nil {
			return nil, err
		}
	}

	r := &release{Version: v}
	if r.env, err = a.environment(ctx, m); err != nil {
		return nil, err
	}
	a.warn(m, r.env)
	config, err := a.inspect(ctx, r, root)
	if err != nil {
		return nil, err
	}
	if r.Mounts, err = config.mounts(root); err != nil {
		return nil, err
	}
	err = a.images(ctx, r, root, config)
	if err == nil {
		err = a.describe(ctx, r, file)
	}
	if err != nil {
		a.dropImages(context.WithoutCancel(ctx), r.Images)
		return nil, err
	}
	return r, nil
}

// notRunningYet refuses an app that somebody already runs by hand: the first
// deploy would replace its containers and take over its data.
func (a *app) notRunningYet(ctx context.Context) error {
	filter := "label=" + projectLabel + "=" + a.key
	containers, err := a.docker(ctx, nil, "ps", "--all", "--quiet", "--filter", filter)
	if err != nil {
		return err
	}
	volumes, err := a.docker(ctx, nil, "volume", "ls", "--quiet", "--filter", filter)
	if err != nil {
		return err
	}
	if containers+volumes != "" {
		return fmt.Errorf("ja existe container ou volume do projeto %s nesta maquina, e o deploy nao assume um app que ja roda", a.key)
	}
	return nil
}

// environment is what the app's compose file sees, and nothing else.
func (a *app) environment(ctx context.Context, m *manifest.Manifest) ([]string, error) {
	values, err := a.Values.Fetch(ctx, m)
	if err != nil {
		return nil, err
	}
	a.remember(values)

	host := sha256.Sum256([]byte(a.Hostname))
	env := []string{
		"HOMELAB_HOST_ID=" + hex.EncodeToString(host[:])[:12],
		// The attestation Docker adds by default gives the same build another
		// id every time, and every container would be recreated.
		"BUILDX_NO_DEFAULT_ATTESTATIONS=1",
	}
	var missing []string
	for _, name := range slices.Concat(m.Secrets, m.Config) {
		if _, ok := values[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("o app precisa de valores que o deploy ainda nao busca: %s", strings.Join(missing, ", "))
	}
	for _, name := range slices.Concat(m.Secrets, m.Config, m.OptionalSecrets, m.OptionalConfig) {
		if value, ok := values[name]; ok {
			env = append(env, name+"="+value)
		}
	}
	return env, nil
}

// warn names what the app asked for and does not get.
func (a *app) warn(m *manifest.Manifest, env []string) {
	for _, name := range slices.Concat(m.OptionalSecrets, m.OptionalConfig) {
		if !slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, name+"=") }) {
			a.say("aviso: %s e opcional e fica sem valor", name)
		}
	}
	var parts []string
	for _, part := range []struct {
		name  string
		asked bool
	}{{"web", m.Web != nil}, {"front", m.Front != nil}, {"snapshot", len(m.Snapshot) > 0}, {"checks", len(m.Checks) > 0}} {
		if part.asked {
			parts = append(parts, part.name)
		}
	}
	if len(parts) > 0 {
		a.say("aviso: o deploy ainda nao cuida de %s, que estao no cadastro", strings.Join(parts, ", "))
	}
}

// inspect asks Compose what the version turns on, and fills in the timeout and
// the idle services.
func (a *app) inspect(ctx context.Context, r *release, root string) (*model, error) {
	out, err := a.compose(ctx, r, root, "", "config", "--no-env-resolution", "--format", "json")
	if err != nil {
		return nil, err
	}
	m := &model{}
	if err := json.Unmarshal([]byte(out), m); err != nil {
		return nil, errors.New("saida inesperada de `docker compose config`")
	}
	if r.timeout, err = m.waitTimeout(); err != nil {
		return nil, err
	}
	all, err := a.compose(ctx, r, root, "", "--profile", "*", "config", "--services")
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Fields(all) {
		if _, on := m.Services[name]; !on {
			r.idle = append(r.idle, name)
		}
	}
	return m, nil
}

// imageComponent is what Docker takes in the name of an image.
var imageComponent = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

// images builds what the version builds, gives each image a tag that never
// moves, and downloads the rest.
func (a *app) images(ctx context.Context, r *release, root string, m *model) error {
	building, shared := map[string]string{}, map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(m.Services)) {
		s := m.Services[name]
		if len(s.Build) == 0 {
			r.Images[name] = s.Image
			continue
		}
		if !imageComponent.MatchString(name) {
			return fmt.Errorf("services.%s: um service com build precisa de um nome em minusculas, sem sinais repetidos", name)
		}
		building[name] = a.imageName(name) + ":build"
		if s.Image != "" {
			shared[s.Image] = name
		}
	}

	override := filepath.Join(a.dir, "build.yaml")
	if err := writeOverride(override, building, nil); err != nil {
		return err
	}
	if len(building) > 0 {
		a.say("construindo %s", short(r.Commit))
		if _, err := a.compose(ctx, r, root, override, "--progress", "plain", "build"); err != nil {
			return fmt.Errorf("a versao %s nao foi construida, e nada mudou no que esta no ar:\n%w", short(r.Commit), err)
		}
	}
	for name, image := range building {
		id, err := a.docker(ctx, nil, "image", "inspect", "--format", "{{.Id}}", image)
		if err != nil {
			return err
		}
		tag := a.imageName(name) + ":" + short(strings.TrimPrefix(id, "sha256:"))
		if _, err := a.docker(ctx, nil, "image", "tag", image, tag); err != nil {
			return err
		}
		if _, err := a.docker(ctx, nil, "image", "rm", image); err != nil {
			return err
		}
		r.Images[name] = tag
	}
	// A service may use, by name, the image that another one builds.
	for name, image := range r.Images {
		if builder, ok := shared[image]; ok {
			r.Images[name] = r.Images[builder]
		}
	}

	if err := writeOverride(override, r.Images, nil); err != nil {
		return err
	}
	if _, err := a.compose(ctx, r, root, override, "pull", "--quiet", "--ignore-buildable", "--policy", "missing"); err != nil {
		return fmt.Errorf("uma imagem nao foi baixada, e nada mudou no que esta no ar:\n%w", err)
	}
	return nil
}

// override is the only file we add to the app's own.
type override struct {
	Services map[string]overrideService `json:"services"`
}

type overrideService struct {
	Image  string            `json:"image,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
}

func overrideText(images, hashes map[string]string) (string, error) {
	o := override{Services: map[string]overrideService{}}
	for name, image := range images {
		o.Services[name] = overrideService{Image: image}
	}
	for name, hash := range hashes {
		s := o.Services[name]
		s.Labels = map[string]string{filesHashLabel: hash}
		o.Services[name] = s
	}
	b, err := json.MarshalIndent(o, "", "  ") // JSON is YAML too
	return string(b) + "\n", err
}

func writeOverride(file string, images, hashes map[string]string) error {
	text, err := overrideText(images, hashes)
	if err != nil {
		return err
	}
	return os.WriteFile(file, []byte(text), 0o600)
}

// describe writes the override of the version, and what tells it from others.
func (a *app) describe(ctx context.Context, r *release, file string) error {
	hashes := map[string]string{}
	for name, mounted := range r.Mounts {
		if len(mounted) == 0 {
			continue
		}
		hash, err := a.filesHash(ctx, r.Commit, mounted)
		if err != nil {
			return fmt.Errorf("services.%s: %w", name, err)
		}
		hashes[name] = hash
	}
	var err error
	if r.Override, err = overrideText(r.Images, hashes); err != nil {
		return err
	}
	compose, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(append(append(compose, 0), r.Override...))
	r.Fingerprint = hex.EncodeToString(sum[:])
	return nil
}

func (a *app) entry() *manifest.Entry { return &manifest.Entry{Key: a.key, Allow: a.allow} }

// stored gets a version that was up before ready to go up again. It passed the
// check back then, but the list may have changed: what the check says today is
// left in refused, for the caller to decide.
func (a *app) stored(ctx context.Context, worktree string, v Version) (*release, error) {
	root := filepath.Join(a.dir, worktree)
	m, refused, _ := manifest.Load(ctx, filepath.Dir(filepath.Join(root, v.Compose)), a.entry())
	if m == nil {
		return nil, refusal("o cadastro da versao "+short(v.Commit)+" nao pode ser lido", refused)
	}
	r := &release{Version: v, refused: refused}
	var err error
	if r.env, err = a.environment(ctx, m); err != nil {
		return nil, fmt.Errorf("versao %s: %w", short(v.Commit), err)
	}
	_, err = a.inspect(ctx, r, root)
	return r, err
}

// swap trades the running version for r. When r does not get healthy, the
// running one goes back up, and the error says both things. On success the
// caller records the version and calls finish.
func (a *app) swap(ctx context.Context, r *release) error {
	var back *release
	if current := a.state.current(); current != nil {
		// Found out now, and not after the running version is gone.
		var err error
		if back, err = a.stored(ctx, running, *current); err != nil {
			return fmt.Errorf("nao daria para voltar se a versao nova falhasse: %w", err)
		}
	}
	if err := a.begin(r.Version); err != nil {
		return err
	}
	a.say("subindo %s", short(r.Commit))
	failed := a.up(ctx, r)
	if failed == nil {
		return nil
	}

	if ctx.Err() != nil {
		failed = errors.New("o comando foi interrompido")
	}

	// Going back has to happen even when what failed was a Ctrl+C.
	ctx = context.WithoutCancel(ctx)
	a.state.Failure = &Failure{Commit: r.Commit, Reason: failed.Error(), At: time.Now().UTC()}
	outcome, err := a.restore(ctx, back)
	if err != nil {
		return fmt.Errorf("a versao %s falhou: %w\n%w", short(r.Commit), failed, err)
	}
	return fmt.Errorf("a versao %s falhou: %w\n%s", short(r.Commit), failed, outcome)
}

// undoInterrupted finishes going back from a swap that the machine stopped halfway.
func (a *app) undoInterrupted(ctx context.Context) error {
	if a.state.Swap == nil {
		return nil
	}
	a.say("a ultima troca foi interrompida, voltando antes de continuar")
	var back *release
	if current := a.state.current(); current != nil {
		if err := a.checkout(ctx, running, current.Commit); err != nil {
			return err
		}
		var err error
		if back, err = a.stored(ctx, running, *current); err != nil {
			return err
		}
	}
	if a.state.Failure == nil || a.state.Failure.Commit != a.state.Swap.Commit {
		a.state.Failure = &Failure{Commit: a.state.Swap.Commit, Reason: "a troca foi interrompida", At: time.Now().UTC()}
	}
	outcome, err := a.restore(ctx, back)
	if err != nil {
		return err
	}
	a.say("%s", outcome)
	return nil
}

// restore undoes the swap written in the state, and says what is up after it.
// While it fails, the swap stays written, so the next command tries again.
func (a *app) restore(ctx context.Context, back *release) (string, error) {
	swap := a.state.Swap
	if err := a.save(); err != nil { // the reason, before anything else fails
		return "", err
	}
	outcome := "Nada ficou no ar. Os volumes foram mantidos"
	if back == nil {
		if _, err := a.docker(ctx, nil, "compose", "-p", a.key, "down", "--remove-orphans"); err != nil {
			return "", fmt.Errorf("e nao deu para tirar os containers dela: %w", err)
		}
	} else {
		if err := a.dropStale(ctx, back.Version, swap.Commit); err != nil {
			return "", fmt.Errorf("e a volta para %s tambem falhou: %w", short(back.Commit), err)
		}
		if err := a.up(ctx, back); err != nil {
			return "", fmt.Errorf("e a volta para %s tambem falhou: %w", short(back.Commit), err)
		}
		// Refusing it would leave the app down, so it only gets said.
		if len(back.refused) > 0 {
			a.say("aviso: %s", refusal("a versao "+short(back.Commit)+" voltou, mas nao passa mais na conferencia", back.refused))
		}
		outcome = "Voltou para a versao " + short(back.Commit) + ", que esta no ar"
	}
	return outcome, a.finish(ctx, []Version{{Images: swap.Images}})
}

// dropStale removes the containers of the version we go back to whose files
// were changed by the other one. A folder that the other version deleted comes
// back as another folder, and a container from before would keep seeing the
// deleted one, while to Compose nothing about it changed.
func (a *app) dropStale(ctx context.Context, back Version, other string) error {
	stale := map[string]bool{}
	for name, mounted := range back.Mounts {
		if len(mounted) == 0 {
			continue
		}
		before, err := a.filesHash(ctx, back.Commit, mounted)
		if err != nil {
			return err
		}
		after, err := a.filesHash(ctx, other, mounted)
		stale[name] = err != nil || before != after
	}
	return a.remove(ctx, func(service string) bool { return stale[service] })
}

// up puts a version in `src` and waits until it is healthy. The error is the
// reason why it is not.
func (a *app) up(ctx context.Context, r *release) error {
	if err := a.checkout(ctx, running, r.Commit); err != nil {
		return err
	}
	override := filepath.Join(a.dir, "override.yaml")
	if err := os.WriteFile(override, []byte(r.Override), 0o600); err != nil {
		return err
	}
	_, err := a.compose(ctx, r, filepath.Join(a.dir, running), override, "--progress", "quiet",
		"up", "--detach", "--no-build",
		"--pull", "never", // a missing homelab/ image must not come from a registry
		"--wait", "--wait-timeout", strconv.Itoa(int((r.timeout+time.Second-1)/time.Second)),
		"--remove-orphans")
	if err != nil {
		if reason := a.diagnose(ctx); reason != "" {
			return errors.New(reason)
		}
		return err
	}
	// Compose leaves alone the containers of a service whose profile was
	// turned off, orphans or not.
	if err := a.remove(ctx, func(service string) bool { return slices.Contains(r.idle, service) }); err != nil {
		return err
	}
	return a.settle(ctx)
}

// finish closes the swap. before has the versions that may have left the state.
func (a *app) finish(ctx context.Context, before []Version) error {
	a.state.Swap = nil
	if err := a.save(); err != nil {
		return err
	}
	for _, v := range before {
		a.dropImages(ctx, v.Images)
	}
	return a.keepCommits(ctx)
}

func short(id string) string { return id[:min(12, len(id))] }
