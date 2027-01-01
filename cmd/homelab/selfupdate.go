package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"homelab/internal/api"
	"homelab/internal/deploy"
	"homelab/internal/paths"
	"homelab/internal/selfupdate"
	"homelab/internal/version"
)

const unit = "homelabd.service"

// runVersion is also what install.sh reads to know that the service works.
func runVersion() error {
	fmt.Println("este comando:", version.Commit)
	v, err := systemd{}.Version(context.Background())
	switch {
	case err != nil:
		fmt.Println("o servico: nao respondeu em", paths.Socket)
	case v.Credential:
		fmt.Printf("o servico: %s, e leu a credencial do Bitwarden\n", v.Commit)
	default:
		fmt.Printf("o servico: %s, sem a credencial do Bitwarden\n", v.Commit)
	}
	return nil
}

func runSelfUpdate(args []string) error {
	asked := ""
	if len(args) == 1 {
		asked = args[0]
	}
	if len(args) > 1 || strings.HasPrefix(asked, "-") && asked != "--previous" || len(args) == 1 && asked == "" {
		return errors.New("uso: homelab self-update [<commit> | --previous]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	d, err := deploy.New(os.Stdout)
	if err != nil {
		return err
	}
	dir := filepath.Join(d.Root, "bin")
	u := &selfupdate.Updater{
		Dir:     dir,
		Source:  selfupdate.FromEnvironment(filepath.Join(dir, "source.git")),
		Service: systemd{},
		Quiet:   d.Quiet,
		Reads:   readsList,
		Out:     os.Stdout,
		Answer:  time.Minute,
		Steady:  3 * time.Second,
		Poll:    500 * time.Millisecond,
	}
	if asked == "--previous" {
		return u.Previous(ctx)
	}
	return u.Update(ctx, asked)
}

// readsList has the binary itself check the list of apps that is on the disk. In
// a machine without one there is nothing that it could refuse.
func readsList(ctx context.Context, binary string) error {
	list := paths.AppsFile()
	if _, err := os.Stat(list); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	said, err := exec.CommandContext(ctx, binary, "check", "--apps", list).CombinedOutput()
	if err == nil {
		return nil
	}
	return fmt.Errorf("ele nao le a lista de apps que esta em %s:\n%s", list, cmp.Or(strings.TrimSpace(string(said)), err.Error()))
}

// systemd is the homelabd of this machine.
type systemd struct{}

func (systemd) Version(ctx context.Context) (v api.Version, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://homelabd/version", nil)
	if err != nil {
		return v, err
	}
	resp, err := socketClient().Do(req)
	if err != nil {
		return v, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return v, errors.New(resp.Status)
	}
	return v, json.NewDecoder(resp.Body).Decode(&v)
}

func (systemd) PID(ctx context.Context) (int, error) {
	out, err := exec.CommandContext(ctx, "systemctl", "show", "--property=ActiveState,MainPID", unit).Output()
	if err != nil {
		return 0, fmt.Errorf("o systemd nao respondeu: %w", err)
	}
	return parsePID(string(out))
}

func parsePID(out string) (int, error) {
	is := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		name, value, _ := strings.Cut(line, "=")
		is[name] = value
	}
	switch is["ActiveState"] {
	case "inactive", "failed", "":
		return 0, errors.New("o servico " + unit + " nao esta rodando. Quem instala e o install.sh; se ja foi instalado: sudo systemctl start homelabd")
	}
	pid, err := strconv.Atoi(is["MainPID"])
	if err != nil {
		return 0, errors.New("saida inesperada do systemctl")
	}
	return pid, nil
}

func (systemd) Signal(pid int, signal syscall.Signal) error { return syscall.Kill(pid, signal) }
