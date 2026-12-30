package deploy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clone is where somebody runs the app by hand.
func (w *world) clone() string { return filepath.Join(filepath.Dir(w.appsFile), w.key+"-clone") }

// byHand puts the app up the way it was done before the homelab.
func (w *world) byHand(env ...string) { w.Helper(); w.composeUp(nil, env...) }

func (w *world) composeUp(flags []string, env ...string) {
	w.Helper()
	if _, err := os.Stat(w.clone()); err != nil {
		if out, err := exec.Command("git", "clone", "--quiet", w.origin, w.clone()).CombinedOutput(); err != nil {
			w.Fatalf("%s", out)
		}
	}
	cmd := exec.Command("docker", append(append([]string{"compose"}, flags...), "up", "--detach", "--build", "--wait")...)
	cmd.Dir, cmd.Env = w.clone(), append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		w.Fatalf("%s", out)
	}
}

func (w *world) adopt(commit string, yes bool) error {
	return w.d.Adopt(context.Background(), w.key, w.appsFile, commit, yes)
}

// machine is all that adopting must not change.
func (w *world) machine() string {
	filter := "label=" + projectLabel + "=" + w.key
	return docker("ps", "--all", "--no-trunc", "--filter", filter, "--format", "{{.ID}} {{.Image}} {{.State}}") + "\n" +
		docker("volume", "ls", "--filter", filter, "--format", "{{.Name}}")
}

func (w *world) refuses(err error, before string, parts ...string) {
	w.Helper()
	w.fails(err, parts...)
	w.equal("containers and volumes after a refusal", w.machine(), before)
	if images := w.images(); len(images) > 0 {
		w.Errorf("images = %v", images)
	}
	if _, err := os.Stat(filepath.Join(w.d.stateDir(), w.key+".json")); err == nil {
		w.Error("a refusal left a state")
	}
	if strings.Contains(err.Error()+w.out.String(), "m4rk3d") {
		w.Errorf("a value was shown: %v\n%s", err, w.out)
	}
}

func TestAdoptedAppKeepsItsDataInTheFirstDeploy(t *testing.T) {
	w := newWorld(t)
	v1 := w.commit(w.database("v1"))
	w.byHand()
	before := w.machine()

	w.fails(w.deploy(), "homelab adopt "+w.key)
	w.must(w.adopt("", false))
	w.equal("after only comparing", w.machine(), before)
	if images := w.images(); len(images) > 0 || !strings.Contains(w.out.String(), "Nada mudou") {
		t.Errorf("images = %v\n%s", images, w.out)
	}

	w.must(w.adopt("", true))
	w.equal("after adopting", w.machine(), before)
	s := w.state()
	if len(s.Versions) != 1 || s.current().Commit != v1 || s.Follow != nil || time.Since(s.current().DeployedAt) > time.Hour {
		t.Errorf("state = %+v", s)
	}
	w.fails(w.adopt("", true), "ja cuida deste app")

	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	w.equal("rows", w.rows(), "ok; v1; v2")
	if copies := w.snapshots(); len(copies) != 1 || copies[0].Commit != v1 {
		t.Errorf("copies = %+v", copies)
	}
	w.must(w.rollback())
	w.equal("version after a rollback to what was adopted", docker("exec", w.id("app"), "/sqlite", "rows"), "ok; v1; v2; v1")
}

func TestFirstDeployThatBreaksGoesBackToWhatRan(t *testing.T) {
	w := newWorld(t)
	w.commit(w.database("v1"))
	w.byHand()
	image := docker("inspect", "--format", "{{.ImageManifestDescriptor.Digest}}{{.Config.Cmd}}", w.id("app"))
	w.must(w.adopt("", true))
	w.commit(map[string]string{"version": "v2 breaks"})
	w.fails(w.deploy(), "Voltou para a versao")
	w.equal("rows", w.rows(), "ok; v1; v2 breaks; v1")
	w.equal("image", docker("inspect", "--format", "{{.ImageManifestDescriptor.Digest}}{{.Config.Cmd}}", w.id("app")), image)
}

func TestForgettingGivesTheAppBack(t *testing.T) {
	w := newWorld(t)
	w.commit(w.database("v1"))
	w.byHand()
	volumes := docker("volume", "ls", "--quiet", "--filter", "label="+projectLabel+"="+w.key)
	w.must(w.adopt("", true))
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	before := w.machine()

	file := filepath.Join(w.d.stateDir(), w.key+".json")
	whole, err := os.ReadFile(file)
	w.must(err)
	w.must(os.WriteFile(file, []byte(strings.Replace(string(whole), "{", `{"swap":{"commit":"x"},`, 1)), 0o600))
	w.fails(w.d.Forget(w.key), "troca pela metade")
	w.must(os.WriteFile(file, whole, 0o600))

	// With nothing else in reach.
	alone := &Deployer{Root: w.d.Root, Out: w.out}
	w.must(alone.Forget(w.key))
	w.equal("after forgetting", w.machine(), before)
	if kept, err := os.ReadFile(file + forgotten); err != nil || string(kept) != string(whole) {
		t.Errorf("the state was not kept: %v", err)
	}
	if states, err := w.d.states(); err != nil || len(states) != 0 {
		t.Errorf("states = %v, %v", states, err)
	}
	w.must(alone.Forget(w.key))
	w.fails(w.deploy(), "nao assume um app que ja roda")
	w.fails(w.adopt("", false), "foi o proprio homelab", file+forgotten)

	w.byHand()
	w.equal("volumes", docker("volume", "ls", "--quiet", "--filter", "label="+projectLabel+"="+w.key), volumes)
	w.equal("rows", w.rows(), "ok; v1; v2; v1")
	w.must(w.adopt("", true))
}

// Each case puts up one version and compares with another, or with a clone that
// is not as it was.
func TestWhatIsNotAdopted(t *testing.T) {
	const extra = "  other:\n    build: .\n    command: [serve]\n    stop_grace_period: 0s\n    volumes: [\"data:/data\"]\n"
	change := func(old, new string) func(*world) string {
		return func(w *world) string {
			before := w.compose("")
			after := strings.Replace(before, old, new, 1)
			if after == before {
				w.Fatalf("no %q in the compose file", old)
			}
			return w.commit(map[string]string{"compose.yaml": after})
		}
	}
	command := "command: [serve]\n"
	for name, c := range map[string]struct {
		first func(w *world) string // the compose file that runs, or the usual one
		up    func(w *world)        // how, or as usual
		then  func(w *world) string // what happens after it, with the commit to name
		want  []string
	}{
		"nothing runs": {up: func(*world) {}, want: []string{"nenhum container do projeto"}},
		"another name of project": {up: func(w *world) {
			w.composeUp([]string{"-p", w.key + "-x"})
			w.Cleanup(func() {
				_ = exec.Command("docker", "compose", "-p", w.key+"-x", "down", "--volumes", "--timeout", "0").Run()
			})
		}, want: []string{"nenhum container do projeto", "vazios"}},
		"no name in the file": {
			first: func(w *world) string { return strings.Replace(w.compose(""), "name: "+w.key+"\n", "", 1) },
			up:    func(w *world) { w.composeUp([]string{"-p", w.key}) },
			want:  []string{"falta o `name:`"}},
		"volume with another name": {then: func(w *world) string {
			w.list(", allow: { names: [another] }")
			return change("{ data: {} }", "{ data: { name: another } }")(w)
		}, want: []string{"/data passaria do volume ", " para o another"}},
		"volume in another folder": {then: change("data:/data", "data:/other"), want: []string{"_data, que hoje fica em /data, nao seria usado ali"}},
		"volume that is not there": {then: change(`"data:/data", `, `"data:/data", "more:/more", `), want: []string{"undefined volume more"}},
		"volume born empty": {then: func(w *world) string {
			return w.commit(map[string]string{"compose.yaml": strings.NewReplacer("{ data: {} }", "{ data: {}, more: {} }", `"data:/data", `, `"data:/data", "more:/more", `).Replace(w.compose(""))})
		}, want: []string{"_more nao existe, e nasceria vazio"}},
		"volume without a name": {first: func(w *world) string {
			return strings.Replace(w.compose(""), `"data:/data", `, `"data:/data", "/cache", `, 1)
		}, want: []string{"/cache, num volume sem nome"}},
		"files out of Git": {then: func(w *world) string {
			w.must(os.WriteFile(filepath.Join(w.clone(), "conf/kept"), []byte("data"), 0o600))
			return ""
		}, want: []string{"usa conf do clone, que tem arquivo fora do Git"}},
		"folder out of Git": {first: func(w *world) string {
			return strings.Replace(w.compose(""), "./conf:/conf:ro", "./own:/conf:ro", 1)
		}, want: []string{"own do clone, que nao esta no commit"}},
		"folder not used anymore": {then: change(`, "./conf:/conf:ro"`, ""), want: []string{"usa hoje conf do clone, e nao usaria mais"}},
		"service that left": {first: func(w *world) string { return w.compose(extra) }, then: func(w *world) string {
			return w.commit(map[string]string{"compose.yaml": w.compose("")})
		}, want: []string{"services.other: roda hoje, mas nao esta no compose"}},
		"service with a profile that is off": {first: func(w *world) string { return w.compose(extra) }, then: func(w *world) string {
			return w.commit(map[string]string{"compose.yaml": w.compose(extra + "    profiles: [more]\n")})
		}, want: []string{"services.other: roda hoje, e ficaria desligado"}},
		"service that does not run": {then: func(w *world) string {
			return w.commit(map[string]string{"compose.yaml": w.compose(extra)})
		}, want: []string{"services.other: esta no compose do commit, mas nao roda hoje"}},
		"service that is down": {first: func(w *world) string { return w.compose(extra) }, then: func(w *world) string {
			docker("stop", w.id("other"))
			return ""
		}, want: []string{"services.other: nao esta de pe"}},
		"service that is sick": {then: func(w *world) string {
			docker("exec", w.id("app"), "/app", "write", "/version", "broken")
			for docker("inspect", "--format", "{{.State.Health.Status}}", w.id("app")) != "unhealthy" {
				time.Sleep(100 * time.Millisecond)
			}
			return ""
		}, want: []string{"services.app: nao esta de pe e saudavel"}},
		"variable that gets lost": {
			first: func(w *world) string {
				return strings.Replace(w.compose(""), command, command+"    environment: { MODE: m4rk3d-a, SIZE: m4rk3d-b, KEY: m4rk3d-c, GONE: m4rk3d-d }\n", 1)
			},
			then: func(w *world) string {
				w.bitwarden()
				compose := strings.Replace(w.compose(""), command, command+"    environment: { MODE: '${THE_MODE:-}', SIZE: '', KEY: '${THE_KEY:-}' }\n", 1)
				return w.commit(map[string]string{"compose.yaml": strings.Replace(compose, "title: Demo", "title: Demo, optional_config: [THE_MODE], optional_secrets: [THE_KEY]", 1)})
			},
			want: []string{
				"services.app.environment.MODE: tem valor hoje, e ficaria vazia. Para dar valor: gh variable set THE_MODE --env homelab --repo someone/",
				"services.app.environment.SIZE: tem valor hoje, e ficaria vazia. O compose do commit a deixa vazia",
				"services.app.environment.KEY: tem valor hoje, e ficaria vazia. Guarde no projeto shared do Bitwarden com o nome TEST_",
				"services.app.environment.GONE: tem valor hoje, e ficaria vazia. O compose do commit nao da valor a ela",
			}},
		"port": {then: change(command, command+"    ports: [\"127.0.0.1:18999:81\"]\n"), want: []string{"services.app.ports: hoje publica nenhuma porta, e publicaria 127.0.0.1:18999->81/tcp"}},
		"secret that is not there": {then: func(w *world) string {
			w.bitwarden()
			return w.commit(map[string]string{"compose.yaml": w.with("secrets: [KEY]", "KEY")})
		}, want: []string{"faltam segredos", "__KEY"}},
		"registration that is refused": {then: change(command, command+"    privileged: true\n"), want: []string{"nao passou na conferencia", "privileged"}},
		"clone with a change": {then: func(w *world) string {
			w.must(os.WriteFile(filepath.Join(w.clone(), "version"), []byte("mine"), 0o600))
			return ""
		}, want: []string{"ha arquivo do git mudado"}},
		"clone that is gone": {then: func(w *world) string {
			w.must(os.Rename(w.clone(), w.clone()+"-moved"))
			return ""
		}, want: []string{"nao existe mais", "--commit <sha>"}},
		"clone in another commit": {then: func(w *world) string {
			w.commit(map[string]string{"notes.md": "words"})
			time.Sleep(1100 * time.Millisecond) // Git only counts seconds
			if out, err := exec.Command("git", "-C", w.clone(), "pull", "--quiet").CombinedOutput(); err != nil {
				w.Fatalf("%s", out)
			}
			return ""
		}, want: []string{"foi para outro commit depois que os containers foram criados"}},
		"clone that is gone, with the commit": {then: func(w *world) string {
			commit := strings.TrimSpace(w.git("rev-parse", "HEAD"))
			w.must(os.Rename(w.clone(), w.clone()+"-moved"))
			return commit
		}, want: []string{"usa conf do clone, que nao existe mais"}},
		"mounted file with a change, with the commit": {then: func(w *world) string {
			w.must(os.WriteFile(filepath.Join(w.clone(), "conf/text"), []byte("mine"), 0o600))
			return strings.TrimSpace(w.git("rev-parse", "HEAD"))
		}, want: []string{"usa conf do clone, com mudanca que nao esta em commit nenhum"}},
		"commit out of the main": {then: func(w *world) string {
			w.git("checkout", "--quiet", "-b", "side")
			commit := w.commit(map[string]string{"notes.md": "words"})
			w.git("checkout", "--quiet", "main")
			return commit
		}, want: []string{"nao esta na main"}},
		"not a commit": {then: func(*world) string { return "main" }, want: []string{"nao e um commit"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			compose := w.compose("")
			if c.first != nil {
				compose = c.first(w)
			}
			w.commit(map[string]string{"compose.yaml": compose, "conf/text": "one"})
			if c.up != nil {
				c.up(w)
			} else {
				w.byHand()
			}
			commit := ""
			if c.then != nil {
				commit = c.then(w)
			}
			before := w.machine()
			for _, yes := range []bool{false, true} {
				w.refuses(w.adopt(commit, yes), before, c.want...)
			}
		})
	}
}

// The clone of the homelab still has a commit that left the main.
func TestCommitThatLeftTheMainIsNotAdopted(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.compose(""), "conf/text": "one"})
	first := w.git("rev-parse", "HEAD")
	left := w.commit(map[string]string{"notes.md": "words"})
	w.byHand()
	w.must(w.adopt(left, false))
	w.git("reset", "--quiet", "--hard", first)
	w.refuses(w.adopt(left, true), w.machine(), "nao esta na main")
}

func TestAppOfTwoFilesIsNotAdopted(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.compose(""), "conf/text": "one", "more.yaml": "services: { app: { environment: { A: b } } }\n"})
	w.composeUp([]string{"-f", "compose.yaml", "-f", "more.yaml"})
	w.refuses(w.adopt("", true), w.machine(), "mais de um arquivo de compose")
}

func TestWhatOnlyLooksDifferentIsSaid(t *testing.T) {
	w := newWorld(t)
	fake := w.bitwarden()
	fake.HasSecrets(w.secret("KEY", "m4rk3d-new"))
	w.gh.HasVariables(map[string]string{"MODE": "other", "NEW": "x"})
	compose := strings.Replace(w.with("secrets: [KEY], config: [MODE, NEW]", "KEY", "MODE", "NEW"), "    build: .\n", "    build: .\n    labels: { note: \"${MODE}\" }\n", 1)
	w.commit(map[string]string{"compose.yaml": compose, "conf/text": "one"})
	w.byHand("KEY=m4rk3d-old", "MODE=now", "NEW=")
	before := w.machine()
	w.must(w.adopt("", true))
	w.equal("machine", w.machine(), before)
	out := w.out.String()
	for _, part := range []string{"a variavel KEY muda de valor", "a variavel MODE muda de valor", "a variavel NEW muda de valor", "o label note muda"} {
		if !strings.Contains(out, part) {
			t.Errorf("no %q in\n%s", part, out)
		}
	}
	if strings.Contains(out, "m4rk3d") {
		t.Error("a value was shown")
	}
	state, err := os.ReadFile(filepath.Join(w.d.stateDir(), w.key+".json"))
	w.must(err)
	if strings.Contains(string(state), "m4rk3d") {
		t.Error("a secret is in the state")
	}
	if s := w.state(); s.current().Config["MODE"] != "other" {
		t.Errorf("config = %v", s.current().Config)
	}
}

// Building again takes the ID of the image away from a container that runs.
func TestImageWhoseIDIsGone(t *testing.T) {
	gone := func(w *world) bool {
		return strings.Contains(docker("image", "inspect", docker("inspect", "--format", "{{.Image}}", w.id("app"))), "No such image")
	}
	build := func(w *world) {
		w.Helper()
		cmd := exec.Command("docker", "compose", "build")
		cmd.Dir = w.clone()
		if out, err := cmd.CombinedOutput(); err != nil {
			w.Fatalf("%s", out)
		}
	}
	start := func(t *testing.T) (*world, string) {
		w := newWorld(t)
		commit := w.commit(w.database("v1"))
		w.byHand()
		time.Sleep(1100 * time.Millisecond) // the time of the build is in what is around the image
		return w, commit
	}
	t.Run("same content", func(t *testing.T) {
		w, _ := start(t)
		build(w)
		if !gone(w) {
			t.Skip("this Docker keeps the ID")
		}
		before := w.machine()
		w.must(w.adopt("", true))
		w.equal("machine", w.machine(), before)
		w.commit(map[string]string{"version": "v2 breaks"})
		w.fails(w.deploy(), "Voltou para a versao")
		w.equal("rows", w.rows(), "ok; v1; v2 breaks; v1")
	})
	t.Run("another content", func(t *testing.T) {
		w, commit := start(t)
		w.must(os.WriteFile(filepath.Join(w.clone(), "version"), []byte("mine"), 0o600))
		build(w)
		if !gone(w) {
			t.Skip("this Docker keeps the ID")
		}
		w.refuses(w.adopt(commit, true), w.machine(), "a imagem que ele roda nao existe mais")
	})
}
