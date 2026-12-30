package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"homelab/internal/follow"
	"homelab/internal/tool"
)

// Repo is where the homelab itself comes from.
const Repo = "SamuelDenani/homelab"

// GitHub takes the homelab from the `main` of its repo, which is public.
type GitHub struct {
	Dir     string // of the bare repo that is kept here
	Address string // of the repo, for git
	Path    string // where to look for git and docker
	Env     []string
	CI      func(ctx context.Context, repo, commit string) (follow.CI, error)
}

func FromEnvironment(dir string) GitHub {
	return GitHub{
		Dir:     dir,
		Address: "https://github.com/" + Repo + ".git",
		Path:    os.Getenv("PATH"),
		Env:     []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "GIT_TERMINAL_PROMPT=0"},
		CI:      follow.FromEnvironment().CI,
	}
}

var hexadecimal = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

func (g GitHub) git(ctx context.Context, args ...string) ([]byte, error) {
	args = append([]string{"--git-dir", g.Dir, "-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)
	out, err := tool.Run(ctx, g.Path, 2*time.Minute, g.Env, "git", args...)
	var failed *tool.Failed
	if errors.As(err, &failed) {
		return nil, fmt.Errorf("git: %w", failed)
	}
	return out, err
}

// Pick follows the rule of the apps: only what passed the CI goes up.
func (g GitHub) Pick(ctx context.Context, asked string) (string, error) {
	if asked != "" && !hexadecimal.MatchString(asked) {
		return "", fmt.Errorf("%q nao e um commit", asked)
	}
	if _, err := g.git(ctx, "init", "--quiet", "--bare", g.Dir); err != nil {
		return "", err
	}
	if _, err := g.git(ctx, "fetch", "--quiet", "--no-tags", g.Address, "+refs/heads/main:refs/heads/main"); err != nil {
		return "", err
	}
	const main = "refs/heads/main"
	if asked == "" {
		asked = main
	}
	out, err := g.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", asked+"^{commit}")
	commit := strings.TrimSpace(string(out))
	if err == nil {
		_, err = g.git(ctx, "merge-base", "--is-ancestor", commit, main)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("%s nao e um commit da main de %s", asked, Repo)
	}
	ci, err := g.CI(ctx, Repo, commit)
	if err != nil {
		return "", err
	}
	if !ci.Green() {
		return "", fmt.Errorf("%s nao pode subir: %s", short(commit), ci.Reason)
	}
	return commit, nil
}

// Build leaves the binary of a commit in file, whole or not at all. It is built
// by Docker, so the machine needs no Go.
func (g GitHub) Build(ctx context.Context, commit, file string) error {
	content, err := g.git(ctx, "archive", commit)
	if err != nil {
		return err
	}
	// In the same folder, so that a rename is enough.
	tmp, err := os.MkdirTemp(filepath.Dir(file), ".build-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "build", "--quiet", "--build-arg", "COMMIT="+commit, "--output", "type=local,dest="+tmp, "-")
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(content)
	var said bytes.Buffer
	cmd.Stderr = &said
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lines := strings.Split(strings.TrimSpace(said.String()), "\n")
		return fmt.Errorf("o docker build falhou:\n%s", strings.Join(lines[max(0, len(lines)-15):], "\n"))
	}
	built := filepath.Join(tmp, "homelab")
	f, err := os.Open(built)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(built, file)
}
