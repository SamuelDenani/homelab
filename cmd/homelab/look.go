package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"homelab/internal/deploy"
	"homelab/internal/paths"
)

// The commands here never go through the service: they need no secret, and are
// wanted the most when it is down.

// hasServices tells whether this machine has the services of homelab.yml too.
func hasServices() bool {
	_, err := os.Stat(paths.EtcDir)
	return !errors.Is(err, fs.ErrNotExist)
}

func runStatus() error {
	err := withDeployer(func(ctx context.Context, d *deploy.Deployer) error {
		return d.PrintStatus(ctx, paths.AppsFile())
	})
	if hasServices() {
		err = errors.Join(err, printServices())
	}
	return err
}

type logsArgs struct {
	name, service string
	follow        bool
}

func parseLogs(args []string) (l logsArgs, err error) {
	wrong := errors.New("uso: homelab logs <app> [<service>] [--follow]")
	for _, arg := range args {
		switch {
		case arg == "--follow", arg == "-f":
			l.follow = true
		case strings.HasPrefix(arg, "-"):
			return l, fmt.Errorf("flag desconhecida %q em `homelab logs`", arg)
		case arg == "":
			return l, wrong
		case l.name == "":
			l.name = arg
		case l.service == "":
			l.service = arg
		default:
			return l, wrong
		}
	}
	if l.name == "" {
		return l, wrong
	}
	return l, nil
}

func runLogs(args []string) error {
	l, err := parseLogs(args)
	if err != nil {
		return err
	}
	return withDeployer(func(ctx context.Context, d *deploy.Deployer) error {
		switch {
		case d.Knows(l.name):
			return d.Logs(ctx, l.name, l.service, l.follow)
		case hasServices() && l.service == "":
			return serviceLogs(ctx, l.name, l.follow)
		}
		return fmt.Errorf("o homelab nao cuida de nenhum app %s nesta maquina", l.name)
	})
}

func parseRemove(args []string) (app, list string, yes bool, err error) {
	var rest []string
	for _, arg := range args {
		if arg == "--yes" && !yes {
			yes = true
			continue
		}
		rest = append(rest, arg)
	}
	app, list, err = parseListed("remove", rest)
	if err != nil {
		err = errors.New("uso: homelab remove <app> [--yes] [--apps <arquivo>]")
	}
	return app, list, yes, err
}

func runRemove(args []string) error {
	app, list, yes, err := parseRemove(args)
	if err != nil {
		return err
	}
	if list == "" {
		list = paths.AppsFile()
	}
	return withDeployer(func(ctx context.Context, d *deploy.Deployer) error { return d.Remove(ctx, app, list, yes) })
}
