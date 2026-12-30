package main

import (
	"context"
	"errors"
	"fmt"

	"homelab/internal/manifest"
)

// errNotReady exits with 1 without adding a line: the problems are already out.
var errNotReady = errors.New("app is not ready")

func runCheck(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("informe uma pasta: homelab check <pasta>")
	}
	m, problems := manifest.Load(context.Background(), args[0])
	for _, p := range problems {
		fmt.Println(p)
	}
	if len(problems) > 0 {
		return errNotReady
	}
	fmt.Printf("%s: pronto para o homelab\n", m.Name)
	return nil
}
