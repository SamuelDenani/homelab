package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path"
	"strings"
	"time"

	"homelab/internal/apps"
	"homelab/internal/deploy"
	"homelab/internal/follow"
	"homelab/internal/paths"
)

// listSource is where the list of apps comes from. Without a repo, it is the
// one that is already in the machine.
type listSource struct{ repo, path string }

// parseListSource takes --list and --list-path out of args.
func parseListSource(args []string) (from listSource, rest []string, err error) {
	for i := 0; i < len(args); i++ {
		dst := &from.repo
		switch args[i] {
		case "--list":
		case "--list-path":
			dst = &from.path
		default:
			rest = append(rest, args[i])
			continue
		}
		if i++; i == len(args) || *dst != "" {
			return from, nil, errors.New("--list e --list-path levam um valor cada, uma vez so")
		}
		*dst = args[i]
	}
	switch {
	case (from.repo == "") != (from.path == ""):
		return from, nil, errors.New("--list <dono/nome> e --list-path <arquivo> andam juntos")
	case from.repo != "" && !apps.RepoName.MatchString(from.repo):
		return from, nil, errors.New("--list precisa ser dono/nome")
	case from.path != "" && (path.IsAbs(from.path) || path.Clean(from.path) != from.path || strings.HasPrefix(from.path, "..")):
		return from, nil, errors.New("--list-path precisa ser o caminho do arquivo dentro do repo, sem / no comeco e sem ..")
	}
	return from, rest, nil
}

func runFollow(args []string) error {
	wrong := errors.New("uso: homelab follow [<app> [--off]] [--apps <arquivo>], ou homelab follow --once [--list <dono/nome> --list-path <arquivo>]")
	from, args, err := parseListSource(args)
	if err != nil {
		return err
	}
	var app, list string
	var off, once bool
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--off" && !off:
			off = true
		case arg == "--once" && !once:
			once = true
		case arg == "--apps" && list == "" && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--"):
			i++
			list = args[i]
		case arg != "" && !strings.HasPrefix(arg, "--") && app == "":
			app = arg
		default:
			return wrong
		}
	}
	if once && (app != "" || off || list != "") || !once && from.repo != "" || off && app == "" {
		return wrong
	}
	if list == "" {
		list = paths.AppsFile()
	}
	return withDeployer(func(ctx context.Context, d *deploy.Deployer) error {
		switch {
		case once:
			newFollower(d, from, slog.New(slog.NewJSONHandler(os.Stdout, nil))).Round(ctx)
			return ctx.Err()
		case app == "":
			return d.ListFollowed(list)
		case off:
			return d.FollowOff(app)
		}
		return d.FollowOn(ctx, app, list, nextVersion(follow.FromEnvironment()))
	})
}

// nextVersion says what a round would find now.
func nextVersion(g follow.GitHub) func(context.Context, string) (string, string, error) {
	return func(ctx context.Context, repo string) (string, string, error) {
		commit, err := g.Main(ctx, repo)
		if err != nil {
			return "", "", err
		}
		ci, err := g.CI(ctx, repo, commit)
		if err != nil {
			return "", "", err
		}
		if !ci.Green() {
			return commit, "mas ainda nao: " + ci.Reason, nil
		}
		return commit, "com CI verde", nil
	}
}

func newFollower(d *deploy.Deployer, from listSource, log *slog.Logger) *follow.Follower {
	d.Out = follow.Lines(log)
	return &follow.Follower{
		Machine:  d,
		GitHub:   follow.FromEnvironment(),
		AppsFile: paths.AppsFile(),
		Repo:     from.repo,
		Path:     from.path,
		Log:      log,
		Now:      time.Now,
	}
}
