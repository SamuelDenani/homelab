// Package selfupdate trades the homelab of the service for the one of another
// commit, without root: the service runs as the owner of the folder where the
// binaries are, and systemd starts it again whenever it leaves.
package selfupdate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"homelab/internal/api"
)

const (
	kept     = 3 // binaries
	prefix   = "homelab-"
	current  = "homelab"  // the link that the unit runs
	previous = "previous" // the link to what it was before
)

// Service is the homelabd that systemd runs.
type Service interface {
	// Version is what it answers on its socket.
	Version(ctx context.Context) (api.Version, error)
	// PID is 0 between two tries, and an error when systemd is not trying.
	PID(ctx context.Context) (int, error)
	Signal(pid int, signal syscall.Signal) error
}

// Source is where the commits come from.
type Source interface {
	// Pick turns what was asked for, or the main when it is empty, into a commit
	// that may run here.
	Pick(ctx context.Context, asked string) (string, error)
	Build(ctx context.Context, commit, file string) error
}

type Updater struct {
	Dir     string // of the binaries
	Source  Source
	Service Service
	Quiet   func() (release func(), err error) // keeps every app as it is
	// Reads asks a binary whether it can work with what is on the disk. Going
	// back to one that cannot read the list of apps would leave every command
	// refusing to work, this one included.
	Reads  func(ctx context.Context, binary string) error
	Out    io.Writer
	Answer time.Duration // how long a homelab has to answer
	Steady time.Duration // and how long after that it has to be the same process
	Poll   time.Duration
}

// Update takes the service to a commit.
func (u *Updater) Update(ctx context.Context, asked string) error {
	return u.alone(ctx, func() error {
		commit, err := u.Source.Pick(ctx, asked)
		if err != nil {
			return err
		}
		if u.runs(ctx, commit) {
			fmt.Fprintf(u.Out, "o servico ja esta em %s\n", short(commit))
			return nil
		}
		file := filepath.Join(u.Dir, prefix+commit)
		if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(u.Out, "construindo %s\n", short(commit))
			if err := u.Source.Build(ctx, commit, file); err != nil {
				return fmt.Errorf("%s nao foi construido, e nada mudou: %w", short(commit), err)
			}
		} else if err != nil {
			return err
		}
		return u.change(ctx, commit)
	})
}

// Previous takes it back to what it was before the last change.
func (u *Updater) Previous(ctx context.Context) error {
	return u.alone(ctx, func() error {
		commit := u.link(previous)
		if commit == "" {
			return errors.New("nao ha homelab anterior guardado")
		}
		return u.change(ctx, commit)
	})
}

// alone keeps two updates from running together.
func (u *Updater) alone(ctx context.Context, run func() error) error {
	if u.link(current) == "" {
		return fmt.Errorf("o homelab nao foi instalado como servico em %s. Quem instala e o install.sh", filepath.Dir(u.Dir))
	}
	if _, err := u.Service.PID(ctx); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(u.Dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("outro self-update ja esta rodando")
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return run()
}

func (u *Updater) runs(ctx context.Context, commit string) bool {
	v, err := u.Service.Version(ctx)
	return err == nil && v.Commit == commit && u.link(current) == commit
}

// change makes the service run a binary that is already here, and puts the one
// of before back if that one does not answer.
func (u *Updater) change(ctx context.Context, commit string) error {
	release, err := u.Quiet()
	if err != nil {
		return fmt.Errorf("nada mudou, porque agora nao da: %w", err)
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := u.Reads(ctx, filepath.Join(u.Dir, prefix+commit)); err != nil {
		return fmt.Errorf("o homelab %s nao serve para esta maquina agora, e nada mudou: %w", short(commit), err)
	}

	before := u.link(current)
	if err := u.point(current, commit); err != nil {
		return err
	}
	fmt.Fprintf(u.Out, "trocando %s por %s\n", short(before), short(commit))
	if failed := u.restart(ctx, commit); failed != nil {
		// Going back has to happen even when what failed was a Ctrl+C.
		ctx := context.WithoutCancel(ctx)
		if err := u.point(current, before); err != nil {
			return fmt.Errorf("o homelab %s falhou: %w\nE nao deu para voltar: %w", short(commit), failed, err)
		}
		if err := u.restart(ctx, before); err != nil {
			return fmt.Errorf("o homelab %s falhou: %w\nO link voltou para %s, mas ele tambem falhou: %w\nVeja: journalctl -u homelabd", short(commit), failed, short(before), err)
		}
		return fmt.Errorf("o homelab %s falhou: %w\nVoltou para %s, que esta no ar. Veja: journalctl -u homelabd", short(commit), failed, short(before))
	}
	if before != commit {
		if err := u.point(previous, before); err != nil {
			return err
		}
	}
	now := time.Now()
	if err := os.Chtimes(filepath.Join(u.Dir, prefix+commit), now, now); err != nil {
		return err
	}
	if err := u.prune(); err != nil {
		fmt.Fprintf(u.Out, "aviso: os binarios antigos nao foram apagados: %s\n", err)
	}
	fmt.Fprintf(u.Out, "o servico esta em %s\n", short(commit))
	return nil
}

// restart asks the process that runs now to leave, and waits until the one that
// systemd starts in its place answers as the commit, and goes on doing it. A
// broken binary shows up as active for an instant in each try.
func (u *Updater) restart(ctx context.Context, commit string) error {
	old, err := u.Service.PID(ctx)
	if err != nil {
		return err
	}
	if old != 0 {
		if err := u.Service.Signal(old, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("o servico nao aceitou o sinal de parar: %w", err)
		}
	}
	start := time.Now()
	steady, since := 0, time.Time{}
	killed := false
	for ; time.Since(start) < u.Answer; time.Sleep(u.Poll) {
		if ctx.Err() != nil {
			return errors.New("o comando foi interrompido")
		}
		pid, err := u.Service.PID(ctx)
		if err != nil {
			steady = 0
			continue
		}
		if pid == old && old != 0 {
			// No app is being changed, so there is nothing for it to finish.
			if !killed && time.Since(start) > u.Answer/3 {
				killed = true
				_ = u.Service.Signal(old, syscall.SIGKILL)
			}
			continue
		}
		v, err := u.Service.Version(ctx)
		if err != nil || pid == 0 || v.Commit != commit {
			steady = 0
			continue
		}
		if steady != pid {
			steady, since = pid, time.Now()
		}
		if time.Since(since) >= u.Steady {
			return nil
		}
	}
	return fmt.Errorf("nao respondeu em %s", u.Answer)
}

// link is the commit that a link names, or nothing.
func (u *Updater) link(name string) string {
	target, err := os.Readlink(filepath.Join(u.Dir, name))
	commit, ok := strings.CutPrefix(target, prefix)
	if err != nil || !ok {
		return ""
	}
	return commit
}

// point changes a link in one step. The binary that runs is never written over.
func (u *Updater) point(name, commit string) error {
	if _, err := os.Stat(filepath.Join(u.Dir, prefix+commit)); err != nil {
		return err
	}
	tmp := filepath.Join(u.Dir, ".link")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Symlink(prefix+commit, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(u.Dir, name)); err != nil {
		return err
	}
	dir, err := os.Open(u.Dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// prune keeps the binaries that were used last.
func (u *Updater) prune() error {
	entries, err := os.ReadDir(u.Dir)
	if err != nil {
		return err
	}
	type binary struct {
		name string
		used time.Time
	}
	var old []binary
	linked := 0
	for _, e := range entries {
		commit, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok || !e.Type().IsRegular() {
			continue
		}
		if commit == u.link(current) || commit == u.link(previous) {
			linked++
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		old = append(old, binary{e.Name(), info.ModTime()})
	}
	slices.SortFunc(old, func(a, b binary) int { return cmp.Compare(b.used.UnixNano(), a.used.UnixNano()) })
	for _, b := range old[min(len(old), kept-linked):] {
		if err := os.Remove(filepath.Join(u.Dir, b.name)); err != nil {
			return err
		}
	}
	return nil
}

func short(id string) string { return id[:min(12, len(id))] }
