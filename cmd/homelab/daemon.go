package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	"homelab/internal/api"
	"homelab/internal/apply"
	"homelab/internal/config"
	"homelab/internal/control"
	"homelab/internal/deploy"
	"homelab/internal/dockerevents"
	"homelab/internal/follow"
	"homelab/internal/keeper"
	"homelab/internal/paths"
	"homelab/internal/secrets"
	"homelab/internal/version"
)

const debounce = 2 * time.Second

func runDaemon(dev bool, from listSource) error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	d, err := deploy.New(nil)
	if err != nil {
		return err
	}

	// The socket comes before anything that takes time. A service that never
	// becomes healthy makes `docker compose up --wait` block for the whole
	// --wait-timeout, and that is when `homelab status` and `homelab logs` are
	// needed the most. It is also how the installer and self-update know that
	// this binary works.
	applier := newApplier(dev)
	l, err := api.Listen(paths.Socket)
	if err != nil {
		return err
	}
	// The Handler must be set explicitly here: a bare http.Server{} has a nil
	// Handler and falls back to http.DefaultServeMux, silently serving the
	// wrong mux.
	f := newFollower(d, from, log)
	byHand := newControl(d, f, log)
	srv := &http.Server{Handler: api.NewServer(newDockerState(applier, log), byHand, log)}
	go func() { _ = srv.Serve(l) }()
	defer func() {
		// Whoever asked for something is still told how it ended.
		byHand.Close()
		ending, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ending)
		srv.Close()
	}()
	log.Info("no ar", "commit", version.Commit)

	if from.repo == "" {
		return runServices(ctx, applier, log)
	}
	if err := secrets.FromEnvironment().Ready(); err != nil {
		log.Warn("a credencial do Bitwarden nao foi lida, e app com segredo nao sobe", "motivo", err.Error())
	}
	k := &keeper.Keeper{Machine: d, AppsFile: f.AppsFile, Log: log, Now: time.Now}
	return alongside(ctx, []func(context.Context){
		func(ctx context.Context) { f.Run(ctx, follow.Every) },
		func(ctx context.Context) {
			ticker := time.NewTicker(keeper.Every)
			defer ticker.Stop()
			k.Run(ctx, ticker.C)
		},
	}, func(ctx context.Context) error {
		if _, err := os.Stat(paths.EtcDir); errors.Is(err, fs.ErrNotExist) {
			log.Info("sem " + paths.EtcDir + ", so os apps sao seguidos")
			<-ctx.Done()
			return nil
		}
		return runServices(ctx, applier, log)
	})
}

// newControl runs what is asked for by hand, with the same list of apps that is
// followed.
func newControl(d *deploy.Deployer, f *follow.Follower, log *slog.Logger) *control.Control {
	return &control.Control{
		Machine: func(out io.Writer) control.Machine {
			mine := *d // the output is of each command
			mine.Out = out
			return &mine
		},
		AppsFile: f.AppsFile,
		Refresh:  f.Refresh,
		Log:      log,
	}
}

// alongside takes care of the apps, in rounds that do not wait for each other,
// while run does the rest of the daemon's work. It only returns when all are
// over: a deploy that is cut short needs the time to put the previous version
// back.
func alongside(ctx context.Context, rounds []func(context.Context), run func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	var going sync.WaitGroup
	for _, round := range rounds {
		going.Add(1)
		go func() {
			defer going.Done()
			round(ctx)
		}()
	}
	defer func() {
		cancel()
		going.Wait()
	}()
	return run(ctx)
}

// runServices takes care of the services of homelab.yml, until ctx ends.
func runServices(ctx context.Context, applier *apply.Applier, log *slog.Logger) error {
	if _, err := applier.Apply(ctx); err != nil {
		// A bad file at boot must not stop the daemon: it logs and keeps
		// serving, so the operator can fix the file and have it picked up.
		log.Error("apply inicial falhou", "erro", err)
	}

	watcher := &dockerevents.Watcher{
		Restarter: dockerevents.CLIRestarter{},
		Backoff:   dockerevents.Backoff{Min: time.Second, Max: 30 * time.Second},
		Log:       log,
	}
	go watchEventsWithRetry(ctx, watcher, log, dockerevents.Watch)

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer fsw.Close()
	if err := fsw.Add(paths.EtcDir); err != nil {
		return err
	}

	var timer *time.Timer
	for {
		select {
		case <-ctx.Done():
			log.Info("encerrando")
			return nil
		case ev := <-fsw.Events:
			base := filepath.Base(ev.Name)
			if base != "compose.yml" && base != "compose.dev.yml" &&
				base != "homelab.yml" {
				continue
			}
			if timer != nil {
				timer.Stop()
			}
			timer = time.AfterFunc(debounce, func() {
				// A panic in one apply cycle must not take down the daemon: the
				// event watcher (and with it the unhealthy restart) and the API
				// server live in this same process. Same policy as the failed
				// boot apply — log loudly, keep serving.
				defer func() {
					if r := recover(); r != nil {
						log.Error("panico no ciclo de apply, daemon segue no ar",
							"panico", r, "stack", string(debug.Stack()))
					}
				}()
				// The identity is reloaded on every fired event, not cached at
				// boot: an operator who flips auto_apply in homelab.yml must see
				// it take effect on the next file change, not have to restart
				// the daemon to turn the automatism off.
				if shouldSkipAutoApply(log, config.LoadIdentity) {
					return
				}
				if _, err := applier.Apply(ctx); err != nil {
					log.Error("apply falhou, a configuracao anterior segue rodando", "erro", err)
					return
				}
				log.Info("apply concluido")
			})
		case err := <-fsw.Errors:
			log.Error("watcher de arquivo", "erro", err)
		}
	}
}

// watchFn matches dockerevents.Watch's signature. A seam so
// watchEventsWithRetry can be tested without a real `docker events`
// subprocess.
type watchFn func(context.Context, *dockerevents.Watcher) error

// watchEventsWithRetry keeps the Docker event stream open for the lifetime of
// the daemon. A single call to watch (normally dockerevents.Watch) is only
// one attempt: anything that ends the stream — a scanner error (ErrTooLong,
// dockerd restarting mid-read), or `docker events` exiting on its own with
// status 0, which is just as fatal here as a scanner error since nothing
// else reads the stream — must be retried, or the unhealthy-restart path
// (the entire reason this package exists) stays silently off for the rest of
// the process's life while the daemon, the API and `docker compose` all keep
// looking healthy. Only ctx being done ends this loop for good.
func watchEventsWithRetry(ctx context.Context, w *dockerevents.Watcher, log *slog.Logger, watch watchFn) {
	for attempt := 0; ; attempt++ {
		err := watch(ctx, w)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Error("stream de eventos do docker parou, tentando reconectar",
				"tentativa", attempt+1, "erro", err)
		} else {
			// docker events exited cleanly (status 0). No caller keeps reading
			// after that either, so treat it exactly like an error: retry.
			log.Warn("stream de eventos do docker encerrou sozinho sem erro, tentando reconectar",
				"tentativa", attempt+1)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.Backoff.After(attempt)):
		}
	}
}

// shouldSkipAutoApply reports whether a file-triggered apply must be skipped
// because homelab.yml has auto_apply: false. It logs at INFO when it does,
// so a change that was seen and deliberately ignored looks different in the
// journal from a change nothing noticed at all.
//
// It fails open — returns false, meaning "do not skip" — when the identity
// file cannot be loaded at all: this function has no good way to decide what
// auto_apply should mean for a homelab.yml that will not even parse, and
// silently swallowing the file change here would hide the problem in a
// different way than the one this function exists to fix. Applier.Apply
// reloads the identity itself right after and reports that same error
// through its normal, visible path instead.
func shouldSkipAutoApply(log *slog.Logger, loadIdentity func(string) (*config.Identity, error)) bool {
	id, err := loadIdentity(paths.IdentityFile)
	if err != nil {
		return false
	}
	if id.AutoApply {
		return false
	}
	log.Info("mudanca detectada mas auto_apply=false, ignorando: rode `homelabctl apply` para aplicar manualmente")
	return true
}
