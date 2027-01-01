package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// Heal restarts the containers of an app that are still unhealthy, of the ones
// given, and then those that share the network of one: they are left without any
// until they are restarted too. Nothing that is stopped gets started.
//
// It holds the app, so that no deploy takes a container that is coming back for
// a new version that is broken.
func (d *Deployer) Heal(ctx context.Context, key string, ids []string) (services []string, err error) {
	a, err := d.open(key)
	if err != nil {
		return nil, err
	}
	defer a.close()
	if a.state.current() == nil || a.state.Swap != nil || a.state.Removal != nil {
		return nil, nil
	}
	all, err := a.containers(ctx)
	if err != nil {
		return nil, err
	}
	sick := map[string]bool{}
	for _, c := range all {
		sick[c.ID] = slices.Contains(ids, c.ID) && c.State.Running && c.health() == "unhealthy"
	}
	var turn, behind []container
	for _, c := range all {
		switch owner, _ := strings.CutPrefix(c.HostConfig.NetworkMode, "container:"); {
		case sick[owner] && c.State.Running:
			behind = append(behind, c)
		case sick[c.ID]:
			turn = append(turn, c)
		}
	}
	for _, c := range append(turn, behind...) {
		if _, restartErr := a.docker(ctx, nil, c.restart()...); restartErr != nil {
			err = errors.Join(err, restartErr)
			continue
		}
		services = append(services, c.service())
	}
	return services, err
}

// restart gives the time to stop that the app asks for, but never none: then
// Docker 29 may take the files of the container away after it is back, and it
// runs with nobody able to enter it, not even its health check.
func (c container) restart() []string {
	if c.Config.StopTimeout != nil && *c.Config.StopTimeout == 0 {
		return []string{"restart", "-t", "1", c.ID}
	}
	return []string{"restart", c.ID}
}
