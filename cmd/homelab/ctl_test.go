package main

import (
	"strings"
	"testing"
)

func TestLogsURL(t *testing.T) {
	for follow, want := range map[bool]string{false: "http://homelabd/services/a%20b/logs", true: "http://homelabd/services/a%20b/logs?follow="} {
		if got := logsURL("a b", follow); got != want {
			t.Errorf("logsURL(%v) = %q, want %q", follow, got, want)
		}
	}
}

func TestLogsArguments(t *testing.T) {
	for args, want := range map[string]logsArgs{
		"demo":              {name: "demo"},
		"demo web":          {name: "demo", service: "web"},
		"demo --follow -f":  {name: "demo", follow: true},
		"--follow demo web": {name: "demo", service: "web", follow: true},
	} {
		if got, err := parseLogs(strings.Fields(args)); err != nil || got != want {
			t.Errorf("logs %q = %+v, %v", args, got, err)
		}
	}
	for _, args := range []string{"", "a b c", "--follow"} {
		if _, err := parseLogs(strings.Fields(args)); err == nil || !strings.Contains(err.Error(), "uso:") {
			t.Errorf("logs %q: %v", args, err)
		}
	}
}

func TestRemoveArguments(t *testing.T) {
	app, list, yes, err := parseRemove([]string{"demo", "--yes", "--apps", "x.yml"})
	if app != "demo" || list != "x.yml" || !yes || err != nil {
		t.Errorf("remove = %q, %q, %v, %v", app, list, yes, err)
	}
	for _, args := range []string{"", "a b", "a --yes --yes", "a --other", "--yes", "a --apps"} {
		if err := dispatch(append([]string{"remove"}, strings.Fields(args)...)); err == nil || !strings.Contains(err.Error(), "uso: homelab remove") {
			t.Errorf("remove %q: %v", args, err)
		}
	}
}

// What an app and a service of homelab.yml have in common is only the name.
func TestLogsOfWhatNobodyKnows(t *testing.T) {
	t.Setenv("HOMELAB_ROOT", t.TempDir())
	if err := dispatch([]string{"logs", "demo", "web"}); err == nil || !strings.Contains(err.Error(), "nao cuida de nenhum app demo") {
		t.Errorf("err = %v", err)
	}
}

// Nothing here answers forward_auth, so turning it off would serve every
// auth=session route with no login.
func TestApplierKeepsForwardAuthOn(t *testing.T) {
	if !newApplier(false).IncludeForwardAuth {
		t.Error("IncludeForwardAuth = false: auth=session routes would be open")
	}
}
