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
	"homelab/internal/image"
	"homelab/internal/paths"
)

func newApplier(dev bool) *apply.Applier {
	// Marco 2: o portal existe, entao o forward_auth passa a ser emitido. No
	// Marco 1 isto era false porque apontar para um servico inexistente daria
	// 502 em toda rota.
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

// parseImageFlags reads --as/--sha256 in any order, out of the tokens that
// follow the source argument. Anything else — including a flag missing its
// value — is a named error instead of being silently ignored, which is what
// the previous loop (bounded to len(args)-1 precisely to avoid indexing past
// the end) did with a trailing, unrecognized, or value-less token.
func parseImageFlags(args []string) (ref, sum string, err error) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--as":
			if i+1 >= len(args) {
				return "", "", fmt.Errorf("--as precisa de um valor")
			}
			ref = args[i+1]
			i++
		case "--sha256":
			if i+1 >= len(args) {
				return "", "", fmt.Errorf("--sha256 precisa de um valor")
			}
			sum = args[i+1]
			i++
		default:
			return "", "", fmt.Errorf("flag desconhecida %q em `homelab image import`", args[i])
		}
	}
	return ref, sum, nil
}

func runImage(args []string) error {
	if len(args) < 2 || args[0] != "import" {
		return fmt.Errorf("uso: homelab image import <url|file> --as <ref> [--sha256 <digest>]")
	}
	src, err := image.ParseSource(args[1])
	if err != nil {
		return err
	}
	ref, sum, err := parseImageFlags(args[2:])
	if err != nil {
		return err
	}
	return image.Import(context.Background(), src, ref, sum)
}
