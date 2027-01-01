// Package keeper looks at every app once a minute. It writes down how they are,
// for the apps that may read it, and restarts the containers that got sick.
//
// It has a clock of its own: the round that follows the `main` of the apps
// stops for as long as a build takes.
package keeper

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"homelab/internal/deploy"
)

const (
	Every = time.Minute
	// lookTimeout is for Docker to answer. Without an answer nothing is
	// written, and who reads the catalog sees that it is old.
	lookTimeout = 30 * time.Second
	// healTimeout has to fit the time that the containers ask for to stop.
	healTimeout = 10 * time.Minute
	maxWait     = 30 * time.Minute
)

// Machine is the part of the deploy that this needs.
type Machine interface {
	LookAt(ctx context.Context, appsFile string) (*deploy.Look, error)
	WriteCatalog(entries []deploy.Entry, now time.Time) error
	Describe(ctx context.Context, key, appsFile string) error
	Heal(ctx context.Context, key string, ids []string) ([]string, error)
}

type Keeper struct {
	Machine  Machine
	AppsFile string
	Log      *slog.Logger
	Now      func() time.Time

	said    map[string]string
	healing sync.WaitGroup

	mu    sync.Mutex
	busy  map[string]bool // apps with a restart going on
	waits map[string]wait // by container
}

// wait is how long a container that was restarted is left alone.
type wait struct {
	until time.Time
	last  time.Duration
}

// Run does a turn now and one at each tick, until ctx ends.
func (k *Keeper) Run(ctx context.Context, tick <-chan time.Time) {
	defer k.healing.Wait()
	for ctx.Err() == nil {
		k.safely(ctx)
		select {
		case <-ctx.Done():
		case <-tick:
		}
	}
}

// safely keeps a panic from taking down everything else the daemon does.
func (k *Keeper) safely(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			k.Log.Error("panico ao olhar os apps, a proxima volta tenta de novo", "panico", r, "stack", string(debug.Stack()))
		}
	}()
	k.Turn(ctx)
}

// Turn looks at the apps once. Nothing in it waits for a restart.
func (k *Keeper) Turn(ctx context.Context) {
	looking, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	look, err := k.Machine.LookAt(looking, k.AppsFile)
	if ctx.Err() != nil {
		return
	}
	k.tell("look", "os apps nao foram olhados, e o catalogo ficou como estava", err)
	if err != nil {
		return
	}
	k.tell("write", "o catalogo dos apps nao foi escrito, e isso nao muda nenhum app", k.Machine.WriteCatalog(look.Entries, k.Now()))
	k.heal(ctx, look.Containers)
	for _, key := range look.Untitled {
		err := k.Machine.Describe(looking, key, k.AppsFile)
		var busy *deploy.Busy
		if ctx.Err() != nil || errors.As(err, &busy) {
			continue
		}
		k.tell("title of "+key, "o titulo do app nao foi lido, e vale a chave dele", err)
	}
}

// tell logs an error once, and again only after it was gone or is another.
func (k *Keeper) tell(about, message string, err error) {
	if k.said == nil {
		k.said = map[string]string{}
	}
	if err == nil {
		delete(k.said, about)
		return
	}
	if k.said[about] != err.Error() {
		k.said[about] = err.Error()
		k.Log.Warn(message, "motivo", err.Error())
	}
}

// heal restarts what is sick and is not waiting, each app on its own: one that
// takes long to stop must not make the catalog old.
func (k *Keeper) heal(ctx context.Context, all []deploy.Container) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.waits == nil {
		k.waits, k.busy = map[string]wait{}, map[string]bool{}
	}
	now, there, due := k.Now(), map[string]bool{}, map[string][]string{}
	for _, c := range all {
		there[c.ID] = true
		switch {
		case c.Healthy:
			delete(k.waits, c.ID)
		case c.Sick && !k.busy[c.App] && !now.Before(k.waits[c.ID].until):
			due[c.App] = append(due[c.App], c.ID)
		}
	}
	for id := range k.waits {
		if !there[id] {
			delete(k.waits, id)
		}
	}
	for key, ids := range due {
		before := map[string]wait{}
		for _, id := range ids {
			before[id] = k.waits[id]
			last := min(max(2*before[id].last, Every), maxWait)
			// A bit less, so that the turn of that minute is not the one that waits.
			k.waits[id] = wait{until: now.Add(last - Every/4), last: last}
		}
		k.busy[key] = true
		k.healing.Add(1)
		go func() {
			defer k.healing.Done()
			k.restart(ctx, key, ids, before)
		}()
	}
}

func (k *Keeper) restart(ctx context.Context, key string, ids []string, before map[string]wait) {
	// What shares the network of a container cannot be left behind because the
	// service is stopping.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), healTimeout)
	defer cancel()
	services, err := k.Machine.Heal(ctx, key, ids)
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.busy, key)
	var busy *deploy.Busy
	if errors.As(err, &busy) { // a deploy has it, and may be about to replace it
		for id, w := range before {
			k.waits[id] = w
		}
		return
	}
	if len(services) > 0 {
		k.Log.Warn("container doente, reiniciado", "app", key, "services", strings.Join(services, ", "))
	}
	if err != nil {
		k.Log.Error("container doente, e o reinicio nao deu certo", "app", key, "erro", err.Error())
	}
}
