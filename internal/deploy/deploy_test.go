package deploy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab/internal/manifest"
)

// The tests here use Docker and git for real. The only image is made of a
// binary built right here, so nothing is downloaded.

var binary []byte

func TestMain(m *testing.M) {
	code := func() int {
		if exec.Command("docker", "info").Run() == nil {
			dir, err := os.MkdirTemp("", "app")
			if err != nil {
				panic(err)
			}
			defer os.RemoveAll(dir)
			build := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", filepath.Join(dir, "app"), "./testdata/app")
			build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
			if out, err := build.CombinedOutput(); err != nil {
				panic(string(out))
			}
			if binary, err = os.ReadFile(filepath.Join(dir, "app")); err != nil {
				panic(err)
			}
		}
		return m.Run()
	}()
	os.Exit(code)
}

type world struct {
	*testing.T
	d        *Deployer
	key      string
	origin   string // the app's repo, as if it were on the internet
	appsFile string
	out      *bytes.Buffer
}

func newWorld(t *testing.T) *world {
	t.Helper()
	if binary == nil {
		if os.Getenv("CI") != "" {
			t.Fatal("docker is required on CI")
		}
		t.Skip("docker not available")
	}
	t.Parallel()
	random := make([]byte, 5)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	return addApp(t, root, "test-"+hex.EncodeToString(random))
}

// addApp makes an app under root, which other apps may share.
func addApp(t *testing.T, root, key string) *world {
	t.Helper()
	out := &bytes.Buffer{}
	w := &world{T: t, key: key, origin: filepath.Join(root, "origin/someone", key+".git"), appsFile: filepath.Join(root, key+".yml"), out: out}
	w.d = &Deployer{Root: filepath.Join(root, "var"), GitBase: filepath.Join(root, "origin"), Hostname: "test", Values: NoValues{}, Out: out, Settle: time.Second}
	w.list("")
	w.must(os.MkdirAll(w.origin, 0o755))
	w.git("init", "--quiet", "--initial-branch=main")
	w.write(map[string]string{
		"app":        string(binary),
		"version":    "v1",
		"Dockerfile": "FROM scratch\nCOPY --chmod=755 app /app\nCOPY version /version\nENTRYPOINT [\"/app\"]\n",
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("output:\n%s", out)
		}
		_ = exec.Command("docker", "compose", "-p", key, "down", "--volumes", "--remove-orphans", "--timeout", "0").Run()
		if images := w.images(); len(images) > 0 {
			_ = exec.Command("docker", append([]string{"image", "rm", "--force"}, images...)...).Run()
		}
	})
	return w
}

func (w *world) must(err error) {
	w.Helper()
	if err != nil {
		w.Fatal(err)
	}
}

func (w *world) list(extra string) {
	w.Helper()
	w.must(os.WriteFile(w.appsFile, []byte("domain: example.test\napps:\n  "+w.key+": { repo: someone/"+w.key+extra+" }\n"), 0o600))
}

func (w *world) git(args ...string) string {
	w.Helper()
	cmd := exec.Command("git", append([]string{"-C", w.origin, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *world) write(files map[string]string) {
	w.Helper()
	for name, content := range files {
		path := filepath.Join(w.origin, name)
		w.must(os.MkdirAll(filepath.Dir(path), 0o755))
		w.must(os.WriteFile(path, []byte(content), 0o644))
	}
}

// commit writes the files on `main` and returns the new commit.
func (w *world) commit(files map[string]string) string {
	w.Helper()
	w.write(files)
	w.git("add", "--all")
	w.git("commit", "--quiet", "--message", "change")
	return w.git("rev-parse", "HEAD")
}

func (w *world) deploy() error { return w.d.Deploy(context.Background(), w.key, w.appsFile) }

func (w *world) rollback() error { return w.d.Rollback(context.Background(), w.key, w.appsFile) }

func (w *world) state() *State {
	w.Helper()
	s, _, err := readState(filepath.Join(w.d.stateDir(), w.key+".json"))
	w.must(err)
	return s
}

func docker(args ...string) string {
	out, _ := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out))
}

// id is the container of a service, or empty.
func (w *world) id(service string) string {
	return docker("ps", "--all", "--quiet", "--filter", "label="+projectLabel+"="+w.key, "--filter", "label="+serviceLabel+"="+service)
}

func (w *world) cat(service, path string) string {
	return docker("exec", w.id(service), "/app", "cat", path)
}

func (w *world) images() []string {
	images := strings.Fields(docker("image", "ls", "--format", "{{.Repository}}:{{.Tag}}", "--filter", "reference=homelab/"+w.key+"/*"))
	slices.Sort(images)
	return images
}

func (w *world) equal(what, got, want string) {
	w.Helper()
	if got != want {
		w.Errorf("%s = %q, want %q", what, got, want)
	}
}

// fails checks that err says each of the parts.
func (w *world) fails(err error, parts ...string) {
	w.Helper()
	if err == nil {
		w.Fatal("no error")
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			w.Errorf("error does not say %q:\n%v", part, err)
		}
	}
}

// compose is the app of most tests. %s is its name; services go at the end of
// the services block.
func (w *world) compose(services string) string {
	return fmt.Sprintf(`name: %s
x-homelab: { version: 1, title: Demo }
volumes: { data: {} }
services:
  app:
    build: .
    command: [serve]
    stop_grace_period: 0s
    volumes: ["data:/data", "./conf:/conf:ro"]
    healthcheck: { test: [CMD, /app, healthy], interval: 200ms, retries: 2 }
%s`, w.key, services)
}

func (w *world) first() string {
	w.Helper()
	commit := w.commit(map[string]string{"compose.yaml": w.compose(""), "conf/text": "one"})
	w.must(w.deploy())
	return commit
}

func TestEndToEnd(t *testing.T) {
	w := newWorld(t)
	w.first()
	w.equal("version", w.cat("app", "/version"), "v1")
	id := w.id("app")

	docs := w.commit(map[string]string{"notes.md": "words"})
	w.must(w.deploy())
	w.equal("container after a commit of words", w.id("app"), id)
	if s := w.state(); len(s.Versions) != 1 || s.Versions[0].Commit != docs {
		t.Errorf("versions = %+v", s.Versions)
	}

	mounted := w.commit(map[string]string{"conf/text": "two"})
	w.must(w.deploy())
	if w.id("app") == id {
		t.Error("the container was not recreated after a mounted file changed")
	}
	w.equal("mounted file", w.cat("app", "/conf/text"), "two")

	broken := w.commit(map[string]string{"version": "v2 broken", "conf/text": "three"})
	err := w.deploy()
	reason := "o service app nao ficou saudavel"
	w.fails(err, short(broken), reason, "Voltou para a versao "+short(mounted))
	w.equal("version", w.cat("app", "/version"), "v1")
	w.equal("mounted file", w.cat("app", "/conf/text"), "two")
	w.equal("data in the volume", w.cat("app", "/data/first"), "v1")
	s := w.state()
	if s.Failure == nil || s.Failure.Commit != broken || s.Failure.Reason != reason || s.Failure.At.IsZero() {
		t.Errorf("failure = %+v", s.Failure)
	}
	if s.Swap != nil || s.current().Commit != mounted || len(s.Versions) != 2 {
		t.Errorf("state = %+v", s)
	}
	if got := w.images(); len(got) != 1 {
		t.Errorf("images = %v, want only the one in use", got)
	}

	info, err := os.Stat(filepath.Join(w.d.stateDir(), w.key+".json"))
	w.must(err)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode of the state = %v", info.Mode())
	}
}

func TestBuildErrorTouchesNothing(t *testing.T) {
	w := newWorld(t)
	w.first()
	id := w.id("app")
	w.commit(map[string]string{"Dockerfile": "FROM scratch\nCOPY missing /missing\n", "conf/text": "two"})
	w.fails(w.deploy(), "nao foi construida", "missing")
	w.equal("container", w.id("app"), id)
	w.equal("mounted file", w.cat("app", "/conf/text"), "one")
	if s := w.state(); s.Swap != nil || len(s.Versions) != 1 {
		t.Errorf("state = %+v", s)
	}
}

func TestNewAppThatFailsLeavesOnlyItsVolume(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.compose(""), "conf/text": "one", "version": "broken"})
	w.fails(w.deploy(), "o service app nao ficou saudavel", "Nada ficou no ar")
	w.equal("container", w.id("app"), "")
	w.equal("volume", docker("volume", "ls", "--quiet", "--filter", "label="+projectLabel+"="+w.key), w.key+"_data")
	if got := w.images(); len(got) != 0 {
		t.Errorf("images = %v", got)
	}

	// The volume is ours, so the next try is not taken for somebody else's app.
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	w.equal("version", w.cat("app", "/version"), "v2")
}

func TestServiceThatKeepsCrashing(t *testing.T) {
	w := newWorld(t)
	v1 := w.first()
	w.commit(map[string]string{"compose.yaml": w.compose("  worker: { build: ., command: [crash], restart: always }\n")})
	w.fails(w.deploy(), "o service worker cai e religa sem parar", "Voltou para a versao "+short(v1))
	w.equal("worker", w.id("worker"), "")
}

func TestServiceThatEnds(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.compose("  job: { build: ., command: [done] }\n"), "conf/text": "one"})
	w.fails(w.deploy(), "o service job terminou com codigo 0")
}

func TestRollbackAndResume(t *testing.T) {
	w := newWorld(t)
	w.first()
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	w.commit(map[string]string{"version": "v3"})
	w.must(w.deploy())

	w.must(w.rollback())
	w.equal("version", w.cat("app", "/version"), "v2")
	w.fails(w.deploy(), "homelab resume "+w.key)
	w.must(w.rollback())
	w.equal("version", w.cat("app", "/version"), "v1")
	w.fails(w.rollback(), "nao ha versao anterior")
	if s := w.state(); !s.Paused || s.Current != 2 || len(s.Versions) != 3 {
		t.Errorf("state = %+v", s)
	}

	id := w.id("app")
	w.must(w.d.Resume(w.key))
	w.equal("container after resume", w.id("app"), id)
	w.commit(map[string]string{"version": "v4"})
	w.must(w.deploy())
	w.equal("version", w.cat("app", "/version"), "v4")
	// v2 and v3 were left behind, so v1 is what comes before v4.
	w.must(w.rollback())
	w.equal("version", w.cat("app", "/version"), "v1")
}

func TestRollbackToAVersionThatNoLongerWorks(t *testing.T) {
	w := newWorld(t)
	w.first()
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	docker("image", "rm", w.state().Versions[1].Images["app"])
	w.fails(w.rollback(), "Voltou para a versao")
	w.equal("version", w.cat("app", "/version"), "v2")
	if s := w.state(); s.Paused || s.Current != 0 {
		t.Errorf("state = %+v", s)
	}
}

// granted deploys v1 with a permission that the list gives it, and returns a
// compose file that does not need it.
func (w *world) granted() (plain string) {
	w.Helper()
	w.list(grant)
	needs := strings.Replace(w.compose(""), "command: [serve]\n", "command: [serve]\n    cap_add: [NET_RAW]\n", 1)
	w.commit(map[string]string{"compose.yaml": needs, "conf/text": "one"})
	w.must(w.deploy())
	return w.compose("")
}

const grant = ", allow: { cap_add: [NET_RAW] }"

const lostGrant = "services.app.cap_add: pede a permissao NET_RAW do kernel. Libera: allow.cap_add: [NET_RAW]"

func TestRollbackRespectsTheListOfToday(t *testing.T) {
	w := newWorld(t)
	plain := w.granted()
	w.commit(map[string]string{"compose.yaml": plain, "version": "v2"})
	w.must(w.deploy())
	id := w.id("app")

	w.list("")
	w.fails(w.rollback(), "nao passa mais na conferencia, e nada mudou no que esta no ar", lostGrant)
	w.equal("container", w.id("app"), id)
	if s := w.state(); s.Paused || s.Current != 0 || s.Swap != nil {
		t.Errorf("state = %+v", s)
	}

	// Out of the list, nothing is granted at all.
	w.must(os.WriteFile(w.appsFile, []byte("domain: example.test\napps: {}\n"), 0o600))
	w.fails(w.rollback(), "nao esta na lista")

	w.list(grant)
	w.must(w.rollback())
	w.equal("version", w.cat("app", "/version"), "v1")
}

func TestFailedDeployGoesBackEvenWithoutThePermission(t *testing.T) {
	w := newWorld(t)
	plain := w.granted()
	w.list("")
	w.commit(map[string]string{"compose.yaml": plain, "version": "broken"})
	w.fails(w.deploy(), "Voltou para a versao")
	w.equal("version", w.cat("app", "/version"), "v1")
	if out := w.out.String(); !strings.Contains(out, "aviso: a versao") || !strings.Contains(out, lostGrant) {
		t.Errorf("no warning:\n%s", out)
	}
}

func TestInterruptedSwap(t *testing.T) {
	w := newWorld(t)
	w.first()
	// v2 deletes the mounted folder, which v1 then has to see again.
	w.must(os.RemoveAll(filepath.Join(w.origin, "conf")))
	v2 := w.commit(map[string]string{"compose.yaml": strings.Replace(w.compose(""), `, "./conf:/conf:ro"`, "", 1)})

	// What a power cut right after the checkout leaves behind.
	a, err := w.d.open(w.key)
	w.must(err)
	ctx := context.Background()
	_, err = a.fetch(ctx, "someone/"+w.key)
	w.must(err)
	w.must(a.begin(Version{Commit: v2}))
	w.must(a.checkout(ctx, running, v2))
	w.must(os.WriteFile(filepath.Join(a.repo(), "worktrees", running, "index.lock"), nil, 0o600))
	a.close()

	w.fails(w.rollback(), "nao ha versao anterior")
	w.equal("mounted file", w.cat("app", "/conf/text"), "one")
	s := w.state()
	if s.Swap != nil || s.Failure == nil || s.Failure.Commit != v2 {
		t.Errorf("state = %+v", s)
	}
	w.must(w.deploy())
	w.equal("commit", w.state().current().Commit, v2)
}

func TestInterruptedFirstSwap(t *testing.T) {
	w := newWorld(t)
	commit := w.commit(map[string]string{"compose.yaml": w.compose(""), "conf/text": "one"})
	a, err := w.d.open(w.key)
	w.must(err)
	_, err = a.fetch(context.Background(), "someone/"+w.key)
	w.must(err)
	w.must(a.begin(Version{Commit: commit}))
	a.close()
	w.must(w.deploy())
	w.equal("version", w.cat("app", "/version"), "v1")
}

func TestCancelledDeployGoesBack(t *testing.T) {
	w := newWorld(t)
	w.first()
	w.commit(map[string]string{"compose.yaml": strings.Replace(w.compose(""), "retries: 2", "retries: 1000", 1), "version": "broken"})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for w.state().Swap == nil {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(time.Second)
		cancel()
	}()
	w.fails(w.d.Deploy(ctx, w.key, w.appsFile), "o comando foi interrompido", "Voltou para a versao")
	w.equal("version", w.cat("app", "/version"), "v1")
}

func TestProjectThatAlreadyRuns(t *testing.T) {
	w := newWorld(t)
	docker("volume", "create", "--label", projectLabel+"="+w.key, w.key+"_data")
	w.commit(map[string]string{"compose.yaml": w.compose(""), "conf/text": "one"})
	w.fails(w.deploy(), "ja existe container ou volume")
	w.equal("container", w.id("app"), "")
}

func TestTwoAtTheSameTime(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.compose(""), "conf/text": "one"})
	a, err := w.d.open(w.key)
	w.must(err)
	w.fails(w.deploy(), "outro comando ja esta mexendo")
	a.close()
	w.must(w.deploy())
}

func TestHostOfAnotherApp(t *testing.T) {
	w := newWorld(t)
	web := func(w *world) string {
		return strings.Replace(w.compose(""), "title: Demo", "title: Demo, web: { service: app, port: 80, host: demo }", 1)
	}
	w.commit(map[string]string{"compose.yaml": web(w), "conf/text": "one"})
	w.must(w.deploy())
	if !strings.Contains(w.out.String(), "aviso: o deploy ainda nao cuida de web") {
		t.Errorf("no warning about web:\n%s", w.out)
	}

	other := addApp(t, filepath.Dir(w.d.Root), w.key+"-b")
	other.commit(map[string]string{"compose.yaml": web(other), "conf/text": "one"})
	other.fails(other.deploy(), "o endereco ja tem dono", `"demo" repetido`, w.key)
	other.equal("container", other.id("app"), "")
}

func TestOldVersionsLeaveTheirTags(t *testing.T) {
	w := newWorld(t)
	w.first()
	first := w.state().Versions[0].Images["app"]
	for _, v := range []string{"v2", "v3", "v4"} {
		if !slices.Contains(w.images(), first) {
			t.Fatalf("before %s: %s is gone from %v", v, first, w.images())
		}
		w.commit(map[string]string{"version": v})
		w.must(w.deploy())
	}
	var want []string
	for _, v := range w.state().Versions {
		want = append(want, v.Images["app"])
	}
	slices.Sort(want)
	if got := w.images(); len(want) != 3 || !slices.Equal(got, want) {
		t.Errorf("images = %v, want %v", got, want)
	}
}

// Values that the test knows, in place of a secret manager.
type fakeValues map[string]string

func (f fakeValues) Fetch(context.Context, *manifest.Manifest) (map[string]string, error) {
	return f, nil
}

func (w *world) withVariables() string {
	compose := w.compose("  extra: { build: ., command: [serve], profiles: [extra], volumes: [\"data:/data\"], stop_grace_period: 0s }\n")
	compose = strings.Replace(compose, "title: Demo",
		"title: Demo, secrets: [DEMO_TOKEN], config: [DEMO_MODE], optional_secrets: [DEMO_EXTRA], optional_config: [COMPOSE_PROFILES]", 1)
	return strings.Replace(compose, "command: [serve]\n", "command: [serve]\n    environment: [DEMO_TOKEN, DEMO_MODE, DEMO_EXTRA]\n", 1)
}

func TestAppThatNeedsValuesIsRefused(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.withVariables(), "conf/text": "one"})
	w.fails(w.deploy(), "DEMO_TOKEN, DEMO_MODE")
	if strings.Contains(w.out.String(), "construindo") {
		t.Error("it was built")
	}
	w.equal("container", w.id("app"), "")
}

func TestValuesAreNeverShown(t *testing.T) {
	w := newWorld(t)
	token := "marked-token-\"quoted\""
	w.d.Values = fakeValues{"DEMO_TOKEN": token, "DEMO_MODE": "marked-mode"}
	w.commit(map[string]string{"compose.yaml": w.withVariables(), "conf/text": "one"})
	w.must(w.deploy())
	if env := docker("inspect", "--format", "{{json .Config.Env}}", w.id("app")); !strings.Contains(env, "marked-token") {
		t.Errorf("the app did not get its value: %s", env)
	}
	if !strings.Contains(w.out.String(), "aviso: DEMO_EXTRA e opcional e fica sem valor") {
		t.Error("no warning about DEMO_EXTRA")
	}

	// Docker repeats the value in both errors: an image name, then a build step.
	w.commit(map[string]string{"compose.yaml": strings.Replace(w.withVariables(), "    build: .\n", "    image: \"registry.example.test/${DEMO_TOKEN}\"\n", 1)})
	byName := w.deploy()
	w.fails(byName, "***")
	w.commit(map[string]string{
		"compose.yaml": strings.Replace(w.withVariables(), "    build: .\n", "    build: { context: ., args: { MODE: \"${DEMO_MODE}\" } }\n", 1),
		"Dockerfile":   "FROM scratch\nARG MODE\nCOPY ${MODE} /x\n",
	})
	byStep := w.deploy()
	w.fails(byStep, "***")

	texts := map[string]string{"output": w.out.String(), "error by name": byName.Error(), "error by step": byStep.Error()}
	w.must(filepath.WalkDir(w.d.Root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || strings.Contains(path, "/repo.git/") {
			return err
		}
		b, err := os.ReadFile(path)
		texts[path] = string(b)
		return err
	}))
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		if strings.Contains(texts[name], "marked-") {
			t.Errorf("a value is in %s:\n%s", name, texts[name])
		}
	}
}

func TestProfileTurnedOff(t *testing.T) {
	w := newWorld(t)
	values := fakeValues{"DEMO_TOKEN": "a", "DEMO_MODE": "b", "COMPOSE_PROFILES": "extra"}
	w.d.Values = values
	w.commit(map[string]string{"compose.yaml": w.withVariables(), "conf/text": "one"})
	w.must(w.deploy())
	if w.id("extra") == "" {
		t.Fatal("the profile was not turned on")
	}
	delete(values, "COMPOSE_PROFILES")
	w.must(w.deploy())
	w.equal("container of the profile", w.id("extra"), "")
	if w.id("app") == "" {
		t.Error("the other service is gone")
	}
}

func TestMountThatIsNotInTheCommit(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.compose("")})
	w.fails(w.deploy(), "services.app: conf nao esta no commit")
}

func TestRefusedByTheCheck(t *testing.T) {
	w := newWorld(t)
	ports := "  peer: { build: ., command: [serve], ports: [\"127.0.0.1:0:80\"], privileged: true }\n"
	w.commit(map[string]string{"compose.yaml": w.compose(ports), "conf/text": "one"})
	w.fails(w.deploy(), "nao passou na conferencia", "services.peer.privileged", "services.peer.ports")
}

func TestComposeFileInAFolder(t *testing.T) {
	w := newWorld(t)
	w.list(", path: deploy")
	w.commit(map[string]string{"deploy/compose.yaml": strings.NewReplacer("build: .", "build: ..", "./conf", "../conf").Replace(w.compose("")), "conf/text": "one"})
	w.must(w.deploy())
	w.equal("mounted file", w.cat("app", "/conf/text"), "one")
}

func TestOneServiceUsesTheImageOfAnother(t *testing.T) {
	w := newWorld(t)
	compose := strings.Replace(w.compose("  peer: { image: demo-image, command: [serve], volumes: [\"data:/data\"], stop_grace_period: 0s }\n"),
		"build: .", "build: .\n    image: demo-image", 1)
	w.commit(map[string]string{"compose.yaml": compose, "conf/text": "one"})
	w.must(w.deploy())
	w.equal("version of the peer", w.cat("peer", "/version"), "v1")
}

func TestBadArguments(t *testing.T) {
	w := newWorld(t)
	w.fails(w.d.Deploy(context.Background(), "missing", w.appsFile), "nao esta na lista")
	w.fails(w.d.Resume("../x"), "nao e a chave de um app")
	w.fails(w.rollback(), "nao ha versao anterior")
	w.fails(w.deploy(), "git:") // the repo has no commit
}

func TestHide(t *testing.T) {
	a := &app{}
	a.remember(map[string]string{"A": "abc", "B": "abc-longer", "C": "line one\nline two\n}", "D": `with "quotes"`, "E": ""})
	for text, want := range map[string]string{
		"x abc-longer y abc":            "x *** y ***",
		"failed at line two: {}":        "failed at ***: {}",
		`invalid "with \"quotes\"" now`: `invalid "***" now`,
		`"line one\nline two\n}"`:       `"***"`,
		"nothing here":                  "nothing here",
	} {
		if got := a.hide(text); got != want {
			t.Errorf("hide(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestWaitTimeout(t *testing.T) {
	for start, want := range map[string]time.Duration{"": 2 * time.Minute, "10s": 2 * time.Minute, "5m0s": 5*time.Minute + 30*time.Second} {
		m := &model{Services: map[string]service{"a": {}, "b": {}}}
		s := m.Services["b"]
		s.Healthcheck.StartPeriod = start
		m.Services["b"] = s
		if got, err := m.waitTimeout(); err != nil || got != want {
			t.Errorf("%q: %v, %v", start, got, err)
		}
	}
}
