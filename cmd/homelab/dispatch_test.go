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

// TestDevFlagIsOnlyRecognizedBeforeTheSubcommand locks in that --dev is only
// stripped when it leads the whole argument list. A `--dev` that shows up
// after the subcommand belongs to that subcommand's own arguments, not to
// the global dispatcher — sweeping it from anywhere would silently eat a
// token the subcommand was supposed to see.
//
// The coordinator's original sketch of this test called
// dispatch([]string{"logs", "--dev"}) and expected the resulting error to
// mention an unknown flag. Traced against the actual runLogs: with only one
// token after "logs", that token fills the *service name* slot (args[0]),
// never reaches the flag-parsing loop (args[1:]), and so never triggers
// "flag desconhecida" — it would instead fail while trying to reach the
// (absent, in a test environment) unix socket. To exercise the flag-parsing
// path this test actually claims to cover, it passes a service name ahead of
// --dev, landing --dev in args[1:] where logsURL's unknown-flag rejection
// (added in the same correction round) fires.
func TestDevFlagIsOnlyRecognizedBeforeTheSubcommand(t *testing.T) {
	err := dispatch([]string{"logs", "servico-exemplo", "--dev"})
	if err == nil {
		t.Fatal("esperava erro do subcomando logs, nao silencio")
	}
	if strings.Contains(err.Error(), "informe o servico") {
		t.Error("o --dev foi engolido pelo dispatch: logs recebeu zero argumentos")
	}
	if !strings.Contains(err.Error(), "flag desconhecida") {
		t.Errorf("erro = %v, quer reclamar de flag desconhecida (prova de que --dev chegou ate o parsing de flags do logs)", err)
	}
}

// TestSubcommandsWithoutArgsRejectExtraTokens locks in that daemon/validate/
// apply/status refuse an extra token instead of discarding it in silence.
// `--dev` to the right of the subcommand used to be exactly this: dev stayed
// false and the command ran without the overlay, with no indication anything
// was wrong. Flag that changes behavior must never be swallowed quietly —
// same principle as rejecting a repeated --follow and an unrecognized
// image-import token.
//
// "daemon" is included, unlike the coordinator's sketch (which left it out
// to avoid actually starting the daemon): in this implementation the
// no-args guard is a separate switch that runs and returns *before* the
// routing switch that calls runDaemon, so dispatch(["daemon", "--dev"])
// never reaches runDaemon — it fails the guard first, same as the other
// three. Confirmed by reading dispatch: the guard's switch statement is
// physically first, unconditional on which of the four subcommands matched.
func TestSubcommandsWithoutArgsRejectExtraTokens(t *testing.T) {
	for _, sub := range []string{"daemon", "validate", "apply", "status"} {
		err := dispatch([]string{sub, "--dev"})
		if err == nil {
			t.Errorf("`homelab %s --dev` nao reclamou", sub)
			continue
		}
		if !strings.Contains(err.Error(), "--dev") {
			t.Errorf("`homelab %s --dev` = %q, a mensagem precisa ensinar onde a flag vai", sub, err)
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
