package main

import (
	"strings"
	"testing"

	"homelab/internal/paths"
)

func TestDeployArguments(t *testing.T) {
	for args, want := range map[string][2]string{
		"demo":             {"demo", paths.AppsFile()},
		"demo --apps list": {"demo", "list"},
		"--apps list demo": {"demo", "list"},
	} {
		if app, list, err := parseListed("deploy", strings.Fields(args)); err != nil || app != want[0] || list != want[1] {
			t.Errorf("%q = %q, %q, %v", args, app, list, err)
		}
	}
	for command, wrong := range map[string][]string{
		"deploy":   {"", "a b", "demo --apps", "--apps list", "demo --other", "demo --apps a --apps b"},
		"rollback": {"", "a b", "demo --apps", "--apps list", "demo --other"},
		"resume":   {"", "a b", "--all", "demo --apps list"},
	} {
		for _, args := range wrong {
			if err := dispatch(append([]string{command}, strings.Fields(args)...)); err == nil || !strings.Contains(err.Error(), "uso: homelab "+command) {
				t.Errorf("%s %q: err = %v", command, args, err)
			}
		}
	}
}

func TestUsageListsTheDeployCommands(t *testing.T) {
	for _, want := range []string{"homelab deploy <app>", "homelab rollback <app>", "homelab resume <app>"} {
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
