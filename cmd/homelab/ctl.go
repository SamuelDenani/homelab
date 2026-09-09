package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"

	"homelab/internal/apply"
	"homelab/internal/image"
	"homelab/internal/paths"
)

func newApplier(dev bool) *apply.Applier {
	// Marco 1 has no portal yet, so forward_auth is omitted: pointing it at a
	// service that does not exist would 502 every route.
	return apply.New(composeFiles(dev), dev, false, apply.ExecRunner{})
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

func runLogs(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("informe o servico: homelab logs <servico> [--follow]")
	}
	name := args[0]
	url := "http://homelabd/services/" + name + "/logs"
	for _, a := range args[1:] {
		if a == "--follow" || a == "-f" {
			url += "?follow"
		}
	}
	resp, err := socketClient().Get(url)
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

func runImage(args []string) error {
	if len(args) < 2 || args[0] != "import" {
		return fmt.Errorf("uso: homelab image import <url|file> --as <ref> [--sha256 <digest>]")
	}
	src, err := image.ParseSource(args[1])
	if err != nil {
		return err
	}
	var ref, sum string
	for i := 2; i < len(args)-1; i++ {
		switch args[i] {
		case "--as":
			ref = args[i+1]
		case "--sha256":
			sum = args[i+1]
		}
	}
	return image.Import(context.Background(), src, ref, sum)
}
