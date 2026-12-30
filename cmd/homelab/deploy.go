package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"homelab/internal/deploy"
	"homelab/internal/paths"
)

func parseDeploy(args []string) (app, list string, err error) {
	wrong := errors.New("uso: homelab deploy <app> [--apps <arquivo>]")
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
	if list == "" {
		list = paths.AppsFile
	}
	return app, list, nil
}

func parseApp(command string, args []string) (string, error) {
	if len(args) != 1 || strings.HasPrefix(args[0], "--") {
		return "", errors.New("uso: homelab " + command + " <app>")
	}
	return args[0], nil
}

func runDeploy(args []string) error {
	app, list, err := parseDeploy(args)
	if err != nil {
		return err
	}
	return withDeployer(func(ctx context.Context, d *deploy.Deployer) error { return d.Deploy(ctx, app, list) })
}

func runRollback(args []string) error {
	app, err := parseApp("rollback", args)
	if err != nil {
		return err
	}
	return withDeployer(func(ctx context.Context, d *deploy.Deployer) error { return d.Rollback(ctx, app) })
}

func runResume(args []string) error {
	app, err := parseApp("resume", args)
	if err != nil {
		return err
	}
	return withDeployer(func(_ context.Context, d *deploy.Deployer) error { return d.Resume(app) })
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
