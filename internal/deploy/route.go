package deploy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"homelab/internal/apps"
	"homelab/internal/manifest"
	"homelab/internal/route"
)

// Route is the address of the app at the gateway. What should be there is never
// kept: it comes from the version that is up and from the list of apps.
type Route struct {
	// Text is the last file that was proven, and is what comes back when
	// another one is not good. Name is its address.
	Text    string    `json:"text,omitempty"`
	Name    string    `json:"name,omitempty"`
	Gateway string    `json:"gateway,omitempty"` // the container it was proven in
	Off     bool      `json:"off,omitempty"`     // taken out by hand, until somebody asks for it
	Reason  string    `json:"reason,omitempty"`  // why the one that should be there is not
	At      time.Time `json:"at,omitzero"`
}

func (r *Route) trouble() string {
	if r.Text == "" {
		return "sem endereco: " + oneLine(r.Reason)
	}
	return fmt.Sprintf("https://%s com problema: %s", r.Name, oneLine(r.Reason))
}

func webOf(m *manifest.Manifest) *Web {
	if m.Web == nil {
		return nil
	}
	return &Web{Service: m.Web.Service, Port: m.Web.Port, Socket: m.Web.Socket}
}

func (d *Deployer) routesDir() string { return filepath.Join(d.Root, "routes") }

func (d *Deployer) findGateway(ctx context.Context, g *apps.Gateway) (*route.Gateway, error) {
	docker := func(ctx context.Context, args ...string) (string, error) {
		return (&app{Deployer: d}).docker(ctx, nil, args...)
	}
	return route.Find(ctx, docker, g.Project, g.Service, g.Port, d.routesDir(), d.Routes)
}

// errOldVersion is a version written down before its web was.
var errOldVersion = errors.New("o cadastro da versao que esta no ar ainda nao foi lido")

// address is the one that should be there, or nil for none.
func (a *app) address(ctx context.Context) (*route.Address, error) {
	v := a.state.current()
	if v == nil || v.Hosts.Web == "" || a.state.Removal != nil || a.state.Route != nil && a.state.Route.Off {
		return nil, nil
	}
	to := &route.Address{Name: v.Hosts.Web + "." + a.domain}
	if v.Web == nil {
		return to, errOldVersion
	}
	if v.Web.Socket != "" {
		to.To = route.Socket(v.Hosts.Web, v.Web.Socket)
		return to, nil
	}
	all, err := a.containers(ctx)
	if err != nil {
		return to, err
	}
	for _, c := range all {
		if c.service() != v.Web.Service {
			continue
		}
		for _, port := range c.HostConfig.PortBindings[fmt.Sprintf("%d/tcp", v.Web.Port)] {
			if port.HostIP == "127.0.0.1" && port.HostPort != "" && port.HostPort != "0" {
				to.To = "127.0.0.1:" + port.HostPort
				return to, nil
			}
		}
	}
	return to, fmt.Errorf("o service %s nao publica a porta %d em 127.0.0.1, com numero fixo", v.Web.Service, v.Web.Port)
}

// settled tells whether the address is there and was already proven, in the
// Caddy that runs now. Then nobody touches Caddy, which is how almost every
// deploy ends.
func (a *app) settled(g *route.Gateway, to *route.Address) bool {
	return a.inPlace(to) && (to == nil || a.state.Route.Gateway == g.ID && g.ID != "")
}

// inPlace tells whether the file is the right one, and was proven some time.
func (a *app) inPlace(to *route.Address) bool {
	disk, err := route.Read(a.routesDir(), a.key)
	if err != nil {
		return false
	}
	proven := ""
	if a.state.Route != nil {
		proven = a.state.Route.Text
	}
	if to == nil {
		return disk == "" && proven == ""
	}
	return disk == to.Text() && proven == disk
}

// fixRoute makes the address be what it should. The error is why it is not,
// which is also kept in the state. With again, one that was already proven is
// proven once more.
func (a *app) fixRoute(ctx context.Context, again bool) (changed bool, err error) {
	g, err := a.findGateway(ctx, a.gateway)
	if err != nil {
		return false, err
	}
	old := false
	if v := a.state.current(); v != nil && v.Hosts.Web != "" && v.Web == nil && a.state.Removal == nil {
		m, refused, _ := manifest.Load(ctx, filepath.Dir(filepath.Join(a.dir, src, v.Compose)), a.entry())
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if m == nil || m.Web == nil {
			return false, a.noteRoute(refusal("o cadastro da versao que esta no ar nao pode ser lido", refused), false)
		}
		v.Web, old = webOf(m), true
	}
	to, err := a.address(ctx)
	if err != nil {
		return false, a.noteRoute(err, old)
	}
	if a.settled(g, to) && (to == nil || !again) {
		return false, a.noteRoute(nil, old)
	}
	// Already there, but proven long ago or in a Caddy that was replaced.
	if to != nil && a.inPlace(to) && g.Proven(ctx, to.Name) == nil {
		old = old || a.state.Route.Gateway != g.ID
		a.state.Route.Gateway = g.ID
		return false, a.noteRoute(nil, old)
	}

	// Each check is of the whole configuration, so the apps take turns.
	turn, err := a.routesTurn(ctx)
	if err != nil {
		return false, err
	}
	defer unlock(turn)
	kept := a.state.Route
	if kept == nil {
		kept = &Route{}
		a.state.Route = kept
	}
	if to == nil {
		if err = g.Close(ctx, a.key, kept.Name); err == nil {
			kept.Text, kept.Name, kept.Gateway = "", "", ""
		}
	} else {
		stays := ""
		stays, err = g.Open(ctx, a.key, *to, kept.Text)
		if err == nil {
			kept.Name, kept.Gateway = to.Name, g.ID
		} else if stays == "" {
			kept.Name, kept.Gateway = "", ""
		}
		old = old || kept.Text != stays || err == nil
		kept.Text = stays
	}
	if err != nil && ctx.Err() != nil {
		err = errors.New("o comando foi interrompido")
	}
	return err == nil, a.noteRoute(err, old || err == nil)
}

// noteRoute keeps the reason, or that there is none, and gives it back. Nothing
// is written when nothing changed.
func (a *app) noteRoute(reason error, changed bool) error {
	text := ""
	if reason != nil {
		text = reason.Error()
	}
	if text == "" && a.state.Route == nil || a.state.Route != nil && a.state.Route.Reason == text {
		if changed {
			return errors.Join(reason, a.save())
		}
		return reason
	}
	if a.state.Route == nil {
		a.state.Route = &Route{}
	}
	a.state.Route.Reason, a.state.Route.At = text, time.Now().UTC()
	return errors.Join(reason, a.save())
}

func (a *app) routesTurn(ctx context.Context) (*os.File, error) {
	for {
		// The dot keeps it apart from the lock of an app called routes.
		l, err := lock(filepath.Join(a.stateDir(), ".routes.lock"), false)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return l, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// routeAfterSwap gives a version that just went up its address. The version is
// good whatever comes of it, so a failure is only said.
func (a *app) routeAfterSwap(ctx context.Context) {
	if a.gateway == nil {
		return
	}
	if a.state.Route != nil && a.state.Route.Off && a.state.current().Hosts.Web != "" {
		a.say("o endereco dele esta desligado. Para ligar: homelab route %s", a.key)
	}
	changed, err := a.fixRoute(ctx, false)
	a.sayRoute(changed, err)
}

func (a *app) sayRoute(changed bool, err error) {
	r := a.state.Route
	switch {
	case err != nil && (r == nil || r.Text == ""):
		a.say("aviso: o app esta no ar, mas sem endereco: %s", oneLine(err.Error()))
	case err != nil:
		a.say("aviso: o app esta no ar, mas o endereco https://%s esta com problema: %s", r.Name, oneLine(err.Error()))
	case changed && r.Name != "":
		a.say("endereco no ar: https://%s", r.Name)
	case changed:
		a.say("o endereco saiu, e o app continua no ar")
	}
}

// openRoute opens an app that is or was up here, in the list or not: it may
// have left the list and still be up.
func (d *Deployer) openRoute(key string, list *apps.List) (*app, error) {
	a, err := d.open(key)
	if err != nil {
		return nil, err
	}
	a.listed, a.domain, a.gateway = list.Apps[key], list.Domain, list.Gateway
	return a, nil
}

func routeList(appsFile string) (*apps.List, error) {
	list, problems := apps.Load(appsFile)
	if len(problems) > 0 {
		return nil, refusal("a lista de apps tem erro", problems)
	}
	return list, nil
}

// Unrouted lists the apps whose address is not what it should be. It takes no
// lock, so that looking never gets in the way of a command.
func (d *Deployer) Unrouted(ctx context.Context, appsFile string) ([]string, error) {
	list, err := routeList(appsFile)
	if err != nil || list.Gateway == nil {
		return nil, err
	}
	states, err := d.states()
	if err != nil {
		return nil, err
	}
	var keys []string
	var g *route.Gateway
	for _, key := range slices.Sorted(maps.Keys(states)) {
		s := states[key]
		if s.Swap != nil || s.current() == nil {
			continue
		}
		if g == nil {
			if g, err = d.findGateway(ctx, list.Gateway); err != nil {
				return nil, err
			}
		}
		a := d.peek(key, s, list)
		to, err := a.address(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil || !a.settled(g, to) || s.Route != nil && s.Route.Reason != "" {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// peek is an app that nobody holds, only to be read.
func (d *Deployer) peek(key string, s *State, list *apps.List) *app {
	return &app{Deployer: d, key: key, dir: filepath.Join(d.Root, "apps", key), state: s, listed: list.Apps[key], domain: list.Domain, gateway: list.Gateway}
}

// Route makes the address of an app be what it should, for a round.
func (d *Deployer) Route(ctx context.Context, key, appsFile string) error {
	list, err := routeList(appsFile)
	if err != nil {
		return err
	}
	a, err := d.openRoute(key, list)
	if err != nil {
		return err
	}
	defer a.close()
	if list.Gateway == nil || a.state.current() == nil || a.state.Swap != nil {
		return nil
	}
	changed, err := a.fixRoute(ctx, false)
	if err == nil {
		a.sayRoute(changed, nil)
	}
	return err
}

// RouteOn proves the address of the app again, and makes it if it is missing.
func (d *Deployer) RouteOn(ctx context.Context, key, appsFile string) error {
	list, err := routeList(appsFile)
	if err != nil {
		return err
	}
	if list.Gateway == nil {
		return errors.New("a lista de apps nao diz qual e o Caddy, em `gateway`")
	}
	a, err := d.waitRoute(ctx, key, list)
	if err != nil {
		return err
	}
	defer a.close()
	switch current := a.state.current(); {
	case a.state.Removal != nil:
		return fmt.Errorf("o app foi tirado desta maquina. Para por de volta: homelab deploy %s", key)
	case current == nil:
		return fmt.Errorf("o app nunca subiu nesta maquina. Suba a primeira versao com: homelab deploy %s", key)
	case a.state.Swap != nil:
		return fmt.Errorf("o app ficou com uma troca pela metade. Resolva antes com: homelab deploy %s", key)
	case current.Hosts.Web == "":
		return errors.New("o cadastro do app nao tem web, entao ele nao tem endereco")
	}
	if r := a.state.Route; r != nil && r.Off {
		r.Off = false
		if err := a.save(); err != nil {
			return err
		}
	}
	if _, err := a.fixRoute(ctx, true); err != nil {
		a.sayRoute(false, err)
		return fmt.Errorf("o endereco de %s nao esta pronto", key)
	}
	a.say("endereco no ar: https://%s", a.state.Route.Name)
	return nil
}

// RouteOff takes the address out, and keeps it out. The app stays up.
func (d *Deployer) RouteOff(ctx context.Context, key, appsFile string) error {
	if err := validKey(key); err != nil {
		return err
	}
	list, err := routeList(appsFile)
	if err != nil {
		return err
	}
	_, missing := os.Stat(filepath.Join(d.stateDir(), key+".json"))
	disk, err := route.Read(d.routesDir(), key)
	if err != nil {
		return err
	}
	if missing != nil && disk == "" {
		return fmt.Errorf("o app %s nao tem endereco nesta maquina", key)
	}
	a, err := d.waitRoute(ctx, key, list)
	if err != nil {
		return err
	}
	defer a.close()
	if a.known {
		if a.state.Route == nil {
			a.state.Route = &Route{}
		}
		a.state.Route.Off = true
		if err := a.save(); err != nil {
			return err
		}
	}
	if list.Gateway != nil && a.known {
		_, err = a.fixRoute(ctx, false)
	} else if disk != "" {
		// Nobody knows the app anymore, or where its Caddy is.
		err = a.dropRoute(ctx)
	}
	if err != nil {
		return err
	}
	a.say("sem endereco, e o app continua no ar. Para ligar de novo: homelab route %s", key)
	return nil
}

func (a *app) dropRoute(ctx context.Context) error {
	if a.gateway == nil {
		return os.Remove(filepath.Join(a.routesDir(), a.key+".caddy"))
	}
	g, err := a.findGateway(ctx, a.gateway)
	if err != nil {
		return err
	}
	turn, err := a.routesTurn(ctx)
	if err != nil {
		return err
	}
	defer unlock(turn)
	return g.Close(ctx, a.key, "")
}

// waitRoute opens the app, and gives a round that is looking at it the time to
// end.
func (d *Deployer) waitRoute(ctx context.Context, key string, list *apps.List) (*app, error) {
	for limit := time.Now().Add(time.Minute); ; {
		a, err := d.openRoute(key, list)
		var busy *Busy
		if !errors.As(err, &busy) || time.Now().After(limit) {
			return a, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// ListRoutes shows the address of every app, or why it has none.
func (d *Deployer) ListRoutes(ctx context.Context, appsFile string) error {
	list, err := routeList(appsFile)
	if err != nil {
		return err
	}
	if list.Gateway == nil {
		return errors.New("a lista de apps nao diz qual e o Caddy, em `gateway`")
	}
	states, err := d.states()
	if err != nil {
		return err
	}
	for key := range list.Apps {
		if states[key] == nil {
			states[key] = &State{}
		}
	}
	g, err := d.findGateway(ctx, list.Gateway)
	if err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(states)) {
		fmt.Fprintf(d.Out, "%s: %s\n", key, d.peek(key, states[key], list).routeLine(ctx, g))
	}
	return nil
}

func (a *app) routeLine(ctx context.Context, g *route.Gateway) string {
	r := a.state.Route
	switch current := a.state.current(); {
	case a.state.Removal != nil:
		return "tirado desta maquina"
	case current == nil:
		return "nunca subiu"
	case current.Hosts.Web == "":
		return "nao tem web no cadastro"
	case r != nil && r.Off:
		return "desligado por homelab route " + a.key + " --off"
	case r != nil && r.Reason != "":
		return r.trouble()
	}
	to, err := a.address(ctx)
	if err == nil && a.settled(g, to) {
		return "https://" + to.Name
	}
	return strings.TrimSpace("sem endereco: ainda nao conferido. Para conferir: homelab route " + a.key)
}
