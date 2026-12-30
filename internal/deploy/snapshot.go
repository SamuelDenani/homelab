package deploy

import (
	"archive/tar"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	keptSnapshots = 5 // of each kind, the replaced ones being the other kind
	replaced      = "-replaced"
	partial       = ".partial-" // a folder that is not a whole snapshot, yet or anymore
	snapshotFile  = "snapshot.json"
	// helperLabel marks the containers that are never started and only give
	// docker cp a way into a volume. Its value is the app.
	helperLabel = "homelab.snapshot-helper"
)

// Snapshot is a copy of the volumes of an app, taken while it was stopped.
type Snapshot struct {
	Name    string           `json:"-"`      // of its folder: date, commit, and whether it is a replaced one
	Commit  string           `json:"commit"` // the version that had been using the data
	At      time.Time        `json:"at"`
	Bytes   int64            `json:"bytes"`
	Volumes []SnapshotVolume `json:"volumes"`
}

type SnapshotVolume struct {
	volumeSetup
	File   string `json:"file"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// volumeSetup is what it takes to make a volume again the way it was. It also
// reads what `docker volume inspect` says.
type volumeSetup struct {
	Name    string            `json:"name"`
	Driver  string            `json:"driver"`
	Labels  map[string]string `json:"labels,omitempty"`
	Options map[string]string `json:"options,omitempty"`
}

var snapshotName = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{4,12}(` + replaced + `)?$`)

// Replaced reports whether it holds data that a restore took out of the way.
func (s Snapshot) Replaced() bool { return strings.HasSuffix(s.Name, replaced) }

func (d *Deployer) snapshotsDir(key string) string { return filepath.Join(d.Root, "snapshots", key) }

func (a *app) snapshotDir(name string) string { return filepath.Join(a.snapshotsDir(a.key), name) }

// newSnapshotName gives a name nobody has. Two swaps never fit in a second, but
// the clock may be set back.
func (a *app) newSnapshotName(commit, suffix string) string {
	for at := time.Now().UTC(); ; at = at.Add(time.Second) {
		name := at.Format("20060102-150405-") + short(commit) + suffix
		if _, err := os.Lstat(a.snapshotDir(name)); err != nil {
			return name
		}
	}
}

func readSnapshot(dir string) (*Snapshot, error) {
	b, err := os.ReadFile(filepath.Join(dir, snapshotFile))
	if err != nil {
		return nil, err
	}
	s := &Snapshot{Name: filepath.Base(dir)}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("o %s de %s nao pode ser lido: %w", snapshotFile, s.Name, err)
	}
	return s, nil
}

// Snapshots lists the copies of an app, newest first.
func (d *Deployer) Snapshots(key string) ([]Snapshot, error) {
	if err := validKey(key); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(d.snapshotsDir(key))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var all []Snapshot
	for _, entry := range entries {
		if !snapshotName.MatchString(entry.Name()) {
			continue
		}
		s, err := readSnapshot(filepath.Join(d.snapshotsDir(key), entry.Name()))
		if err != nil {
			return nil, err
		}
		all = append(all, *s)
	}
	slices.SortFunc(all, func(x, y Snapshot) int { return cmp.Compare(y.Name, x.Name) })
	return all, nil
}

// ListSnapshots shows them on the screen.
func (d *Deployer) ListSnapshots(key string) error {
	all, err := d.Snapshots(key)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		fmt.Fprintf(d.Out, "%s: nenhuma copia guardada\n", key)
	}
	for _, s := range all {
		kind := ""
		if s.Replaced() {
			kind = "  dados que uma restauracao tirou do lugar"
		}
		fmt.Fprintf(d.Out, "%s  %s  commit %s  %s%s\n", s.Name, s.At.Local().Format("2006-01-02 15:04"), short(s.Commit), size(s.Bytes), kind)
	}
	return nil
}

func size(bytes int64) string {
	switch {
	case bytes >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(bytes)/(1<<30))
	case bytes >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(bytes)/(1<<20))
	}
	return fmt.Sprintf("%.1f KB", float64(bytes)/(1<<10))
}

// kept lists, by name, the volumes that a swap between the two versions has to
// copy first: what either of them asks for and is already there.
func (a *app) kept(ctx context.Context, versions ...*release) ([]volumeSetup, error) {
	names := map[string]bool{}
	for _, r := range versions {
		for _, volume := range r.manifest.Snapshot {
			name := r.volumes[volume]
			if name == "" {
				return nil, fmt.Errorf("nao deu para saber o nome do volume %s no Docker", volume)
			}
			names[name] = true
		}
	}
	return a.existing(ctx, slices.Sorted(maps.Keys(names)))
}

// existing tells how each of the volumes was made, leaving out those that do
// not exist.
func (a *app) existing(ctx context.Context, names []string) ([]volumeSetup, error) {
	if len(names) == 0 {
		return nil, nil
	}
	out, err := a.docker(ctx, nil, "volume", "ls", "--quiet")
	if err != nil {
		return nil, err
	}
	all := strings.Fields(out)
	names = slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !slices.Contains(all, name) })
	if len(names) == 0 {
		return nil, nil
	}
	if out, err = a.docker(ctx, nil, append([]string{"volume", "inspect"}, names...)...); err != nil {
		return nil, err
	}
	var volumes []volumeSetup
	if err := json.Unmarshal([]byte(out), &volumes); err != nil {
		return nil, errors.New("saida inesperada de `docker volume inspect`")
	}
	return volumes, nil
}

// withVolume makes a container of the app that is never started, with the
// volume at /snapshot, and removes it when use is done. nocopy keeps Docker
// from filling an empty volume with what the image has there.
func (a *app) withVolume(ctx context.Context, r *release, volume, options string, use func(id string) error) (err error) {
	image, err := a.localImage(ctx, r)
	if err != nil {
		return err
	}
	id, err := a.docker(ctx, nil, "create", "--pull", "never", "--network", "none",
		"--label", helperLabel+"="+a.key,
		// The image has these from its build, and with them this would be
		// taken for a container of the app.
		"--label", projectLabel+"=", "--label", serviceLabel+"=",
		"--volume", volume+":/snapshot:"+options, image, "x")
	if err != nil {
		return err
	}
	defer func() {
		// --volumes only takes the nameless ones that the image declares.
		_, rmErr := a.docker(context.WithoutCancel(ctx), nil, "rm", "--force", "--volumes", id)
		if err == nil {
			err = rmErr
		}
	}()
	return use(id)
}

// localImage is any image of the version that is here.
func (a *app) localImage(ctx context.Context, r *release) (string, error) {
	var err error
	for _, service := range slices.Sorted(maps.Keys(r.Images)) {
		if _, err = a.docker(ctx, nil, "image", "inspect", "--format", "{{.Id}}", r.Images[service]); err == nil {
			return r.Images[service], nil
		}
	}
	return "", fmt.Errorf("nenhuma imagem da versao %s esta na maquina: %w", short(r.Commit), err)
}

// sweep removes what a command that was killed left behind.
func (a *app) sweep(ctx context.Context) error {
	ids, err := a.docker(ctx, nil, "ps", "--all", "--quiet", "--filter", "label="+helperLabel+"="+a.key)
	if err != nil {
		return err
	}
	if ids != "" {
		if _, err := a.docker(ctx, nil, append([]string{"rm", "--force", "--volumes"}, strings.Fields(ids)...)...); err != nil {
			return err
		}
	}
	halves, err := filepath.Glob(a.snapshotDir(partial + "*"))
	if err != nil {
		return err
	}
	for _, half := range halves {
		if err := os.RemoveAll(half); err != nil {
			return err
		}
	}
	return nil
}

// export writes the whole volume to w. Asking for /snapshot, and not for
// /snapshot/., is what keeps the owner and the mode of its root.
func (a *app) export(ctx context.Context, r *release, volume string, w io.Writer) error {
	return a.withVolume(ctx, r, volume, "ro,nocopy", func(id string) error {
		return a.stream(ctx, nil, nil, w, "cp", "--archive", id+":/snapshot", "-")
	})
}

type counter int64

func (c *counter) Write(p []byte) (int, error) {
	*c += counter(len(p))
	return len(p), nil
}

// roomFor refuses when the disk could not take the copy and then, if it has to
// be put back, another one of what it replaces. It reads the volumes while the
// app runs, so nothing has stopped yet.
func (a *app) roomFor(ctx context.Context, r *release, volumes []volumeSetup) (int64, error) {
	var bytes counter
	for _, v := range volumes {
		if err := a.export(ctx, r, v.Name, &bytes); err != nil {
			return 0, fmt.Errorf("nao deu para medir o volume %s: %w", v.Name, err)
		}
	}
	dir := a.snapshotsDir(a.key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	free := a.Free
	if free == nil {
		free = freeBytes
	}
	have, err := free(dir)
	if err != nil {
		return 0, err
	}
	if need := 2 * int64(bytes); have < need {
		return 0, fmt.Errorf("falta espaco em %s para a copia dos dados: precisa de %s livres e tem %s", dir, size(need), size(have))
	}
	return int64(bytes), nil
}

func freeBytes(dir string) (int64, error) {
	var disk syscall.Statfs_t
	if err := syscall.Statfs(dir, &disk); err != nil {
		return 0, err
	}
	return int64(disk.Bavail) * int64(disk.Bsize), nil
}

// takeSnapshot copies the volumes, with nobody writing to them. The folder
// only gets its name when everything in it reached the disk.
func (a *app) takeSnapshot(ctx context.Context, r *release, name, commit string, volumes []volumeSetup) (err error) {
	dir := a.snapshotDir(partial + name)
	if err := errors.Join(os.RemoveAll(dir), os.MkdirAll(dir, 0o700)); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	s := Snapshot{Commit: commit, At: time.Now().UTC(), Volumes: []SnapshotVolume{}}
	for _, setup := range volumes {
		v := SnapshotVolume{volumeSetup: setup, File: setup.Name + ".tar"}
		if err := a.copyVolume(ctx, r, filepath.Join(dir, v.File), &v); err != nil {
			return fmt.Errorf("o volume %s nao foi copiado: %w", v.Name, err)
		}
		s.Bytes += v.Bytes
		s.Volumes = append(s.Volumes, v)
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := writeSynced(filepath.Join(dir, snapshotFile), func(w io.Writer) error {
		_, err := w.Write(append(b, '\n'))
		return err
	}); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	if err := os.Rename(dir, a.snapshotDir(name)); err != nil {
		return err
	}
	return syncDir(a.snapshotsDir(a.key))
}

// copyVolume copies one volume and fills in what tells the file from a damaged one.
func (a *app) copyVolume(ctx context.Context, r *release, file string, v *SnapshotVolume) error {
	sum, bytes := sha256.New(), counter(0)
	err := writeSynced(file, func(w io.Writer) error {
		check := newTarCheck()
		err := a.export(ctx, r, v.Name, io.MultiWriter(w, sum, &bytes, check))
		return errors.Join(err, check.Close())
	})
	v.Bytes, v.SHA256 = int64(bytes), hex.EncodeToString(sum.Sum(nil))
	return err
}

// tarCheck reads what is written to it as a tar, up to the end. Docker says so
// when it breaks off, but not when a file changed size while it was read.
type tarCheck struct {
	*io.PipeWriter
	done chan error
}

func newTarCheck() *tarCheck {
	r, w := io.Pipe()
	c := &tarCheck{PipeWriter: w, done: make(chan error, 1)}
	go func() {
		files, err := tar.NewReader(r), error(nil)
		for err == nil {
			_, err = files.Next()
		}
		if errors.Is(err, io.EOF) {
			err = nil
		}
		_, _ = io.Copy(io.Discard, r) // never holds the copy back
		c.done <- err
	}()
	return c
}

func (c *tarCheck) Close() error {
	c.PipeWriter.Close()
	if err := <-c.done; err != nil {
		return fmt.Errorf("a copia saiu incompleta: %w", err)
	}
	return nil
}

func writeSynced(file string, write func(io.Writer) error) error {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(write(f), f.Sync(), f.Close())
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// wholeSnapshot reads a copy and refuses one whose files are not what was
// written back then.
func (a *app) wholeSnapshot(name string) (*Snapshot, error) {
	if !snapshotName.MatchString(name) {
		return nil, fmt.Errorf("%q nao e o nome de uma copia. Para ver as que existem: homelab snapshots %s", name, a.key)
	}
	s, err := readSnapshot(a.snapshotDir(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("a copia %s nao existe. Para ver as que existem: homelab snapshots %s", name, a.key)
	}
	if err != nil {
		return nil, err
	}
	for _, v := range s.Volumes {
		f, err := os.Open(filepath.Join(a.snapshotDir(name), filepath.Base(v.File)))
		if err != nil {
			return nil, err
		}
		sum := sha256.New()
		_, err = io.Copy(sum, f)
		f.Close()
		if err != nil {
			return nil, err
		}
		if hex.EncodeToString(sum.Sum(nil)) != v.SHA256 {
			return nil, fmt.Errorf("a copia %s esta estragada: %s nao e mais o arquivo que foi gravado", name, v.File)
		}
	}
	return s, nil
}

func (a *app) hasSnapshot(name string) bool {
	if name == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(a.snapshotDir(name), snapshotFile))
	return err == nil
}

// copyBefore stops the app and copies the volumes under the name that the
// state already has.
func (a *app) copyBefore(ctx context.Context, back *release, volumes []volumeSetup, bytes int64) error {
	a.say("copiando os dados, %s, com o app parado", size(bytes))
	start := time.Now()
	if _, err := a.docker(ctx, nil, "compose", "-p", a.key, "stop"); err != nil {
		return err
	}
	if err := a.takeSnapshot(ctx, back, a.state.Swap.Snapshot, back.Commit, volumes); err != nil {
		return err
	}
	a.say("copia %s pronta em %s", a.state.Swap.Snapshot, time.Since(start).Round(100*time.Millisecond))
	return nil
}

// goBack puts back up the version that was running, with the data it finds.
// Only when it does not get healthy with them does the copy of the swap come
// back, once. why tells what was wrong with the data that were left out.
func (a *app) goBack(ctx context.Context, back *release) (why, err error) {
	swap := a.state.Swap
	if swap.Restore != nil {
		if why = a.restoreData(ctx, back); why != nil && swap.Restore != nil {
			return nil, why // the volumes are neither one thing nor the other
		}
		if why != nil {
			ctx = context.WithoutCancel(ctx) // the app has to come back all the same
		}
	}
	if err := a.dropStale(ctx, back.Version, swap.Commit); err != nil {
		return nil, err
	}
	err = a.up(ctx, back)
	if err == nil || swap.Restored || !a.hasSnapshot(swap.Snapshot) {
		return why, err
	}
	var sick unhealthy
	switch {
	case ctx.Err() != nil && swap.ByHand:
		err = errors.New("o comando foi interrompido")
		ctx = context.WithoutCancel(ctx)
	case ctx.Err() != nil || !errors.As(err, &sick):
		return nil, err // says nothing about the data
	}
	why = err
	a.say("a versao %s nao subiu com estes dados: %s. Voltando os da copia %s", short(back.Commit), why, swap.Snapshot)
	swap.Restore = &Restore{From: swap.Snapshot}
	if !strings.HasSuffix(swap.Snapshot, replaced) { // else what is there came from a copy
		swap.Restore.Replaced = a.newSnapshotName(swap.Commit, replaced)
	}
	if err := a.restoreData(ctx, back); err != nil {
		return nil, fmt.Errorf("%w\ne os dados da copia %s nao voltaram: %w", why, swap.Snapshot, err)
	}
	return why, a.up(ctx, back)
}

// restoreData does what Swap.Restore says, from the start, however far an
// earlier try went. When it cannot, the data from before go back, and it only
// stays written while the volumes are halfway.
func (a *app) restoreData(ctx context.Context, back *release) error {
	swap := a.state.Swap
	if err := a.save(); err != nil {
		return err
	}
	failed := a.replaceVolumes(ctx, back)
	if failed == nil {
		swap.Restored = swap.Restore.From == swap.Snapshot
		if swap.Restore.Replaced != "" {
			swap.LeftOut = swap.Restore.Replaced
		}
		swap.Restore = nil
		return a.save()
	}
	if ctx.Err() != nil {
		failed = errors.New("o comando foi interrompido")
	}
	before := swap.Restore.Replaced
	if before == "" {
		return failed
	}
	if a.hasSnapshot(before) {
		a.say("%s. Devolvendo os dados de antes", failed)
		swap.Restore = &Restore{From: before}
		if err := errors.Join(a.save(), a.replaceVolumes(context.WithoutCancel(ctx), back)); err != nil {
			return fmt.Errorf("%w\ne os dados de antes, na copia %s, tambem nao voltaram: %w", failed, before, err)
		}
	}
	swap.Restored = before == swap.Snapshot
	swap.Restore = nil
	return errors.Join(failed, a.save())
}

// replaceVolumes trades what the volumes hold for a copy. Nothing is touched
// before the copy proves whole, the volumes are free and what they hold is
// copied too.
func (a *app) replaceVolumes(ctx context.Context, back *release) error {
	todo := *a.state.Swap.Restore
	s, err := a.wholeSnapshot(todo.From)
	if err != nil {
		return err
	}
	if _, err := a.docker(ctx, nil, "compose", "-p", a.key, "down", "--remove-orphans"); err != nil {
		return err
	}
	var names []string
	for _, v := range s.Volumes {
		names = append(names, v.Name)
		users, err := a.docker(ctx, nil, "ps", "--all", "--filter", "volume="+v.Name, "--format", "{{.Names}}")
		if err != nil {
			return err
		}
		if users != "" {
			return fmt.Errorf("o volume %s esta em uso por um container de fora do app: %s", v.Name, strings.Join(strings.Fields(users), ", "))
		}
	}
	setups := map[string]volumeSetup{}
	for _, v := range s.Volumes {
		setups[v.Name] = v.volumeSetup
	}
	if todo.Replaced != "" {
		// In a second try the volumes may already be halfway, but then this
		// copy is there.
		if !a.hasSnapshot(todo.Replaced) {
			there, err := a.existing(ctx, names)
			if err != nil {
				return err
			}
			if err := a.takeSnapshot(ctx, back, todo.Replaced, a.state.Swap.Commit, there); err != nil {
				return err
			}
		}
		before, err := readSnapshot(a.snapshotDir(todo.Replaced))
		if err != nil {
			return err
		}
		for _, v := range before.Volumes {
			setups[v.Name] = v.volumeSetup
		}
	}
	for _, v := range s.Volumes {
		if err := a.refill(ctx, back, setups[v.Name], a.snapshotDir(filepath.Join(s.Name, filepath.Base(v.File)))); err != nil {
			return fmt.Errorf("o volume %s nao foi restaurado: %w", v.Name, err)
		}
	}
	return nil
}

// refill makes the volume again, the same but for what the tar has.
func (a *app) refill(ctx context.Context, r *release, setup volumeSetup, file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	there, err := a.existing(ctx, []string{setup.Name})
	if err != nil {
		return err
	}
	if len(there) > 0 {
		if _, err := a.docker(ctx, nil, "volume", "rm", setup.Name); err != nil {
			return err
		}
	}
	create := []string{"volume", "create", "--driver", setup.Driver}
	for _, key := range slices.Sorted(maps.Keys(setup.Labels)) {
		create = append(create, "--label", key+"="+setup.Labels[key])
	}
	for _, key := range slices.Sorted(maps.Keys(setup.Options)) {
		create = append(create, "--opt", key+"="+setup.Options[key])
	}
	if _, err := a.docker(ctx, nil, append(create, setup.Name)...); err != nil {
		return err
	}
	return a.withVolume(ctx, r, setup.Name, "nocopy", func(id string) error {
		return a.stream(ctx, nil, f, io.Discard, "cp", "--archive", "-", id+":/")
	})
}

// prune keeps the last copies of each kind. Losing one of the old ones is not
// worth failing for.
func (a *app) prune() {
	all, err := a.Snapshots(a.key)
	if err != nil {
		a.say("aviso: as copias antigas nao foram apagadas: %v", err)
		return
	}
	seen := map[bool]int{}
	for _, s := range all {
		if seen[s.Replaced()]++; seen[s.Replaced()] <= keptSnapshots || a.cites(s.Name) {
			continue
		}
		// Without its name first, so that a half deleted one is never taken
		// for whole.
		gone := a.snapshotDir(partial + s.Name)
		if err := errors.Join(os.Rename(a.snapshotDir(s.Name), gone), os.RemoveAll(gone)); err != nil {
			a.say("aviso: a copia %s nao foi apagada: %v", s.Name, err)
		}
	}
}

// cites reports whether the state still needs the copy.
func (a *app) cites(name string) bool {
	swap := a.state.Swap
	return swap != nil && (swap.Snapshot == name || swap.Restore != nil && (swap.Restore.From == name || swap.Restore.Replaced == name))
}

// Restore puts the data of a copy back, and leaves the version as it is.
// Without yes it only tells what it would do.
func (d *Deployer) Restore(ctx context.Context, key, appsFile, name string, yes bool) error {
	a, err := d.openListed(key, appsFile)
	if err != nil {
		return err
	}
	defer a.close()
	if yes {
		if err := a.undoInterrupted(ctx); err != nil {
			return err
		}
	} else if a.state.Swap != nil {
		return errors.New("a ultima troca foi interrompida. O proximo comando que mexe no app volta dela antes, e com --yes este tambem")
	}
	current := a.state.current()
	if current == nil {
		return errors.New("o app nunca subiu nesta maquina, entao nao ha versao para usar os dados")
	}
	s, err := a.wholeSnapshot(name)
	if err != nil {
		return err
	}
	if !yes {
		a.say("a copia %s tem %s, de %s, feita com a versao %s", name, size(s.Bytes), s.At.Local().Format("2006-01-02 15:04"), short(s.Commit))
		for _, v := range s.Volumes {
			a.say("  o volume %s seria trocado inteiro pelo que esta nela", v.Name)
		}
		a.say("o app para durante a troca, o que esta nos volumes hoje fica guardado em outra copia, e a versao continua a %s", short(current.Commit))
		a.say("nada mudou. Para fazer: homelab restore %s %s --yes", key, name)
		return nil
	}

	back, err := a.running(ctx)
	if err != nil {
		return err
	}
	if err := a.fill(ctx, nil, back); err != nil {
		return err
	}
	if _, err := a.inspect(ctx, back); err != nil {
		return err
	}
	var names []string
	for _, v := range s.Volumes {
		names = append(names, v.Name)
	}
	there, err := a.existing(ctx, names)
	if err != nil {
		return err
	}
	if _, err := a.roomFor(ctx, back, there); err != nil {
		return err
	}
	before := a.newSnapshotName(current.Commit, replaced)
	a.state.Swap = &Swap{
		Commit: current.Commit, Hosts: current.Hosts, StartedAt: time.Now().UTC(),
		ByHand: true, Snapshot: before, Restore: &Restore{From: name, Replaced: before},
	}
	a.say("trocando os dados pelos da copia %s", name)
	if err := a.trade(ctx, back); err != nil {
		return err
	}
	a.prune()
	return nil
}

// trade does a restore asked for by hand, or what is left of one. If the app
// does not get healthy with the copy, it goes back to the data it had.
func (a *app) trade(ctx context.Context, back *release) error {
	leftOut := a.state.Swap.Snapshot
	why, err := a.goBack(ctx, back)
	if err != nil {
		return fmt.Errorf("a restauracao parou no meio, e o proximo comando no app continua dela: %w", err)
	}
	if err := a.finish(context.WithoutCancel(ctx), nil); err != nil {
		return err
	}
	if why != nil {
		return fmt.Errorf("a copia nao serviu: %w\nO app esta no ar com os dados de antes, na versao %s", why, short(back.Commit))
	}
	a.say("os dados da copia voltaram, e a versao %s esta no ar com eles. O que estava la ficou na copia %s", short(back.Commit), leftOut)
	return nil
}
