// Package control does, inside the service, the commands that somebody runs by
// hand: only the service gets the token of Bitwarden.
package control

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"

	"homelab/internal/api"
)

// Machine is the part of the deploy that the commands need.
type Machine interface {
	Available(key string) error
	Deploy(ctx context.Context, key, appsFile string) error
	Rollback(ctx context.Context, key, appsFile string) error
	Resume(key string) error
	Adopt(ctx context.Context, key, appsFile, commit string, yes bool) error
	Restore(ctx context.Context, key, appsFile, name string, yes bool) error
}

type Control struct {
	Machine  func(out io.Writer) Machine
	AppsFile string
	// Refresh brings the list of apps, and says why it could not, if so.
	Refresh func(ctx context.Context) (warning string)
	Log     *slog.Logger

	mu      sync.Mutex
	runs    map[string]context.CancelFunc
	closed  bool
	running sync.WaitGroup
}

func (c *Control) Start(command, app string, ask api.Ask) (string, func(func(string)) error, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return "", nil, api.ErrStopping
	}
	if c.runs == nil {
		c.runs = map[string]context.CancelFunc{}
	}
	id := rand.Text()
	ctx, cancel := context.WithCancel(context.Background())
	c.runs[id] = cancel
	c.running.Add(1)
	return id, func(say func(string)) error {
		defer c.running.Done()
		defer func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			delete(c.runs, id)
			cancel()
		}()
		log := c.Log.With("app", app, "comando", command)
		log.Info("comando pedido a mao")
		err := c.do(ctx, command, app, ask, func(line string) {
			log.Info(line)
			say(line)
		})
		if err != nil {
			log.Error("o comando nao deu certo", "erro", err.Error())
		} else {
			log.Info("comando terminado")
		}
		return err
	}, nil
}

// Cancel cuts a run short. It still goes back to the previous version before it
// ends.
func (c *Control) Cancel(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	cancel, ok := c.runs[id]
	if ok {
		cancel()
	}
	return ok
}

// Close cuts every run short, and waits until each one has gone back.
func (c *Control) Close() {
	c.mu.Lock()
	c.closed = true
	for _, cancel := range c.runs {
		cancel()
	}
	c.mu.Unlock()
	c.running.Wait()
}

func (c *Control) do(ctx context.Context, command, app string, ask api.Ask, say func(string)) (err error) {
	defer func() {
		if r := recover(); r != nil {
			c.Log.Error("panico num comando", "app", app, "panico", r, "stack", string(debug.Stack()))
			err = errors.New("o comando quebrou no servico. Veja: journalctl -u homelabd")
		}
	}()
	m := c.Machine(lines(say))
	if err := m.Available(app); err != nil {
		return err
	}
	if command != "resume" { // which reads nothing of the list
		if why := c.Refresh(ctx); why != "" && ctx.Err() == nil {
			say("aviso: a lista de apps nao foi atualizada, e vale a ultima boa: " + why)
		}
	}
	if ctx.Err() != nil {
		return errors.New("o comando foi interrompido, e nada mudou")
	}
	switch command {
	case "adopt":
		err = m.Adopt(ctx, app, c.AppsFile, ask.Commit, ask.Yes)
	case "deploy":
		err = m.Deploy(ctx, app, c.AppsFile)
	case "rollback":
		err = m.Rollback(ctx, app, c.AppsFile)
	case "resume":
		err = m.Resume(app)
	case "restore":
		err = m.Restore(ctx, app, c.AppsFile, ask.Snapshot, ask.Yes)
	default:
		err = fmt.Errorf("comando desconhecido: %s", command)
	}
	if errors.Is(err, context.Canceled) {
		return errors.New("o comando foi interrompido, e nada mudou no que esta no ar")
	}
	return err
}

// lines is where the deploy writes. It always writes whole lines.
type lines func(string)

func (l lines) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		l(line)
	}
	return len(p), nil
}
