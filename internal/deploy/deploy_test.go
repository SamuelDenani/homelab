package deploy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab/internal/hostconfig"
	"homelab/internal/secrets"
	"homelab/internal/tooltest"
)

// The tests here use Docker and git for real. The only image is made of a
// binary built right here, so nothing is downloaded.

var binary, sqlite []byte

const dockerfile = "FROM scratch\nCOPY --chmod=755 app /app\nCOPY version /version\nENTRYPOINT [\"/app\"]\n"

func TestMain(m *testing.M) {
	tooltest.Main()
	removeAsAnother()
	code := func() int {
		if exec.Command("docker", "info").Run() == nil {
			dir, err := os.MkdirTemp("", "app")
			if err != nil {
				panic(err)
			}
			defer os.RemoveAll(dir)
			build := func(name string) []byte {
				cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", filepath.Join(dir, name), ".")
				cmd.Dir = filepath.Join("testdata", name)
				cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
				if name == "sqlite" {
					cmd.Env = append(cmd.Env, "GOFLAGS=") // it is another module
				}
				if out, err := cmd.CombinedOutput(); err != nil {
					panic(string(out))
				}
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					panic(err)
				}
				return b
			}
			binary, sqlite = build("app"), build("sqlite")
		}
		return m.Run()
	}()
	os.Exit(code)
}

type world struct {
	*testing.T
	d        *Deployer
	gh       *tooltest.Fake // with the settings of the app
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
	w := &world{T: t, key: key, origin: filepath.Join(root, "origin/someone", key+".git"), appsFile: filepath.Join(root, key+".yml"), out: out, gh: tooltest.New(t, "gh")}
	w.d = &Deployer{Root: filepath.Join(root, "var"), GitBase: filepath.Join(root, "origin"), Hostname: "test", Secrets: secrets.Bitwarden{}, Config: hostconfig.GitHub{Path: w.gh.Dir, Timeout: 20 * time.Second}, Out: out, Settle: time.Second}
	w.list("")
	w.must(os.MkdirAll(w.origin, 0o755))
	w.git("init", "--quiet", "--initial-branch=main")
	w.write(map[string]string{
		"app":        string(binary),
		"version":    "v1",
		"Dockerfile": dockerfile,
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("output:\n%s", out)
		}
		if left := docker("ps", "--all", "--quiet", "--filter", "label="+helperLabel+"="+key); left != "" {
			t.Errorf("helper containers left behind: %s", left)
			docker(append([]string{"rm", "--force"}, strings.Fields(left)...)...)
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

const projects = `domain: example.test
secrets_projects:
  core: { id: 00000000-0000-0000-0000-000000000001 }
  shared: { id: 00000000-0000-0000-0000-000000000002, prefixed: true }
`

func (w *world) list(extra string) {
	w.Helper()
	w.must(os.WriteFile(w.appsFile, []byte(projects+"apps:\n  "+w.key+": { repo: someone/"+w.key+extra+" }\n"), 0o600))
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
	if f := w.state().Failure; !f.ByHand || f.Fell != nil { // it is not about the main
		t.Errorf("failure = %+v", f)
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
	w.must(a.begin(Version{Commit: v2}, ""))
	w.must(a.checkout(ctx, src, v2))
	w.must(os.WriteFile(filepath.Join(a.repo(), "worktrees", src, "index.lock"), nil, 0o600))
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

// Compose was cut short between making the new container and removing the old
// one. Given both, it leaves the old one stopped.
func TestInterruptedWithTwoContainers(t *testing.T) {
	w := newWorld(t)
	w.first()
	v2 := w.commit(map[string]string{"version": "v2"})
	a, err := w.d.open(w.key)
	w.must(err)
	_, err = a.fetch(context.Background(), "someone/"+w.key)
	w.must(err)
	w.must(a.begin(Version{Commit: v2}, ""))
	a.close()
	old := w.id("app")
	create := []string{"create", "--name", old + "_" + w.key + "-app-1"}
	for _, label := range []string{projectLabel, serviceLabel, oneOffLabel, "com.docker.compose.container-number"} {
		create = append(create, "--label", label+"="+docker("inspect", "--format", `{{index .Config.Labels "`+label+`"}}`, old))
	}
	docker(append(create, "--label", configHashLabel+"=another", w.state().current().Images["app"], "serve")...)
	docker("stop", old)

	w.fails(w.rollback(), "nao ha versao anterior")
	w.equal("version", w.cat("app", "/version"), "v1")
	if s := w.state(); s.Swap != nil {
		t.Errorf("state = %+v", s)
	}
}

func TestInterruptedFirstSwap(t *testing.T) {
	w := newWorld(t)
	commit := w.commit(map[string]string{"compose.yaml": w.compose(""), "conf/text": "one"})
	a, err := w.d.open(w.key)
	w.must(err)
	_, err = a.fetch(context.Background(), "someone/"+w.key)
	w.must(err)
	w.must(a.begin(Version{Commit: commit}, ""))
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
		ports := fmt.Sprintf("build: .\n    ports: [\"127.0.0.1:%d:80\"]", freePort(t))
		return strings.NewReplacer("title: Demo", "title: Demo, web: { service: app, port: 80, host: demo }", "build: .", ports).Replace(w.compose(""))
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

const token = "0.m4rk3d-access-token.x:y=="

// bitwarden gives the app a project that it shares with others.
func (w *world) bitwarden() *tooltest.Fake {
	w.Helper()
	w.list(", secrets_project: shared")
	fake := tooltest.New(w.T, "bws")
	credentials := w.TempDir()
	w.must(os.WriteFile(filepath.Join(credentials, "bws-access-token"), []byte(token), 0o600))
	w.d.Secrets = secrets.Bitwarden{Credentials: credentials, Path: fake.Dir, Timeout: 20 * time.Second}
	return fake
}

// secret is one of the app's, as the shared project has it.
func (w *world) secret(name, value string) tooltest.Secret {
	return tooltest.Secret{Key: strings.ToUpper(strings.ReplaceAll(w.key, "-", "_")) + "__" + name, Value: value}
}

func (w *world) env(service, name string) string {
	return docker("exec", w.id(service), "/app", "env", name)
}

// with declares the variables in the registration and gives them to the app.
// lists is like `secrets: [A], config: [B]`.
func (w *world) with(lists string, variables ...string) string {
	compose := strings.Replace(w.compose(""), "title: Demo", "title: Demo, "+lists, 1)
	return strings.Replace(compose, "command: [serve]\n", "command: [serve]\n    environment: ["+strings.Join(variables, ", ")+"]\n", 1)
}

func TestMissingValuesAreRefusedBeforeTheBuild(t *testing.T) {
	w := newWorld(t)
	fake := w.bitwarden()
	fake.HasSecrets(w.secret("PRESENT", "marked"), w.secret("EMPTY", ""), tooltest.Secret{Key: "ABSENT", Value: "marked"})
	w.commit(map[string]string{"compose.yaml": w.with("secrets: [PRESENT, EMPTY, ABSENT], config: [MODE, SIZE, GIVEN]", "PRESENT", "EMPTY", "ABSENT", "MODE", "SIZE", "GIVEN"), "conf/text": "one"})
	w.gh.HasVariables(map[string]string{"GIVEN": "a"})
	err := w.deploy()
	w.fails(err,
		"no projeto shared do Bitwarden: "+w.secret("EMPTY", "").Key+", "+w.secret("ABSENT", "").Key,
		"falta configuracao no GitHub:\n",
		"gh variable set MODE --env homelab --repo someone/"+w.key+" --body <valor>\n",
		"gh variable set SIZE --env homelab --repo someone/"+w.key+" --body <valor>")
	if strings.Contains(err.Error(), "GIVEN") || strings.Contains(err.Error(), "environments/") {
		t.Errorf("it asks for what is there: %v", err)
	}
	if strings.Contains(w.out.String(), "construindo") {
		t.Error("it was built")
	}
	w.equal("container", w.id("app"), "")
}

func TestOptionalSecrets(t *testing.T) {
	w := newWorld(t)
	fake := w.bitwarden()
	fake.HasSecrets(w.secret("A", "a"), w.secret("B", ""))
	w.commit(map[string]string{"compose.yaml": w.with("optional_secrets: [A, B, C]", "A", "B", "C"), "conf/text": "one"})
	w.must(w.deploy())
	w.equal("A", w.env("app", "A"), "a")
	for _, name := range []string{"B", "C"} {
		if !strings.Contains(w.out.String(), "aviso: "+name+" e opcional e fica sem valor") {
			t.Errorf("no warning about %s:\n%s", name, w.out)
		}
	}

	// Not knowing is not the same as not having.
	id := w.id("app")
	fake.Answers(tooltest.Answer{Stderr: "Error: no network", Exit: 1})
	w.fails(w.deploy(), "o bws nao leu o projeto shared: Error: no network")
	w.equal("container", w.id("app"), id)
	if s := w.state(); s.Swap != nil || len(s.Versions) != 1 {
		t.Errorf("state = %+v", s)
	}
}

func TestSecretReachesTheContainerAsItIs(t *testing.T) {
	w := newWorld(t)
	fake := w.bitwarden()
	const odd = "a$HOME ${X} $$ 'one' \"two\" back\\slash \\n\nsecond line\t#end"
	fake.HasSecrets(w.secret("ODD", odd))
	w.commit(map[string]string{"compose.yaml": w.with("secrets: [ODD]", "ODD", `"COPY=${ODD}"`), "conf/text": "one"})
	w.must(w.deploy())
	w.equal("passed by name", w.env("app", "ODD"), odd)
	w.equal("written with a variable", w.env("app", "COPY"), odd)

	id, before := w.id("app"), w.state()
	fake.HasSecrets(w.secret("ODD", "new value"))
	w.must(w.deploy())
	w.equal("after the change", w.env("app", "ODD"), "new value")
	if w.id("app") == id {
		t.Error("the container is the same")
	}
	if s := w.state(); len(s.Versions) != 1 || s.Versions[0].Fingerprint != before.Versions[0].Fingerprint {
		t.Errorf("versions = %+v", s.Versions)
	}
	// Each deploy asked once, for the new version and the old one together.
	if calls := len(fake.Calls()); calls != 2 {
		t.Errorf("bws ran %d times in 2 deploys", calls)
	}
}

func TestSecretThatOnlyTheOldVersionNeeds(t *testing.T) {
	w := newWorld(t)
	fake := w.bitwarden()
	fake.HasSecrets(w.secret("OLD", "old"))
	v1 := w.commit(map[string]string{"compose.yaml": w.with("secrets: [OLD]", "OLD"), "conf/text": "one"})
	w.must(w.deploy())

	v2 := w.commit(map[string]string{"compose.yaml": w.with("secrets: [NEW]", "NEW")})
	fake.HasSecrets(w.secret("NEW", "new"))
	id := w.id("app")
	w.fails(w.deploy(), short(v1), w.secret("OLD", "").Key, "mantenha o nome antigo")
	w.equal("container", w.id("app"), id)

	before := len(fake.Calls())
	fake.HasSecrets(w.secret("NEW", "new"), w.secret("OLD", "newer"))
	w.must(w.deploy())
	w.equal("commit", w.state().current().Commit, v2)
	w.equal("NEW", w.env("app", "NEW"), "new")
	if calls := len(fake.Calls()) - before; calls != 1 {
		t.Errorf("bws ran %d times in one deploy", calls)
	}

	// The value of back then is stored nowhere.
	w.must(w.rollback())
	w.equal("OLD after the rollback", w.env("app", "OLD"), "newer")
}

func TestInterruptedSwapNeedsTheSecretsAgain(t *testing.T) {
	w := newWorld(t)
	fake := w.bitwarden()
	fake.HasSecrets(w.secret("A", "a"))
	w.commit(map[string]string{"compose.yaml": w.with("secrets: [A]", "A"), "conf/text": "one"})
	w.must(w.deploy())
	a, err := w.d.open(w.key)
	w.must(err)
	w.must(a.begin(Version{Commit: a.state.current().Commit}, ""))
	a.close()

	fake.Answers(tooltest.Answer{Exit: 1})
	w.fails(w.deploy(), "o bws nao leu o projeto shared")
	if w.state().Swap == nil {
		t.Error("the swap was forgotten")
	}
	before := len(fake.Calls())
	fake.HasSecrets(w.secret("A", "b"))
	w.must(w.deploy())
	w.equal("A", w.env("app", "A"), "b")
	if calls := len(fake.Calls()) - before; calls != 1 {
		t.Errorf("bws ran %d times in one deploy", calls)
	}
}

func TestAppWithoutSecretsNeverAsksForThem(t *testing.T) {
	w := newWorld(t)
	fake := w.bitwarden()
	w.d.Secrets = secrets.Bitwarden{Path: fake.Dir}
	w.first()
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	w.must(w.rollback())
	if calls := len(fake.Calls()); calls != 0 {
		t.Errorf("bws ran %d times", calls)
	}
}

func TestSecretWithNoProject(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.with("optional_secrets: [A]", "A"), "conf/text": "one"})
	w.fails(w.deploy(), "nao passou na conferencia", "secrets: o app lista segredo, mas a lista de apps nao tem o secrets_project dele")
}

func TestValuesAreNeverShown(t *testing.T) {
	w := newWorld(t)
	w.gh.HasVariables(map[string]string{"DEMO_MODE": "plain-mode"})
	fake := w.bitwarden()
	mine := w.secret("DEMO_TOKEN", "m4rk3d-\"quoted\"\nm4rk3d-line two")
	strangers := []tooltest.Secret{
		{Key: "OTHER_APP__DEMO_TOKEN", Value: "m4rk3d-of-another-app", Note: "m4rk3d-note"},
		{Key: "STRANGER", Value: "m4rk3d-stranger"},
		{Key: "DEMO_TOKEN", Value: "m4rk3d-with-no-prefix"},
		w.secret("NOT_LISTED", "m4rk3d-not-listed"),
	}
	fake.HasSecrets(append(strangers, mine)...)
	compose := w.with("secrets: [DEMO_TOKEN], config: [DEMO_MODE], optional_secrets: [DEMO_EXTRA]", "DEMO_TOKEN", "DEMO_MODE", "DEMO_EXTRA",
		// These would show a stranger that reached docker compose.
		`"SEEN=${OTHER_APP__DEMO_TOKEN:-no}${STRANGER:-no}${NOT_LISTED:-no}${`+w.secret("NOT_LISTED", "").Key+`:-no}${BWS_ACCESS_TOKEN:-no}"`)
	w.commit(map[string]string{"compose.yaml": compose, "conf/text": "one"})
	w.must(w.deploy())
	w.equal("DEMO_TOKEN", w.env("app", "DEMO_TOKEN"), mine.Value)
	w.equal("SEEN", w.env("app", "SEEN"), "nonononono")
	if env := docker("inspect", "--format", "{{json .Config.Env}}", w.id("app")); strings.Count(env, "m4rk3d") != 2 { // its two lines
		t.Errorf("env of the container = %s", env)
	}
	if history := docker("image", "history", "--no-trunc", w.state().Versions[0].Images["app"]); strings.Contains(history, "m4rk3d") {
		t.Errorf("a value is in the image: %s", history)
	}

	w.equal("stored setting", w.state().current().Config["DEMO_MODE"], "plain-mode")

	// Docker repeats a value in the first error, as an image name. The second
	// version goes up, fails and goes back.
	texts := map[string]string{}
	w.commit(map[string]string{"compose.yaml": strings.Replace(compose, "    build: .\n", "    image: \"registry.example.test/${DEMO_TOKEN}\"\n", 1)})
	err := w.deploy()
	w.fails(err, "***")
	texts["error by name"] = err.Error()
	w.commit(map[string]string{"compose.yaml": compose, "version": "broken"})
	err = w.deploy()
	w.fails(err, "Voltou para a versao")
	texts["error of the failed version"] = err.Error()
	fake.Answers(tooltest.Answer{Stdout: "m4rk3d words", Stderr: token, Exit: 1})
	err = w.deploy()
	w.fails(err, "o bws nao leu o projeto shared")
	texts["error of bws"] = err.Error()

	look, err := w.d.LookAt(context.Background(), w.appsFile)
	w.must(err)
	w.must(w.d.WriteCatalog(look.Entries, time.Now()))
	w.must(w.d.PrintStatus(context.Background(), w.appsFile))
	w.must(w.d.Remove(context.Background(), w.key, w.appsFile, false))
	texts["output"] = w.out.String()
	w.must(filepath.WalkDir(w.d.Root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		texts[path] = string(b)
		return err
	}))
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		if strings.Contains(texts[name], "m4rk3d") {
			t.Errorf("a value is in %s:\n%.2000q", name, texts[name])
		}
		if strings.Contains(texts[name], "STRANGER") && !strings.HasSuffix(name, "compose.yaml") {
			t.Errorf("the name of a stranger is in %s:\n%.2000q", name, texts[name])
		}
	}
}

func TestProfileTurnedOnAndOff(t *testing.T) {
	w := newWorld(t)
	compose := strings.Replace(w.compose("  extra: { build: ., command: [serve], profiles: [extra], volumes: [\"data:/data\"], stop_grace_period: 0s }\n"),
		"title: Demo", "title: Demo, optional_config: [COMPOSE_PROFILES]", 1)
	w.commit(map[string]string{"compose.yaml": compose, "conf/text": "one"})
	w.must(w.deploy())
	w.equal("container of the profile", w.id("extra"), "")
	id := w.id("app")
	w.gh.HasVariables(map[string]string{"COMPOSE_PROFILES": "extra"})
	w.must(w.deploy())
	if w.id("extra") == "" {
		t.Fatal("the profile was not turned on")
	}
	for _, off := range []map[string]string{{"COMPOSE_PROFILES": "off"}, nil} {
		w.gh.HasVariables(off)
		w.must(w.deploy())
		w.equal("container of the profile", w.id("extra"), "")
	}
	w.equal("the other service", w.id("app"), id)
}

func TestSettingsReachTheContainer(t *testing.T) {
	w := newWorld(t)
	w.gh.HasVariables(map[string]string{"PLAIN": "1", "ODD": "a $HOME 'b' \"c\"\nsecond line", "EMPTY": "off", "NONE": "off", "NOT_LISTED": "x"})
	w.commit(map[string]string{"conf/text": "one", "compose.yaml": w.with("config: [PLAIN, ODD, EMPTY], optional_config: [NONE, ABSENT]",
		"PLAIN", "ODD", `"EMPTY=<${EMPTY-unset}>"`, `"NONE=${NONE-unset}"`, `"ABSENT=${ABSENT-unset}"`, `"SEEN=${NOT_LISTED-unset}"`)})
	w.must(w.deploy())
	for name, want := range map[string]string{"PLAIN": "1", "ODD": "a $HOME 'b' \"c\"\nsecond line", "EMPTY": "<>", "NONE": "unset", "ABSENT": "unset", "SEEN": "unset"} {
		w.equal(name, w.env("app", name), want)
	}
	if out := w.out.String(); !strings.Contains(out, "aviso: ABSENT e opcional") || strings.Contains(out, "NONE") {
		t.Errorf("output:\n%s", out)
	}
	if got, want := w.state().current().Config, map[string]string{"PLAIN": "1", "ODD": "a $HOME 'b' \"c\"\nsecond line", "EMPTY": ""}; !maps.Equal(got, want) {
		t.Errorf("stored = %q", got)
	}
}

// healthyWhile makes the app healthy only while MODE is the name of a file that
// it has.
func (w *world) healthyWhile() string {
	return strings.Replace(w.with("config: [MODE]", "MODE"), "test: [CMD, /app, healthy]", `test: [CMD, /app, cat, "/conf/${MODE}"]`, 1)
}

func TestSettingThatChanged(t *testing.T) {
	w := newWorld(t)
	w.gh.HasVariables(map[string]string{"MODE": "one"})
	w.commit(map[string]string{"compose.yaml": w.healthyWhile(), "conf/one": "1", "conf/two": "2"})
	w.must(w.deploy())
	id := w.id("app")

	w.gh.HasVariables(map[string]string{"MODE": "two"})
	w.must(w.deploy())
	w.equal("MODE", w.env("app", "MODE"), "two")
	if s := w.state(); w.id("app") == id || len(s.Versions) != 1 || s.Versions[0].Config["MODE"] != "two" {
		t.Errorf("container %s (was %s), versions = %+v", w.id("app"), id, s.Versions)
	}

	w.gh.HasVariables(map[string]string{"MODE": "broken"})
	w.fails(w.deploy(), "Voltou para a versao")
	w.equal("MODE after going back", w.env("app", "MODE"), "two")
	if s := w.state(); s.Swap != nil || len(s.Versions) != 1 || s.Versions[0].Config["MODE"] != "two" {
		t.Errorf("state = %+v", s)
	}
}

func TestGoingBackDoesNotNeedGitHub(t *testing.T) {
	w := newWorld(t)
	w.gh.HasVariables(map[string]string{"MODE": "one"})
	compose := w.with("optional_config: [MODE]", "MODE")
	w.commit(map[string]string{"compose.yaml": compose, "conf/text": "one"})
	w.must(w.deploy())
	w.gh.HasVariables(map[string]string{"MODE": "two"})
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())

	// Not even with only optional ones does an unread setting go unnoticed.
	id := w.id("app")
	w.gh.Answers(tooltest.Answer{Stderr: "gh: Bad gateway (HTTP 502)\n", Exit: 1})
	w.fails(w.deploy(), "o gh nao leu a configuracao", "HTTP 502")
	w.gh.NoEnvironment()
	w.fails(w.deploy(), "nao existe em someone/"+w.key, "subiu com configuracao de la")
	w.equal("container", w.id("app"), id)

	calls := len(w.gh.Calls())
	w.must(w.rollback())
	w.equal("MODE after the rollback", w.env("app", "MODE"), "one")

	// The power went out in the middle of a swap.
	a, err := w.d.open(w.key)
	w.must(err)
	w.must(a.begin(Version{Commit: a.state.Versions[0].Commit}, ""))
	a.close()
	docker("rm", "--force", w.id("app"))
	w.fails(w.deploy(), "o app esta parado")
	w.equal("MODE after the interrupted swap", w.env("app", "MODE"), "one")
	if s := w.state(); s.Swap != nil || len(w.gh.Calls()) != calls {
		t.Errorf("gh ran %d times, swap = %+v", len(w.gh.Calls())-calls, s.Swap)
	}
}

func TestNoEnvironment(t *testing.T) {
	w := newWorld(t)
	w.gh.NoEnvironment()
	w.commit(map[string]string{"compose.yaml": w.with("optional_config: [MODE]", "MODE"), "conf/text": "one"})
	w.must(w.deploy())
	if out := w.out.String(); !strings.Contains(out, "aviso: o environment homelab nao existe em someone/"+w.key) || !strings.Contains(out, "aviso: MODE e opcional") {
		t.Errorf("output:\n%s", out)
	}
	w.commit(map[string]string{"compose.yaml": w.with("config: [MODE]", "MODE")})
	err := w.deploy()
	create, set := "gh api --method PUT repos/someone/"+w.key+"/environments/homelab", "gh variable set MODE --env homelab"
	w.fails(err, create, set)
	if strings.Index(err.Error(), create) > strings.Index(err.Error(), set) {
		t.Errorf("wrong order: %v", err)
	}
}

func TestAppWithoutSettingsNeverAsksForThem(t *testing.T) {
	w := newWorld(t)
	w.first()
	if calls := w.gh.Calls(); len(calls) != 0 {
		t.Errorf("gh ran %d times", len(calls))
	}
}

func TestEachNameHasOneSource(t *testing.T) {
	w := newWorld(t)
	w.bitwarden().HasSecrets(w.secret("A", "secret a"), w.secret("B", "secret b"))
	w.gh.HasVariables(map[string]string{"A": "setting a", "B": "setting b"})
	w.commit(map[string]string{"compose.yaml": w.with("secrets: [A], config: [B]", "A", "B"), "conf/text": "one"})
	w.must(w.deploy())
	w.equal("A", w.env("app", "A"), "secret a")
	w.equal("B", w.env("app", "B"), "setting b")
	if got := w.state().current().Config; !maps.Equal(got, map[string]string{"B": "setting b"}) {
		t.Errorf("stored = %q", got)
	}
}

func TestStateFromBeforeTheSettings(t *testing.T) {
	w := newWorld(t)
	w.first()
	b, err := os.ReadFile(filepath.Join(w.d.stateDir(), w.key+".json"))
	w.must(err)
	if strings.Contains(string(b), `"config"`) {
		t.Fatalf("an app with no settings has the field: %s", b)
	}
	w.gh.HasVariables(map[string]string{"MODE": "one"})
	w.commit(map[string]string{"compose.yaml": w.with("config: [MODE]", "MODE"), "version": "broken"})
	w.fails(w.deploy(), "Voltou para a versao")
}

// The login that git uses and the one that reads the settings come from the
// same gh, found the way the real command finds it. Not in parallel, because it
// changes the PATH.
func TestLoginOfGit(t *testing.T) {
	if binary == nil {
		t.Skip("docker not available")
	}
	random := make([]byte, 5)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	w := addApp(t, t.TempDir(), "test-"+hex.EncodeToString(random))
	t.Setenv("PATH", w.gh.Dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	w.d.Config = hostconfig.FromEnvironment()
	files := http.StripPrefix("/someone/"+w.key+".git/", http.FileServer(http.Dir(filepath.Join(w.origin, ".git"))))
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
		if user, password, _ := in.BasicAuth(); user != tooltest.User || password != tooltest.Password {
			out.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			http.Error(out, "who are you?", http.StatusUnauthorized)
			return
		}
		files.ServeHTTP(out, in)
	}))
	defer server.Close()
	w.d.GitBase = server.URL

	w.gh.HasVariables(map[string]string{"MODE": "one"})
	w.commit(map[string]string{"compose.yaml": w.with("config: [MODE]", "MODE"), "conf/text": "one"})
	w.git("update-server-info")
	w.must(w.deploy())
	w.equal("MODE", w.env("app", "MODE"), "one")
	var ran []string
	for _, call := range w.gh.Calls() {
		ran = append(ran, call.Args[0])
	}
	if !slices.Contains(ran, "auth") || !slices.Contains(ran, "api") {
		t.Errorf("gh ran for %q", ran)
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
