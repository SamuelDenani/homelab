package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPIDOfTheService(t *testing.T) {
	for out, want := range map[string]int{
		"MainPID=42\nActiveState=active\n":    42,
		"MainPID=0\nActiveState=activating\n": 0,
	} {
		if got, err := parsePID(out); err != nil || got != want {
			t.Errorf("parsePID(%q) = %d, %v", out, got, err)
		}
	}
	for _, out := range []string{"MainPID=0\nActiveState=inactive\n", "MainPID=0\nActiveState=failed\n", "", "ActiveState=active\n"} {
		if got, err := parsePID(out); err == nil {
			t.Errorf("parsePID(%q) = %d, want an error", out, got)
		}
	}
}

func TestSelfUpdateRefusesOddArguments(t *testing.T) {
	for _, args := range [][]string{{""}, {"--off"}, {"abcdef1", "--previous"}, {"--previous", "--previous"}} {
		if err := runSelfUpdate(args); err == nil || !strings.Contains(err.Error(), "uso:") {
			t.Errorf("self-update %q: %v", args, err)
		}
	}
}

// The binary is the one that decides, in the folder that the service uses.
func TestListReadByTheOtherBinary(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOMELAB_ROOT", root)
	binary := filepath.Join(root, "other")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n[ \"$1 $2\" = 'check --apps' ] && grep -q old \"$3\" && exit 0\necho 'apps.demo.allow.new: campo desconhecido'; exit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := readsList(ctx, binary); err != nil {
		t.Errorf("without a list: %v", err)
	}
	for content, want := range map[string]string{"old": "", "new": "nao le a lista de apps que esta em " + root + "/apps.yml:\napps.demo.allow.new: campo desconhecido"} {
		if err := os.WriteFile(filepath.Join(root, "apps.yml"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := readsList(ctx, binary); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("with a list that is %s: %v", content, err)
		}
	}
}
