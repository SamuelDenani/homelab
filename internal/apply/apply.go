// Package apply orchestrates one cycle and holds no logic of its own: every
// decision belongs to config, compose or caddy. The order matters - nothing is
// written and nothing is started until validation has passed, so a bad edit
// leaves the running system untouched.
package apply

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"homelab/internal/caddy"
	"homelab/internal/compose"
	"homelab/internal/config"
	"homelab/internal/paths"
	"homelab/internal/portalview"
)

type Runner interface {
	Up(ctx context.Context, files []string) error
	ReloadCaddy(ctx context.Context) error
}

type Result struct {
	Managed   []compose.Managed
	Caddyfile string
}

type Applier struct {
	Files              []string
	DevMode            bool
	IncludeForwardAuth bool
	PortalUpstream     string
	Runner             Runner
	WriteFile          func(name string, data []byte, perm os.FileMode) error

	// ValidateCaddy rejects a generated Caddyfile before it is installed. A
	// bug in the generator must never be able to take down routing for
	// everything, so Apply writes the candidate to a temporary path and
	// refuses to install it unless this returns nil. It is a required field,
	// like every other seam here: a misconfigured Applier that leaves this
	// nil must panic loudly rather than silently skip validation.
	ValidateCaddy func(ctx context.Context, path string) error

	// Rename installs a validated Caddyfile by moving it over the one in use.
	// It is a seam, not a direct os.Rename call, because unit tests must
	// never touch the real /etc/homelab/Caddyfile.
	Rename func(oldpath, newpath string) error

	// SecretsDir is where secrets are materialized. It is a field, not the
	// paths constant, because Materialize deletes anything in that directory
	// that the config does not ask for: a test pointed at the real
	// /run/homelab/secrets would destroy live secrets.
	SecretsDir string

	// LockFile is the advisory lock Apply takes against a concurrent
	// `homelab apply` run over SSH as a separate process - mu below only
	// serializes goroutines inside this process, it cannot see another one.
	// It is a field, not the paths constant, for the same reason SecretsDir
	// is: a test pointed at the real /run/homelab/apply.lock would collide
	// with a real daemon holding it.
	LockFile string

	// CaddyFile is where the generated config is installed. A field, not the
	// constant, for the same reason SecretsDir and LockFile are: a test
	// pointed at the real path would fight the running daemon.
	CaddyFile string

	// PortalView is where the resolved view for the portal is installed. A
	// field, like CaddyFile and SecretsDir, so a test never fights the
	// running daemon over the real path.
	PortalView string

	// mu serializes Apply against itself. The daemon calls it from two
	// independent goroutines: the debounce timer and the API's Redeploy
	// handler. Waiting is the right behavior here - the second caller then
	// applies the latest state of the files.
	mu sync.Mutex

	// seams for testing
	resolve  func(context.Context, []string) (*compose.Config, error)
	identity func(string) (*config.Identity, error)
	secrets  func(string) (config.Secrets, error)
}

func New(files []string, devMode, includeForwardAuth bool, runner Runner) *Applier {
	return &Applier{
		Files:              files,
		DevMode:            devMode,
		IncludeForwardAuth: includeForwardAuth,
		PortalUpstream:     "portal:8080",
		Runner:             runner,
		WriteFile:          os.WriteFile,
		ValidateCaddy:      ValidateCaddyfile,
		Rename:             os.Rename,
		SecretsDir:         paths.SecretsDir,
		LockFile:           paths.ApplyLock,
		CaddyFile:          paths.CaddyFile,
		PortalView:         paths.PortalView,
		resolve:            compose.Resolve,
		identity:           config.LoadIdentity,
		secrets:            config.LoadSecrets,
	}
}

// validateResolved is the shared core of Validate and Apply: given an already
// resolved config and identity, it decides whether the config is acceptable
// and renders the Caddyfile that would result. It has no side effects of its
// own. Apply resolves the config once, for materializing secrets, and passes
// that same value in here instead of resolving a second time, so one apply
// cycle never shells out to `docker compose config` twice.
func (a *Applier) validateResolved(id *config.Identity, cfg *compose.Config) (*Result, error) {
	managed, err := compose.Validate(cfg, id, a.DevMode)
	if err != nil {
		return nil, fmt.Errorf("configuracao invalida, nada foi alterado:\n%w", err)
	}
	text, err := caddy.Generate(id, managed, caddy.Options{
		IncludeForwardAuth: a.IncludeForwardAuth,
		PortalUpstream:     a.PortalUpstream,
	})
	if err != nil {
		return nil, err
	}
	return &Result{Managed: managed, Caddyfile: text}, nil
}

// Validate runs everything up to, but not including, any side effect.
func (a *Applier) Validate(ctx context.Context) (*Result, error) {
	id, err := a.identity(paths.IdentityFile)
	if err != nil {
		return nil, err
	}
	cfg, err := a.resolve(ctx, a.Files)
	if err != nil {
		return nil, err
	}
	return a.validateResolved(id, cfg)
}

// lockApply takes an exclusive, non-blocking advisory lock. paths.CaddyFile's
// temp file and the Compose project are single-writer resources, and a manual
// `homelab apply` over SSH is a separate process from the daemon - a mutex
// cannot see it. Failing fast beats blocking: whoever typed the command wants
// to know the daemon is mid-apply, not hang.
func lockApply(path string) (func(), error) {
	// RuntimeDirectory only exists once systemd has started homelabd, and
	// O_CREATE does not create parent directories. A manual `homelab apply`
	// during bootstrap - before the service was ever enabled - is the first
	// command an operator runs, and it would otherwise fail with a bare ENOENT
	// that says nothing about the cause.
	//
	// 0750 on purpose, matching RuntimeDirectoryMode in homelabd.service: if
	// this call is the one that creates /run/homelab, siblings that another
	// process has to reach - portal.json, the API socket - must not end up
	// behind a 0700 the operator never chose.
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("criando %s: %w", dir, err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("abrindo o lock de apply %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("ja existe um apply em andamento (lock em %s): %w", path, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func (a *Applier) Apply(ctx context.Context) (*Result, error) {
	// mu serializes Apply against other goroutines in this process (the
	// debounce timer and the API's Redeploy handler); the file lock below
	// serializes it against a concurrent `homelab apply` in a different
	// process entirely, which mu cannot see.
	a.mu.Lock()
	defer a.mu.Unlock()

	unlock, err := lockApply(a.LockFile)
	if err != nil {
		return nil, err
	}
	defer unlock()

	id, err := a.identity(paths.IdentityFile)
	if err != nil {
		return nil, err
	}
	secrets, err := a.secrets(paths.SecretsFile)
	if err != nil {
		return nil, err
	}
	cfg, err := a.resolve(ctx, a.Files)
	if err != nil {
		return nil, err
	}

	res, err := a.validateResolved(id, cfg)
	if err != nil {
		return nil, err
	}

	// Materialize only after validation passed. An earlier draft did it first,
	// arguing Compose needed the files to resolve `secrets:` sources - measured
	// and false: `docker compose config` resolves them fine while the files are
	// missing, and only `docker compose up` needs them. Doing it first meant a
	// compose.yml with an unrelated label error would still write and DELETE
	// real files under SecretsDir, which in production is the directory mounted
	// into running containers - while the error said "nada foi alterado".
	if err := secrets.Materialize(a.SecretsDir, cfg.Secrets); err != nil {
		return nil, err
	}

	// The candidate is written to a temporary path first and only installed
	// over the live Caddyfile once ValidateCaddy accepts it. A bug in the
	// generator must never be able to take down routing for everything: if
	// validation refuses the candidate, the temporary is removed and the
	// Caddyfile already in use is left untouched.
	// Bootstrap: caddy will not start without a config file, and the container
	// has to be up before Up can succeed. On the very first apply there is no
	// previous config to protect, so writing one here costs nothing — and it is
	// deliberately the catch-all-only config (Generate with no services), never
	// the full one, so a failed Up on first run leaves the disk rejecting every
	// host instead of routing to services that never came up.
	if _, statErr := os.Stat(a.CaddyFile); os.IsNotExist(statErr) {
		bootstrap, gerr := caddy.Generate(id, nil, caddy.Options{})
		if gerr != nil {
			return nil, gerr
		}
		// 0755 on the directory: it is bind-mounted read-only into the caddy
		// container and has to stay traversable.
		if err := os.MkdirAll(filepath.Dir(a.CaddyFile), 0o755); err != nil {
			return nil, fmt.Errorf("criando %s: %w", filepath.Dir(a.CaddyFile), err)
		}
		if err := a.WriteFile(a.CaddyFile, []byte(bootstrap), 0o644); err != nil {
			return nil, fmt.Errorf("escrevendo o Caddyfile de bootstrap: %w", err)
		}
	}

	tmp := a.CaddyFile + ".novo"
	if err := a.WriteFile(tmp, []byte(res.Caddyfile), 0o644); err != nil {
		return nil, fmt.Errorf("escrevendo %s: %w", tmp, err)
	}
	if err := a.ValidateCaddy(ctx, tmp); err != nil {
		os.Remove(tmp)
		return nil, fmt.Errorf("o Caddyfile gerado e invalido, o roteamento anterior foi mantido: %w", err)
	}
	// Up runs before Rename. Up depends only on a.Files, never on the
	// Caddyfile, so there is no technical reason to install the candidate
	// before compose confirms the services it describes actually started. If
	// Up fails, the active Caddyfile is left genuinely untouched - not just
	// unreloaded in the running caddy process (ReloadCaddy never runs either),
	// but unchanged on disk. That matters beyond the immediate request: caddy
	// only rereads the Caddyfile from disk on a cold start, so if the
	// container restarts for any unrelated reason (an OOM kill on a 1GB box,
	// `docker restart`, a host reboot, or the unhealthy-restart backoff Task 9
	// adds) before the next successful apply, it must not come back up
	// pointed at a config describing services that never started.
	if err := a.Runner.Up(ctx, a.Files); err != nil {
		return nil, fmt.Errorf("docker compose up falhou: %w", err)
	}
	if err := a.Rename(tmp, a.CaddyFile); err != nil {
		return nil, fmt.Errorf("instalando %s: %w", a.CaddyFile, err)
	}
	if err := a.Runner.ReloadCaddy(ctx); err != nil {
		return nil, fmt.Errorf("recarregando o caddy: %w", err)
	}

	// Written last, and only on success: the view describes what is routed and
	// serving. Writing it earlier would let the sidebar announce a service that
	// the apply then failed to bring up.
	//
	// By this point Up, Rename and ReloadCaddy have all already succeeded:
	// the services are running and the new routing is live. A failure here
	// is not "nada foi alterado" like the sibling error above - it is a
	// partial success, and the message below says so, so an operator reading
	// it knows the deploy itself worked and only the portal's view is stale.
	view, err := portalview.Build(id, secrets, res.Managed)
	if err != nil {
		return nil, fmt.Errorf("servicos no ar e roteamento ja esta valendo, mas a view do portal nao pode ser montada: %w", err)
	}
	if err := portalview.Write(a.PortalView, view); err != nil {
		return nil, fmt.Errorf("servicos no ar e roteamento ja esta valendo, mas a view do portal nao pode ser escrita: %w", err)
	}
	return res, nil
}
