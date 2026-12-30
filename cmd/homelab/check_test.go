package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckNeedsExactlyOneFolder(t *testing.T) {
	for _, args := range [][]string{{"check"}, {"check", "a", "b"}} {
		if err := dispatch(args); err == nil || !strings.Contains(err.Error(), "homelab check <pasta>") {
			t.Errorf("dispatch(%v) = %v", args, err)
		}
	}
}

func TestCheckOfFolderWithoutComposeIsNotReady(t *testing.T) {
	if err := dispatch([]string{"check", t.TempDir()}); !errors.Is(err, errNotReady) {
		t.Errorf("err = %v, want errNotReady", err)
	}
}

func TestUsageListsCheck(t *testing.T) {
	if !strings.Contains(usage(), "homelab check <pasta>") {
		t.Errorf("usage does not mention check:\n%s", usage())
	}
}

func TestCheckArguments(t *testing.T) {
	for _, c := range []struct {
		args string
		want checkArgs
	}{
		{"dir", checkArgs{dir: "dir"}},
		{"--apps list", checkArgs{apps: "list"}},
		{"dir --apps list --app key", checkArgs{"dir", "list", "key"}},
		{"--app key --apps list dir", checkArgs{"dir", "list", "key"}},
	} {
		if got, err := parseCheck(strings.Fields(c.args)); err != nil || got != c.want {
			t.Errorf("%q = %+v, %v", c.args, got, err)
		}
	}
	for _, args := range []string{
		"", "a b", "dir --apps list", "dir --app key", "--app key", "--apps list --app key", "dir --apps",
		"dir --other", "--apps --app key dir", "dir --apps a --apps b --app key",
	} {
		if _, err := parseCheck(strings.Fields(args)); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckWithAList(t *testing.T) {
	if err := exec.Command("docker", "compose", "version").Run(); err != nil && os.Getenv("CI") == "" {
		t.Skipf("docker compose not available: %v", err)
	}
	app := filepath.Dir(writeFile(t, "compose.yaml", `name: demo-broker
x-homelab: { version: 1, title: Demo }
services:
  broker: { image: registry.example.test/broker:1, ports: ["1883:1883"] }
`))
	withSecret := filepath.Dir(writeFile(t, "compose.yaml", `name: demo-app
x-homelab: { version: 1, title: Demo, optional_secrets: [API_TOKEN] }
services:
  app: { image: registry.example.test/app:1, environment: [API_TOKEN] }
`))
	list := writeFile(t, "apps.yaml", `domain: example.test
apps:
  demo-app: { repo: someone/demo-app }
  demo-broker: { repo: someone/demo-broker, allow: { lan_ports: [1883] } }
`)
	withProject := writeFile(t, "apps.yaml", `domain: example.test
secrets_projects:
  core: { id: 00000000-0000-0000-0000-000000000001 }
apps:
  demo-app: { repo: someone/demo-app, secrets_project: core }
`)
	for _, c := range []struct {
		name  string
		args  []string
		ready bool
	}{
		{"no list", []string{app}, true},
		{"granted", []string{app, "--apps", list, "--app", "demo-broker"}, true},
		{"another app of the list", []string{app, "--apps", list, "--app", "demo-app"}, false},
		{"not in the list", []string{app, "--apps", list, "--app", "missing"}, false},
		{"a secret and no list", []string{withSecret}, true},
		{"a secret and its project", []string{withSecret, "--apps", withProject, "--app", "demo-app"}, true},
		{"a secret and no project", []string{withSecret, "--apps", list, "--app", "demo-app"}, false},
		{"the list alone", []string{"--apps", list}, true},
	} {
		err := runCheck(c.args)
		if c.ready && err != nil || !c.ready && !errors.Is(err, errNotReady) {
			t.Errorf("%s: err = %v", c.name, err)
		}
	}
}
