package main

import (
	"context"
	"errors"
	"strings"

	"homelab/internal/deploy"
	"homelab/internal/paths"
)

type routeArgs struct {
	app, list string
	off       bool
}

func parseRoute(args []string) (r routeArgs, err error) {
	wrong := errors.New("uso: homelab route [<app> [--off]] [--apps <arquivo>]")
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--off" && !r.off:
			r.off = true
		case arg == "--apps" && r.list == "" && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--"):
			i++
			r.list = args[i]
		case arg != "" && !strings.HasPrefix(arg, "--") && r.app == "":
			r.app = arg
		default:
			return r, wrong
		}
	}
	if r.off && r.app == "" {
		return r, wrong
	}
	return r, nil
}

// runRoute never goes through the service: it only needs Docker and the folder
// of the routes, and has to work when the service is down.
func runRoute(args []string) error {
	r, err := parseRoute(args)
	if err != nil {
		return err
	}
	if r.list == "" {
		r.list = paths.AppsFile()
	}
	return withDeployer(func(ctx context.Context, d *deploy.Deployer) error {
		switch {
		case r.app == "":
			return d.ListRoutes(ctx, r.list)
		case r.off:
			return d.RouteOff(ctx, r.app, r.list)
		}
		return d.RouteOn(ctx, r.app, r.list)
	})
}
