package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"homelab/internal/apps"
	"homelab/internal/manifest"
)

// errNotReady exits with 1 without adding a line: the problems are already out.
var errNotReady = errors.New("app is not ready")

type checkArgs struct{ dir, apps, app string }

func parseCheck(args []string) (checkArgs, error) {
	var c checkArgs
	wrong := errors.New("uso: homelab check <pasta> [--apps <arquivo> --app <chave>], ou homelab check --apps <arquivo>")
	for i := 0; i < len(args); i++ {
		dst, value := &c.dir, args[i]
		if args[i] == "--apps" || args[i] == "--app" {
			dst = &c.apps
			if args[i] == "--app" {
				dst = &c.app
			}
			if i++; i == len(args) {
				return c, wrong
			}
			value = args[i]
		}
		if *dst != "" || value == "" || strings.HasPrefix(value, "--") {
			return c, wrong
		}
		*dst = value
	}
	// The folder alone, the list alone, or all three.
	if (c.dir == "" && c.apps == "") || (c.app != "") != (c.dir != "" && c.apps != "") {
		return c, wrong
	}
	return c, nil
}

func runCheck(args []string) error {
	c, err := parseCheck(args)
	if err != nil {
		return err
	}

	var entry *manifest.Entry
	var problems []manifest.Problem
	if c.apps != "" {
		var list *apps.List
		list, problems = apps.Load(c.apps)
		if c.dir == "" {
			return finish(problems, nil, fmt.Sprintf("lista valida: %d app(s)", len(list.Apps)))
		}
		app, ok := list.Apps[c.app]
		if !ok {
			problems = append(problems, manifest.Problem{Field: "apps", Message: fmt.Sprintf("o app %q nao esta na lista", c.app)})
		}
		entry = &manifest.Entry{Key: c.app, Allow: app.Allow, SecretsProject: app.SecretsProject != nil}
	}

	m, found, needs := manifest.Load(context.Background(), c.dir, entry)
	problems = append(problems, found...)
	ready := ""
	if m != nil {
		ready = m.Name + ": pronto para o homelab"
	}
	return finish(problems, needs, ready)
}

func finish(problems []manifest.Problem, needs []manifest.Need, ready string) error {
	for _, p := range problems {
		fmt.Println(p)
	}
	for _, n := range needs {
		fmt.Println(n)
	}
	if len(problems) > 0 {
		return errNotReady
	}
	fmt.Println(ready)
	return nil
}
