package manifest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const example = `name: demo-app

x-homelab:
  version: 1
  title: Demo
  about: What it does, in one line.
  web: { service: app, port: 8080, host: demo }
  secrets: [DEMO_TOKEN]
  optional_secrets: [DEMO_EXTRA_TOKEN]
  config: [DEMO_MODE]
  optional_config: [DEMO_LOCALE]
  snapshot: [data]
  checks: [https://demo.example.test/health]
  front: { host: demo-front, target: web, back_paths: [/api/*, /ws] }

services:
  app:
    build: .
    environment:
      DEMO_TOKEN: ${DEMO_TOKEN:-}
      DEMO_MODE: ${DEMO_MODE:?}
      DEMO_LOCALE: ${DEMO_LOCALE:-}
      DEMO_EXTRA_TOKEN: ${DEMO_EXTRA_TOKEN:-}
      LOG_LEVEL: ${LOG_LEVEL:-info}
    volumes: [data:/data]
    ports: ["127.0.0.1:18080:8080"]
    healthcheck: { test: ["CMD", "true"] }

volumes:
  data:
`

const threeServices = `name: demo-stack

x-homelab:
  version: 1
  title: Demo stack
  web: { service: app, socket: app.sock, host: demo }
  secrets: [TUNNEL_TOKEN]
  config: [BROKER_URL]

services:
  broker:
    image: registry.example.test/broker:1
    healthcheck: { test: "true" }
  app:
    build: .
    environment: ["BROKER_URL=${BROKER_URL}", "HOST_ID=${HOMELAB_HOST_ID}"]
    depends_on: [broker]
    healthcheck: { test: ["CMD-SHELL", "true"] }
  tunnel:
    image: registry.example.test/tunnel:1
    profiles: [tunnel]
    environment:
      TOKEN: ${TUNNEL_TOKEN}
`

// requireCompose skips at home without the Docker CLI, and fails on CI.
func requireCompose(t *testing.T) {
	t.Helper()
	if err := exec.Command("docker", "compose", "version").Run(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("docker compose is required on CI: %v", err)
		}
		t.Skipf("docker compose not available: %v", err)
	}
}

func appDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func load(t *testing.T, compose string) (*Manifest, []string) {
	t.Helper()
	requireCompose(t)
	m, problems, _ := Load(context.Background(), appDir(t, map[string]string{"compose.yaml": compose}), nil)
	return m, lines(problems)
}

func lines(problems []Problem) []string {
	var out []string
	for _, p := range problems {
		out = append(out, p.String())
	}
	return out
}

// edit replaces old with new in the example, failing if old is not there, so a
// case can never silently test the untouched file.
func edit(t *testing.T, pairs ...string) string {
	t.Helper()
	s := example
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(s, pairs[i]) {
			t.Fatalf("the example has no %q", pairs[i])
		}
		s = strings.Replace(s, pairs[i], pairs[i+1], 1)
	}
	return s
}

func TestExamplePasses(t *testing.T) {
	m, problems := load(t, example)
	if len(problems) > 0 {
		t.Fatalf("problems:\n%s", strings.Join(problems, "\n"))
	}
	want := &Manifest{
		Name:            "demo-app",
		Version:         1,
		Title:           "Demo",
		About:           "What it does, in one line.",
		Web:             &Web{Service: "app", Host: "demo", Port: 8080},
		Secrets:         []string{"DEMO_TOKEN"},
		OptionalSecrets: []string{"DEMO_EXTRA_TOKEN"},
		Config:          []string{"DEMO_MODE"},
		OptionalConfig:  []string{"DEMO_LOCALE"},
		Snapshot:        []string{"data"},
		Checks:          []string{"https://demo.example.test/health"},
		Front:           &Front{Host: "demo-front", Target: "web", BackPaths: []string{"/api/*", "/ws"}},
	}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("manifest = %+v, want %+v", m, want)
	}
}

func TestThreeServicesPass(t *testing.T) {
	m, problems := load(t, threeServices)
	if len(problems) > 0 {
		t.Fatalf("problems:\n%s", strings.Join(problems, "\n"))
	}
	if m.Web.Socket != "app.sock" || m.Web.Port != 0 {
		t.Errorf("web = %+v", m.Web)
	}
}

func TestComposeYmlIsAccepted(t *testing.T) {
	requireCompose(t)
	_, problems, _ := Load(context.Background(), appDir(t, map[string]string{"compose.yml": example}), nil)
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
}

func TestProblems(t *testing.T) {
	const (
		web    = "web: { service: app, port: 8080, host: demo }"
		health = `healthcheck: { test: ["CMD", "true"] }`
		label  = "precisa ser um rotulo so: minusculas, numeros e hifen no meio, ate 63 caracteres, sem ponto"
		port   = "web.port: precisa ser um numero de 1 a 65535"

		unpublished = `web.port: o service "app" precisa publicar a porta 8080 em 127.0.0.1, com numero fixo, como 127.0.0.1:8080:8080`
	)
	unlisted := func(name string) string {
		return `variaveis: "` + name + `" e usada sem valor padrao e nao esta em secrets, optional_secrets, config nem optional_config`
	}

	cases := []struct {
		name  string
		edits []string // old, new
		want  []string
	}{
		{"no name", []string{"name: demo-app\n", ""},
			[]string{"name: falta o `name:` no topo do compose"}},
		{"no block", []string{"x-homelab:", "x-other:"},
			[]string{"x-homelab: falta o bloco", unlisted("DEMO_EXTRA_TOKEN"), unlisted("DEMO_LOCALE"), unlisted("DEMO_MODE"), unlisted("DEMO_TOKEN")}},
		{"unknown field", []string{"title: Demo", "title: Demo\n  colour: red"},
			[]string{"colour: campo desconhecido"}},
		{"unknown field in web", []string{"host: demo }", "host: demo, tls: true }"},
			[]string{"web.tls: campo desconhecido"}},
		{"unknown field in front", []string{"target: web,", "target: web, cache: 1,"},
			[]string{"front.cache: campo desconhecido"}},
		{"no version", []string{"  version: 1\n", ""},
			[]string{"version: obrigatorio"}},
		{"wrong version", []string{"version: 1", `version: "1"`},
			[]string{"version: precisa ser o numero 1"}},
		{"no title", []string{"  title: Demo\n", ""},
			[]string{"title: obrigatorio"}},
		{"no web service", []string{"service: app, ", ""},
			[]string{"web.service: obrigatorio"}},
		{"unknown web service", []string{"service: app", "service: api"},
			[]string{`web.service: o service "api" nao existe no compose`}},
		{"no healthcheck", []string{"    " + health + "\n", ""},
			[]string{`web.service: o service "app" nao tem healthcheck`}},
		{"disabled healthcheck", []string{health, `healthcheck: { disable: true, test: ["CMD", "true"] }`},
			[]string{`web.service: o service "app" nao tem healthcheck`}},
		{"NONE healthcheck", []string{health, `healthcheck: { test: ["NONE"] }`},
			[]string{`web.service: o service "app" nao tem healthcheck`}},
		{"port and socket", []string{"port: 8080", "port: 8080, socket: app.sock"},
			[]string{"web: use `port` ou `socket`, nao os dois"}},
		{"no port nor socket", []string{"port: 8080, ", ""},
			[]string{"web: falta `port` ou `socket`"}},
		{"port zero", []string{"port: 8080", "port: 0"}, []string{port}},
		{"port too high", []string{"port: 8080", "port: 65536"}, []string{port}},
		{"port as text", []string{"port: 8080", `port: "8080"`}, []string{port}},
		{"socket with a path", []string{"port: 8080", "socket: run/app.sock"},
			[]string{"web.socket: precisa ser um nome de arquivo, sem caminho"}},
		{"port that is not published", []string{"    ports: [\"127.0.0.1:18080:8080\"]\n", ""}, []string{unpublished}},
		{"another port published", []string{":18080:8080", ":18080:80"}, []string{unpublished}},
		{"port published in udp", []string{":18080:8080", ":18080:8080/udp"}, []string{unpublished}},
		{"port published in the IPv6 loopback", []string{"127.0.0.1:", "[::1]:"}, []string{unpublished}},
		{"port published by another service", []string{"    ports: [\"127.0.0.1:18080:8080\"]\n", "", "\nvolumes:\n", "  job:\n    image: x\n    ports: [\"127.0.0.1:18080:8080\"]\n\nvolumes:\n"}, []string{unpublished}},
		{"port published twice, once well", []string{"[\"127.0.0.1:18080:8080\"]", "[\"127.0.0.1:18081:81\", \"127.0.0.1:18080:8080\"]"}, nil},
		{"random port", []string{"127.0.0.1:18080:8080", "127.0.0.1::8080"},
			[]string{"services.app.ports: a porta 8080 do container precisa de uma porta fixa no host, porque a sorteada nunca e liberada", unpublished}},
		{"its own address", []string{"info}", "info}\n      HOSTS: ${HOMELAB_WEB_HOST}\n      MORE: ${HOMELAB_WEB_HOST:-}"}, nil},
		{"its own address in a list", []string{"optional_config: [DEMO_LOCALE]", "optional_config: [DEMO_LOCALE, HOMELAB_WEB_HOST]", "info}", "info}\n      HOSTS: ${HOMELAB_WEB_HOST}"},
			[]string{`optional_config: "HOMELAB_WEB_HOST" e reservado, porque muda o proprio docker compose ou e do homelab`}},
		{"no web host", []string{", host: demo }", " }"},
			[]string{"web.host: obrigatorio"}},
		{"web host with a dot", []string{"host: demo }", "host: demo.example.test }"},
			[]string{"web.host: " + label}},
		{"web host in upper case", []string{"host: demo }", "host: Demo }"},
			[]string{"web.host: " + label}},
		{"front host ending in a hyphen", []string{"host: demo-front", "host: demo-"},
			[]string{"front.host: " + label}},
		{"front host too long", []string{"host: demo-front", "host: " + strings.Repeat("a", 64)},
			[]string{"front.host: " + label}},
		{"no front target", []string{"target: web, ", ""},
			[]string{"front.target: obrigatorio"}},
		{"back path without slash", []string{"/ws]", "ws]"},
			[]string{"front.back_paths[1]: precisa comecar com /"}},
		{"unknown volume", []string{"snapshot: [data]", "snapshot: [data, cache]"},
			[]string{`snapshot: o volume "cache" nao existe no compose`}},
		{"repeated volume", []string{"snapshot: [data]", "snapshot: [data, data]"},
			[]string{`snapshot: "data" repetido`}},
		{"repeated in one list", []string{"secrets: [DEMO_TOKEN]", "secrets: [DEMO_TOKEN, DEMO_TOKEN]"},
			[]string{`secrets: "DEMO_TOKEN" repetido, ja esta em secrets`}},
		{"repeated across lists", []string{"config: [DEMO_MODE]", "config: [DEMO_MODE, DEMO_TOKEN]"},
			[]string{`config: "DEMO_TOKEN" repetido, ja esta em secrets`}},
		{"unlisted plain reference", []string{"info}", "info}\n      OTHER: ${OTHER}"}, []string{unlisted("OTHER")}},
		{"unlisted with empty default", []string{"info}", "info}\n      OTHER: ${OTHER:-}"}, []string{unlisted("OTHER")}},
		{"unlisted required", []string{"info}", "info}\n      OTHER: ${OTHER:?}"}, []string{unlisted("OTHER")}},
		{"unlisted, required in one use and defaulted in another", []string{"info}", "info}\n      A: ${OTHER:?}\n      B: ${OTHER:-b}"}, []string{unlisted("OTHER")}},
		{"unlisted, plain in one use and defaulted in another", []string{"info}", "info}\n      A: ${OTHER}\n      B: ${OTHER:-b}"}, []string{unlisted("OTHER")}},
		{"defaulted in every use", []string{"info}", "info}\n      A: ${OTHER:-a}\n      B: ${OTHER:-b} $${OTHER}"}, nil},
		{"unlisted pass-through in a map", []string{"info}", "info}\n      OTHER:"}, []string{unlisted("OTHER")}},
		{"unlisted in a service with profiles", []string{"\nvolumes:\n", "  job:\n    image: x\n    profiles: [jobs]\n    command: ${OTHER}\n\nvolumes:\n"},
			[]string{unlisted("OTHER")}},
		{"listed but unused", []string{"config: [DEMO_MODE]", "config: [DEMO_MODE, DEMO_GONE]"},
			[]string{`config: "DEMO_GONE" esta na lista, mas o compose nao usa`}},
		{"a value in a list", []string{"secrets: [DEMO_TOKEN]", "secrets: [DEMO_TOKEN, DEMO_KEY=hunter2]"},
			[]string{"secrets[1]: nao e um nome de variavel (o arquivo traz so o nome, nunca o valor)"}},
		{"list that is not a list", []string{"snapshot: [data]", "snapshot: data"},
			[]string{"snapshot: precisa ser uma lista"}},
		{"http check", []string{"https://demo", "http://demo"},
			[]string{"checks[0]: precisa ser um endereco https://"}},
		{"check with a password", []string{"https://demo", "https://someone:hunter2@demo"},
			[]string{"checks[0]: nao pode ter usuario nem senha, porque o endereco aparece na saida"}},
		{"check with a user", []string{"https://demo", "https://someone@demo"},
			[]string{"checks[0]: nao pode ter usuario nem senha, porque o endereco aparece na saida"}},
		{"web that is not a block", []string{web, "web: app"},
			[]string{"web: precisa ser um bloco de campos"}},
		{"everything at once", []string{"name: demo-app\n", "", "  title: Demo\n", "", "port: 8080", "port: 0", "snapshot: [data]", "snapshot: [cache]"},
			[]string{"name: falta o `name:` no topo do compose", "title: obrigatorio", port, `snapshot: o volume "cache" nao existe no compose`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, got := load(t, edit(t, c.edits...))
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

func TestPassThroughCountsAsUse(t *testing.T) {
	_, problems := load(t, edit(t,
		"environment:\n      DEMO_TOKEN: ${DEMO_TOKEN:-}\n", "environment:\n      DEMO_TOKEN:\n"))
	if len(problems) > 0 {
		t.Errorf("map form: %v", problems)
	}

	_, problems = load(t, `name: demo-app
x-homelab: { version: 1, title: Demo, secrets: [LISTED, FROM_ENV] }
services:
  app:
    image: x
    environment: [LISTED, FIXED=1]
    secrets: [key]
secrets:
  key: { environment: FROM_ENV }
`)
	if len(problems) > 0 {
		t.Errorf("list form and top-level secret: %v", problems)
	}
}

func TestNoComposeFile(t *testing.T) {
	want := []string{"compose: a pasta nao tem compose.yaml nem compose.yml"}
	for _, dir := range []string{t.TempDir(), filepath.Join(t.TempDir(), "missing")} {
		if _, problems, _ := Load(context.Background(), dir, nil); !reflect.DeepEqual(lines(problems), want) {
			t.Errorf("problems = %v, want %v", problems, want)
		}
	}
}

func TestComposeRefused(t *testing.T) {
	_, got := load(t, edit(t, "name: demo-app\n", "", "    build: .\n", "    build: .\n    bogus: 1\n"))
	if len(got) != 2 || got[0] != "name: falta o `name:` no topo do compose" {
		t.Fatalf("problems = %q", got)
	}
	// Docker's own message, on one line.
	if !strings.HasPrefix(got[1], "compose: ") || !strings.Contains(got[1], "bogus") || strings.Contains(got[1], "\n") {
		t.Errorf("problem = %q", got[1])
	}
}

func TestEnvironmentDoesNotChangeTheResult(t *testing.T) {
	requireCompose(t)
	t.Setenv("COMPOSE_PROJECT_NAME", "from-env")
	t.Setenv("COMPOSE_FILE", "elsewhere.yaml")
	t.Setenv("COMPOSE_PROFILES", "nothing")

	dir := appDir(t, map[string]string{
		"compose.yaml": threeServices,
		".env":         "COMPOSE_PROJECT_NAME=from-file\nCOMPOSE_FILE=elsewhere.yaml\nCOMPOSE_PROFILES=nothing\n",
	})
	m, problems, _ := Load(context.Background(), dir, nil)
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if m.Name != "demo-stack" {
		t.Errorf("name = %q", m.Name)
	}
}

func TestValuesAreNeverReported(t *testing.T) {
	requireCompose(t)
	t.Setenv("DEMO_TOKEN", "value-from-env")
	t.Setenv("OTHER", "value-from-env")

	dotenv := "DEMO_MODE=value-from-file\nOTHER=value-from-file\n"
	for name, compose := range map[string]string{
		"problems of ours": edit(t, "info}", "info}\n      OTHER: ${OTHER}\n      PASS:"),
		"refused by Docker": edit(t, "    build: .\n",
			"    build: .\n    bogus: ${OTHER}\n"),
		"unreadable include": edit(t, "name: demo-app\n", "name: demo-app\ninclude: [\"${OTHER}.yaml\"]\n"),
	} {
		dir := appDir(t, map[string]string{"compose.yaml": compose, ".env": dotenv})
		_, problems, _ := Load(context.Background(), dir, nil)
		if len(problems) == 0 {
			t.Errorf("%s: no problem", name)
		}
		for _, p := range problems {
			if strings.Contains(p.String(), "value-from") {
				t.Errorf("%s: a value was reported: %s", name, p)
			}
		}
	}
}

func TestOrderIsStable(t *testing.T) {
	compose := edit(t,
		"title: Demo", "title: Demo\n  zz: 1\n  aa: 1",
		"info}", "info}\n      ZZ: ${ZZ}\n      AA: ${AA}")
	_, first := load(t, compose)
	for range 5 {
		if _, again := load(t, compose); !reflect.DeepEqual(first, again) {
			t.Fatalf("order changed:\n%v\n%v", first, again)
		}
	}
}
