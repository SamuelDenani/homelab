package deploy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"homelab/internal/route"
)

// Remove takes the app out of this machine, in the list or not. Its data, their
// copies and its folder stay, so that a deploy brings it back as it was. Without
// yes it only tells what would go.
//
// Each step is written down or can be seen in Docker, so that running it again
// finishes one that was cut short.
func (d *Deployer) Remove(ctx context.Context, key, appsFile string, yes bool) error {
	if err := validKey(key); err != nil {
		return err
	}
	if !d.Knows(key) {
		return fmt.Errorf("o homelab nao cuida de nenhum app %s nesta maquina", key)
	}
	list, err := routeList(appsFile)
	if err != nil {
		return err
	}
	a, err := d.waitRoute(ctx, key, list)
	if err != nil {
		return err
	}
	defer a.close()
	if a.state.Swap != nil {
		return fmt.Errorf("o app ficou com uma troca pela metade. Resolva antes com: homelab deploy %s", key)
	}
	here, err := a.belongings(ctx)
	if err != nil {
		return err
	}
	if !yes {
		return a.tellRemoval(here)
	}

	if s := a.state; s.Removal == nil {
		s.Removal = &Removal{At: time.Now().UTC()}
		if v := s.current(); v != nil {
			s.Removal.Title, s.Removal.About = v.Title, v.About
		}
	}
	if a.state.Follow != nil {
		a.state.Follow.On = false
	}
	if err := a.save(); err != nil {
		return err
	}

	if err := a.leaveRoute(ctx, here.route); err != nil {
		return fmt.Errorf("o endereco nao saiu, e o app continua no ar. Rode de novo depois de resolver: %w", err)
	}
	if err := a.leaveDocker(ctx, here); err != nil {
		return err
	}

	// The state goes before the images: with a version in it, the next deploy
	// would count on going back to them.
	s := a.state
	s.Removal.Done = true
	s.Versions, s.Current, s.Paused, s.Failure, s.Unanswered, s.Route = nil, 0, false, nil, nil, nil
	if err := a.save(); err != nil {
		return err
	}
	for _, image := range here.images {
		if _, err := a.docker(ctx, nil, "image", "rm", image); err != nil && !strings.Contains(err.Error(), "No such image") {
			a.say("aviso: a imagem %s nao pode ser apagada agora", image)
		}
	}
	a.say("tirado desta maquina")
	a.tellIssue()
	a.tellKept(here)
	return nil
}

// belongings is what the app has in this machine.
type belongings struct {
	containers []string // ids
	services   []string
	networks   []network
	images     []string // built here
	volumes    []string
	route      string // the file that is on the disk
	copies     int
}

type network struct {
	name  string
	users []string // the projects of others with a container in it
}

func (a *app) belongings(ctx context.Context) (*belongings, error) {
	b := &belongings{}
	mine := "label=" + projectLabel + "=" + a.key
	lines := func(args ...string) ([]string, error) {
		out, err := a.docker(ctx, nil, args...)
		if out == "" || err != nil {
			return nil, err
		}
		return strings.Split(out, "\n"), nil
	}
	// The ones of `docker compose run` too, which hold the networks.
	all, err := lines("ps", "--all", "--no-trunc", "--filter", mine, "--format", `{{.ID}}{{"\t"}}{{.Label "`+serviceLabel+`"}}`)
	if err != nil {
		return nil, err
	}
	for _, line := range all {
		id, service, _ := strings.Cut(line, "\t")
		b.containers = append(b.containers, id)
		b.services = append(b.services, service)
	}
	slices.Sort(b.services)
	b.services = slices.Compact(b.services)
	names, err := lines("network", "ls", "--filter", mine, "--format", "{{.Name}}")
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		// A container that is stopped counts: without the network it would not
		// start again.
		projects, err := lines("ps", "--all", "--filter", "network="+name, "--format", `{{.Label "`+projectLabel+`"}}`+"\t{{.Names}}")
		if err != nil {
			return nil, err
		}
		n := network{name: name}
		for _, line := range projects {
			project, container, _ := strings.Cut(line, "\t")
			if project != a.key && !slices.Contains(n.users, orElse(project, container)) {
				n.users = append(n.users, orElse(project, container))
			}
		}
		slices.Sort(n.users)
		b.networks = append(b.networks, n)
	}
	if b.images, err = lines("image", "ls", "--format", "{{.Repository}}:{{.Tag}}", "--filter", "reference="+a.imageName("*")); err != nil {
		return nil, err
	}
	if b.volumes, err = lines("volume", "ls", "--quiet", "--filter", mine); err != nil {
		return nil, err
	}
	if b.route, err = route.Read(a.routesDir(), a.key); err != nil {
		return nil, err
	}
	copies, err := a.Snapshots(a.key)
	b.copies = len(copies)
	return b, err
}

// leaveRoute takes the address out. The state already says that there is none
// to have, so a round that gets here first does the same.
func (a *app) leaveRoute(ctx context.Context, disk string) error {
	if a.gateway != nil {
		_, err := a.fixRoute(ctx, false)
		return err
	}
	if disk == "" {
		return nil
	}
	return a.dropRoute(ctx)
}

func (a *app) leaveDocker(ctx context.Context, b *belongings) error {
	if err := a.sweep(ctx); err != nil {
		return err
	}
	for _, id := range b.containers {
		for _, args := range [][]string{{"stop", id}, {"rm", "--force", id}} {
			if _, err := a.docker(ctx, nil, args...); err != nil && !strings.Contains(err.Error(), "No such container") {
				return fmt.Errorf("um container nao saiu. Rode de novo: %w", err)
			}
		}
	}
	for _, n := range b.networks {
		if len(n.users) > 0 {
			a.say("a rede %s fica, porque %s usa", n.name, strings.Join(n.users, ", "))
			continue
		}
		if _, err := a.docker(ctx, nil, "network", "rm", n.name); err != nil && !strings.Contains(err.Error(), "not found") {
			return fmt.Errorf("a rede %s nao saiu. Rode de novo: %w", n.name, err)
		}
	}
	return nil
}

func (a *app) tellRemoval(b *belongings) error {
	if r := a.state.Removal; r != nil && r.Done && len(b.containers)+len(b.images)+len(b.networks) == 0 && b.route == "" {
		return errors.New("o app ja foi tirado desta maquina. Para por de volta: homelab deploy " + a.key)
	}
	going := []string{}
	if f := a.state.Follow; f != nil && f.On {
		going = append(going, "o follow")
	}
	if r := a.state.Route; r != nil && r.Name != "" {
		going = append(going, "o endereco https://"+r.Name)
	} else if b.route != "" {
		going = append(going, "o endereco")
	}
	if len(b.services) > 0 {
		going = append(going, "os containers de "+strings.Join(b.services, ", "))
	}
	var networks, kept []string
	for _, n := range b.networks {
		if len(n.users) == 0 {
			networks = append(networks, n.name)
		} else {
			kept = append(kept, "a rede "+n.name+", que "+strings.Join(n.users, ", ")+" usa")
		}
	}
	if len(networks) > 0 {
		going = append(going, "as redes "+strings.Join(networks, ", "))
	}
	if len(b.images) > 0 {
		going = append(going, fmt.Sprintf("%d imagem(ns) construida(s) aqui, e com elas o homelab rollback", len(b.images)))
	}
	if len(going) > 0 {
		a.say("sairiam: %s", strings.Join(going, "; "))
	}
	if len(kept) > 0 {
		a.say("ficaria tambem %s", strings.Join(kept, "; "))
	}
	a.tellIssue()
	a.tellKept(b)
	a.say("nada mudou. Para tirar: homelab remove %s --yes", a.key)
	return nil
}

func (a *app) tellIssue() {
	if f := a.state.Follow; f != nil && f.Issue != nil && !f.Issue.Up {
		a.say("a issue #%d, da versao que falhou, continua aberta no repo da lista", f.Issue.Number)
	}
}

// tellKept says what is never taken out by a command.
func (a *app) tellKept(b *belongings) {
	volumes := "nenhum volume"
	if len(b.volumes) > 0 {
		volumes = "os volumes (" + strings.Join(b.volumes, ", ") + ")"
	}
	a.say("ficam: %s, %d copia(s) dos dados e a pasta %s. homelab deploy %s sobe de novo com os mesmos dados", volumes, b.copies, filepath.Join(a.Root, "apps", a.key), a.key)
}
