package apps

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"homelab/internal/manifest"
)

func load(t *testing.T, content string) (*List, []string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "apps.yaml")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	list, problems := Load(file)
	var out []string
	for _, p := range problems {
		out = append(out, p.String())
	}
	return list, out
}

const full = `domain: example.test
secrets_projects:
  core: { id: 00000000-0000-0000-0000-000000000001 }
  shared: { id: 00000000-0000-0000-0000-000000000002, prefixed: true }
gateway: { project: home-gateway, service: caddy, port: 8443 }
apps:
  demo-app: { repo: someone/demo-app }
  demo-broker:
    repo: someone/demo-broker
    path: deploy/
    secrets_project: shared
    deploy: manual
    allow:
      lan_ports: [1883]
      host_paths: [/srv/media]
      devices: [/dev/net/tun]
      cap_add: [NET_ADMIN]
      gpu: true
      names: [shared-data]
      public: [demo-front]
      catalog: true
`

func TestFullList(t *testing.T) {
	got, problems := load(t, full)
	if problems != nil {
		t.Fatalf("problems: %v", problems)
	}
	core := SecretsProject{Name: "core", ID: "00000000-0000-0000-0000-000000000001"}
	shared := SecretsProject{Name: "shared", ID: "00000000-0000-0000-0000-000000000002", Prefixed: true}
	want := &List{Domain: "example.test", Gateway: &Gateway{Project: "home-gateway", Service: "caddy", Port: 8443}, SecretsProjects: map[string]SecretsProject{"core": core, "shared": shared}, Apps: map[string]App{
		"demo-app": {Repo: "someone/demo-app", Path: "."},
		"demo-broker": {
			Repo: "someone/demo-broker", Path: "deploy", SecretsProject: &shared, Manual: true,
			Allow: manifest.Allow{
				LANPorts: []int{1883}, HostPaths: []string{"/srv/media"}, Devices: []string{"/dev/net/tun"},
				CapAdd: []string{"NET_ADMIN"}, GPU: true, Names: []string{"shared-data"}, Public: []string{"demo-front"}, Catalog: true,
			},
		},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("list = %+v, want %+v", got, want)
	}
}

func TestProblems(t *testing.T) {
	const (
		never = "da acesso a maquina inteira e nunca pode ser liberado"
		port  = "precisa ser um numero de 1 a 65535"
		where = "precisa ser uma pasta dentro do repo, sem / no comeco e sem .."
	)
	cases := []struct {
		name, old, new string
		want           []string
	}{
		{"unknown field at the top", "domain:", "owner: x\ndomain:", []string{"owner: campo desconhecido"}},
		{"unknown field in an app", "deploy: manual", "deploy: manual\n    branch: x", []string{"apps.demo-broker.branch: campo desconhecido"}},
		{"unknown field in allow", "gpu: true", "gpu: true\n      root: true", []string{"apps.demo-broker.allow.root: campo desconhecido"}},
		{"no domain", "domain: example.test\n", "", []string{"domain: obrigatorio"}},
		{"domain that is an address", "example.test", "https://example.test", []string{"domain: precisa ser um dominio, como example.test"}},
		{"no repo", "{ repo: someone/demo-app }", "{}", []string{"apps.demo-app.repo: obrigatorio"}},
		{"repo that is an address", "someone/demo-app", "https://example.test/someone/demo-app", []string{"apps.demo-app.repo: precisa ser dono/nome"}},
		{"repo with no owner", "someone/demo-app", "demo-app", []string{"apps.demo-app.repo: precisa ser dono/nome"}},
		{"repo that is a folder", "someone/demo-app", "someone/..", []string{"apps.demo-app.repo: precisa ser dono/nome"}},
		{"app with nothing", "{ repo: someone/demo-app }", "", []string{"apps.demo-app: precisa ser um bloco de campos"}},
		{"absolute path", "deploy/", "/deploy", []string{"apps.demo-broker.path: " + where}},
		{"path that goes up", "deploy/", "a/../../b", []string{"apps.demo-broker.path: " + where}},
		{"key that is not a label", "demo-app:", "Demo_App:",
			[]string{"apps.Demo_App: a chave precisa ser um rotulo so: minusculas, numeros e hifen no meio, ate 63 caracteres, sem ponto"}},
		{"secrets project that is not there", "secrets_project: shared", "secrets_project: missing",
			[]string{"apps.demo-broker.secrets_project: missing nao esta em secrets_projects"}},
		{"secrets project with an id that is not one", "00000000-0000-0000-0000-000000000002", "shared",
			[]string{"secrets_projects.shared.id: precisa ser um UUID"}},
		{"secrets project with no id", "{ id: 00000000-0000-0000-0000-000000000001 }", "{}", []string{"secrets_projects.core: precisa de id ou de name, um so"}},
		{"secrets project with id and name", "core: { id: 00000000-0000-0000-0000-000000000001 }", "core: { id: 00000000-0000-0000-0000-000000000001, name: Core }", []string{"secrets_projects.core: precisa de id ou de name, um so"}},
		{"secrets project with an odd name", "core: { id: 00000000-0000-0000-0000-000000000001 }", "core: { name: [Core] }", []string{"secrets_projects.core.name: precisa ser um texto"}},
		{"secrets projects with one name", "core: { id: 00000000-0000-0000-0000-000000000001 }", "core: { name: One place }\n  other: { name: One place }", []string{"secrets_projects.other.name: repetido, ja esta em secrets_projects.core"}},
		{"unknown field in a secrets project", "prefixed: true }", "prefixed: true, token: x }", []string{"secrets_projects.shared.token: campo desconhecido"}},
		{"prefixed that is not a flag", "prefixed: true }", "prefixed: maybe }", []string{"secrets_projects.shared.prefixed: precisa ser true ou false"}},
		{"one project under two names", "00000000-0000-0000-0000-000000000002", "00000000-0000-0000-0000-000000000001",
			[]string{"secrets_projects.shared.id: repetido, ja esta em secrets_projects.core"}},
		{"two apps in a project of one", "{ repo: someone/demo-app }", "{ repo: someone/demo-app, secrets_project: core }\n  demo-other: { repo: someone/demo-other, secrets_project: core }",
			[]string{"apps.demo-other.secrets_project: core ja e do app demo-app. Um projeto de varios apps precisa de prefixed: true"}},
		{"key that would share names", "demo-broker:", "demo--broker:",
			[]string{"apps.demo--broker.secrets_project: a chave do app nao pode ter -- num projeto com prefixed, porque o nome dos segredos seria igual ao de outro app"}},
		{"other deploy", "deploy: manual", "deploy: never", []string{"apps.demo-broker.deploy: precisa ser auto ou manual"}},
		{"ports out of range", "[1883]", "[0, 1, 65535, 65536, '80']",
			[]string{"apps.demo-broker.allow.lan_ports[0]: " + port, "apps.demo-broker.allow.lan_ports[3]: " + port, "apps.demo-broker.allow.lan_ports[4]: " + port}},
		{"relative host path", "[/srv/media]", "[srv/media]", []string{"apps.demo-broker.allow.host_paths[0]: precisa ser um caminho absoluto"}},
		{"relative device", "[/dev/net/tun]", "[net/tun]", []string{"apps.demo-broker.allow.devices[0]: precisa ser um caminho absoluto"}},
		{"protected host paths", "[/srv/media]", "[/, /var/run/docker.sock, /var/lib, /var/lib/homelab/x, /srv/../run]",
			[]string{"apps.demo-broker.allow.host_paths[0]: " + never, "apps.demo-broker.allow.host_paths[1]: " + never,
				"apps.demo-broker.allow.host_paths[2]: " + never, "apps.demo-broker.allow.host_paths[3]: " + never,
				"apps.demo-broker.allow.host_paths[4]: " + never}},
		{"catalog that is not a flag", "catalog: true", "catalog: 1", []string{"apps.demo-broker.allow.catalog: precisa ser true ou false"}},
		{"gpu that is not a flag", "gpu: true", "gpu: all", []string{"apps.demo-broker.allow.gpu: precisa ser true ou false"}},
		{"list that is not one", "[NET_ADMIN]", "NET_ADMIN", []string{"apps.demo-broker.allow.cap_add: precisa ser uma lista"}},
		{"public with a dot", "[demo-front]", "[demo.example.test]",
			[]string{"apps.demo-broker.allow.public[0]: precisa ser um rotulo so: minusculas, numeros e hifen no meio, ate 63 caracteres, sem ponto"}},
		{"two documents", "domain:", "---\nx: 1\n---\ndomain:", []string{"apps: o arquivo precisa ter um documento so", "x: campo desconhecido", "domain: obrigatorio", "apps: obrigatorio"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(full, c.old) {
				t.Fatalf("the list has no %q", c.old)
			}
			if _, got := load(t, strings.Replace(full, c.old, c.new, 1)); !slices.Equal(got, c.want) {
				t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

func TestUnreadableList(t *testing.T) {
	if _, problems := Load(filepath.Join(t.TempDir(), "missing.yaml")); len(problems) != 1 {
		t.Errorf("missing file: %v", problems)
	}
	for _, content := range []string{"", "apps: [", "a: 1\na: 2", "- x"} {
		if _, got := load(t, content); len(got) != 1 {
			t.Errorf("%q: %v", content, got)
		}
	}
}

func TestSecretName(t *testing.T) {
	if got := (SecretsProject{}).SecretName("demo-app", "API_TOKEN"); got != "API_TOKEN" {
		t.Errorf("alone = %q", got)
	}
	if got := (SecretsProject{Prefixed: true}).SecretName("demo-broker", "API_TOKEN"); got != "DEMO_BROKER__API_TOKEN" {
		t.Errorf("prefixed = %q", got)
	}
}

func TestGatewayProblems(t *testing.T) {
	const name = "precisa ser o nome que o Compose usa: letras, numeros, ponto, hifen e _"
	for gateway, want := range map[string][]string{
		"x":  {"gateway: precisa ser um bloco de campos"},
		"{}": {"gateway.project: obrigatorio", "gateway.service: obrigatorio", "gateway.port: obrigatorio"},
		"{ project: a b, service: 'c=d', port: 0, host: x }": {"gateway.host: campo desconhecido", "gateway.project: " + name, "gateway.service: " + name, "gateway.port: precisa ser um numero de 1 a 65535"},
		"{ project: a, service: c, port: '8443' }":           {"gateway.port: precisa ser um numero de 1 a 65535"},
		"{ project: a, service: c, port: 65536 }":            {"gateway.port: precisa ser um numero de 1 a 65535"},
	} {
		if _, got := load(t, "domain: example.test\ngateway: "+gateway+"\napps: {}\n"); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", gateway, got, want)
		}
	}
	if list, got := load(t, "domain: example.test\napps: {}\n"); got != nil || list.Gateway != nil {
		t.Errorf("without one: %+v, %q", list.Gateway, got)
	}
}
