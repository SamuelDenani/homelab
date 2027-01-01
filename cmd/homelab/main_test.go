package main

import (
	"strings"
	"testing"
)

func TestUsageListsEverySubcommand(t *testing.T) {
	got := usage()
	for _, want := range []string{"daemon", "validate", "apply", "status", "logs", "version", "self-update", "route"} {
		if !strings.Contains(got, want) {
			t.Errorf("usage nao menciona %q:\n%s", want, got)
		}
	}
}

func TestComposeFilesIncludesDevOverlayOnlyInDevMode(t *testing.T) {
	prod := composeFiles(false)
	if len(prod) != 1 || !strings.HasSuffix(prod[0], "compose.yml") {
		t.Errorf("prod = %v, quer so o compose.yml", prod)
	}
	dev := composeFiles(true)
	if len(dev) != 2 || !strings.HasSuffix(dev[1], "compose.dev.yml") {
		t.Errorf("dev = %v, quer compose.yml seguido do overlay", dev)
	}
}

func TestUnknownSubcommandIsAnError(t *testing.T) {
	if err := dispatch([]string{"voar"}); err == nil ||
		!strings.Contains(err.Error(), "voar") {
		t.Fatalf("erro = %v, quer citar o subcomando desconhecido", err)
	}
}
