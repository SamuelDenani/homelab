package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"homelab/internal/api"
	"homelab/internal/deploy"
)

// parseListed reads the arguments of a command on one app of the list. The list
// is empty when nobody named one.
func parseListed(command string, args []string) (app, list string, err error) {
	wrong := errors.New("uso: homelab " + command + " <app> [--apps <arquivo>]")
	for i := 0; i < len(args); i++ {
		dst, value := &app, args[i]
		if args[i] == "--apps" {
			if i++; i == len(args) {
				return "", "", wrong
			}
			dst, value = &list, args[i]
		}
		if *dst != "" || value == "" || strings.HasPrefix(value, "--") {
			return "", "", wrong
		}
		*dst = value
	}
	if app == "" {
		return "", "", wrong
	}
	return app, list, nil
}

func runDeploy(args []string) error {
	app, list, err := parseListed("deploy", args)
	if err != nil {
		return err
	}
	return onApp("deploy", app, list, api.Ask{}, func(ctx context.Context, d *deploy.Deployer, list string) error {
		return d.Deploy(ctx, app, list)
	})
}

func runRollback(args []string) error {
	app, list, err := parseListed("rollback", args)
	if err != nil {
		return err
	}
	return onApp("rollback", app, list, api.Ask{}, func(ctx context.Context, d *deploy.Deployer, list string) error {
		return d.Rollback(ctx, app, list)
	})
}

func runResume(args []string) error {
	if len(args) != 1 || strings.HasPrefix(args[0], "--") {
		return errors.New("uso: homelab resume <app>")
	}
	return onApp("resume", args[0], "", api.Ask{}, func(_ context.Context, d *deploy.Deployer, _ string) error {
		return d.Resume(args[0])
	})
}

func runSnapshots(args []string) error {
	if len(args) != 1 || strings.HasPrefix(args[0], "--") {
		return errors.New("uso: homelab snapshots <app>")
	}
	return withDeployer(func(_ context.Context, d *deploy.Deployer) error { return d.ListSnapshots(args[0]) })
}

func runRestore(args []string) error {
	app, snapshot, list, yes, err := parseRestore(args)
	if err != nil {
		return err
	}
	return onApp("restore", app, list, api.Ask{Snapshot: snapshot, Yes: yes}, func(ctx context.Context, d *deploy.Deployer, list string) error {
		return d.Restore(ctx, app, list, snapshot, yes)
	})
}

func parseRestore(args []string) (app, snapshot, list string, yes bool, err error) {
	wrong := errors.New("uso: homelab restore <app> <copia> [--yes] [--apps <arquivo>]")
	var names []string
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--yes" && !yes:
			yes = true
		case arg == "--apps" && list == "" && i+1 < len(args):
			i++
			list = args[i]
		case arg == "" || strings.HasPrefix(arg, "--"):
			return "", "", "", false, wrong
		default:
			names = append(names, arg)
		}
	}
	if len(names) != 2 || strings.HasPrefix(list, "--") {
		return "", "", "", false, wrong
	}
	return names[0], names[1], list, yes, nil
}

// withDeployer turns a Ctrl+C into a cancelled context, so that a deploy
// halfway through can put the previous version back before leaving.
func withDeployer(run func(context.Context, *deploy.Deployer) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	d, err := deploy.New(os.Stdout)
	if err != nil {
		return err
	}
	return run(ctx, d)
}
