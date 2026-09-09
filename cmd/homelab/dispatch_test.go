package main

import (
	"strings"
	"testing"

	"homelab/internal/paths"
)

// This file adds coverage the brief's main_test.go (Step 1) does not: it is
// intentionally kept separate so main_test.go stays byte-for-byte what the
// brief specified.

func TestComposeFilesProdIsExactlyThePathsConstant(t *testing.T) {
	got := composeFiles(false)
	want := []string{paths.ComposeFile}
	if len(got) != len(want) || got[0] != want[0] {
		t.Errorf("composeFiles(false) = %v, want %v", got, want)
	}
}

func TestComposeFilesDevIsComposeThenOverlayExactly(t *testing.T) {
	got := composeFiles(true)
	want := []string{paths.ComposeFile, paths.ComposeDevFile}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("composeFiles(true) = %v, want %v", got, want)
	}
}

func TestEmptyArgsPrintsUsageAndReturnsNoError(t *testing.T) {
	if err := dispatch(nil); err != nil {
		t.Fatalf("dispatch(nil) = %v, quer nil (so deve imprimir o uso)", err)
	}
}

func TestDevFlagAloneAlsoPrintsUsage(t *testing.T) {
	// rest fica vazio depois de remover --dev: tem que cair no mesmo caminho
	// de "sem argumentos", nao ser tratado como subcomando desconhecido.
	if err := dispatch([]string{"--dev"}); err != nil {
		t.Fatalf("dispatch([--dev]) = %v, quer nil", err)
	}
}

func TestHelpAliasesReturnNoError(t *testing.T) {
	for _, alias := range []string{"help", "-h", "--help"} {
		if err := dispatch([]string{alias}); err != nil {
			t.Errorf("dispatch([%q]) = %v, quer nil", alias, err)
		}
	}
}

// TestKnownSubcommandsAreRoutedNotRejected confirms every subcommand named in
// dispatch's switch actually reaches its own handler instead of falling
// through to the default "subcomando desconhecido" branch — the failure mode
// a copy-paste error or a missing case would produce. None of these require
// a real docker daemon or a real homelabd socket to prove routing: every path
// below fails fast (missing /etc/homelab/homelab.yml, missing arguments, or a
// unix socket file that does not exist), well before anything would block.
func TestKnownSubcommandsAreRoutedNotRejected(t *testing.T) {
	for _, args := range [][]string{
		{"validate"},
		{"apply"},
		{"status"},
		{"logs"},
		{"image"},
	} {
		err := dispatch(args)
		if err != nil && strings.Contains(err.Error(), "subcomando desconhecido") {
			t.Errorf("dispatch(%v) foi tratado como subcomando desconhecido: %v", args, err)
		}
	}
}
