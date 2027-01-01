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
	"homelab/internal/hostconfig"
	"homelab/internal/manifest"
	"homelab/internal/paths"
	"homelab/internal/route"
	"homelab/internal/secrets"
)

type Deployer struct {
	Root     string // where everything about the apps is kept
	GitBase  string // what comes before owner/name.git
	Hostname string
	Secrets  SecretSource
	Config   ConfigSource
	Out      io.Writer
	Settle   time.Duration                   // how long a version that came up is watched
	Checks   Checks                          // how the addresses in `checks` are asked for
	Free     func(dir string) (int64, error) // bytes left on the disk of dir; nil asks the system
	Routes   route.Settings                  // how the addresses that the gateway opens are proven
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
		Secrets:  secrets.FromEnvironment(),
		Config:   hostconfig.FromEnvironment(),
		Out:      out,
		Settle:   10 * time.Second,
		Checks:   defaultChecks(),
		Routes:   route.DefaultSettings(),
	}, nil
}

// app is one app while a command holds its lock.
type app struct {
	*Deployer
	key     string
	listed  apps.App      // what the app list says of it today
	list    string        // which list that was
	domain  string        // of that list
	gateway *apps.Gateway // of that list, or nil
	dir     string        // apps/<key>
	state   *State
	known   bool              // the state file exists
	swapped bool              // this command got as far as the swap
	byHand  bool              // somebody asked for this, and sees how it ends
	asked   map[string]bool   // secrets already looked for, by variable
	secret  map[string]string // the ones that were found
	hidden  []string          // to hide from what Docker says
	lock    *os.File
}

const (
	src  = "src"  // the worktree the containers use; its path never changes
	next = "next" // the one where a version is checked and built

	overrideFile = "override.yaml" // what we add to the compose file of src
)

// openListed opens an app that is in the list, with what the list says of it.
func (d *Deployer) openListed(key, appsFile string) (*app, error) {
	id := ListID(appsFile)
	list, problems := apps.Load(appsFile)
	if len(problems) > 0 {
		return nil, refusal("a lista de apps tem erro", problems)
	}
	listed, ok := list.Apps[key]
	if !ok {
		return nil, fmt.Errorf("o app %q nao esta na lista", key)
	}
	a, err := d.open(key)
	if err != nil {
		return nil, err
	}
	a.listed, a.list, a.domain, a.gateway = listed, id, list.Domain, list.Gateway
	return a, nil
}

func (d *Deployer) open(key string) (*app, error) {
	if err := validKey(key); err != nil {
		return nil, err
	}
	a := &app{Deployer: d, key: key, dir: filepath.Join(d.Root, "apps", key), asked: map[string]bool{}, secret: map[string]string{}}
	if err := errors.Join(os.MkdirAll(a.dir, 0o755), os.MkdirAll(d.stateDir(), 0o700), d.makeCatalogDir()); err != nil {
		return nil, err
	}
	var err error
	a.lock, err = lock(filepath.Join(d.stateDir(), key+".lock"), false)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, &Busy{key}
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

func validKey(key string) error {
	if !manifest.HostLabel.MatchString(key) {
		return fmt.Errorf("%q nao e a chave de um app", key)
	}
	return nil
}

func (a *app) close() { unlock(a.lock) }

func (a *app) say(format string, args ...any) {
	fmt.Fprintf(a.Out, a.key+": "+format+"\n", args...)
}

// Deploy puts the `main` of the app up. appsFile is the list of apps.
func (d *Deployer) Deploy(ctx context.Context, key, appsFile string) error {
	return d.deploy(ctx, key, appsFile, "")
}

// deploy puts up the `main`, or nothing if only is given and is another commit.
func (d *Deployer) deploy(ctx context.Context, key, appsFile, only string) error {
	a, err := d.openListed(key, appsFile)
	if err != nil {
		return err
	}
	defer a.close()
	if only != "" {
		// Asked under the lock, for whoever turned it off in the meantime.
		if a.state.Follow == nil || !a.state.Follow.On || a.listed.Manual {
			return ErrNotFollowed
		}
	}
	a.byHand = only == ""
	if err := a.undoInterrupted(ctx); err != nil {
		return err
	}
	if a.state.Paused {
		return fmt.Errorf("o app esta parado numa versao antiga. Para voltar a atualizar: homelab resume %s", key)
	}

	a.say("buscando a main de %s", a.listed.Repo)
	commit, err := a.fetch(ctx, a.listed.Repo)
	if err != nil {
		return err
	}
	if only != "" {
		if commit != only {
			return ErrMoved
		}
		if f := a.state.Failure; f != nil && f.Commit == commit && f.Interrupted > 1 {
			return a.giveUp(commit, final(errors.New("a troca para ela foi interrompida duas vezes, e pode ser ela que derruba a maquina")))
		}
	}
	return a.giveUp(commit, a.deployCommit(ctx, commit, only != ""))
}

// giveUp writes a failure of the commit itself down, for those that happen
// before the swap. The swap writes its own.
func (a *app) giveUp(commit string, err error) error {
	var f *Final
	// Without a state yet, writing one would say that the app is ours, and the
	// next deploy would take over one that somebody runs by hand.
	if !errors.As(err, &f) || a.swapped || !a.known {
		return err
	}
	failure := a.failed(commit, err.Error(), true)
	var same *fellBefore
	failure.Same = errors.As(err, &same)
	return errors.Join(err, a.save())
}

// fellBefore is a commit that is the version that already fell in the swap.
// Trying it would take the app down again for the same end.
type fellBefore struct{ fell Fell }

func (e *fellBefore) Error() string {
	reason, _, _ := strings.Cut(e.fell.Reason, "\n")
	return fmt.Sprintf("e a mesma versao que falhou em %s, e nao foi tentada de novo: %s", short(e.fell.Commit), reason)
}

// deployCommit does the rest once the commit is here. With pinned, the `main`
// has to be still that commit when the swap starts.
func (a *app) deployCommit(ctx context.Context, commit string, pinned bool) error {
	r, err := a.check(ctx, commit)
	if err != nil {
		return err
	}
	if !a.known {
		if err := a.notRunningYet(ctx); err != nil {
			return err
		}
	}
	back, err := a.running(ctx)
	if err != nil {
		return err
	}
	if err := a.fill(ctx, r, back); err != nil {
		return err
	}
	a.warn(r)
	if err := a.build(ctx, r); err != nil {
		return err
	}
	if pinned {
		now, err := a.fetch(ctx, a.listed.Repo)
		if err == nil && now != commit {
			err = ErrMoved
		}
		if f := a.state.Failure; err == nil && f != nil && f.Fell.is(r.Version, a.list) {
			err = final(&fellBefore{*f.Fell})
		}
		if err != nil {
			a.dropImages(context.WithoutCancel(ctx), r.Images)
			return err
		}
	}
	current := a.state.current()
	same := current != nil && current.Fingerprint == r.Fingerprint
	if err := a.swap(ctx, r, back); err != nil {
		if a.state.Swap == nil {
			a.dropImages(context.WithoutCancel(ctx), r.Images)
		}
		return err
	}

	before := slices.Clone(a.state.Versions)
	if same {
		// Only a setting, or something the app does not use, changed. Counting
		// it as a version would push out the one to go back to.
		v := &a.state.Versions[a.state.Current]
		v.Commit, v.Config, v.Web, v.Title, v.About = commit, r.Config, r.Web, r.Title, r.About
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
	a.prune()
	a.say("versao %s no ar", short(commit))
	a.routeAfterSwap(ctx)
	return nil
}

// Rollback puts up the version stored right before the current one, and stops
// Deploy from undoing it. The version has to fit what the list grants today,
// which may be less than when it first went up.
func (d *Deployer) Rollback(ctx context.Context, key, appsFile string) error {
	a, err := d.openListed(key, appsFile)
	if err != nil {
		return err
	}
	defer a.close()
	a.byHand = true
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
	back, err := a.running(ctx)
	if err != nil {
		return err
	}
	if err := a.fill(ctx, r, back); err != nil {
		return err
	}
	if _, err := a.inspect(ctx, r); err != nil {
		return err
	}
	if err := a.swap(ctx, r, back); err != nil {
		return err
	}
	a.state.Current, a.state.Paused = target, true
	if err := a.finish(ctx, nil); err != nil {
		return err
	}
	a.prune()
	a.say("versao %s no ar. O app fica nela ate voce rodar: homelab resume %s", short(v.Commit), key)
	a.routeAfterSwap(ctx)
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
	manifest *manifest.Manifest
	root     string   // the worktree it was read from
	env      []string // set by fill, like all below by inspect
	timeout  time.Duration
	idle     []string           // services in the file that no active profile turns on
	volumes  map[string]string  // what Docker calls each volume of the file
	off      []string           // optional settings that are empty on purpose
	stored   bool               // it was up before
	refused  []manifest.Problem // only in a stored version: what the check says of it today
}

// check puts the commit in `next` and refuses what cannot go up.
func (a *app) check(ctx context.Context, commit string) (*release, error) {
	if err := a.checkout(ctx, next, commit); err != nil {
		return nil, err
	}
	root := filepath.Join(a.dir, next)
	dir := filepath.Join(root, filepath.FromSlash(a.listed.Path))
	m, problems, _ := manifest.Load(ctx, dir, a.entry())
	if ctx.Err() != nil {
		return nil, ctx.Err() // and whatever it says is because of that
	}
	if len(problems) > 0 {
		return nil, final(refusal("a versao "+short(commit)+" nao passou na conferencia", problems))
	}
	file, err := manifest.ComposeFile(dir)
	if err != nil {
		return nil, final(err)
	}
	rel, err := filepath.Rel(root, file)
	if err != nil {
		return nil, err
	}
	v := Version{Commit: commit, Compose: rel, Images: map[string]string{}, Title: m.Title, About: m.About}
	if m.Web != nil {
		v.Hosts.Web, v.Web = m.Web.Host, webOf(m)
	}
	if m.Front != nil {
		v.Hosts.Front = m.Front.Host
	}
	if err := a.freeHosts(v.Hosts); err != nil {
		return nil, err
	}
	return &release{Version: v, manifest: m, root: root}, nil
}

// build leaves everything the version needs ready, without touching the one
// that is up.
func (a *app) build(ctx context.Context, r *release) error {
	config, err := a.inspect(ctx, r)
	if err != nil {
		return final(err)
	}
	if r.Mounts, err = config.mounts(r.root); err != nil {
		return final(err)
	}
	err = a.images(ctx, r, config)
	if err == nil {
		err = a.describe(ctx, r)
	}
	if err != nil {
		a.dropImages(context.WithoutCancel(ctx), r.Images)
	}
	return err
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
		return fmt.Errorf("ja existe container ou volume do projeto %s nesta maquina, e o deploy nao assume um app que ja roda. Para ver se da para assumir: homelab adopt %s", a.key, a.key)
	}
	return nil
}

// warn names what the app asked for and does not get.
func (a *app) warn(r *release) {
	m := r.manifest
	for _, name := range slices.Concat(m.OptionalSecrets, m.OptionalConfig) {
		if !r.has(name) && !slices.Contains(r.off, name) {
			a.say("aviso: %s e opcional e fica sem valor", name)
		}
	}
	var parts []string
	for _, part := range []struct {
		name  string
		asked bool
	}{{"web", m.Web != nil && a.gateway == nil}, {"front", m.Front != nil}} {
		if part.asked {
			parts = append(parts, part.name)
		}
	}
	if len(parts) > 0 {
		a.say("aviso: o deploy ainda nao cuida de %s, que estao no cadastro", strings.Join(parts, ", "))
	}
}

// inspect asks Compose what the version turns on, and fills in the timeout, the
// idle services and the names of the volumes.
func (a *app) inspect(ctx context.Context, r *release) (*model, error) {
	out, err := a.compose(ctx, r, r.root, "", "config", "--no-env-resolution", "--format", "json")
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
	if out, err = a.compose(ctx, r, r.root, "", "--profile", "*", "config", "--no-env-resolution", "--format", "json"); err != nil {
		return nil, err
	}
	all := &model{}
	if err := json.Unmarshal([]byte(out), all); err != nil {
		return nil, errors.New("saida inesperada de `docker compose config`")
	}
	r.idle, r.volumes = nil, map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(all.Services)) {
		if _, on := m.Services[name]; !on {
			r.idle = append(r.idle, name)
		}
	}
	for name, volume := range all.Volumes {
		r.volumes[name] = volume.Name
	}
	return m, nil
}

// imageComponent is what Docker takes in the name of an image.
var imageComponent = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

// images builds what the version builds, gives each image a tag that never
// moves, and downloads the rest.
func (a *app) images(ctx context.Context, r *release, m *model) error {
	building, shared := map[string]string{}, map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(m.Services)) {
		s := m.Services[name]
		if len(s.Build) == 0 {
			r.Images[name] = s.Image
			continue
		}
		if !imageComponent.MatchString(name) {
			return final(fmt.Errorf("services.%s: um service com build precisa de um nome em minusculas, sem sinais repetidos", name))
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
		if _, err := a.compose(ctx, r, r.root, override, "--progress", "plain", "build"); err != nil {
			return final(fmt.Errorf("a versao %s nao foi construida, e nada mudou no que esta no ar:\n%w", short(r.Commit), err))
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
	if _, err := a.compose(ctx, r, r.root, override, "pull", "--quiet", "--ignore-buildable", "--policy", "missing"); err != nil {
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
func (a *app) describe(ctx context.Context, r *release) error {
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
	compose, err := os.ReadFile(filepath.Join(r.root, r.Compose))
	if err != nil {
		return err
	}
	sum := sha256.Sum256(append(append(compose, 0), r.Override...))
	r.Fingerprint = hex.EncodeToString(sum[:])
	return nil
}

func (a *app) entry() *manifest.Entry {
	return &manifest.Entry{Key: a.key, Allow: a.listed.Allow, SecretsProject: a.listed.SecretsProject != nil}
}

// stored gets a version that was up before ready for fill. It passed the check
// back then, but the list may have changed: what the check says today is left
// in refused, for the caller to decide.
func (a *app) stored(ctx context.Context, worktree string, v Version) (*release, error) {
	root := filepath.Join(a.dir, worktree)
	m, refused, _ := manifest.Load(ctx, filepath.Dir(filepath.Join(root, v.Compose)), a.entry())
	if m == nil {
		return nil, refusal("o cadastro da versao "+short(v.Commit)+" nao pode ser lido", refused)
	}
	return &release{Version: v, manifest: m, root: root, stored: true, refused: refused}, nil
}

// running gets the version that is up, to go back to it. There is none (nil)
// before the first deploy.
func (a *app) running(ctx context.Context) (*release, error) {
	current := a.state.current()
	if current == nil {
		return nil, nil
	}
	return a.stored(ctx, src, *current)
}

// swap trades the running version, back, for r, and copies the data in
// between when the code is another. When r does not get healthy, or an address
// stops answering with it, back goes up again, and the error says both things. On success the caller records the
// version and calls finish.
func (a *app) swap(ctx context.Context, r, back *release) error {
	var volumes []volumeSetup
	var snapshot string
	var bytes int64
	if back != nil {
		// Found out now, and not after the running version is gone.
		if _, err := a.inspect(ctx, back); err != nil {
			return fmt.Errorf("nao daria para voltar se a versao nova falhasse: %w", err)
		}
		if back.Fingerprint != r.Fingerprint {
			var err error
			if volumes, err = a.kept(ctx, back, r); err != nil {
				return err
			}
		}
	}
	if len(volumes) > 0 {
		var err error
		if bytes, err = a.roomFor(ctx, back, volumes); err != nil {
			return fmt.Errorf("a copia dos dados nao comecou, e nada mudou no que esta no ar: %w", err)
		}
		snapshot = a.newSnapshotName(back.Commit, "")
	}
	checking := len(r.manifest.Checks) > 0 && a.touches(ctx, r, back)
	var answers map[string]answer
	if checking {
		var err error
		if answers, err = a.answeredBefore(ctx, r, back); err != nil {
			return err
		}
	}
	if err := a.begin(r.Version, snapshot); err != nil {
		return err
	}
	var failed error
	if snapshot != "" {
		if failed = a.copyBefore(ctx, back, volumes, bytes); failed != nil && ctx.Err() == nil {
			failed = fmt.Errorf("os dados nao foram copiados: %w", failed)
		}
	}
	if failed == nil {
		a.say("subindo %s", short(r.Commit))
		if failed = a.up(ctx, r); failed == nil && checking {
			failed = a.verify(ctx, r, answers)
		}
		if failed == nil {
			if len(r.manifest.Checks) == 0 {
				a.state.Unanswered = nil
			}
			return nil
		}
	}

	if ctx.Err() != nil {
		failed = errors.New("o comando foi interrompido")
	}

	// Going back has to happen even when what failed was a Ctrl+C.
	stopped := ctx.Err() != nil
	failure := a.failed(r.Commit, failed.Error(), !stopped)
	if !stopped && !r.stored { // a rollback that failed says nothing of the `main`
		failure.Fell = &Fell{Commit: r.Commit, Reason: failed.Error(), Fingerprint: r.Fingerprint, Config: r.Config, List: a.list}
	}
	var outcome string
	var err error
	if stopped {
		err = a.clear(context.WithoutCancel(ctx))
	}
	if err == nil {
		outcome, err = a.restore(context.WithoutCancel(ctx), back)
	}
	if err != nil {
		err = fmt.Errorf("a versao %s falhou: %w\n%w", short(r.Commit), failed, err)
	} else {
		outcome += a.verifyBack(ctx, answers)
		err = fmt.Errorf("a versao %s falhou: %w\n%s", short(r.Commit), failed, outcome)
	}
	if stopped {
		return err
	}
	return final(err)
}

// undoInterrupted cleans up after a command that was killed, and finishes going
// back from a swap that the machine stopped halfway.
func (a *app) undoInterrupted(ctx context.Context) error {
	if err := a.sweep(ctx); err != nil {
		return err
	}
	if a.state.Swap == nil {
		return nil
	}
	a.say("a ultima troca foi interrompida, voltando antes de continuar")
	if current := a.state.current(); current != nil {
		if err := a.checkout(ctx, src, current.Commit); err != nil {
			return err
		}
	}
	back, err := a.running(ctx)
	if err != nil {
		return err
	}
	if back != nil {
		if err := a.fill(ctx, nil, back); err != nil {
			return err
		}
		if _, err := a.inspect(ctx, back); err != nil {
			return err
		}
	}
	if swap := a.state.Swap; !swap.ByHand {
		if a.state.Failure == nil || a.state.Failure.Commit != swap.Commit {
			a.failed(swap.Commit, "a troca foi interrompida", false)
		}
		if a.state.Failure.At.Before(swap.StartedAt) || a.state.Failure.Interrupted == 0 {
			a.state.Failure.Interrupted++
			a.state.Failure.At = time.Now().UTC()
		}
	}
	if err := a.clear(ctx); err != nil {
		return err
	}
	if a.state.Swap.ByHand {
		if err := a.trade(ctx, back); a.state.Swap != nil {
			return err
		} else if err != nil {
			a.say("aviso: %s", err)
		}
		return nil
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
		why, err := a.goBack(ctx, back)
		if err != nil {
			return "", fmt.Errorf("e a volta para %s tambem falhou: %w", short(back.Commit), err)
		}
		// Refusing it would leave the app down, so it only gets said.
		if len(back.refused) > 0 {
			a.say("aviso: %s", refusal("a versao "+short(back.Commit)+" voltou, mas nao passa mais na conferencia", back.refused))
		}
		outcome = "Voltou para a versao " + short(back.Commit) + ", que esta no ar"
		if swap.Restored {
			outcome += fmt.Sprintf(".\nEla nao subiu com os dados que a outra deixou, entao voltaram os da copia %s. Os outros estao na copia %s", swap.Snapshot, swap.LeftOut)
		} else if why != nil {
			a.say("aviso: %s", why)
		}
	}
	return outcome, a.finish(ctx, []Version{{Images: swap.Images}})
}

// clear removes every container of the app, after something was cut short.
// Compose replaces one by making the new one beside it first, and when it finds
// both it may leave the old one stopped and say that all is well.
//
// Docker may still be doing the last thing it was asked for, so a container can
// be gone when its turn comes. Then it is worth looking again.
func (a *app) clear(ctx context.Context) error {
	for try := 1; ; try++ {
		err := a.remove(ctx, func(string) bool { return true })
		if err == nil || try == 5 || ctx.Err() != nil {
			return err
		}
		time.Sleep(500 * time.Millisecond)
	}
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

// unhealthy is a version that went up and is not well, and says which service.
type unhealthy string

func (u unhealthy) Error() string { return string(u) }

// up puts a version in `src` and waits until it is healthy. The error is the
// reason why it is not.
func (a *app) up(ctx context.Context, r *release) error {
	if err := a.checkout(ctx, src, r.Commit); err != nil {
		return err
	}
	override := filepath.Join(a.dir, overrideFile)
	if err := os.WriteFile(override, []byte(r.Override), 0o600); err != nil {
		return err
	}
	_, err := a.compose(ctx, r, filepath.Join(a.dir, src), override, "--progress", "quiet",
		"up", "--detach", "--no-build",
		"--pull", "never", // a missing homelab/ image must not come from a registry
		"--wait", "--wait-timeout", strconv.Itoa(int((r.timeout+time.Second-1)/time.Second)),
		"--remove-orphans")
	if err != nil {
		if reason := a.diagnose(ctx, r); reason != "" {
			return unhealthy(reason)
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
