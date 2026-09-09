package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	"homelab/internal/api"
	"homelab/internal/dockerevents"
	"homelab/internal/paths"
)

const debounce = 2 * time.Second

func runDaemon(dev bool) error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	applier := newApplier(dev)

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
	go func() {
		if err := dockerevents.Watch(ctx, watcher, log); err != nil && ctx.Err() == nil {
			log.Error("stream de eventos encerrou", "erro", err)
		}
	}()

	state := newDockerState(applier, log)
	l, err := api.Listen(paths.Socket)
	if err != nil {
		return err
	}
	// The Handler must be set explicitly here: a bare http.Server{} has a nil
	// Handler and falls back to http.DefaultServeMux, silently serving the
	// wrong mux.
	srv := &http.Server{Handler: api.NewServer(state, log)}
	go func() { _ = srv.Serve(l) }()
	defer srv.Close()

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
				base != "homelab.yml" && base != "secrets.yml" {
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
