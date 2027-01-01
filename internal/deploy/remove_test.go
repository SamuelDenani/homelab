package deploy

import (
	"bytes"
	"context"
	"crypto/x509"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"homelab/internal/hostconfig"
	"homelab/internal/route"
	"homelab/internal/secrets"
)

func (w *world) remove() error {
	return w.d.Remove(context.Background(), w.key, w.appsFile, true)
}

func (w *world) networks() string {
	return docker("network", "ls", "--format", "{{.Name}}", "--filter", "label="+projectLabel+"="+w.key)
}

// gone checks what a removal takes out, and what it never does.
func (w *world) gone() {
	w.Helper()
	w.equal("containers", docker("ps", "--all", "--quiet", "--filter", "label="+projectLabel+"="+w.key), "")
	w.equal("networks", w.networks(), "")
	w.equal("images", strings.Join(w.images(), " "), "")
	w.equal("volumes", docker("volume", "ls", "--quiet", "--filter", "label="+projectLabel+"="+w.key), w.key+"_data")
	s := w.state()
	if s.Removal == nil || !s.Removal.Done || s.Removal.Title != "Demo" || s.current() != nil || s.Route != nil || s.Follow != nil && s.Follow.On {
		w.Errorf("state = %+v", s)
	}
}

func TestRemoveAndBack(t *testing.T) {
	w := newWorld(t)
	w.fails(w.remove(), "nao cuida de nenhum app "+w.key)
	if _, err := os.Stat(filepath.Join(w.d.Root, "apps", w.key)); err == nil {
		t.Error("a folder was made for an app that does not exist")
	}
	w.first()
	w.must(w.d.follow(w.key, func(f *Follow) bool {
		f.On, f.Issue = true, &Issue{Number: 12}
		return true
	}))
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	w.must(w.rollback())

	before := *w.state()
	w.out.Reset()
	w.must(w.d.Remove(context.Background(), w.key, w.appsFile, false))
	for _, part := range []string{"sairiam: o follow; os containers de app; as redes " + w.key + "_default; 2 imagem(ns)", "ficam: os volumes (" + w.key + "_data)", "a issue #12", "nada mudou. Para tirar: homelab remove " + w.key + " --yes"} {
		if !strings.Contains(w.out.String(), part) {
			t.Errorf("no %q in\n%s", part, w.out)
		}
	}
	if s := w.state(); s.Removal != nil || !s.Follow.On || w.id("app") == "" || len(s.Versions) != len(before.Versions) {
		t.Errorf("asking changed something: %+v", s)
	}

	// Out of the list too.
	w.must(os.WriteFile(w.appsFile, []byte("domain: example.test\napps: {}\n"), 0o600))
	w.out.Reset()
	w.must(w.remove())
	w.gone()
	if out := strings.Split(strings.TrimSpace(w.out.String()), "\n"); !strings.HasPrefix(out[len(out)-1], w.key+": ficam: os volumes") || !strings.Contains(w.out.String(), "a issue #12") {
		t.Errorf("output:\n%s", w.out)
	}
	if e := w.entry(); e.State != Waiting || e.Up || e.Title != "Demo" {
		t.Errorf("entry = %+v", e)
	}
	if look := w.look(); look.Containers != nil || look.Untitled != nil {
		t.Errorf("look = %+v", look)
	}
	w.fails(w.d.Remove(context.Background(), w.key, w.appsFile, false), "ja foi tirado")
	w.must(w.remove()) // and again is fine

	w.list("")
	w.fails(w.d.FollowOn(context.Background(), w.key, w.appsFile, nil), "foi tirado", "homelab deploy "+w.key)
	w.must(w.deploy())
	w.equal("version", w.cat("app", "/version"), "v2")
	w.equal("data", w.cat("app", "/data/first"), "v1")
	if s := w.state(); s.Removal != nil || s.Paused || len(s.Versions) != 1 {
		t.Errorf("state = %+v", s)
	}
}

func TestRemoveWithASwapCutShort(t *testing.T) {
	w := newWorld(t)
	w.first()
	a, err := w.d.open(w.key)
	w.must(err)
	w.must(a.begin(Version{Commit: strings.Repeat("a", 40)}, ""))
	a.close()
	w.fails(w.remove(), "troca pela metade", "homelab deploy "+w.key)
	if w.id("app") == "" || w.state().Removal != nil {
		t.Error("it was taken out")
	}
}

// What another app holds stays, running or not.
func TestRemoveLeavesASharedNetwork(t *testing.T) {
	w := newWorld(t)
	fixed := w.key + "-shared"
	t.Cleanup(func() { docker("network", "rm", fixed) })
	on := func(w *world) string {
		return strings.Replace(w.compose(""), "    build: .\n", "    build: .\n    networks: [lan]\n", 1) + "networks: { lan: { name: " + fixed + " } }\n"
	}
	other := addApp(t, filepath.Dir(w.d.Root), w.key+"-b")
	for _, one := range []*world{w, other} { // the first one makes the network
		one.list(", allow: { names: [" + fixed + "] }")
		one.commit(map[string]string{"compose.yaml": on(one), "conf/text": "one"})
		one.must(one.deploy())
	}
	was := started(other.id("app"))
	w.must(w.remove())
	w.equal("network", w.networks(), fixed)
	if !strings.Contains(w.out.String(), "a rede "+fixed+" fica, porque "+other.key+" usa") {
		t.Errorf("output:\n%s", w.out)
	}
	w.equal("the other app", started(other.id("app")), was)

	w.must(w.deploy())
	docker("stop", other.id("app"))
	w.must(w.remove())
	docker("start", other.id("app"))
	w.equal("the other app, which was stopped", docker("inspect", "--format", "{{.State.Running}}", other.id("app")), "true")
}

func TestRemoveClosesTheAddressWithCaddyStopped(t *testing.T) {
	g := newGate(t)
	g.started()
	g.commit(map[string]string{"compose.yaml": g.removable()})
	g.must(g.deploy())
	docker("stop", "--time", "0", g.name)
	g.must(g.remove())
	g.gone()
	g.equal("route", g.file(), "")
	if out := g.out.String(); strings.Contains(out, "aviso") {
		t.Errorf("output:\n%s", out)
	}
	docker("start", g.name)
	g.waits()
	g.gets("the name", "panel", device, 421)

	// The name is free for another app, and later for this one.
	a, err := g.d.open("another")
	g.must(err)
	defer a.close()
	g.must(a.freeHosts(Hosts{Web: "panel"}))
}

func TestRemoveStopsWhenTheAddressStays(t *testing.T) {
	g := newGate(t)
	g.started()
	g.commit(map[string]string{"compose.yaml": g.removable()})
	g.must(g.deploy())
	g.config("apps-of-others.caddy", "not a caddyfile {\n")
	g.fails(g.remove(), "o endereco nao saiu, e o app continua no ar")
	if g.id("app") == "" {
		t.Error("the app went, and its address did not")
	}
	g.must(os.Remove(filepath.Join(g.etc, "apps-of-others.caddy")))
	g.must(g.remove())
	g.gone()
	g.gets("the name", "panel", device, 421)
}

// removable is web with data.
func (g *gate) removable() string {
	return strings.Replace(g.web("panel"), "    stop_grace_period", "    volumes: [\"data:/data\"]\n    stop_grace_period", 1) + "volumes: { data: {} }\n"
}

const removeVariable = "HOMELAB_TEST_REMOVE"

// removeAsAnother is the other side of TestRemoveKilledAtEachStep: a homelab of
// its own, that the test can kill.
func removeAsAnother() {
	args := strings.Split(os.Getenv(removeVariable), "\n")
	if len(args) != 4 {
		return
	}
	pem, err := os.ReadFile(args[3])
	if err != nil {
		panic(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(pem)
	d := &Deployer{Root: args[0], Hostname: "test", Secrets: secrets.Bitwarden{}, Config: hostconfig.GitHub{}, Out: os.Stdout, Settle: time.Second,
		Routes: route.Settings{Roots: roots, Timeout: 2 * time.Second, Every: 100 * time.Millisecond, Limit: 6 * time.Second,
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr(device)}, nil
			}}}
	if err := d.Remove(context.Background(), args[1], args[2], true); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	os.Exit(0)
}

// Each time the homelab is killed right before one more of the things it asks
// Docker for, and then the command is run again.
func TestRemoveKilledAtEachStep(t *testing.T) {
	g := newGate(t)
	g.started()
	g.commit(map[string]string{"compose.yaml": g.removable(), "version": "v1"})
	g.must(g.deploy())

	docker("exec", g.id("app"), "/app", "write", "/data/kept", "since the start")
	real, err := exec.LookPath("docker")
	g.must(err)
	bin := t.TempDir()
	left := filepath.Join(bin, "left")
	g.must(os.WriteFile(filepath.Join(bin, "docker"), fmt.Appendf(nil, "#!/bin/sh\nread -r n <%s\nif [ \"$n\" = 0 ]; then kill -9 \"$PPID\"; exit 1; fi\necho $((n - 1)) >%s\nexec %s \"$@\"\n", left, left, real), 0o755))

	kills := 0
	for over := false; !over; kills++ {
		g.must(os.WriteFile(left, []byte(strconv.Itoa(kills)+"\n"), 0o600))
		var out bytes.Buffer
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), removeVariable+"="+strings.Join([]string{g.d.Root, g.key, g.appsFile, filepath.Join(g.etc, "cert.pem")}, "\n"))
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		status, _ := cmd.ProcessState.Sys().(syscall.WaitStatus)
		switch {
		case err == nil:
			over = true
		case !status.Signaled():
			t.Fatalf("it was not killed before call %d: %v\n%s", kills+1, err, out.String())
		}
		// A round of the service may come before the command.
		if s := g.state(); s.Removal != nil && s.current() != nil {
			g.must(g.d.Route(context.Background(), g.key, g.appsFile))
			g.equal("route after a round", g.file(), "")
		}
		g.must(g.remove())
		g.gone()
		g.equal("route", g.file(), "")
		g.gets("the name", "panel", device, 421)
		g.must(g.deploy())
		g.gets("back", "panel", device, 200, "v1")
		g.equal("data", g.cat("app", "/data/kept"), "since the start")
		if t.Failed() {
			t.Fatalf("after %d calls", kills)
		}
	}
	if kills < 10 {
		t.Errorf("only %d steps", kills)
	}
}
