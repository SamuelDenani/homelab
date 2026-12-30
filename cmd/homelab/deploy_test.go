package main

import (
	"strings"
	"testing"
)

func TestDeployArguments(t *testing.T) {
	for args, want := range map[string][2]string{
		"demo":             {"demo", ""},
		"demo --apps list": {"demo", "list"},
		"--apps list demo": {"demo", "list"},
	} {
		if app, list, err := parseListed("deploy", strings.Fields(args)); err != nil || app != want[0] || list != want[1] {
			t.Errorf("%q = %q, %q, %v", args, app, list, err)
		}
	}
	for command, wrong := range map[string][]string{
		"deploy":    {"", "a b", "demo --apps", "--apps list", "demo --other", "demo --apps a --apps b"},
		"rollback":  {"", "a b", "demo --apps", "--apps list", "demo --other"},
		"resume":    {"", "a b", "--all", "demo --apps list"},
		"snapshots": {"", "a b", "--all"},
		"restore":   {"", "demo", "a b c", "demo copy --apps", "demo copy --apps --yes", "demo copy --other", "demo copy --yes --yes", "demo copy --apps a --apps b"},
	} {
		for _, args := range wrong {
			if err := dispatch(append([]string{command}, strings.Fields(args)...)); err == nil || !strings.Contains(err.Error(), "uso: homelab "+command) {
				t.Errorf("%s %q: err = %v", command, args, err)
			}
		}
	}
}

func TestRestoreArguments(t *testing.T) {
	type parsed struct {
		app, snapshot, list string
		yes                 bool
	}
	for args, want := range map[string]parsed{
		"demo copy":                   {"demo", "copy", "", false},
		"demo copy --yes":             {"demo", "copy", "", true},
		"--yes --apps list demo copy": {"demo", "copy", "list", true},
		"demo --apps list copy":       {"demo", "copy", "list", false},
	} {
		app, snapshot, list, yes, err := parseRestore(strings.Fields(args))
		if got := (parsed{app, snapshot, list, yes}); err != nil || got != want {
			t.Errorf("%q = %+v, %v", args, got, err)
		}
	}
}

func TestAdoptArguments(t *testing.T) {
	for args, want := range map[string]adoptArgs{
		"demo":                             {app: "demo"},
		"--yes demo":                       {app: "demo", yes: true},
		"demo --undo":                      {app: "demo", undo: true},
		"demo --commit abc --apps l --yes": {app: "demo", commit: "abc", list: "l", yes: true},
	} {
		if got, err := parseAdopt(strings.Fields(args)); err != nil || got != want {
			t.Errorf("%q = %+v, %v", args, got, err)
		}
	}
	for _, args := range []string{"", "a b", "--yes", "demo --yes --yes", "demo --undo --yes", "demo --undo --commit abc", "demo --undo --apps l", "demo --commit", "demo --commit --yes", "demo --force", "demo --commit a --commit b"} {
		if got, err := parseAdopt(strings.Fields(args)); err == nil {
			t.Errorf("%q = %+v", args, got)
		}
	}
}

func TestUsageListsTheDeployCommands(t *testing.T) {
	for _, want := range []string{"homelab deploy <app>", "homelab rollback <app>", "homelab resume <app>", "homelab snapshots <app>", "homelab restore <app> <copia>"} {
		if !strings.Contains(usage(), want) {
			t.Errorf("usage does not mention %q", want)
		}
	}
}

func TestRelativeRootIsRefused(t *testing.T) {
	t.Setenv("HOMELAB_ROOT", "homelab")
	if err := dispatch([]string{"resume", "demo"}); err == nil || !strings.Contains(err.Error(), "HOMELAB_ROOT") {
		t.Errorf("err = %v", err)
	}
}
