// Package route gives an app its address: one file for the Caddy of the
// machine, which only stays when the address is proven to open for a known
// device and to be closed for any other.
//
// Who the known devices are is not known here. Each file imports `homelab_app`,
// a snippet that the owner of the Caddy writes, and the proof is what keeps a
// snippet that closes nothing from leaving an app open.
package route

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	configFile = "/etc/caddy/Caddyfile" // in the container, where the official image has it
	socketsDir = "/run/homelab"         // in the container, one folder for each web.host
)

// Settings is how an address is looked up and proven.
type Settings struct {
	Resolve func(ctx context.Context, name string) ([]netip.Addr, error)
	Roots   *x509.CertPool // nil for the ones of the system
	Timeout time.Duration  // for one answer
	Every   time.Duration  // between two tries of the proof
	Limit   time.Duration  // how long the proof may take
}

func DefaultSettings() Settings {
	return Settings{Resolve: lookup, Timeout: 5 * time.Second, Every: time.Second, Limit: 30 * time.Second}
}

func lookup(ctx context.Context, name string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupNetIP(ctx, "ip", name+".") // never a name of the local search list
}

// Address is a name and the app that answers for it.
type Address struct {
	Name string // painel.example.test
	To   string // as Caddy writes it: 127.0.0.1:8790, or unix//run/homelab/painel/web.sock
}

// Socket is where Caddy finds the one of an app.
func Socket(host, file string) string { return "unix/" + socketsDir + "/" + host + "/" + file }

// Text is the whole file of an address, and nothing else is ever written.
func (a Address) Text() string {
	return a.Name + " {\n\timport homelab_app\n\treverse_proxy " + a.To + " {\n\t\tstream_close_delay 10m\n\t}\n}\n"
}

// Gateway is the container of the Caddy.
type Gateway struct {
	Settings
	Docker func(ctx context.Context, args ...string) (string, error)
	ID     string
	Up     bool
	Port   int    // where it answers on the loopback
	Dir    string // the folder of the routes, in this machine
	Sees   bool   // the container has that folder
}

// Find asks Docker for the Caddy that the list of apps names. Without one the
// ID is empty.
func Find(ctx context.Context, docker func(context.Context, ...string) (string, error), project, service string, port int, dir string, s Settings) (*Gateway, error) {
	g := &Gateway{Settings: s, Docker: docker, Port: port, Dir: dir}
	ids, err := docker(ctx, "ps", "--all", "--quiet", "--no-trunc",
		"--filter", "label=com.docker.compose.project="+project, "--filter", "label=com.docker.compose.service="+service, "--filter", "label=com.docker.compose.oneoff=False")
	if err != nil || ids == "" {
		return g, err
	}
	out, err := docker(ctx, append([]string{"container", "inspect"}, strings.Fields(ids)...)...)
	if err != nil {
		return nil, err
	}
	var all []struct {
		ID     string `json:"Id"`
		State  struct{ Status string }
		Mounts []struct{ Type, Source string }
	}
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		return nil, err
	}
	for _, c := range all {
		if g.ID != "" && c.State.Status != "running" {
			continue
		}
		g.ID, g.Up, g.Sees = c.ID, c.State.Status == "running", false
		for _, m := range c.Mounts {
			g.Sees = g.Sees || m.Type == "bind" && samePath(m.Source, dir)
		}
	}
	return g, nil
}

func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// Read is the route of the app that is on the disk, or empty.
func Read(dir, app string) (string, error) {
	b, err := os.ReadFile(file(dir, app))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

func file(dir, app string) string { return filepath.Join(dir, app+".caddy") }

// write puts the route in its place in one step, readable by a Caddy without
// any capability. An empty one is no file.
func write(dir, app, text string) error {
	if text == "" {
		if err := os.Remove(file(dir, app)); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*") // which no *.caddy matches
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(text)
	if err := errors.Join(err, tmp.Chmod(0o644), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file(dir, app))
}

// Usable says why no route can be written now, if so.
func (g *Gateway) Usable() error {
	switch {
	case g.ID == "":
		return errors.New("o Caddy que a lista de apps indica nao existe nesta maquina")
	case !g.Sees:
		return fmt.Errorf("o Caddy no ar nao enxerga a pasta %s", g.Dir)
	case !g.Up:
		return errors.New("o Caddy que a lista de apps indica nao esta no ar")
	}
	return nil
}

// Open writes the route of the app, and proves it. before is the one that was
// proven last, or empty: it comes back when the new one is not good. The result
// is what stays, which is only the new one when there is no error.
func (g *Gateway) Open(ctx context.Context, app string, to Address, before string) (stays string, err error) {
	if err := g.Usable(); err != nil {
		if g.Sees {
			// It may be down because of a file that was never checked.
			if now, readErr := Read(g.Dir, app); readErr == nil && now != before {
				err = errors.Join(err, write(g.Dir, app, before))
			}
		}
		return before, err
	}
	ip, err := g.resolve(ctx, to.Name)
	if err != nil {
		return before, err
	}
	if path, ok := strings.CutPrefix(to.To, "unix/"); ok {
		if _, err := g.Docker(ctx, "exec", g.ID, "test", "-S", path); err != nil {
			return before, fmt.Errorf("o Caddy nao enxerga o socket %s", path)
		}
	}
	// Any answer but these means that something made by hand was already there.
	was := g.ask(ctx, to.Name, netip.Addr{})
	known := was.code == closed || was.code == noApp

	if err := write(g.Dir, app, to.Text()); err != nil {
		return before, err
	}
	after := context.WithoutCancel(ctx) // putting back does not stop halfway
	if err := g.validate(ctx); err != nil {
		stays, putErr := g.putBack(after, app, before)
		return stays, errors.Join(fmt.Errorf("o Caddy recusou a rota: %w", err), putErr)
	}
	if err := g.reload(ctx); err != nil {
		stays, putErr := g.putBack(after, app, before)
		return stays, errors.Join(err, putErr)
	}
	open, err := g.prove(ctx, to.Name, ip, known)
	if err == nil {
		return to.Text(), nil
	}
	if open {
		before = "" // it has the same snippet
	}
	stays, putErr := g.putBack(after, app, before)
	if ok := g.validate(after); ok == nil {
		putErr = errors.Join(putErr, g.reload(after))
	}
	return stays, errors.Join(err, putErr)
}

// Proven tells whether the address still is as it was proven, without writing
// or reloading anything.
func (g *Gateway) Proven(ctx context.Context, name string) error {
	if err := g.Usable(); err != nil {
		return err
	}
	ip, err := g.resolve(ctx, name)
	if err != nil {
		return err
	}
	_, err = g.proof(ctx, name, ip)
	return err
}

// Close takes the route of the app out, and waits until the name is gone.
func (g *Gateway) Close(ctx context.Context, app, name string) error {
	if err := write(g.Dir, app, ""); err != nil {
		return err
	}
	if g.Usable() != nil {
		return nil // whatever Caddy comes up later does it without the route
	}
	if err := g.validate(ctx); err != nil {
		return fmt.Errorf("a rota saiu, mas o Caddy recusou o resto da configuracao e nao recarregou: %w", err)
	}
	if err := g.reload(ctx); err != nil {
		return err
	}
	if name == "" {
		return nil
	}
	ip := netip.MustParseAddr("100.64.0.1") // the one of any device will do, known or not
	for limit := time.Now().Add(g.Limit); ; {
		if got := g.ask(ctx, name, ip); got.code == noApp || got.code == 0 {
			return nil
		}
		if !g.pause(ctx, limit) {
			return errors.Join(ctx.Err(), fmt.Errorf("a rota saiu, mas o Caddy ainda responde por %s", name))
		}
	}
}

// putBack leaves the route that was there before, or none when Caddy does not
// take that one either: a file it refuses would keep it from coming up again.
func (g *Gateway) putBack(ctx context.Context, app, before string) (string, error) {
	if err := write(g.Dir, app, before); err != nil {
		return before, err
	}
	if before == "" || g.validate(ctx) == nil {
		return before, nil
	}
	if err := write(g.Dir, app, ""); err != nil {
		return before, err
	}
	if g.validate(ctx) == nil {
		return "", errors.New("a rota de antes tambem foi recusada, e saiu")
	}
	return before, write(g.Dir, app, before) // what is wrong is somewhere else
}

func (g *Gateway) validate(ctx context.Context) error {
	_, err := g.Docker(ctx, "exec", g.ID, "caddy", "validate", "--config", configFile)
	if err == nil || ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New(refusal(err.Error()))
}

// refusal takes the reason out of what Caddy said, which is one line of log for
// each thing it did, the last one being what stopped it.
func refusal(said string) string {
	lines := strings.Split(strings.TrimSpace(said), "\n")
	reason := strings.TrimPrefix(lines[len(lines)-1], "Error: ")
	var line struct{ Msg, Error string }
	if json.Unmarshal([]byte(reason), &line) == nil && line.Msg != "" {
		reason = strings.TrimSuffix(line.Msg+": "+line.Error, ": ")
	}
	return private.ReplaceAllString(strings.TrimPrefix(reason, "adapting config using caddyfile: "), "***")
}

// private is what may be in the files of others that Caddy quotes: a login, or
// the address of a device.
var private = regexp.MustCompile(`[^\s"']+@[^\s"']+|\b\d{1,3}(\.\d{1,3}){3}\b|\b[0-9a-fA-F]{1,4}(:[0-9a-fA-F]{0,4}){3,7}`)

// reload is done from the inside. `docker kill --signal` counts as a stop asked
// for by hand, and Docker would then leave Caddy down after the next reboot.
func (g *Gateway) reload(ctx context.Context) error {
	if _, err := g.Docker(ctx, "exec", g.ID, "kill", "-USR1", "1"); err != nil {
		return fmt.Errorf("o Caddy nao aceitou a recarga: %w", err)
	}
	return nil
}

var tailnet = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

// resolve gives the address of the name in the tailnet. A name that leads
// anywhere else already has an owner.
func (g *Gateway) resolve(ctx context.Context, name string) (netip.Addr, error) {
	all, err := g.Resolve(ctx, name)
	var missing *net.DNSError
	switch {
	case ctx.Err() != nil:
		return netip.Addr{}, ctx.Err()
	case errors.As(err, &missing) && missing.IsNotFound:
		return netip.Addr{}, fmt.Errorf("o nome %s ainda nao existe no DNS", name)
	case err != nil:
		return netip.Addr{}, fmt.Errorf("o DNS nao respondeu por %s", name)
	}
	var found netip.Addr
	for _, ip := range all {
		ip = ip.Unmap()
		if !tailnet[0].Contains(ip) && !tailnet[1].Contains(ip) {
			return netip.Addr{}, fmt.Errorf("o nome %s ja tem dono: ele aponta para fora da tailnet", name)
		}
		if ip.Is4() {
			found = ip
		}
	}
	if !found.IsValid() {
		return netip.Addr{}, fmt.Errorf("o nome %s ainda nao aponta para um endereco da tailnet", name)
	}
	return found, nil
}
