package secrets

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab/internal/apps"
	"homelab/internal/tooltest"
)

func TestMain(m *testing.M) {
	tooltest.Main()
	os.Exit(m.Run())
}

const token = "0.marked-token.marked:key=="

var (
	core   = apps.SecretsProject{Name: "core", ID: "00000000-0000-0000-0000-000000000001"}
	shared = apps.SecretsProject{Name: "shared", ID: "00000000-0000-0000-0000-000000000002", Prefixed: true}
)

func source(t *testing.T) (Bitwarden, *tooltest.Fake) {
	t.Helper()
	fake := tooltest.New(t, "bws")
	credentials := t.TempDir()
	if err := os.WriteFile(filepath.Join(credentials, tokenFile), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Bitwarden{Credentials: credentials, Path: fake.Dir, Home: "/home/someone", Timeout: 20 * time.Second}, fake
}

func fetch(b Bitwarden, project apps.SecretsProject, variables ...string) (map[string]string, error) {
	return b.Fetch(context.Background(), "demo-broker", project, variables, func(string) {})
}

func TestCall(t *testing.T) {
	b, fake := source(t)
	var hidden []string
	if _, err := b.Fetch(context.Background(), "demo-app", core, []string{"API_TOKEN"}, func(s string) { hidden = append(hidden, s) }); err != nil {
		t.Fatal(err)
	}
	calls := fake.Calls()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	if want := []string{"secret", "list", core.ID, "--output", "json", "--color", "no"}; !slices.Equal(calls[0].Args, want) {
		t.Errorf("args = %q, want %q", calls[0].Args, want)
	}
	if want := []string{"PATH=" + fake.Dir, "HOME=/home/someone", "BWS_ACCESS_TOKEN=" + token}; !slices.Equal(calls[0].Env, want) {
		t.Errorf("env = %q, want %q", calls[0].Env, want)
	}
	if !slices.Equal(hidden, []string{token}) {
		t.Errorf("hidden = %q", hidden)
	}
}

func TestOnlyWhatWasAskedFor(t *testing.T) {
	b, fake := source(t)
	fake.HasSecrets(
		tooltest.Secret{Key: "API_TOKEN", Value: "alone"},
		tooltest.Secret{Key: "DEMO_BROKER__API_TOKEN", Value: "ours"},
		tooltest.Secret{Key: "DEMO_BROKER__OTHER", Value: "not asked"},
		tooltest.Secret{Key: "DEMO_BROKER__EMPTY"},
		tooltest.Secret{Key: "DEMO_APP__API_TOKEN", Value: "theirs"},
	)
	got, err := fetch(b, shared, "API_TOKEN", "EMPTY", "MISSING")
	if want := map[string]string{"API_TOKEN": "ours"}; err != nil || !maps.Equal(got, want) {
		t.Errorf("shared = %q, %v", got, err)
	}
	got, err = fetch(b, core, "API_TOKEN")
	if want := map[string]string{"API_TOKEN": "alone"}; err != nil || !maps.Equal(got, want) {
		t.Errorf("core = %q, %v", got, err)
	}
}

func TestRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Bitwarden, *tooltest.Fake)
		want   string
	}{
		"no credentials folder":  {func(b *Bitwarden, _ *tooltest.Fake) { b.Credentials = "" }, "sobe pelo servico"},
		"no token in the folder": {func(b *Bitwarden, _ *tooltest.Fake) { b.Credentials = "/nonexistent" }, "sobe pelo servico"},
		"no bws":                 {func(b *Bitwarden, _ *tooltest.Fake) { b.Path = "/nonexistent" }, "o bws nao esta instalado"},
		"bws that fails": {func(_ *Bitwarden, f *tooltest.Fake) {
			f.Answers(tooltest.Answer{Stderr: "Error: 404 for " + token + "\n", Exit: 1})
		}, "o bws nao leu o projeto shared: Error: 404 for ***"},
		"bws that hangs": {func(b *Bitwarden, f *tooltest.Fake) {
			b.Timeout = 200 * time.Millisecond
			f.Answers(tooltest.Answer{Delay: time.Minute})
		}, "o bws nao respondeu em 200ms"},
		"text":      {func(_ *Bitwarden, f *tooltest.Fake) { f.Answers(tooltest.Answer{Stdout: "marked words"}) }, "nao e uma lista"},
		"null":      {func(_ *Bitwarden, f *tooltest.Fake) { f.Answers(tooltest.Answer{Stdout: "null"}) }, "nao e uma lista"},
		"an object": {func(_ *Bitwarden, f *tooltest.Fake) { f.Answers(tooltest.Answer{Stdout: `{"key":"marked"}`}) }, "nao e uma lista"},
		"nothing":   {func(_ *Bitwarden, f *tooltest.Fake) { f.Answers(tooltest.Answer{}) }, "nao e uma lista"},
		"repeated": {func(_ *Bitwarden, f *tooltest.Fake) {
			f.HasSecrets(tooltest.Secret{Key: "DEMO_BROKER__A", Value: "marked-1"}, tooltest.Secret{Key: "DEMO_BROKER__A", Value: "marked-2"},
				tooltest.Secret{Key: "X", Value: "marked"}, tooltest.Secret{Key: "X", Value: "marked"})
		}, "segredo repetido no projeto shared do Bitwarden, e nao da para saber qual vale: DEMO_BROKER__A"},
	} {
		t.Run(name, func(t *testing.T) {
			b, fake := source(t)
			c.change(&b, fake)
			_, err := fetch(b, shared, "A")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), "marked") || strings.Contains(err.Error(), "X") {
				t.Errorf("the error says too much: %v", err)
			}
		})
	}
}

func TestProjectByItsName(t *testing.T) {
	b, fake := source(t)
	byName := apps.SecretsProject{Name: "core", Title: "One place"}
	const a, z = "00000000-0000-0000-0000-00000000000a", "00000000-0000-0000-0000-00000000000f"
	project := func(id, name string) string { return `{"id":"` + id + `","organizationId":"x","name":"` + name + `"}` }
	secrets := `[{"key":"TOKEN","value":"v"}]`
	for list, want := range map[string]string{
		"[" + project(z, "One place 2") + "," + project(a, "One place") + "]": "",
		"[" + project(z, "one place") + "]":                                   `nenhum projeto do Bitwarden que o token ve se chama "One place"`,
		"[]":                                                                  "nenhum projeto",
		"[" + project(a, "One place") + "," + project(z, "One place") + "]": "2 projetos do Bitwarden se chamam",
		"null": "nao e uma lista de projetos",
	} {
		fake.Answers(tooltest.Answer{Stdout: secrets, Commands: map[string]tooltest.Answer{"project list": {Stdout: list}}})
		before := len(fake.Calls())
		got, err := fetch(b, byName, "TOKEN")
		calls := fake.Calls()[before:]
		if want == "" {
			if err != nil || got["TOKEN"] != "v" || len(calls) != 2 || calls[1].Args[2] != a {
				t.Errorf("%s: %v, %v, %d calls", list, got, err, len(calls))
			}
		} else if err == nil || !strings.Contains(err.Error(), want) || len(calls) != 1 {
			t.Errorf("%s: %v, want %q after %d calls", list, err, want, len(calls))
		}
	}
}
