package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"homelab/internal/api"
	"homelab/internal/deploy"
	"homelab/internal/paths"
)

// onApp does a command on an app through the service, which is the one that has
// the token of Bitwarden. It is done right here when no service answers, when
// the service keeps its apps in another folder, or when somebody named a list:
// the service only takes the one from the repo of the list.
func onApp(command, app, list string, ask api.Ask, here func(context.Context, *deploy.Deployer, string) error) error {
	if list == "" {
		if v, err := (systemd{}).Version(context.Background()); err == nil && v.Root == paths.VarDir() {
			return remote(socketClient(), os.Stdout, command, app, ask)
		}
		list = paths.AppsFile()
	}
	return withDeployer(func(ctx context.Context, d *deploy.Deployer) error { return here(ctx, d, list) })
}

// remote asks the service, and shows what it says until the end. Losing the
// connection does not stop the command there, and Ctrl+C asks for that and goes
// on waiting, because the previous version still has to come back. A second one
// leaves at once.
func remote(client *http.Client, out io.Writer, command, app string, ask api.Ask) error {
	body, err := json.Marshal(ask)
	if err != nil {
		return err
	}
	asked := make(chan os.Signal, 1)
	signal.Notify(asked, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(asked)
	resp, err := client.Post("http://homelabd/apps/"+app+"/"+command, "application/json", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("o servico nao respondeu: %w", err)
	}
	defer resp.Body.Close()
	id := resp.Header.Get(api.RunHeader)
	if resp.StatusCode != http.StatusOK || id == "" {
		said, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		if resp.StatusCode == http.StatusNotFound {
			return errors.New("o servico e de um homelab mais velho, que ainda nao faz isso. Atualize com: homelab self-update")
		}
		return fmt.Errorf("o servico recusou: %s", strings.TrimSpace(string(said)))
	}

	over := make(chan struct{})
	defer close(over)
	go func() {
		select {
		case <-over:
			return
		case <-asked:
		}
		signal.Stop(asked)
		fmt.Fprintln(os.Stderr, "pedindo ao servico para parar, e esperando ele voltar")
		req, err := http.NewRequest(http.MethodDelete, "http://homelabd/runs/"+id, nil)
		if err != nil {
			return
		}
		if resp, err := client.Do(req); err != nil {
			fmt.Fprintln(os.Stderr, "o pedido nao chegou:", err)
		} else {
			resp.Body.Close()
		}
	}()

	for lines := json.NewDecoder(resp.Body); ; {
		var l api.Line
		if err := lines.Decode(&l); err != nil {
			return errors.New("o servico parou no meio, e o que ele ja fez nao da para saber daqui. Quando ele volta, uma troca pela metade e desfeita. Veja: homelab follow e journalctl -u homelabd")
		}
		switch {
		case !l.Done:
			fmt.Fprintln(out, l.Line)
		case l.Error != "":
			return errors.New(l.Error)
		default:
			return nil
		}
	}
}
