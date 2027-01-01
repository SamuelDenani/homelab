package deploy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab/internal/route"
)

// These tests use a Caddy for real, which is the one image that is downloaded.
// It has a certificate made here, for names that only exist here.

const (
	caddyImage = "caddy:2.11.9-alpine"
	device     = "100.64.0.9" // a known one, which is also where the names lead
	other      = "100.64.0.10"

	snippet = `(homelab_app) {
	bind 127.0.0.1
	@stranger not remote_ip ` + device + `
	respond @stranger "no" 403
	request_header -Tailscale-*
	request_header Tailscale-User-Login "me@example.test"
}
`
	opened = "(homelab_app) {\n\tbind 127.0.0.1\n}\n"
)

type gate struct {
	*world
	etc   string
	name  string // the container
	port  int
	app   int // the port of the app in this machine
	names map[string]string
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// newGate is a world with a Caddy that reads the routes, and an app not up yet.
func newGate(t *testing.T) *gate {
	t.Helper()
	w := newWorld(t)
	g := &gate{world: w, etc: filepath.Join(filepath.Dir(w.d.Root), "etc"), name: w.key + "-gateway", port: freePort(t), app: freePort(t), names: map[string]string{}}
	w.must(os.MkdirAll(g.etc, 0o755))
	w.must(os.MkdirAll(filepath.Join(w.d.Root, "routes"), 0o755))
	roots := g.certificate()
	g.config("devices.caddy", snippet)
	g.config("Caddyfile", fmt.Sprintf(`{
	admin off
	auto_https disable_redirects
	https_port %d
	servers {
		listener_wrappers {
			proxy_protocol {
				allow 127.0.0.1/32
			}
			tls
		}
	}
}
*.example.test {
	bind 127.0.0.1
	tls /etc/caddy/cert.pem /etc/caddy/key.pem
	respond "nobody" 421
}
import devices*.caddy
import /routes/*.caddy
import apps*.caddy
`, g.port))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("caddy:\n%s", docker("logs", g.name))
		}
		docker("rm", "--force", "--volumes", g.name)
	})
	w.d.Routes = route.Settings{Roots: roots, Timeout: 2 * time.Second, Every: 100 * time.Millisecond, Limit: 6 * time.Second,
		Resolve: func(_ context.Context, name string) ([]netip.Addr, error) {
			at, ok := g.names[strings.TrimSuffix(name, ".example.test")]
			if !ok {
				at = device
			}
			if at == "" {
				return nil, &net.DNSError{IsNotFound: true}
			}
			return []netip.Addr{netip.MustParseAddr(at)}, nil
		}}
	g.listed()
	return g
}

// listed writes a list of apps that has the Caddy.
func (g *gate) listed() {
	g.Helper()
	g.must(os.WriteFile(g.appsFile, fmt.Appendf(nil, "%sgateway: { project: %s, service: caddy, port: %d }\napps:\n  %s: { repo: someone/%s }\n", projects, g.name, g.port, g.key, g.key), 0o600))
}

func (g *gate) start(more ...string) {
	g.Helper()
	args := append([]string{"run", "--detach", "--name", g.name, "--network", "host", "--restart", "unless-stopped",
		"--read-only", "--tmpfs", "/config", "--cap-drop", "ALL",
		"--label", projectLabel + "=" + g.name, "--label", serviceLabel + "=caddy", "--label", oneOffLabel + "=False",
		"--volume", g.etc + ":/etc/caddy:ro"}, more...)
	if out, err := exec.Command("docker", append(args, caddyImage)...).CombinedOutput(); err != nil {
		g.Fatalf("caddy: %s", out)
	}
	g.waits()
}

func (g *gate) started() { g.Helper(); g.start("--volume", g.d.routesDir()+":/routes:ro") }

// waits until Caddy answers.
func (g *gate) waits() {
	g.Helper()
	for range 100 {
		if code, _ := g.ask("nobody", device); code == 421 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	g.Fatalf("caddy does not answer:\n%s", docker("logs", g.name))
}

func (g *gate) certificate() *x509.CertPool {
	g.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	g.must(err)
	about := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"*.example.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	cert, err := x509.CreateCertificate(rand.Reader, about, about, key.Public(), key)
	g.must(err)
	private, err := x509.MarshalPKCS8PrivateKey(key)
	g.must(err)
	text := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
	g.config("cert.pem", string(text))
	g.config("key.pem", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})))
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(text)
	return roots
}

func (g *gate) config(name, text string) {
	g.Helper()
	g.must(os.WriteFile(filepath.Join(g.etc, name), []byte(text), 0o644))
}

// dial gets to Caddy as a device, or as nobody in particular.
func (g *gate) dial(host, from string) (net.Conn, error) {
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", g.port))
	if err != nil {
		return nil, err
	}
	if from != "" {
		fmt.Fprintf(conn, "PROXY TCP4 %s 127.0.0.1 1 443\r\n", from)
	}
	secure := tls.Client(conn, &tls.Config{ServerName: host + ".example.test", RootCAs: g.d.Routes.Roots})
	_ = secure.SetDeadline(time.Now().Add(10 * time.Second))
	return secure, secure.Handshake()
}

func (g *gate) ask(host, from string, headers ...string) (int, string) {
	conn, err := g.dial(host, from)
	if err != nil {
		return 0, err.Error()
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s.example.test\r\nConnection: close\r\nSec-Fetch-Site: none\r\n%s\r\n", host, strings.Join(append(headers, ""), "\r\n"))
	out, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0, err.Error()
	}
	defer out.Body.Close()
	body, _ := io.ReadAll(out.Body)
	return out.StatusCode, string(body)
}

func (g *gate) gets(what, host, from string, code int, parts ...string) {
	g.Helper()
	got, body := g.ask(host, from)
	if got != code {
		g.Errorf("%s: %s gave %d to %q, want %d: %s", what, host, got, from, code, body)
	}
	for _, part := range parts {
		if !strings.Contains(body, part) {
			g.Errorf("%s: no %q in %q", what, part, body)
		}
	}
}

// socket opens a connection that stays, and checks that it echoes.
func (g *gate) socket(host string) (echo func(text string) error, leave func()) {
	g.Helper()
	conn, err := g.dial(host, device)
	g.must(err)
	fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s.example.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", host)
	in := bufio.NewReader(conn)
	if out, err := http.ReadResponse(in, nil); err != nil || out.StatusCode != http.StatusSwitchingProtocols {
		g.Fatalf("upgrade: %v, %v", out, err)
	}
	return func(text string) error {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(conn, text); err != nil {
			return err
		}
		back := make([]byte, len(text))
		if _, err := io.ReadFull(in, back); err != nil || string(back) != text {
			return fmt.Errorf("got %q, %v", back, err)
		}
		return nil
	}, func() { conn.Close() }
}

// reloads counts how many times Caddy was asked to read everything again.
func (g *gate) reloads() int { return strings.Count(docker("logs", g.name), "reloading config") }

func (g *gate) file() string {
	g.Helper()
	text, err := route.Read(g.d.routesDir(), g.key)
	g.must(err)
	return text
}

// web is an app with an address. The port is fixed in the machine, as the
// check wants.
func (g *gate) web(host string) string {
	return fmt.Sprintf(`name: %s
x-homelab: { version: 1, title: Demo, web: { service: app, port: 80, host: %s } }
services:
  app:
    build: .
    command: [web, ":80"]
    stop_grace_period: 0s
    environment: { WEB_HOST: "${HOMELAB_WEB_HOST:-nothing}" }
    ports: ["127.0.0.1:%d:80"]
    healthcheck: { test: [CMD, /app, healthy], interval: 200ms, retries: 2 }
`, g.key, host, g.app)
}

func (g *gate) unrouted() []string {
	g.Helper()
	keys, err := g.d.Unrouted(context.Background(), g.appsFile)
	g.must(err)
	return keys
}

func (g *gate) says(part string) {
	g.Helper()
	if !strings.Contains(g.out.String(), part) {
		g.Errorf("no %q in\n%s", part, g.out)
	}
	g.out.Reset()
}

func (g *gate) list() string {
	g.Helper()
	g.out.Reset()
	g.must(g.d.ListRoutes(context.Background(), g.appsFile))
	defer g.out.Reset()
	return g.out.String()
}

func TestFirstDeployOpensTheAddress(t *testing.T) {
	g := newGate(t)
	g.started()
	g.commit(map[string]string{"compose.yaml": g.web("panel")})
	g.must(g.deploy())
	g.says("endereco no ar: https://panel.example.test")
	g.equal("file", g.file(), "panel.example.test {\n\timport homelab_app\n\treverse_proxy 127.0.0.1:"+fmt.Sprint(g.app)+" {\n\t\tstream_close_delay 10m\n\t}\n}\n")
	if info, err := os.Stat(filepath.Join(g.d.routesDir(), g.key+".caddy")); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("file: %v, %v", info, err)
	}
	g.equal("HOMELAB_WEB_HOST", docker("exec", g.id("app"), "/app", "env", "WEB_HOST"), "panel.example.test")
	g.equal("list", g.list(), g.key+": https://panel.example.test\n")

	g.gets("a known device", "panel", device, 200, "v1 host=panel.example.test login=me@example.test")
	g.gets("an unknown device", "panel", other, 403)
	g.gets("a connection that says nothing", "panel", "", 403)
	if _, body := g.ask("panel", device, "Tailscale-User-Login: boss@example.test", "Tailscale-User-Name: Boss"); !strings.Contains(body, "login=me@example.test other=") || strings.Contains(strings.ToLower(body), "boss") {
		t.Errorf("a made-up login got to the app: %s", body)
	}

	// An ordinary deploy leaves Caddy alone, and so does a round.
	echo, leave := g.socket("panel")
	defer leave()
	g.must(echo("one"))
	before := g.reloads()
	g.commit(map[string]string{"notes.md": "words"})
	g.must(g.deploy())
	if keys := g.unrouted(); len(keys) != 0 || g.reloads() != before {
		t.Errorf("unrouted = %v, and Caddy read everything %d times more", keys, g.reloads()-before)
	}
	// And what it has to read again for another app does not cut this one.
	docker("exec", g.name, "kill", "-USR1", "1")
	time.Sleep(time.Second)
	g.must(echo("two"))
	g.commit(map[string]string{"version": "v2"})
	g.must(g.deploy())
	g.gets("the next version", "panel", device, 200, "v2")
	if g.reloads() != before+1 {
		t.Errorf("a new version made Caddy read everything again")
	}

	// Taken out by hand, it stays out until somebody asks.
	g.must(g.d.RouteOff(context.Background(), g.key, g.appsFile))
	g.gets("off", "panel", device, 421)
	g.equal("file", g.file(), "")
	g.equal("list", g.list(), g.key+": desligado por homelab route "+g.key+" --off\n")
	g.commit(map[string]string{"version": "v3"})
	g.must(g.deploy())
	g.says("esta desligado")
	if keys := g.unrouted(); len(keys) != 0 {
		t.Errorf("unrouted = %v", keys)
	}
	g.gets("off after a deploy", "panel", device, 421)
	g.must(g.d.RouteOn(context.Background(), g.key, g.appsFile))
	g.gets("on", "panel", device, 200, "v3")

	// A Caddy that was made again has to show that it opens, and nothing else.
	docker("rm", "--force", g.name)
	g.started()
	if keys := g.unrouted(); len(keys) != 1 {
		t.Errorf("unrouted = %v", keys)
	}
	g.must(g.d.Route(context.Background(), g.key, g.appsFile))
	if keys := g.unrouted(); len(keys) != 0 || g.reloads() != 0 {
		t.Errorf("unrouted = %v, %d reloads", keys, g.reloads())
	}

	// An app that is forgotten is as up as before, address included.
	g.must(g.d.Forget(g.key))
	if keys := g.unrouted(); len(keys) != 0 {
		t.Errorf("unrouted = %v", keys)
	}
	g.gets("forgotten", "panel", device, 200)
	g.must(g.d.RouteOff(context.Background(), g.key, g.appsFile))
	time.Sleep(500 * time.Millisecond)
	g.gets("forgotten and off", "panel", device, 421)
	g.fails(g.d.RouteOff(context.Background(), g.key, g.appsFile), "nao tem endereco")
}

func TestAddressByASocket(t *testing.T) {
	g := newGate(t)
	compose := fmt.Sprintf(`name: %s
x-homelab: { version: 1, title: Demo, web: { service: app, socket: web.sock, host: panel } }
volumes: { sock: {} }
services:
  app:
    build: .
    command: [web, /sock/web.sock]
    stop_grace_period: 0s
    volumes: ["sock:/sock"]
    healthcheck: { test: [CMD, /app, healthy], interval: 200ms, retries: 2 }
`, g.key)
	// The volume exists once the app was up, and a Caddy without it says so.
	g.started()
	g.commit(map[string]string{"compose.yaml": compose})
	g.must(g.deploy())
	g.says("sem endereco: o Caddy nao enxerga o socket /run/homelab/panel/web.sock")
	g.equal("file", g.file(), "")
	docker("rm", "--force", g.name)
	g.start("--volume", g.d.routesDir()+":/routes:ro", "--volume", g.key+"_sock:/run/homelab/panel:ro")
	g.must(g.d.Route(context.Background(), g.key, g.appsFile))
	g.gets("a known device", "panel", device, 200, "login=me@example.test")
	g.gets("an unknown device", "panel", other, 403)
	echo, leave := g.socket("panel")
	defer leave()
	g.must(echo("one"))
}

func TestSnippetThatClosesNothing(t *testing.T) {
	g := newGate(t)
	g.config("devices.caddy", opened)
	g.started()
	g.commit(map[string]string{"compose.yaml": g.web("panel")})
	g.must(g.deploy())
	g.says("sem endereco: panel.example.test abre para qualquer aparelho")
	g.equal("file", g.file(), "")
	time.Sleep(500 * time.Millisecond)
	g.gets("a stranger", "panel", "", 421)
	g.gets("a known device", "panel", device, 421)
	g.equal("container", docker("inspect", "--format", "{{.State.Running}}", g.id("app")), "true")

	// The same one over a route that was good takes that one out too.
	g.config("devices.caddy", snippet)
	g.must(g.d.RouteOn(context.Background(), g.key, g.appsFile))
	g.config("devices.caddy", opened)
	g.commit(map[string]string{"compose.yaml": g.web("other")})
	g.must(g.deploy())
	g.equal("file", g.file(), "")
	time.Sleep(500 * time.Millisecond)
	g.gets("the one of before", "panel", "", 421)
}

func TestConfigurationThatCaddyRefuses(t *testing.T) {
	g := newGate(t)
	g.started()
	g.commit(map[string]string{"compose.yaml": g.web("panel")})
	g.must(g.deploy())
	good := g.file()
	comesBack := func(what string) {
		t.Helper()
		docker("restart", "--time", "1", g.name)
		g.waits()
		g.gets(what, "panel", device, 200)
	}

	g.config("apps-by-hand.caddy", "taken.example.test {\n\tbind 127.0.0.1\n\trespond \"by hand\"\n}\n")
	before := g.reloads()
	g.commit(map[string]string{"compose.yaml": g.web("taken")})
	g.must(g.deploy())
	g.says("https://panel.example.test esta com problema: o Caddy recusou a rota: ambiguous site definition: taken.example.test")
	g.equal("file", g.file(), good)
	if g.reloads() != before {
		t.Error("Caddy read a configuration that it refuses")
	}
	comesBack("after a repeated name")

	g.must(os.Remove(filepath.Join(g.etc, "apps-by-hand.caddy")))
	g.must(g.d.RouteOn(context.Background(), g.key, g.appsFile))
	g.gets("once the name is free", "taken", device, 200)
	g.gets("and the one of before", "panel", device, 421)

	// Without the snippet no file of ours is good, so none stays.
	g.must(os.Remove(filepath.Join(g.etc, "devices.caddy")))
	g.commit(map[string]string{"compose.yaml": g.web("panel")})
	g.must(g.deploy())
	g.says("o Caddy recusou a rota")
	g.equal("file", g.file(), "")
	docker("restart", "--time", "1", g.name)
	g.waits()
	g.config("devices.caddy", snippet)
	g.must(g.d.Route(context.Background(), g.key, g.appsFile))
	g.gets("with the snippet back", "panel", device, 200)
}

func TestAddressFollowsARollback(t *testing.T) {
	g := newGate(t)
	g.started()
	g.commit(map[string]string{"compose.yaml": g.web("panel")})
	g.must(g.deploy())
	g.app = freePort(t) // and another port
	g.commit(map[string]string{"compose.yaml": g.web("other"), "version": "v2"})
	g.must(g.deploy())
	g.gets("the new name", "other", device, 200, "v2 host=other")
	g.gets("the old name", "panel", device, 421)
	g.must(g.rollback())
	g.gets("the old name after a rollback", "panel", device, 200, "v1 host=panel")
	g.gets("the new name after a rollback", "other", device, 421)
}

func TestKilledBeforeTheReload(t *testing.T) {
	g := newGate(t)
	g.started()
	g.commit(map[string]string{"compose.yaml": g.web("panel")})
	g.must(g.deploy())
	good := g.file()
	g.commit(map[string]string{"compose.yaml": g.web("other")})
	g.names["other"] = ""
	g.must(g.deploy())
	g.names["other"] = device
	killed := strings.Replace(good, "panel", "other", 1)
	file := filepath.Join(g.d.routesDir(), g.key+".caddy")
	g.must(os.WriteFile(file, []byte(killed), 0o644))
	if keys := g.unrouted(); len(keys) != 1 {
		t.Fatalf("unrouted = %v", keys)
	}
	g.must(g.d.Route(context.Background(), g.key, g.appsFile))
	g.gets("after the next round", "other", device, 200)
	if keys := g.unrouted(); len(keys) != 0 {
		t.Errorf("unrouted = %v", keys)
	}

	// The same, with a file that Caddy refuses and a machine that restarted.
	good = g.file()
	g.names["panel"] = ""
	g.commit(map[string]string{"compose.yaml": g.web("panel")})
	g.must(g.deploy())
	docker("stop", "--time", "1", g.name)
	g.must(os.WriteFile(file, []byte("panel.example.test {\n\timport nobody\n}\n"), 0o644))
	g.fails(g.d.Route(context.Background(), g.key, g.appsFile), "nao esta no ar")
	g.equal("file", g.file(), good)
	docker("start", g.name)
	g.waits()
	g.gets("the one of before", "other", device, 200)
}

func TestNameThatIsNotReady(t *testing.T) {
	g := newGate(t)
	g.started()
	g.names["panel"] = "192.0.2.1"
	g.commit(map[string]string{"compose.yaml": g.web("panel")})
	g.must(g.deploy())
	g.says("sem endereco: o nome panel.example.test ja tem dono")
	g.names["panel"] = ""
	g.fails(g.d.Route(context.Background(), g.key, g.appsFile), "ainda nao existe no DNS")
	g.equal("file", g.file(), "")
	g.equal("version", g.cat("app", "/version"), "v1")
	if line := g.list(); !strings.Contains(line, "sem endereco: o nome panel.example.test ainda nao existe") {
		t.Errorf("list = %s", line)
	}
	g.must(g.d.ListFollowed(g.appsFile))
	g.says("sem endereco: o nome panel.example.test ainda nao existe")
	g.fails(g.d.RouteOn(context.Background(), g.key, g.appsFile), "nao esta pronto")
	if keys := g.unrouted(); len(keys) != 1 {
		t.Errorf("unrouted = %v", keys)
	}
	delete(g.names, "panel")
	g.must(g.d.Route(context.Background(), g.key, g.appsFile))
	g.gets("once it exists", "panel", device, 200)
	g.out.Reset()
	g.must(g.d.ListFollowed(g.appsFile))
	if strings.Contains(g.out.String(), "sem endereco") {
		t.Errorf("still says: %s", g.out)
	}
}

func TestCaddyThatIsNotThere(t *testing.T) {
	g := newGate(t)
	g.commit(map[string]string{"compose.yaml": g.web("panel")})
	g.must(g.deploy())
	g.says("sem endereco: o Caddy que a lista de apps indica nao existe")
	g.start() // without the folder of the routes
	g.commit(map[string]string{"version": "v2"})
	g.must(g.deploy())
	g.says("sem endereco: o Caddy no ar nao enxerga a pasta")
	g.equal("file", g.file(), "")
	docker("rm", "--force", g.name)
	g.started()
	docker("stop", "--time", "1", g.name)
	g.commit(map[string]string{"version": "v3"})
	g.must(g.deploy())
	g.says("nao esta no ar")
	g.equal("file", g.file(), "")
	g.equal("version", g.cat("app", "/version"), "v3")
}

func TestListWithoutAGateway(t *testing.T) {
	g := newGate(t)
	g.started()
	g.list0()
	g.commit(map[string]string{"compose.yaml": g.web("panel")})
	g.must(g.deploy())
	g.says("aviso: o deploy ainda nao cuida de web")
	g.equal("HOMELAB_WEB_HOST", docker("exec", g.id("app"), "/app", "env", "WEB_HOST"), "nothing")
	g.equal("file", g.file(), "")
	if keys := g.unrouted(); len(keys) != 0 {
		t.Errorf("unrouted = %v", keys)
	}
	b, err := os.ReadFile(filepath.Join(g.d.stateDir(), g.key+".json"))
	g.must(err)
	if bytes.Contains(b, []byte(`"route"`)) {
		t.Errorf("state = %s", b)
	}
	g.fails(g.d.RouteOn(context.Background(), g.key, g.appsFile), "nao diz qual e o Caddy")

	// What was up before the list had one gets its address in the next round,
	// even when an older homelab put it up.
	a, err := g.d.open(g.key)
	g.must(err)
	a.state.Versions[0].Web = nil
	g.must(a.save())
	a.close()
	g.listed()
	if keys := g.unrouted(); len(keys) != 1 {
		t.Fatalf("unrouted = %v", keys)
	}
	g.must(g.d.Route(context.Background(), g.key, g.appsFile))
	g.gets("after the next round", "panel", device, 200)
}

// list0 is the list without the Caddy.
func (g *gate) list0() { g.Helper(); g.world.list("") }

// A name that Caddy still serves openly, by a file that somebody just removed,
// is not taken for a snippet that closes nothing.
func TestNameThatWasOpenedByHand(t *testing.T) {
	g := newGate(t)
	g.config("apps-by-hand.caddy", fmt.Sprintf("panel.example.test {\n\tbind 127.0.0.1\n\treverse_proxy 127.0.0.1:%d\n}\n", g.app))
	g.started()
	g.commit(map[string]string{"compose.yaml": g.web("panel")})
	g.must(g.deploy())
	g.says("o Caddy recusou a rota: ambiguous site definition: panel.example.test")
	g.gets("by hand", "panel", "", 200)
	g.must(os.Remove(filepath.Join(g.etc, "apps-by-hand.caddy")))
	g.must(g.d.RouteOn(context.Background(), g.key, g.appsFile))
	g.gets("a stranger", "panel", "", 403)
	g.gets("a known device", "panel", device, 200)
	if n := g.reloads(); n != 1 {
		t.Errorf("Caddy read everything %d times", n)
	}
}
