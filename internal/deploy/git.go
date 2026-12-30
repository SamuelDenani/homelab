package deploy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	fetchTimeout = 60 * time.Second
	// killDelay is how long a killed command's children may hold its output.
	killDelay = 5 * time.Second
	// versionRefs keeps the commits of the stored versions from being
	// collected after `main` is rewritten.
	versionRefs = "refs/homelab/"
)

func (a *app) repo() string { return filepath.Join(a.dir, "repo.git") }

// git runs in the bare repo. No hook runs, and nothing in the environment can
// point it at another repo.
func (a *app) git(ctx context.Context, args ...string) (string, error) {
	args = append([]string{"--git-dir", a.repo(), "-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)
	return runGit(ctx, args...)
}

func runGit(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.WaitDelay = killDelay
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("git: %s", orElse(lastLines(stderr.String(), 5), err.Error()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func orElse(text, otherwise string) string {
	if text != "" {
		return text
	}
	return otherwise
}

// fetch brings the `main` of the app's repo and returns its commit.
func (a *app) fetch(ctx context.Context, repo string) (string, error) {
	if _, err := os.Stat(a.repo()); err != nil {
		if _, err := runGit(ctx, "init", "--quiet", "--bare", a.repo()); err != nil {
			return "", err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	_, err := a.git(ctx,
		"-c", "credential.helper=", // drops the ones from the user's own config
		"-c", "credential.helper=!gh auth git-credential",
		"fetch", "--quiet", "--no-tags", a.GitBase+"/"+repo+".git", "+refs/heads/main:refs/heads/main")
	if errors.Is(err, context.DeadlineExceeded) {
		return "", fmt.Errorf("o git nao respondeu em %s", fetchTimeout)
	}
	if err != nil {
		return "", err
	}
	return a.git(ctx, "rev-parse", "--verify", "refs/heads/main^{commit}")
}

// checkout leaves the worktree (`src` or `next`) exactly at the commit.
func (a *app) checkout(ctx context.Context, worktree, commit string) error {
	dir := filepath.Join(a.dir, worktree)
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if _, err := a.git(ctx, "worktree", "prune"); err != nil {
			return err
		}
		_, err := a.git(ctx, "worktree", "add", "--quiet", "--force", "--detach", dir, commit)
		return err
	}
	// The app is locked, so a lock here was left by a git that died halfway.
	for _, stale := range []string{"index.lock", "HEAD.lock"} {
		os.Remove(filepath.Join(a.repo(), "worktrees", worktree, stale))
	}
	// Without --git-dir: the worktree itself knows where its index is.
	in := []string{"-C", dir, "-c", "core.hooksPath=/dev/null"}
	if _, err := runGit(ctx, append(in, "checkout", "--quiet", "--force", "--detach", commit)...); err != nil {
		return err
	}
	_, err := runGit(ctx, append(in, "clean", "--quiet", "-ffdx")...)
	return err
}

// filesHash identifies the content of some paths of the repo at a commit.
func (a *app) filesHash(ctx context.Context, commit string, paths []string) (string, error) {
	h := sha256.New()
	for _, path := range paths {
		object := path
		if path == "." {
			object = ""
		}
		id, err := a.git(ctx, "rev-parse", "--verify", "--quiet", commit+":"+object)
		if err != nil {
			return "", fmt.Errorf("%s nao esta no commit", path)
		}
		fmt.Fprintf(h, "%s\x00%s\n", path, id)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// keepCommits makes the refs match the stored versions.
func (a *app) keepCommits(ctx context.Context) error {
	want := map[string]bool{}
	for _, v := range a.state.Versions {
		want[versionRefs+v.Commit] = true
		if _, err := a.git(ctx, "update-ref", versionRefs+v.Commit, v.Commit); err != nil {
			return err
		}
	}
	refs, err := a.git(ctx, "for-each-ref", "--format=%(refname)", versionRefs)
	if err != nil {
		return err
	}
	for _, ref := range strings.Fields(refs) {
		if !want[ref] {
			if _, err := a.git(ctx, "update-ref", "-d", ref); err != nil {
				return err
			}
		}
	}
	return nil
}
