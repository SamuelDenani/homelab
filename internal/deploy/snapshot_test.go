package deploy

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// withData is the usual app, with its volume in the registration.
func (w *world) withData() string {
	return strings.Replace(w.compose(""), "title: Demo", "title: Demo, snapshot: [data]", 1)
}

func (w *world) firstWithData() string {
	w.Helper()
	commit := w.commit(map[string]string{"compose.yaml": w.withData(), "conf/text": "one"})
	w.must(w.deploy())
	return commit
}

func (w *world) snapshots() []Snapshot {
	w.Helper()
	all, err := w.d.Snapshots(w.key)
	w.must(err)
	return all
}

// only returns the one copy of a kind.
func (w *world) only(isReplaced bool) Snapshot {
	w.Helper()
	all := slices.DeleteFunc(w.snapshots(), func(s Snapshot) bool { return s.Replaced() != isReplaced })
	if len(all) != 1 {
		w.Fatalf("copies with replaced = %v: %+v", isReplaced, all)
	}
	return all[0]
}

func (w *world) restore(name string, yes bool) error {
	return w.d.Restore(context.Background(), w.key, w.appsFile, name, yes)
}

func (w *world) run(args ...string) string {
	w.Helper()
	return docker(append([]string{"exec", w.id("app"), "/app"}, args...)...)
}

func (w *world) startedAt() string {
	return docker("inspect", "--format", "{{.State.StartedAt}}", w.id("app"))
}

// inTar is the content of a file of the copy of the only volume.
func (w *world) inTar(s Snapshot, name string) string {
	w.Helper()
	f, err := os.Open(filepath.Join(w.d.snapshotsDir(w.key), s.Name, w.key+"_data.tar"))
	w.must(err)
	defer f.Close()
	for r := tar.NewReader(f); ; {
		h, err := r.Next()
		w.must(err)
		if h.Name == "snapshot/"+name {
			var b bytes.Buffer
			_, err := b.ReadFrom(r)
			w.must(err)
			return b.String()
		}
	}
}

func (w *world) database(version string) map[string]string {
	return map[string]string{
		"sqlite":     string(sqlite),
		"Dockerfile": "FROM scratch\nCOPY --chmod=755 sqlite /sqlite\nCOPY version /version\nENTRYPOINT [\"/sqlite\"]\n",
		"compose.yaml": strings.NewReplacer("[CMD, /app, healthy]", "[CMD, /sqlite, rows]").
			Replace(w.withData()),
		"conf/text": "one",
		"version":   version,
	}
}

func (w *world) rows() string { return docker("exec", w.id("app"), "/sqlite", "rows") }

func TestDataOfABrokenVersionStay(t *testing.T) {
	w := newWorld(t)
	v1 := w.commit(w.database("v1"))
	w.must(w.deploy())
	w.equal("rows", w.rows(), "ok; v1")
	if all := w.snapshots(); len(all) != 0 {
		t.Errorf("copies after the first deploy = %+v", all)
	}

	w.commit(map[string]string{"version": "v2 breaks"})
	w.fails(w.deploy(), "Voltou para a versao "+short(v1))
	w.equal("rows", w.rows(), "ok; v1; v2 breaks; v1")
	s := w.only(false)
	if s.Commit != v1 || s.Bytes == 0 || len(w.snapshots()) != 1 {
		t.Errorf("copies = %+v", w.snapshots())
	}
	if out := w.out.String(); strings.Contains(out, "ainda nao cuida") || !strings.Contains(out, "copia "+s.Name+" pronta em ") {
		t.Errorf("output:\n%s", out)
	}
}

func TestDataThatAVersionDamagedComeBack(t *testing.T) {
	w := newWorld(t)
	v1 := w.commit(w.database("v1"))
	w.must(w.deploy())
	volume := docker("volume", "inspect", "--format", "{{json .Labels}}", w.key+"_data")
	w.commit(map[string]string{"version": "v2 damages and breaks"})
	err := w.deploy()
	w.fails(err, "Voltou para a versao "+short(v1), "voltaram os da copia "+w.only(false).Name, "Os outros estao na copia "+w.only(true).Name)
	w.equal("rows", w.rows(), "ok; v1; v1")
	w.equal("damaged file", w.inTar(w.only(true), "app.db"), "not a database anymore, v2 damages and breaks")
	w.equal("labels of the volume", docker("volume", "inspect", "--format", "{{json .Labels}}", w.key+"_data"), volume)
	if s := w.state(); s.Swap != nil || s.current().Commit != v1 || s.Failure == nil {
		t.Errorf("state = %+v", s)
	}
}

// seeded deploys an app that is not root, in a volume that is not root's.
func (w *world) seeded() {
	w.Helper()
	w.commit(map[string]string{
		"compose.yaml":    strings.Replace(w.withData(), "build: .\n", "build: .\n    user: \"1234:2345\"\n", 1),
		"conf/text":       "one",
		"data/from-image": "x",
		// The image also has files where the copy is made.
		"Dockerfile": dockerfile + "COPY --chown=1234:2345 --chmod=700 data /data\nCOPY data /snapshot\n",
	})
	w.must(w.deploy())
	w.equal("seed", w.run("seed"), "")
}

func TestRestoreBringsEverythingBackAsItWas(t *testing.T) {
	w := newWorld(t)
	w.seeded()
	before := w.run("tree")
	for _, want := range []string{"/data dgrwxr-x--- 1234 2345", "/data/private -rw------- 1234 2345 2 1000000000", "../private"} {
		if !strings.Contains(before, want) {
			t.Fatalf("no %q in\n%s", want, before)
		}
	}
	v2 := w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	w.equal("after", w.run("write", "/data/private", "changed"), "")
	w.run("write", "/data/new", "new")

	s := w.only(false)
	started, tree := w.startedAt(), w.run("tree")
	w.must(w.restore(s.Name, false))
	if out := w.out.String(); !strings.Contains(out, w.key+"_data") || !strings.Contains(out, "homelab restore "+w.key+" "+s.Name+" --yes") {
		t.Errorf("output:\n%s", out)
	}
	w.equal("start of the app, without --yes", w.startedAt(), started)
	w.equal("files, without --yes", w.run("tree"), tree)
	if len(w.snapshots()) != 1 || w.state().Swap != nil {
		t.Errorf("copies = %+v", w.snapshots())
	}

	w.must(w.restore(s.Name, true))
	w.equal("files", w.run("tree"), before)
	w.equal("content", w.cat("app", "/data/private"), "p")
	w.equal("write after it", w.run("write", "/data/another", "x"), "")
	w.equal("version", w.cat("app", "/version"), "v2")
	r := w.only(true)
	w.equal("what was there", w.inTar(r, "hard"), "changed")
	if r.Commit != v2 || !strings.Contains(w.out.String(), "ficou na copia "+r.Name) {
		t.Errorf("replaced = %+v, output:\n%s", r, w.out)
	}
	if s := w.state(); s.Swap != nil || s.current().Commit != v2 || s.Failure != nil {
		t.Errorf("state = %+v", s)
	}

	// What a restore left out is a copy like the others.
	w.must(w.restore(r.Name, true))
	w.equal("file from the replaced copy", w.cat("app", "/data/new"), "new")

	w.out.Reset()
	w.must(w.d.ListSnapshots(w.key))
	if lines := strings.Split(strings.TrimSpace(w.out.String()), "\n"); len(lines) != 3 || !strings.Contains(lines[2], s.Name) || strings.Contains(lines[2], "tirou do lugar") || !strings.Contains(lines[0], "tirou do lugar") {
		t.Errorf("list:\n%s", w.out)
	}
	for path, want := range map[string]os.FileMode{"": 0o700, snapshotFile: 0o600, w.key + "_data.tar": 0o600} {
		info, err := os.Stat(filepath.Join(w.d.snapshotsDir(w.key), s.Name, path))
		w.must(err)
		if info.Mode().Perm() != want {
			t.Errorf("mode of %q = %v", path, info.Mode())
		}
	}
}

func TestOnlyAnotherVersionCopiesTheData(t *testing.T) {
	w := newWorld(t)
	fake := w.bitwarden()
	fake.HasSecrets(w.secret("A", "a"))
	w.gh.HasVariables(map[string]string{"B": "b"})
	w.commit(map[string]string{"compose.yaml": strings.Replace(w.with("secrets: [A], config: [B]", "A", "B"), "title: Demo", "title: Demo, snapshot: [data]", 1), "conf/text": "one"})
	w.must(w.deploy())
	id, started := w.id("app"), w.startedAt()

	w.commit(map[string]string{"notes.md": "words"})
	w.must(w.deploy())
	w.equal("container after a commit of words", w.id("app")+w.startedAt(), id+started)
	fake.HasSecrets(w.secret("A", "a2"))
	w.must(w.deploy())
	w.gh.HasVariables(map[string]string{"B": "b2"})
	w.must(w.deploy())
	w.equal("values", w.env("app", "A")+w.env("app", "B"), "a2b2")
	if all := w.snapshots(); len(all) != 0 || strings.Contains(w.out.String(), "copiando") {
		t.Errorf("copies = %+v\n%s", all, w.out)
	}

	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	w.only(false)
	w.must(w.rollback())
	if all := w.snapshots(); len(all) != 2 || all[0].Commit != w.state().Versions[0].Commit {
		t.Errorf("copies after the rollback = %+v", all)
	}
}

func TestAppWithoutSnapshotIsNotCopied(t *testing.T) {
	w := newWorld(t)
	w.first()
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	if _, err := os.Stat(filepath.Join(w.d.Root, "snapshots")); err == nil {
		t.Error("there is a folder of copies")
	}
}

func TestNoRoomForTheCopy(t *testing.T) {
	w := newWorld(t)
	w.firstWithData()
	id, started := w.id("app"), w.startedAt()
	w.commit(map[string]string{"version": "v2"})
	w.d.Free = func(string) (int64, error) { return 100, nil }
	w.fails(w.deploy(), "nada mudou no que esta no ar", "falta espaco", "tem 0.1 KB")
	w.equal("container", w.id("app")+w.startedAt(), id+started)
	if s := w.state(); s.Swap != nil || len(w.snapshots()) != 0 || len(w.images()) != 1 {
		t.Errorf("state = %+v, copies = %+v, images = %v", s, w.snapshots(), w.images())
	}
}

func TestCopyThatFailsBringsTheAppBack(t *testing.T) {
	w := newWorld(t)
	v1 := w.firstWithData()
	w.commit(map[string]string{"version": "v2"})
	dir := w.d.snapshotsDir(w.key)
	// After the measure, the folder of the copies turns into a file.
	w.d.Free = func(string) (int64, error) {
		w.must(os.Remove(dir))
		w.must(os.WriteFile(dir, nil, 0o600))
		return 1 << 40, nil
	}
	w.fails(w.deploy(), "os dados nao foram copiados", "Voltou para a versao "+short(v1))
	w.equal("version", w.cat("app", "/version"), "v1")
	if s := w.state(); s.Swap != nil || len(w.images()) != 1 {
		t.Errorf("state = %+v, images = %v", s, w.images())
	}
	w.must(os.Remove(dir))
	w.d.Free = nil
	w.must(w.deploy())
	w.equal("version", w.cat("app", "/version"), "v2")
}

func TestCancelledCopy(t *testing.T) {
	w := newWorld(t)
	v1 := w.firstWithData()
	w.commit(map[string]string{"version": "v2"})
	ctx, cancel := context.WithCancel(context.Background())
	w.d.Free = func(string) (int64, error) { cancel(); return 1 << 40, nil }
	w.fails(w.d.Deploy(ctx, w.key, w.appsFile), "o comando foi interrompido", "Voltou para a versao "+short(v1))
	w.equal("version", w.cat("app", "/version"), "v1")
	if all := w.snapshots(); len(all) != 0 {
		t.Errorf("copies = %+v", all)
	}
}

// The image of v1 is gone, which says nothing about the data.
func TestDataStayWhenTheVersionCannotEvenStart(t *testing.T) {
	w := newWorld(t)
	w.firstWithData()
	w.commit(map[string]string{"version": "broken"})
	a, r, back, volumes := w.halfway()
	ctx := context.Background()
	w.must(a.copyBefore(ctx, back, volumes, 0))
	_ = a.up(ctx, r)
	a.close()
	image := back.Images["app"]
	docker("image", "tag", image, image+"-kept")
	docker("image", "rm", "--force", image)
	w.fails(w.rollback(), image)
	if s := w.state(); len(w.snapshots()) != 1 || s.Swap == nil || s.Swap.Restore != nil || strings.Contains(w.out.String(), "Voltando os da copia") {
		t.Errorf("copies = %+v, state = %+v", w.snapshots(), s)
	}
	docker("image", "tag", image+"-kept", image)
	docker("image", "rm", image+"-kept")
	w.fails(w.rollback(), "nao ha versao anterior")
	w.equal("version", w.cat("app", "/version"), "v1")
	w.equal("copies", w.only(false).Name, w.snapshots()[0].Name)
}

func TestDamagedCopyIsRefused(t *testing.T) {
	w := newWorld(t)
	w.firstWithData()
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	s := w.only(false)
	file := filepath.Join(w.d.snapshotsDir(w.key), s.Name, w.key+"_data.tar")
	b, err := os.ReadFile(file)
	w.must(err)
	w.must(os.WriteFile(file, b[:len(b)/2], 0o600))
	id, started := w.id("app"), w.startedAt()
	w.fails(w.restore(s.Name, true), "esta estragada")
	w.equal("container", w.id("app")+w.startedAt(), id+started)
	w.fails(w.restore("20200101-000000-abcdef", true), "nao existe", "homelab snapshots "+w.key)
	w.fails(w.restore("../"+s.Name, true), "nao e o nome de uma copia")
	if s := w.state(); s.Swap != nil {
		t.Errorf("state = %+v", s)
	}
}

// halfway opens the app and gets v2 ready, as Deploy does up to the swap.
func (w *world) halfway() (a *app, r, back *release, volumes []volumeSetup) {
	w.Helper()
	ctx := context.Background()
	a, err := w.d.openListed(w.key, w.appsFile)
	w.must(err)
	commit, err := a.fetch(ctx, a.listed.Repo)
	w.must(err)
	r, err = a.check(ctx, commit)
	w.must(err)
	back, err = a.running(ctx)
	w.must(err)
	w.must(a.fill(ctx, r, back))
	w.must(a.build(ctx, r))
	_, err = a.inspect(ctx, back)
	w.must(err)
	volumes, err = a.kept(ctx, back, r)
	w.must(err)
	w.must(a.begin(r.Version, a.newSnapshotName(back.Commit, "")))
	return a, r, back, volumes
}

func TestInterruptedWhileCopying(t *testing.T) {
	w := newWorld(t)
	w.firstWithData()
	w.commit(map[string]string{"version": "v2"})
	a, _, _, _ := w.halfway()
	docker("compose", "-p", w.key, "stop")
	half := a.snapshotDir(partial + a.state.Swap.Snapshot)
	w.must(os.MkdirAll(half, 0o700))
	w.must(os.WriteFile(filepath.Join(half, w.key+"_data.tar"), []byte("half"), 0o600))
	docker("create", "--label", helperLabel+"="+w.key, "--label", projectLabel+"=", w.state().current().Images["app"], "x")
	a.close()

	w.fails(w.rollback(), "nao ha versao anterior")
	w.equal("version", w.cat("app", "/version"), "v1")
	if _, err := os.Stat(half); err == nil || len(w.snapshots()) != 0 || w.state().Swap != nil {
		t.Errorf("copies = %+v, state = %+v", w.snapshots(), w.state())
	}
	w.must(w.deploy())
	w.equal("version", w.cat("app", "/version"), "v2")
}

func TestInterruptedAfterTheDataWereDamaged(t *testing.T) {
	w := newWorld(t)
	w.commit(w.database("v1"))
	w.must(w.deploy())
	v2 := w.commit(map[string]string{"version": "v2 damages"})
	a, r, back, volumes := w.halfway()
	w.must(a.copyBefore(context.Background(), back, volumes, 0))
	if err := a.up(context.Background(), r); err == nil {
		t.Fatal("v2 is healthy")
	}
	a.close()

	w.fails(w.rollback(), "nao ha versao anterior")
	w.equal("rows", w.rows(), "ok; v1; v1")
	w.equal("damaged file", w.inTar(w.only(true), "app.db"), "not a database anymore, v2 damages")
	if s := w.state(); s.Swap != nil || s.Failure == nil || s.Failure.Commit != v2 {
		t.Errorf("state = %+v", s)
	}
}

func TestInterruptedWhileRestoring(t *testing.T) {
	for name, byHand := range map[string]bool{"in a swap": false, "by hand": true} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.commit(w.database("v1"))
			w.must(w.deploy())
			w.commit(map[string]string{"version": "v2 damages"})
			a, r, back, volumes := w.halfway()
			ctx := context.Background()
			w.must(a.copyBefore(ctx, back, volumes, 0))
			_ = a.up(ctx, r)
			swap := a.state.Swap
			swap.Restore = &Restore{From: swap.Snapshot, Replaced: a.newSnapshotName(r.Commit, replaced)}
			if swap.ByHand = byHand; byHand {
				swap.Snapshot, swap.Commit = swap.Restore.Replaced, back.Commit
			}
			w.must(a.save())
			docker("compose", "-p", w.key, "down")
			w.must(a.takeSnapshot(ctx, back, swap.Restore.Replaced, r.Commit, volumes))
			docker("volume", "rm", w.key+"_data")
			docker("volume", "create", w.key+"_data") // empty, and without its labels
			a.close()

			w.fails(w.rollback(), "nao ha versao anterior")
			w.equal("rows", w.rows(), "ok; v1; v1")
			w.equal("damaged file", w.inTar(w.only(true), "app.db"), "not a database anymore, v2 damages")
			w.equal("project of the volume", docker("volume", "inspect", "--format", `{{index .Labels "`+projectLabel+`"}}`, w.key+"_data"), w.key)
			if s := w.state(); s.Swap != nil || (s.Failure == nil) != byHand {
				t.Errorf("state = %+v", s)
			}
		})
	}
}

func TestRestoreOfDataTheVersionCannotUse(t *testing.T) {
	w := newWorld(t)
	w.commit(w.database("v1"))
	w.must(w.deploy())
	w.commit(map[string]string{"version": "v2 damages and breaks"})
	w.fails(w.deploy(), "Voltou para a versao")
	damaged := w.only(true)
	w.fails(w.restore(damaged.Name, true), "a copia nao serviu", "com os dados de antes")
	w.equal("rows", w.rows(), "ok; v1; v1; v1")
	if s := w.state(); s.Swap != nil {
		t.Errorf("state = %+v", s)
	}
}

func TestVolumeThatSomebodyElseUses(t *testing.T) {
	w := newWorld(t)
	w.firstWithData()
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	stranger := docker("create", "--label", projectLabel+"=", "--volume", w.key+"_data:/x", w.state().current().Images["app"], "serve")
	defer docker("rm", "--force", stranger)
	w.run("write", "/data/new", "new")
	w.fails(w.restore(w.only(false).Name, true), "em uso por um container de fora do app", "com os dados de antes")
	w.equal("data", w.cat("app", "/data/new"), "new")
}

// oldSnapshots makes n empty copies of a kind, from years ago.
func oldSnapshots(t *testing.T, d *Deployer, key, suffix string, n int) {
	t.Helper()
	for i := range n {
		dir := filepath.Join(d.snapshotsDir(key), fmt.Sprintf("20200101-00000%d-aaaaaaaaaaaa%s", i, suffix))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, snapshotFile), []byte(`{"commit":"aaaaaaaaaaaa"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheSixthCopyDeletesTheFirst(t *testing.T) {
	w := newWorld(t)
	w.firstWithData()
	count := func(what string, plain, left int) {
		t.Helper()
		kinds := map[bool]int{}
		for _, s := range w.snapshots() {
			kinds[s.Replaced()]++
		}
		if kinds[false] != plain || kinds[true] != left {
			t.Errorf("%s: %+v", what, w.snapshots())
		}
	}
	oldSnapshots(t, w.d, w.key, "", 5)
	oldSnapshots(t, w.d, w.key, replaced, 5)
	w.commit(map[string]string{"version": "broken"})
	w.fails(w.deploy(), "Voltou")
	count("after a failure nothing goes", 6, 5)

	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	count("after a deploy", 5, 5)
	if all := w.snapshots(); strings.HasPrefix(all[0].Name, "2020") || !strings.HasSuffix(all[len(all)-1].Name, replaced) || strings.Contains(fmt.Sprint(all), "20200101-000001-aaaaaaaaaaaa ") {
		t.Errorf("copies = %+v", all)
	}
	w.must(w.restore(w.snapshots()[0].Name, true))
	count("after a restore", 5, 5)
	entries, err := os.ReadDir(w.d.snapshotsDir(w.key))
	w.must(err)
	if len(entries) != 10 {
		t.Errorf("entries = %v", entries)
	}
}

func TestPruneSparesWhatTheStateCites(t *testing.T) {
	d := &Deployer{Root: t.TempDir(), Out: &bytes.Buffer{}}
	a := &app{Deployer: d, key: "demo", state: &State{Swap: &Swap{Snapshot: "20200101-000000-aaaaaaaaaaaa", Restore: &Restore{From: "20200101-000001-aaaaaaaaaaaa", Replaced: "20200101-000000-aaaaaaaaaaaa-replaced"}}}}
	oldSnapshots(t, d, "demo", "", 8)
	oldSnapshots(t, d, "demo", replaced, 8)
	a.prune()
	all, err := d.Snapshots("demo")
	if err != nil || len(all) != 5+2+5+1 {
		t.Errorf("%v, copies = %+v", err, all)
	}
}

func TestTarCheck(t *testing.T) {
	var whole bytes.Buffer
	w := tar.NewWriter(&whole)
	if err := w.WriteHeader(&tar.Header{Name: "a", Size: 2000, Mode: 0o600}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(make([]byte, 2000)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for n, good := range map[int]bool{whole.Len(): true, 1000: false, 700: false} {
		c := newTarCheck()
		if _, err := c.Write(whole.Bytes()[:n]); err != nil {
			t.Fatal(err)
		}
		if err := c.Close(); (err == nil) != good {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
}

// Images carry the labels of the project that built them, and so would the
// helper.
func TestHelperIsNotAContainerOfTheApp(t *testing.T) {
	w := newWorld(t)
	w.firstWithData()
	a, err := w.d.open(w.key)
	w.must(err)
	defer a.close()
	ctx := context.Background()
	w.must(a.withVolume(ctx, &release{Version: *a.state.current()}, w.key+"_data", "ro,nocopy", func(string) error {
		all, err := a.containers(ctx)
		if len(all) != 1 {
			t.Errorf("containers of the app = %+v", all)
		}
		return err
	}))
}
