package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab/internal/apps"
)

func (w *world) look() *Look {
	w.Helper()
	look, err := w.d.LookAt(context.Background(), w.appsFile)
	w.must(err)
	return look
}

func (w *world) entry() Entry {
	w.Helper()
	for _, e := range w.look().Entries {
		if e.Name == w.key {
			return e
		}
	}
	w.Fatal("the app is not there")
	return Entry{}
}

func TestHowAnAppIs(t *testing.T) {
	d := &Deployer{Root: t.TempDir()}
	if err := os.MkdirAll(d.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	busy, err := lock(filepath.Join(d.stateDir(), "busy.lock"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock(busy)

	at := time.Date(2027, 1, 1, 11, 0, 0, 0, time.UTC)
	commit, next := strings.Repeat("1a", 20), strings.Repeat("9f", 20)
	version := func(change ...func(*Version)) []Version {
		v := Version{Commit: commit, Images: map[string]string{"web": "x"}, DeployedAt: at, Title: "Demo", About: "Um app de exemplo"}
		for _, c := range change {
			c(&v)
		}
		return []Version{v}
	}
	addressed := func(v *Version) { v.Hosts.Web = "demo" }
	fell := &Failure{Commit: next, Reason: "o service web nao ficou saudavel", Final: true}
	well := []Container{{Service: "web", State: "running", Status: "Up 2 minutes (healthy)", Healthy: true}}
	was := func(state, status string) []Container {
		return []Container{{Service: "web", State: state, Status: status, Sick: strings.Contains(status, "(unhealthy)")}}
	}
	const noGateway = "sem endereco: a lista de apps nao diz qual e o Caddy"

	for name, c := range map[string]struct {
		key           string
		state         State
		containers    []Container
		want          string
		up            bool
		reason, url   string
		title         string
		hasNoGateway  bool
		versionIsGone bool
	}{
		"up":                       {state: State{Versions: version()}, containers: well, want: Running, up: true},
		"title with nothing in it": {state: State{Versions: version(func(v *Version) { v.Title = " :\n" })}, containers: well, want: Running, up: true, title: "demo"},
		"taken out, no title":      {state: State{Removal: &Removal{Done: true, Title: ":"}}, want: Waiting, title: "demo", versionIsGone: true},
		"before its first answer":  {state: State{Versions: version()}, containers: was("running", "Up 2 seconds (health: starting)"), want: Running, up: true},
		"swap going on":            {key: "busy", state: State{Versions: version(), Swap: &Swap{Commit: next}, Failure: fell}, containers: was("exited", "Exited (1) now"), want: Deploying},
		"swap cut short":           {state: State{Versions: version(), Swap: &Swap{Commit: next}}, containers: well, want: Failed, up: true, reason: "a troca para 9f9f9f9f9f9f parou no meio, e ainda nao foi desfeita"},
		"new one failed":           {state: State{Versions: version(), Failure: fell}, containers: well, want: Failed, up: true, reason: "a versao 9f9f9f9f9f9f nao subiu: o service web nao ficou saudavel"},
		"failed before paused":     {state: State{Versions: version(), Failure: fell, Paused: true}, containers: well, want: Failed, up: true, reason: "a versao 9f9f9f9f9f9f nao subiu: o service web nao ficou saudavel"},
		"failed with a list":       {state: State{Versions: version(), Failure: &Failure{Commit: next, Reason: "a versao 9f9f9f9f9f9f nao passou na conferencia:\n  web: x", Final: true}}, containers: well, want: Failed, up: true, reason: "a versao 9f9f9f9f9f9f nao passou na conferencia"},
		"to be tried again":        {state: State{Versions: version(), Failure: &Failure{Commit: next, Reason: "a troca foi interrompida"}}, containers: well, want: Running, up: true},
		"sick":                     {state: State{Versions: version()}, containers: was("running", "Up 2 hours (unhealthy)"), want: Failed, reason: "o service web nao esta saudavel"},
		"stopped by hand":          {state: State{Versions: version()}, containers: was("exited", "Exited (137) 2 hours ago"), want: Failed, reason: "o service web esta parado, e terminou com codigo 137"},
		"stopped, paused before":   {state: State{Versions: version(), Paused: true}, containers: was("paused", "Up 2 hours (Paused)"), want: Failed, reason: "o service web esta pausado"},
		"in a loop":                {state: State{Versions: version()}, containers: was("restarting", "Restarting (3) 1 second ago"), want: Failed, reason: "o service web cai e religa sem parar"},
		"nothing left":             {state: State{Versions: version()}, want: Failed, reason: "nenhum container dele existe"},
		"one is missing":           {state: State{Versions: version(func(v *Version) { v.Images["db"] = "y" })}, containers: well, want: Failed, reason: "o service db esta sem container"},
		"never went up":            {want: Waiting, title: "demo", versionIsGone: true},
		"first one failed":         {state: State{Failure: fell}, want: Failed, title: "demo", versionIsGone: true, reason: "a versao 9f9f9f9f9f9f nao subiu: o service web nao ficou saudavel"},
		"taken out":                {state: State{Removal: &Removal{Done: true, Title: "Demo"}}, want: Waiting, versionIsGone: true},
		"half taken out":           {state: State{Versions: version(addressed), Removal: &Removal{}}, want: Waiting, reason: "parou no meio de sair. Para terminar: homelab remove demo --yes"},
		"rollback":                 {state: State{Versions: version(), Paused: true}, containers: well, want: Paused, up: true},
		"proven address":           {state: State{Versions: version(addressed), Route: &Route{Text: "x", Name: "demo.example.test"}}, containers: well, want: Running, up: true, url: "https://demo.example.test"},
		"address refused":          {state: State{Versions: version(addressed), Route: &Route{Reason: "o nome demo.example.test ainda nao existe no DNS\nmais"}}, containers: well, want: Running, up: true, reason: "sem endereco: o nome demo.example.test ainda nao existe no DNS"},
		"address with a problem":   {state: State{Versions: version(addressed), Route: &Route{Text: "x", Name: "demo.example.test", Reason: "o Caddy recusou a rota: x"}}, containers: well, want: Running, up: true, url: "https://demo.example.test", reason: "o endereco esta com problema: o Caddy recusou a rota: x"},
		"address turned off":       {state: State{Versions: version(addressed), Route: &Route{Off: true}}, containers: well, want: Running, up: true, reason: "sem endereco: desligado por homelab route demo --off"},
		"nobody gives addresses":   {state: State{Versions: version(addressed)}, containers: well, want: Running, up: true, reason: noGateway, hasNoGateway: true},
		"failed and without route": {state: State{Versions: version(addressed), Failure: fell}, containers: well, want: Failed, up: true, reason: "a versao 9f9f9f9f9f9f nao subiu: o service web nao ficou saudavel; sem endereco: ainda nao conferido"},
		"long reason":              {state: State{Versions: version(), Failure: &Failure{Commit: next, Reason: strings.Repeat("é", 300), Final: true}}, containers: well, want: Failed, up: true, reason: "a versao 9f9f9f9f9f9f nao subiu: " + strings.Repeat("é", 200-3-len("a versao 9f9f9f9f9f9f nao subiu: ")) + "..."},
	} {
		t.Run(name, func(t *testing.T) {
			list := &apps.List{Gateway: &apps.Gateway{}}
			if c.hasNoGateway {
				list.Gateway = nil
			}
			if c.key == "" {
				c.key = "demo"
			}
			e := d.entryOf(c.key, &c.state, list, c.containers)
			if e.State != c.want || e.Up != c.up || e.Reason != c.reason || e.URL != c.url {
				t.Errorf("is %s, up %v, %q, %q\nwant %s, up %v, %q, %q", e.State, e.Up, e.Reason, e.URL, c.want, c.up, c.reason, c.url)
			}
			if c.title == "" {
				c.title = "Demo"
			}
			if e.Title != c.title {
				t.Errorf("title = %q, want %q", e.Title, c.title)
			}
			if gone := e.Version == "" && e.DeployedAt == nil; gone != c.versionIsGone || !gone && (e.Version != "1a1a1a1a1a1a" || !e.DeployedAt.Equal(at)) {
				t.Errorf("version = %q since %v", e.Version, e.DeployedAt)
			}
			if line := e.line(); !strings.HasPrefix(line, c.key+": ") || strings.Contains(line, "\n") {
				t.Errorf("line = %q", line)
			}
		})
	}
}

// Whoever reads the file never sees half of it, and the folder is the same one
// all along.
func TestCatalogIsTradedInOneStep(t *testing.T) {
	d := &Deployer{Root: filepath.Join(t.TempDir(), "var")}
	entries := []Entry{{Name: "demo", Title: strings.Repeat("x", 30_000)}}
	now := time.Date(2027, 1, 1, 12, 0, 0, 5, time.UTC)
	if err := d.WriteCatalog(nil, now); err != nil {
		t.Fatal(err)
	}
	folder, err := os.Stat(d.catalogDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(d.catalogDir(), "catalog.json")
	if b, _ := os.ReadFile(file); string(b) != "{\n  \"schema_version\": 1,\n  \"updated_at\": \"2027-01-01T12:00:00Z\",\n  \"apps\": []\n}\n" {
		t.Errorf("empty catalog = %s", b)
	}

	done, wrong := make(chan struct{}), make(chan error, 1)
	go func() {
		defer close(wrong)
		for reads := 0; ; reads++ {
			b, err := os.ReadFile(file)
			var c Catalog
			if err := errors.Join(err, json.Unmarshal(b, &c)); err != nil {
				wrong <- err
				return
			}
			select {
			case <-done:
				if reads < 1000 {
					wrong <- errors.New("it was barely read")
				}
				return
			default:
			}
		}
	}()
	for i := range 1000 {
		if err := d.WriteCatalog(entries[:i%2], now); err != nil {
			t.Fatal(err)
		}
	}
	for range 50 { // the reader gets its share even in a slow machine
		time.Sleep(20 * time.Millisecond)
	}
	close(done)
	if err := <-wrong; err != nil {
		t.Error(err)
	}
	after, err := os.Stat(d.catalogDir())
	if err != nil || !os.SameFile(folder, after) || after.Mode().Perm() != 0o755 {
		t.Errorf("folder = %v, %v", after, err)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("file = %v, %v", info, err)
	}
	if left, _ := os.ReadDir(d.catalogDir()); len(left) != 1 {
		t.Errorf("left in the folder: %v", left)
	}
}

func TestCatalogOfTheMachine(t *testing.T) {
	w := newWorld(t)
	w.must(os.WriteFile(w.appsFile, []byte(projects+"apps:\n  "+w.key+": { repo: someone/"+w.key+" }\n  another: { repo: someone/another }\n"), 0o600))
	if e := w.entry(); e.State != Waiting || e.Title != w.key {
		t.Errorf("before it goes up: %+v", e)
	}
	w.first()
	look := w.look()
	if len(look.Entries) != 2 || look.Entries[0].Name != "another" || look.Entries[0].State != Waiting {
		t.Errorf("entries = %+v", look.Entries)
	}
	if e := w.entry(); e.State != Running || !e.Up || e.Title != "Demo" || e.Version != short(w.state().current().Commit) {
		t.Errorf("once it is up: %+v", e)
	}
	if len(look.Containers) != 1 || look.Containers[0].ID == "" || len(look.Untitled) != 0 {
		t.Errorf("look = %+v", look)
	}

	w.commit(map[string]string{"version": "broken"})
	w.fails(w.deploy(), "Voltou")
	if e := w.entry(); e.State != Failed || !e.Up || !strings.HasSuffix(e.Reason, "nao subiu: o service app nao ficou saudavel") {
		t.Errorf("with the new version broken: %+v", e)
	}

	docker("stop", w.id("app"))
	if e := w.entry(); e.State != Failed || e.Up || !strings.HasPrefix(e.Reason, "o service app esta parado") {
		t.Errorf("stopped by hand: %+v", e)
	}
	w.out.Reset()
	w.must(w.d.PrintStatus(context.Background(), w.appsFile))
	if out := w.out.String(); !strings.HasPrefix(out, "another: ainda nao subiu\n"+w.key+": fora do ar, "+short(w.state().current().Commit)+" desde ") {
		t.Errorf("status:\n%s", out)
	}

	// Out of the list it goes on being told about, and so does the rest when one
	// state cannot be read.
	w.must(os.WriteFile(w.appsFile, []byte("domain: example.test\napps: {}\n"), 0o600))
	w.must(os.WriteFile(filepath.Join(w.d.stateDir(), "odd.json"), []byte(`{"format": 99}`), 0o600))
	entries := w.look().Entries
	if len(entries) != 2 || entries[0].Name != "odd" || entries[0].State != Failed || entries[1].Name != w.key || entries[1].Title != "Demo" {
		t.Errorf("entries = %+v", entries)
	}
}

// A state of an older homelab has no title, and gets it without a deploy.
func TestTitleOfAnOldState(t *testing.T) {
	w := newWorld(t)
	w.first()
	file := filepath.Join(w.d.stateDir(), w.key+".json")
	b, err := os.ReadFile(file)
	w.must(err)
	var all map[string]any
	w.must(json.Unmarshal(b, &all))
	delete(all["versions"].([]any)[0].(map[string]any), "title")
	b, err = json.Marshal(all)
	w.must(err)
	if bytes.Contains(b, []byte("Demo")) {
		t.Fatalf("state = %s", b)
	}
	w.must(os.WriteFile(file, b, 0o600))

	look := w.look()
	if look.Entries[0].Title != w.key || !slices.Equal(look.Untitled, []string{w.key}) {
		t.Errorf("look = %+v", look)
	}
	w.must(w.d.Describe(context.Background(), w.key, w.appsFile))
	if look := w.look(); look.Entries[0].Title != "Demo" || look.Untitled != nil {
		t.Errorf("look = %+v", look)
	}
}

// reads is an app that mounts the catalog, and runs as nobody in particular.
func (w *world) reads() string {
	return strings.NewReplacer(`"./conf:/conf:ro"`, `"${HOMELAB_CATALOG:-./conf}:/catalog:ro"`, "stop_grace_period", `user: "1234:1234"`+"\n    stop_grace_period").Replace(w.compose(""))
}

func TestAppThatReadsTheCatalog(t *testing.T) {
	w := newWorld(t)
	w.commit(map[string]string{"compose.yaml": w.reads(), "conf/text": "one"})
	w.fails(w.deploy(), "services.app.volumes: le o catalogo dos apps. Libera: allow.catalog: true")

	w.list(", allow: { catalog: true }")
	w.must(w.deploy())
	for _, title := range []string{"First", "Second"} {
		w.must(w.d.WriteCatalog([]Entry{{Name: "demo", Title: title}}, time.Now()))
		if got := w.cat("app", "/catalog/catalog.json"); !strings.Contains(got, title) {
			t.Errorf("the container does not see %q:\n%s", title, got)
		}
	}
	if out := docker("exec", w.id("app"), "/app", "write", "/catalog/x", "y"); !strings.Contains(out, "read-only") {
		t.Errorf("the container wrote in the catalog: %s", out)
	}

	// Without the permission it goes back to the folder of its repo, when it is
	// what there is to go back to.
	w.list("")
	w.commit(map[string]string{"compose.yaml": w.compose(""), "version": "broken"})
	w.fails(w.deploy(), "Voltou para a versao")
	w.equal("its own folder", w.cat("app", "/catalog/text"), "one")
}
