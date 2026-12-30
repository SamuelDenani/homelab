package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"homelab/internal/apply"
	"homelab/internal/paths"
)

func newApplier(dev bool) *apply.Applier {
	// forward_auth stays on although this repo ships nothing that answers it:
	// an auth=session route then fails with 502 instead of being served with
	// no login at all.
	return apply.New(composeFiles(dev), dev, true, apply.ExecRunner{})
}

func runValidate(dev bool) error {
	res, err := newApplier(dev).Validate(context.Background())
	if err != nil {
		return err
	}
	fmt.Printf("configuracao valida: %d servico(s) gerenciado(s)\n", len(res.Managed))
	for _, m := range res.Managed {
		fmt.Printf("  %-24s exposure=%-8s auth=%-8s port=%d\n", m.Name, m.Exposure, m.Auth, m.Port)
	}
	return nil
}

func runApply(dev bool) error {
	res, err := newApplier(dev).Apply(context.Background())
	if err != nil {
		return err
	}
	fmt.Printf("aplicado: %d servico(s) gerenciado(s)\n", len(res.Managed))
	return nil
}

func socketClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", paths.Socket)
		},
	}}
}

func runStatus() error {
	resp, err := socketClient().Get("http://homelabd/services")
	if err != nil {
		return fmt.Errorf("o homelabd nao esta respondendo em %s: %w", paths.Socket, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// A quebra na config (label com typo, role inexistente) tem que
		// aparecer aqui como erro de verdade: sem isso, o operador via socket
		// recebia tela vazia e exit 0 justamente no momento em que o
		// diagnostico mais importa.
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	var services []struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&services); err != nil {
		return err
	}
	for _, s := range services {
		r, err := socketClient().Get("http://homelabd/services/" + s.Name + "/status")
		if err != nil {
			return err
		}
		var st map[string]any
		_ = json.NewDecoder(r.Body).Decode(&st)
		r.Body.Close()
		fmt.Printf("%-24s %v %v\n", s.Name, st["state"], st["health"])
	}
	return nil
}

// logsURL builds the /logs request URL for a service, honoring --follow/-f.
// Building it through net/url instead of string concatenation matters: a
// repeated flag (`--follow -f`) must not produce a second "?", which would
// leave the query string as "follow?follow" and make the server's
// r.URL.Query().Has("follow") miss it silently. url.Values.Set is idempotent,
// so the repeated-flag case stops being a hazard by construction.
func logsURL(name string, flags []string) (string, error) {
	u := url.URL{Scheme: "http", Host: "homelabd", Path: "/services/" + name + "/logs"}
	q := url.Values{}
	for _, a := range flags {
		switch a {
		case "--follow", "-f":
			q.Set("follow", "")
		default:
			return "", fmt.Errorf("flag desconhecida %q em `homelab logs`", a)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func runLogs(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("informe o servico: homelab logs <servico> [--follow]")
	}
	target, err := logsURL(args[0], args[1:])
	if err != nil {
		return err
	}
	resp, err := socketClient().Get(target)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	_, err = io.Copy(os.Stdout, resp.Body)
	return err
}
