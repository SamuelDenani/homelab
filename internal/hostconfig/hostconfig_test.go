package hostconfig

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab/internal/tool"
	"homelab/internal/tooltest"
)

func TestMain(m *testing.M) {
	tooltest.Main()
	os.Exit(m.Run())
}

func source(t *testing.T) (GitHub, *tooltest.Fake) {
	t.Helper()
	fake := tooltest.New(t, "gh")
	for _, name := range tool.GitHubLogin {
		t.Setenv(name, "of-"+name)
	}
	t.Setenv("PATH", fake.Dir)
	t.Setenv("GH_HOST", "elsewhere.example.test")
	t.Setenv("OTHER", "x")
	return FromEnvironment(), fake
}

func TestCall(t *testing.T) {
	g, fake := source(t)
	if g.Timeout != 20*time.Second {
		t.Errorf("timeout = %s", g.Timeout)
	}
	if _, err := g.Fetch(context.Background(), "someone/demo-app", []string{"MODE"}); err != nil {
		t.Fatal(err)
	}
	calls := fake.Calls()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	if want := []string{"api", "--paginate", "repos/someone/demo-app/environments/homelab/variables?per_page=30", "--jq", ".variables[] | {name, value}"}; !slices.Equal(calls[0].Args, want) {
		t.Errorf("args = %q, want %q", calls[0].Args, want)
	}
	want := []string{"GH_PROMPT_DISABLED=1", "HOME=of-HOME", "PATH=" + fake.Dir, "XDG_CONFIG_HOME=of-XDG_CONFIG_HOME", "GH_CONFIG_DIR=of-GH_CONFIG_DIR",
		"GH_TOKEN=of-GH_TOKEN", "GITHUB_TOKEN=of-GITHUB_TOKEN", "DBUS_SESSION_BUS_ADDRESS=of-DBUS_SESSION_BUS_ADDRESS"}
	if !slices.Equal(calls[0].Env, want) {
		t.Errorf("env = %q, want %q", calls[0].Env, want)
	}
}

func TestOnlyWhatWasAskedFor(t *testing.T) {
	g, fake := source(t)
	all := map[string]string{"MODE": "a \"b\"\nc", "lower": "kept in capitals"}
	for i := range 40 {
		all[fmt.Sprintf("A_%02d", i)] = "x"
	}
	fake.HasVariables(all)
	got, err := g.Fetch(context.Background(), "someone/demo-app", []string{"A_39", "MODE", "lower", "MISSING"})
	if want := map[string]string{"A_39": "x", "MODE": all["MODE"], "lower": all["lower"]}; err != nil || !maps.Equal(got, want) {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestRefusals(t *testing.T) {
	answer := func(a tooltest.Answer) func(*GitHub, *tooltest.Fake) {
		return func(_ *GitHub, f *tooltest.Fake) { f.Answers(a) }
	}
	for name, c := range map[string]struct {
		change func(*GitHub, *tooltest.Fake)
		want   string
	}{
		"no gh":    {func(g *GitHub, _ *tooltest.Fake) { g.Path = "/nonexistent" }, "o gh nao esta instalado"},
		"no login": {answer(tooltest.Answer{Stderr: "To get started with GitHub CLI,\nplease run:  gh auth login\n", Exit: 4}), "o gh nao leu a configuracao de someone/demo-app: To get started with GitHub CLI, please run: gh auth login"},
		"no right": {answer(tooltest.Answer{Stderr: "gh: Forbidden (HTTP 403)\n", Exit: 1}), "Forbidden"},
		"slow": {func(g *GitHub, f *tooltest.Fake) {
			g.Timeout = 200 * time.Millisecond
			f.Answers(tooltest.Answer{Delay: time.Minute})
		}, "o gh nao respondeu em 200ms"},
		"text":        {answer(tooltest.Answer{Stdout: "words"}), "nao e uma lista de variaveis"},
		"no value":    {answer(tooltest.Answer{Stdout: `{"name":"MODE"}`}), "nao e uma lista de variaveis"},
		"a list":      {answer(tooltest.Answer{Stdout: `[{"name":"MODE","value":"a"}]`}), "nao e uma lista de variaveis"},
		"cut halfway": {answer(tooltest.Answer{Stdout: `{"name":"MODE","value":"a"}` + "\n" + `{"name":`}), "nao e uma lista de variaveis"},
	} {
		t.Run(name, func(t *testing.T) {
			g, fake := source(t)
			c.change(&g, fake)
			got, err := g.Fetch(context.Background(), "someone/demo-app", []string{"MODE"})
			if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrNoEnvironment) || got != nil {
				t.Errorf("got %q, %v, want %q", got, err, c.want)
			}
		})
	}
	g, fake := source(t)
	fake.NoEnvironment()
	if _, err := g.Fetch(context.Background(), "someone/demo-app", []string{"MODE"}); !errors.Is(err, ErrNoEnvironment) {
		t.Errorf("no environment: %v", err)
	}
}
