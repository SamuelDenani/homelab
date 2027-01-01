package deploy

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const logLines = "500" // of each container

// Knows tells whether the homelab ever put the app up in this machine.
func (d *Deployer) Knows(key string) bool {
	_, err := os.Stat(filepath.Join(d.stateDir(), key+".json"))
	return validKey(key) == nil && err == nil
}

// Logs shows what the app wrote, of one service or of all, and then goes on
// with follow. It is the text of the app, and nothing is hidden in it.
func (d *Deployer) Logs(ctx context.Context, key, service string, follow bool) error {
	all, err := d.everyContainer(ctx)
	if err != nil {
		return err
	}
	services := map[string]bool{}
	for _, c := range all {
		if c.App == key {
			services[c.Service] = true
		}
	}
	if len(services) == 0 {
		return fmt.Errorf("o app %s nao tem nenhum container", key)
	}
	// Compose finds them by their labels. The folder of the app has no file for
	// it to read.
	args := []string{"compose", "-p", key, "logs", "--tail", logLines}
	if follow {
		args = append(args, "--follow")
	}
	if service != "" {
		if !services[service] {
			return fmt.Errorf("o app %s nao tem o service %s. Tem: %s", key, service, strings.Join(slices.Sorted(maps.Keys(services)), ", "))
		}
		args = append(args, "--no-log-prefix", service)
	}
	a := &app{Deployer: d, key: key, dir: filepath.Join(d.Root, "apps", key)}
	err = a.stream(ctx, nil, nil, d.Out, args...)
	if ctx.Err() != nil {
		return nil // Ctrl+C is how one leaves
	}
	return err
}
