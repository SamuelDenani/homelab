package manifest

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// app builds a compose file with one service that has the given lines, plus
// anything else at the top level.
func app(service, top string) string {
	return `name: demo-app
x-homelab: { version: 1, title: Demo, config: [LISTED], optional_config: [EXTRA] }
services:
  app:
    environment: ["LISTED=${LISTED}", "EXTRA=${EXTRA:-}"]
    ` + strings.ReplaceAll(strings.TrimSpace(service), "\n", "\n    ") + "\n" + top
}

const image = "image: registry.example.test/app:1\n"

// repo writes the files in a folder that is the root of a repo.
func repo(t *testing.T, files map[string]string) string {
	t.Helper()
	// Not t.TempDir: its path has the name of the test, commas included.
	root, err := os.MkdirTemp("", "repo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func check(t *testing.T, dir string, allow *Allow) (problems, needs []string) {
	t.Helper()
	requireCompose(t)
	var entry *Entry
	if allow != nil {
		entry = &Entry{Key: "demo-app", Allow: *allow, SecretsProject: true}
	}
	_, found, asked := Load(context.Background(), dir, entry)
	for _, n := range asked {
		needs = append(needs, n.String())
	}
	return lines(found), needs
}

func expect(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// everything grants all there is to grant, to show that some things never are.
var everything = Allow{
	LANPorts:  []int{53, 80, 1883, 8080},
	HostPaths: []string{"/", "/run", "/etc", "/var/lib/docker", "/var/run/docker.sock", "/srv/media"},
	Devices:   []string{"/dev/net/tun"},
	CapAdd:    []string{"ALL", "NET_ADMIN"},
	GPU:       true,
	Names:     []string{"host", "shared-data"},
	Public:    []string{"demo-front"},
}

func TestRefusedWhateverTheListSays(t *testing.T) {
	const (
		outside  = " fica fora do repo"
		machine  = " da acesso a maquina inteira e nunca e liberado"
		notTaken = "campo nao aceito"
		label    = "nao pode ter nada que comece com homelab. ou com.docker."
		built    = "homelab/ e o nome das imagens construidas na maquina"
		external = "nada de fora do compose e aceito"
		address  = "precisa ser uma pasta do repo, e nao um endereco"
	)
	random := func(port string) string {
		return "services.app.ports: a porta " + port + " do container precisa de uma porta fixa no host, porque a sorteada nunca e liberada"
	}

	cases := []struct {
		name, service, top string
		want               []string
	}{
		// Closed list of fields.
		{"privileged", image + "privileged: true", "", []string{"services.app.privileged: " + notTaken}},
		{"field turned off is refused too", image + "privileged: false", "", []string{"services.app.privileged: " + notTaken}},
		{"namespaces of the host", image + "pid: host\nipc: host\nuts: host\nuserns_mode: host\ncgroup: host", "",
			[]string{"services.app.cgroup: " + notTaken, "services.app.ipc: " + notTaken, "services.app.pid: " + notTaken,
				"services.app.userns_mode: " + notTaken, "services.app.uts: " + notTaken}},
		{"docker api socket", image + "use_api_socket: true", "", []string{"services.app.use_api_socket: " + notTaken}},
		{"hook", image + "post_start: [{ command: id, privileged: true }]", "", []string{"services.app.post_start: " + notTaken}},
		{"runtime", image + "runtime: other", "", []string{"services.app.runtime: " + notTaken}},
		{"sysctls", image + "sysctls: { net.core.somaxconn: 1 }", "", []string{"services.app.sysctls: " + notTaken}},
		{"label_file, which is not opened", image + "label_file: /etc/passwd", "", []string{"services.app.label_file: " + notTaken}},
		{"field that comes from an anchor", image + "x-shared: &shared { privileged: true }\nlabels: { a: b }", "  other: { <<: *shared, image: x }",
			[]string{"services.other.privileged: " + notTaken}},
		{"build on the host network", "build: { context: ., network: host, privileged: true, ssh: [default] }", "",
			[]string{"services.app.build.network: " + notTaken, "services.app.build.privileged: " + notTaken, "services.app.build.ssh: " + notTaken}},
		{"unknown top-level block", image, "models: { m: { model: x } }", []string{"models: " + notTaken}},
		{"volume that is a bind in disguise", image + "volumes: [data:/data]",
			"volumes: { data: { driver_opts: { type: none, o: bind, device: / } } }", []string{"volumes.data.driver_opts: " + notTaken}},
		{"the same volume, used by nobody", image, "volumes: { data: { driver_opts: { type: none, o: bind, device: / } } }",
			[]string{"volumes.data.driver_opts: " + notTaken}},
		{"network options", image + "networks: [lan]", "networks: { lan: { attachable: true } }", []string{"networks.lan.attachable: " + notTaken}},
		{"secret driver", image + "secrets: [key]", "secrets: { key: { file: ./key, driver: other } }", []string{"secrets.key.driver: " + notTaken}},

		// Ports.
		{"random port", image + `ports: ["8080"]`, "", []string{random("8080")}},
		{"random port on loopback", image + `ports: ["127.0.0.1::8080"]`, "", []string{random("8080")}},
		{"port zero", image + "ports: [{ target: 8080, published: 0, host_ip: 127.0.0.1 }]", "", []string{random("8080")}},
		{"random port from a range", image + `ports: ["127.0.0.1:8000-8010:80"]`, "", []string{random("80")}},

		// Mounts.
		{"folder of the repo, writable", image + "volumes: [./data:/data]", "",
			[]string{"services.app.volumes: DIR/data fica dentro do repo, entao so com :ro"}},
		{"host folder, writable", image + "volumes: [/srv/media:/media]", "",
			[]string{"services.app.volumes: /srv/media fica fora do repo, entao so com :ro e com allow.host_paths"}},
		{"docker socket", image + "volumes: [/var/run/docker.sock:/docker.sock:ro]", "", []string{"services.app.volumes: /var/run/docker.sock" + machine}},
		{"root of the host", image + "volumes: [/:/host:ro]", "", []string{"services.app.volumes: /" + machine}},
		{"folder that holds the socket", image + "volumes: [/run:/host:ro]", "", []string{"services.app.volumes: /run" + machine}},
		{"inside the docker folder", image + "volumes: [/var/lib/docker/volumes:/v:ro]", "", []string{"services.app.volumes: /var/lib/docker/volumes" + machine}},
		{"homelab folder", image + "volumes: [/var/lib/homelab:/v:ro]", "", []string{"services.app.volumes: /var/lib/homelab" + machine}},
		{"credentials", image + "volumes: [/run/credentials/x:/v:ro]", "", []string{"services.app.volumes: /run/credentials/x" + machine}},
		{"dots in the path", image + "volumes: [/srv/../run:/v:ro]", "", []string{"services.app.volumes: /run" + machine}},
		{"writable below a read-only mount", image + "volumes: [{ type: bind, source: ./data, target: /d, read_only: true, bind: { recursive: writable } }]", "",
			[]string{"services.app.volumes: a opcao bind.recursive, em DIR/data, nao e aceita"}},
		{"mount of an image", image + "volumes: [{ type: image, source: other, target: /o }]", "",
			[]string{"services.app.volumes: o tipo image, em /o, nao e aceito"}},

		// The rest of the service.
		{"every capability", image + "cap_add: [all]", "", []string{"services.app.cap_add: ALL nunca e liberado"}},
		{"device that is not a path", image + "devices: [example.test/kind=x]", "",
			[]string{`services.app.devices: "example.test/kind=x" nao e um caminho de dispositivo do host`}},
		{"device through deploy", image + "deploy: { resources: { reservations: { devices: [{ capabilities: [tpu] }] } } }", "",
			[]string{"services.app.deploy.resources.reservations.devices: so aceita gpu"}},
		{"device through gpus", image + "gpus: [{ driver: cdi, capabilities: [gpu], device_ids: [example.test/kind=x] }]", "",
			[]string{"services.app.gpus: so aceita gpu"}},
		{"host network", image + "network_mode: host", "", []string{"services.app.network_mode: so pode ser none, bridge ou service:<service do compose>"}},
		{"network of another container", image + "network_mode: container:other", "",
			[]string{"services.app.network_mode: so pode ser none, bridge ou service:<service do compose>"}},
		{"seccomp off", image + "security_opt: [seccomp:unconfined]", "", []string{"services.app.security_opt: so pode ser no-new-privileges:true"}},
		{"new privileges on", image + "security_opt: [no-new-privileges:false]", "", []string{"services.app.security_opt: so pode ser no-new-privileges:true"}},
		{"remote logs", image + "logging: { driver: syslog }", "", []string{"services.app.logging.driver: so pode ser json-file, local ou none"}},
		{"homelab label", image + "labels: { homelab.auth: none }", "", []string{"services.app.labels: " + label}},
		{"compose label in a list", image + "labels: [com.docker.compose.project=other]", "", []string{"services.app.labels: " + label}},
		{"label on a volume", image + "volumes: [data:/data]", "volumes: { data: { labels: { com.docker.x: y } } }", []string{"volumes.data.labels: " + label}},
		{"label on an unused network", image, "networks: { lan: { labels: [homelab.x=y] } }", []string{"networks.lan.labels: " + label}},
		{"image built here", "image: homelab/other", "", []string{"services.app.image: " + built}},
		{"image built here, long name", "image: docker.io/homelab/other", "", []string{"services.app.image: " + built}},

		// Names and things from outside.
		{"host network by name", image + "networks: [lan]", "networks: { lan: { name: host } }", []string{"networks.lan.name: a rede host nunca e liberada"}},
		{"other network driver", image + "networks: [lan]", "networks: { lan: { driver: macvlan } }", []string{"networks.lan.driver: so pode ser bridge"}},
		{"network addresses", image + "networks: [lan]", "networks: { lan: { ipam: { config: [{ subnet: 192.0.2.0/24 }] } } }", []string{"networks.lan.ipam: precisa ficar vazio"}},
		{"external volume", image + "volumes: [data:/data]", "volumes: { data: { external: true, name: shared-data } }", []string{"volumes.data.external: " + external}},
		{"external network", image + "networks: [lan]", "networks: { lan: { external: true } }", []string{"networks.lan.external: " + external}},
		{"external secret", image + "secrets: [key]", "secrets: { key: { external: true } }", []string{"secrets.key.external: " + external}},
		{"external config, used by nobody", image, "configs: { conf: { external: true } }", []string{"configs.conf.external: " + external}},

		// Files.
		{"env_file outside", image + "env_file: [/etc/environment]", "", []string{"services.app.env_file: /etc/environment" + outside}},
		{"optional env_file outside", image + "env_file: [{ path: /etc/nothing, required: false }]", "", []string{"services.app.env_file: /etc/nothing" + outside}},
		{"secret outside", image + "secrets: [key]", "secrets: { key: { file: /etc/shadow } }", []string{"secrets.key.file: /etc/shadow" + outside}},
		{"config outside", image + "configs: [conf]", "configs: { conf: { file: /etc/shadow } }", []string{"configs.conf.file: /etc/shadow" + outside}},
		{"build outside", "build: { context: /srv }", "", []string{"services.app.build.context: /srv" + outside, "services.app.build.dockerfile: /srv/Dockerfile" + outside}},
		{"dockerfile outside", "build: { context: ., dockerfile: /etc/Dockerfile }", "", []string{"services.app.build.dockerfile: /etc/Dockerfile" + outside}},
		{"extra context outside", "build: { context: ., additional_contexts: { etc: /etc } }", "", []string{"services.app.build.additional_contexts: /etc" + outside}},
		{"extra context from an address", "build: { context: ., additional_contexts: { other: 'https://example.test/x.git' } }", "",
			[]string{"services.app.build.additional_contexts: other precisa ser uma pasta do repo, service: ou docker-image://"}},
		{"extra context from an image built here", "build: { context: ., additional_contexts: { other: 'docker-image://homelab/other' } }", "",
			[]string{"services.app.build.additional_contexts: " + built}},
		{"extra context from an image built here, long name", "build: { context: ., additional_contexts: { other: 'docker-image://docker.io/homelab/other:1' } }", "",
			[]string{"services.app.build.additional_contexts: " + built}},
		{"build from git", "build: https://example.test/x.git", "", []string{"services.app.build.context: " + address}},
		{"build from git over ssh", "build: git@example.test:x/y.git", "", []string{"services.app.build.context: " + address}},

		// Variables.
		{"variable of the machine", image + `working_dir: "${HOME:-/x}"`, "",
			[]string{`variaveis: "HOME" vem da maquina onde o comando roda, entao o compose nao pode usar`}},
		{"listed variable in a mount", image + `volumes: ["${LISTED}:/x:ro"]`, "",
			[]string{`services.app.volumes: usa "LISTED", que vem do cadastro: ` + freeFieldsText}},
		{"listed variable that swaps the folder", image + `volumes: ["${EXTRA:+./ok:}/etc:/x"]`, "",
			[]string{"services.app.volumes: DIR/ok fica dentro do repo, entao so com :ro",
				`services.app.volumes: usa "EXTRA", que vem do cadastro: ` + freeFieldsText}},
		{"listed variable inside another", image + `user: "${OTHER:-${LISTED}}"`, "",
			[]string{`services.app.user: usa "LISTED", que vem do cadastro: ` + freeFieldsText}},
		{"host id in a name", image + "volumes: [data:/data]", `volumes: { data: { name: "demo-app_${HOMELAB_HOST_ID}" } }`,
			[]string{`volumes.data.name: usa "HOMELAB_HOST_ID", que vem do cadastro: ` + freeFieldsText}},
		{"its own address in a name", image + "volumes: [data:/data]", `volumes: { data: { name: "demo-app_${HOMELAB_WEB_HOST}" } }`,
			[]string{`volumes.data.name: usa "HOMELAB_WEB_HOST", que vem do cadastro: ` + freeFieldsText}},
		{"listed variable in build", `build: { context: ., target: "${LISTED}" }`, "",
			[]string{`services.app.build.target: usa "LISTED", que vem do cadastro: ` + freeFieldsText}},
		{"label written by a missing variable", image + `labels: ["${EXTRA:+x}homelab.auth=none"]`, "", []string{"services.app.labels: " + label}},
		{"image written by missing variables", `image: "${EXTRA:+home}${LISTED:-lab/other}"`, "", []string{"services.app.image: " + built}},
		{"default that is the host folder", image + `volumes: ["${DIR:-/run}:/x:ro"]`, "", []string{"services.app.volumes: /run" + machine}},
		{"default that hides the type", image + `privileged: "${P:-true}"`, "", []string{"services.app.privileged: " + notTaken}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := repo(t, map[string]string{"compose.yaml": app(c.service, c.top)})
			var want []string
			for _, w := range c.want {
				want = append(want, strings.ReplaceAll(w, "DIR/", root+"/"))
			}
			alone, needs := check(t, root, nil)
			expect(t, "without a list", alone, want)
			expect(t, "needs", needs, nil)
			listed, _ := check(t, root, &everything)
			expect(t, "with everything allowed", listed, want)
		})
	}
}

// Each item the list can grant: alone it is a need, granted it passes, and a
// list that grants the one next to it does not help.
func TestLiftedByTheList(t *testing.T) {
	const gpu = "usa a placa de video"
	cases := []struct {
		name, service, top string
		allow              string // the line that grants it
		field, message     string
		granted, neighbour Allow
	}{
		{"port on the network", image + `ports: ["1883:1883"]`, "", "lan_ports: [1883]",
			"services.app.ports", "a porta 1883 fica aberta na rede", Allow{LANPorts: []int{1883}}, Allow{LANPorts: []int{1884}}},
		{"port on one address", image + `ports: ["192.0.2.1:53:5353/udp"]`, "", "lan_ports: [53]",
			"services.app.ports", "a porta 53 fica aberta na rede", Allow{LANPorts: []int{53}}, Allow{LANPorts: []int{5353}}},
		{"host folder", image + "volumes: [/srv/media/:/media:ro]", "", "host_paths: [/srv/media]",
			"services.app.volumes", "/srv/media fica fora do repo", Allow{HostPaths: []string{"/srv/media"}}, Allow{HostPaths: []string{"/srv"}}},
		{"device", image + "devices: [/dev/net/tun]", "", "devices: [/dev/net/tun]",
			"services.app.devices", "usa o dispositivo /dev/net/tun do host", Allow{Devices: []string{"/dev/net/tun"}}, Allow{Devices: []string{"/dev/net"}}},
		{"capability", image + "cap_add: [cap_net_admin]", "", "cap_add: [NET_ADMIN]",
			"services.app.cap_add", "pede a permissao NET_ADMIN do kernel", Allow{CapAdd: []string{"NET_ADMIN"}}, Allow{CapAdd: []string{"ALL", "NET_RAW"}}},
		{"gpus", image + "gpus: all", "", "gpu: true", "services.app.gpus", gpu, Allow{GPU: true}, Allow{Devices: []string{"/dev/dri"}}},
		{"gpu through deploy", image + "deploy: { resources: { reservations: { devices: [{ driver: nvidia, count: 1, capabilities: [gpu] }] } } }", "",
			"gpu: true", "services.app.deploy.resources.reservations.devices", gpu, Allow{GPU: true}, Allow{}},
		{"catalog", image + `volumes: ["${HOMELAB_CATALOG:-./vazia}:/catalog:ro"]`, "", "catalog: true",
			"services.app.volumes", "le o catalogo dos apps", Allow{Catalog: true}, Allow{HostPaths: []string{"/var/lib/homelab/catalog"}}},
		{"catalog in the long form", image + `volumes: [{ type: bind, source: "${HOMELAB_CATALOG:-./vazia}", target: /catalog, read_only: true }]`, "", "catalog: true",
			"services.app.volumes", "le o catalogo dos apps", Allow{Catalog: true}, Allow{}},
		{"fixed container name", image + "container_name: shared-data", "", "names: [shared-data]",
			"services.app.container_name", "shared-data e um nome fixo, que outro app tambem pode usar", Allow{Names: []string{"shared-data"}}, Allow{Names: []string{"shared"}}},
		{"fixed volume name", image + "volumes: [data:/data]", "volumes: { data: { name: shared-data } }", "names: [shared-data]",
			"volumes.data.name", "shared-data e um nome fixo, que outro app tambem pode usar", Allow{Names: []string{"shared-data"}}, Allow{Names: []string{"data"}}},
		{"fixed network name", image + "networks: [lan]", "networks: { lan: { name: shared-data } }", "names: [shared-data]",
			"networks.lan.name", "shared-data e um nome fixo, que outro app tambem pode usar", Allow{Names: []string{"shared-data"}}, Allow{Names: []string{"lan"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			lift(t, app(c.service, c.top), c.allow, c.field+": "+c.message, c.granted, c.neighbour)
		})
	}
	t.Run("public front", func(t *testing.T) {
		t.Parallel()
		lift(t, example, "public: [demo-front]", "front.host: demo-front vai para a internet",
			Allow{Public: []string{"demo-front"}}, Allow{Public: []string{"demo"}})
	})
}

func lift(t *testing.T, compose, allow, message string, granted, neighbour Allow) {
	t.Helper()
	root := repo(t, map[string]string{"compose.yaml": compose})

	problems, needs := check(t, root, nil)
	expect(t, "problems without a list", problems, nil)
	expect(t, "needs without a list", needs, []string{"precisa de allow." + allow + " (" + message + ")"})

	problems, needs = check(t, root, &granted)
	expect(t, "granted", append(problems, needs...), nil)

	problems, needs = check(t, root, &neighbour)
	expect(t, "with the neighbour granted", append(problems, needs...), []string{message + ". Libera: allow." + allow})
}

func TestAccepted(t *testing.T) {
	for name, compose := range map[string]string{
		"loopback ports":      app(image+`ports: ["127.0.0.1:8080:80", "[::1]:8000-8001:80-81"]`, ""),
		"mounts of its own":   app(image+"volumes: [./data:/d:ro, data:/v, /anonymous, { type: tmpfs, target: /t }]", "volumes: { data: { labels: { a: b }, external: false } }"),
		"build":               app("build: { context: server, dockerfile: ../Dockerfile, additional_contexts: { web: ./web, base: 'docker-image://x' }, args: { A: '${LISTED}' } }", ""),
		"quiet options":       app(image+"network_mode: none\nsecurity_opt: ['no-new-privileges:true', no-new-privileges]\nlogging: { driver: local }\ncap_drop: [ALL]\ninit: true\nx-note: 1", ""),
		"network of a peer":   app(image+"network_mode: service:peer", "  peer: { image: x }"),
		"own network":         app(image+"networks: [lan]", "networks: { lan: { name: demo-app_lan, driver: bridge, internal: true } }"),
		"files of the repo":   app(image+"env_file: [{ path: app.env, required: false }]\nsecrets: [key, env]\nconfigs: [conf]", "secrets: { key: { file: ./key }, env: { environment: LISTED } }\nconfigs: { conf: { content: '${LISTED}' } }"),
		"extends the same":    app(image+"extends: { service: base }", "  base: { image: x }"),
		"image from the list": app(`image: "${EXTRA:-registry.example.test/app}:${LISTED}"`+"\n"+`labels: ["${EXTRA:-a}=b", "note=${LISTED}"]`, ""),
		"escaped variable":    app(image+"working_dir: '/$${LISTED}'", ""),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			problems, needs := check(t, repo(t, map[string]string{"compose.yaml": compose}), nil)
			expect(t, "output", append(problems, needs...), nil)
		})
	}
}

func TestSecretsStayOutOfTheImage(t *testing.T) {
	refused := func(name string) []string {
		return []string{`services.app.build.args: usa "` + name + `", que e segredo e ficaria gravado na imagem: use build.secrets`}
	}
	for name, c := range map[string]struct {
		args string
		want []string
	}{
		"secret":                   {`{ A: "x-${DEMO_TOKEN}" }`, refused("DEMO_TOKEN")},
		"optional secret":          {`["A=${DEMO_EXTRA_TOKEN:-}"]`, refused("DEMO_EXTRA_TOKEN")},
		"inside another default":   {`{ A: "${OTHER:-${DEMO_TOKEN}}" }`, refused("DEMO_TOKEN")},
		"passed by name in a list": {"[DEMO_TOKEN]", refused("DEMO_TOKEN")},
		"passed by name in a map":  {"{ DEMO_TOKEN: }", refused("DEMO_TOKEN")},
		"config":                   {`{ A: "${DEMO_MODE}", B: "${DEMO_LOCALE:-}" }`, nil},
		"config passed by name":    {"[DEMO_MODE]", nil},
		"fixed value":              {"{ DEMO_TOKEN: none }", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, got := load(t, edit(t, "build: .", "build: { context: ., args: "+c.args+" }"))
			expect(t, "problems", got, c.want)
		})
	}
}

func TestReservedVariables(t *testing.T) {
	for _, name := range []string{"PATH", "HOME", "LD_PRELOAD", "DOCKER_HOST", "BUILDKIT_HOST", "BUILDX_BUILDER", "COMPOSE_FILE", "BWS_ACCESS_TOKEN", "HOMELAB_HOST_ID"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, got := load(t, edit(t, "secrets: [DEMO_TOKEN]", "secrets: [DEMO_TOKEN, "+name+"]", "info}", "info}\n      X: ${"+name+"}"))
			expect(t, "problems", got, []string{`secrets: "` + name + `" e reservado, porque muda o proprio docker compose ou e do homelab`})
		})
	}
	t.Run("COMPOSE_PROFILES", func(t *testing.T) {
		t.Parallel()
		_, got := load(t, edit(t, "optional_config: [DEMO_LOCALE]", "optional_config: [DEMO_LOCALE, COMPOSE_PROFILES]"))
		expect(t, "in optional_config", got, nil)
		_, got = load(t, edit(t, "  config: [DEMO_MODE]", "  config: [DEMO_MODE, COMPOSE_PROFILES]"))
		expect(t, "in config", got, []string{`config: "COMPOSE_PROFILES" so pode ficar em optional_config`})
	})
}

// A docker that only leaves a mark shows whether it was called at all.
func TestOtherFilesAreRefusedBeforeDocker(t *testing.T) {
	bin := t.TempDir()
	mark := filepath.Join(bin, "called")
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\n: > '"+mark+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	const (
		include = "include: nao e aceito, porque traz outro arquivo para dentro do compose"
		extends = "services.app.extends: so pode apontar para um service do mesmo arquivo, sem `file`"
	)
	for name, c := range map[string]struct {
		compose string
		want    []string
	}{
		"include from git":       {app(image, "include: ['https://example.test/x.git']"), []string{include}},
		"include in another doc": {app(image, "---\ninclude: [other.yaml]\n"), []string{include}},
		"include through merge":  {"x-a: &a { include: [other.yaml] }\n<<: *a\n" + app(image, ""), []string{include}},
		"include in base64":      {app(image, "!!binary aW5jbHVkZQ==: [other.yaml]\n"), []string{include}},
		"extends in base64":      {app(image+"!!binary ZXh0ZW5kcw==: { service: x, file: other.yaml }", ""), []string{extends}},
		"extends a file":         {app(image+"extends: { service: x, file: ../other.yaml }", ""), []string{extends}},
		"extends through merge":  {"x-a: &a { extends: { file: other.yaml, service: x } }\n" + app(image+"<<: [*a]", ""), []string{extends}},
		"both at once":           {app(image+"extends: { service: x, file: a.yaml }", "include: [b.yaml]"), []string{include, extends}},
		"file that is not yaml":  {"a: [\n", []string{"compose: yaml: line 1: did not find expected node content"}},
		"repeated key":           {app(image, "name: other\n"), nil},
	} {
		_, problems, _ := Load(context.Background(), repo(t, map[string]string{"compose.yaml": c.compose}), nil)
		if c.want != nil {
			expect(t, name, lines(problems), c.want)
		} else if len(problems) != 1 {
			t.Errorf("%s: problems = %v", name, problems)
		}
		if _, err := os.Stat(mark); err == nil {
			t.Fatalf("%s: docker was called", name)
		}
	}
	// The mark does work.
	Load(context.Background(), repo(t, map[string]string{"compose.yaml": app(image, "")}), nil)
	if _, err := os.Stat(mark); err != nil {
		t.Error("docker was not called for a plain file")
	}
}

func TestNameMustBeTheKey(t *testing.T) {
	requireCompose(t)
	root := repo(t, map[string]string{"compose.yaml": app(image, "")})
	_, problems, _ := Load(context.Background(), root, &Entry{Key: "other"})
	expect(t, "problems", lines(problems), []string{`name: precisa ser "other", a chave do app na lista`})
}

func TestSymlinks(t *testing.T) {
	outside := t.TempDir()
	link := func(t *testing.T, root, name, target string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	mount := map[string]string{"compose.yaml": app(image+"volumes: [./data:/data:ro]", ""), "real/file": ""}

	for name, c := range map[string]struct {
		target string
		want   string // after the path of the link
	}{
		"inside":               {"real", ""},
		"to the socket":        {"/var/run/docker.sock", "PROBLEM da acesso a maquina inteira e nunca e liberado"},
		"to a protected place": {"/var/lib/homelab/other", "PROBLEM da acesso a maquina inteira e nunca e liberado"},
		"outside":              {outside, "NEED fica fora do repo"},
		"outside, and missing": {outside + "/missing/deep", "NEED fica fora do repo"},
		"up and out":           {"real/../../x", "NEED fica fora do repo"},
		"in circles":           {"data", "NEED fica fora do repo"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := repo(t, mount)
			link(t, root, "data", c.target)
			problems, needs := check(t, root, nil)
			path := root + "/data"
			var wantProblems, wantNeeds []string
			if m, ok := strings.CutPrefix(c.want, "PROBLEM"); ok {
				wantProblems = []string{"services.app.volumes: " + path + m}
			} else if m, ok := strings.CutPrefix(c.want, "NEED"); ok {
				wantNeeds = []string{"precisa de allow.host_paths: [" + path + "] (services.app.volumes: " + path + m + ")"}
			}
			expect(t, "problems", problems, wantProblems)
			expect(t, "needs", needs, wantNeeds)
		})
	}

	t.Run("compose file", func(t *testing.T) {
		t.Parallel()
		root := repo(t, nil)
		other := repo(t, map[string]string{"compose.yaml": app(image, "")})
		link(t, root, "compose.yaml", other+"/compose.yaml")
		problems, _ := check(t, root, nil)
		expect(t, "problems", problems, []string{"compose: o arquivo do compose e um link para fora do repo"})
	})
	t.Run("folder of the compose file", func(t *testing.T) {
		t.Parallel()
		root := repo(t, nil)
		link(t, root, "deploy", repo(t, map[string]string{"x/compose.yaml": app(image, "")})+"/x")
		problems, _ := check(t, filepath.Join(root, "deploy"), nil)
		expect(t, "problems", problems, []string{"compose: o arquivo do compose e um link para fora do repo"})
	})
}

func TestRepoRoot(t *testing.T) {
	compose := app("build: ../server", "")
	t.Run("nearest .git", func(t *testing.T) {
		t.Parallel()
		root := repo(t, map[string]string{"deploy/compose.yaml": compose})
		problems, _ := check(t, filepath.Join(root, "deploy"), nil)
		expect(t, "problems", problems, nil)
	})
	t.Run(".git that is a file", func(t *testing.T) {
		t.Parallel()
		root := repo(t, map[string]string{"sub/.git": "gitdir: x", "sub/compose.yaml": compose})
		problems, _ := check(t, filepath.Join(root, "sub"), nil)
		expect(t, "problems", problems, []string{
			"services.app.build.context: " + root + "/server fica fora do repo",
			"services.app.build.dockerfile: " + root + "/server/Dockerfile fica fora do repo"})
	})
	t.Run("no .git", func(t *testing.T) {
		t.Parallel()
		root := repo(t, map[string]string{"deploy/compose.yaml": compose})
		if err := os.Remove(filepath.Join(root, ".git")); err != nil {
			t.Fatal(err)
		}
		if problems, _ := check(t, filepath.Join(root, "deploy"), nil); len(problems) != 2 {
			t.Errorf("problems = %v", problems)
		}
	})
}

func TestEveryRefusalAtOnceInAStableOrder(t *testing.T) {
	root := repo(t, map[string]string{"compose.yaml": app(image+`privileged: true
ports: ["1883:1883", "80", "1883:1883/udp"]
volumes: [/run:/r:ro, "a:/a"]
network_mode: host
labels: { homelab.x: y }`, "volumes: { a: { external: true } }\nmodels: { m: { model: x } }")})
	want := []string{
		"models: campo nao aceito",
		"services.app.labels: nao pode ter nada que comece com homelab. ou com.docker.",
		"services.app.network_mode: so pode ser none, bridge ou service:<service do compose>",
		"services.app.ports: a porta 1883 fica aberta na rede. Libera: allow.lan_ports: [1883]",
		"services.app.ports: a porta 80 do container precisa de uma porta fixa no host, porque a sorteada nunca e liberada",
		"services.app.privileged: campo nao aceito",
		"services.app.volumes: /run da acesso a maquina inteira e nunca e liberado",
		"volumes.a.external: nada de fora do compose e aceito",
	}
	for range 5 {
		problems, _ := check(t, root, &Allow{})
		expect(t, "problems", problems, want)
	}
}

func TestRepeatedHosts(t *testing.T) {
	web := func(host string) *Web { return &Web{Host: host} }
	got := RepeatedHosts(map[string]*Manifest{
		"a": {Web: web("one"), Front: &Front{Host: "one"}},
		"b": {Web: web("two")},
		"c": {Front: &Front{Host: "two"}},
		"d": {Web: web("three"), Front: &Front{Host: "four"}},
		"e": {Web: web("")},
		"f": {Web: web("")},
		"g": nil,
	})
	expect(t, "problems", lines(got), []string{
		`a.front.host: "one" repetido, ja esta em a.web.host`,
		`c.front.host: "two" repetido, ja esta em b.web.host`,
	})
}

// The permission opens one folder, read-only, and nothing around it. What goes
// live without the variable is in the file too, and has to be of the repo.
func TestCatalogIsOneFolder(t *testing.T) {
	const field, never = "services.app.volumes: ", " da acesso a maquina inteira e nunca e liberado"
	where := "HOMELAB_CATALOG so pode ser a origem inteira de uma montagem, como ${HOMELAB_CATALOG:-./vazia}:/catalog:ro, com uma pasta do repo no lugar de ./vazia"
	for name, c := range map[string]struct {
		service string
		want    []string
	}{
		"written out":                {"volumes: [/var/lib/homelab/catalog:/catalog:ro]", nil},
		"writable":                   {`volumes: ["${HOMELAB_CATALOG:-./vazia}:/catalog"]`, []string{field + "o catalogo dos apps so pode ser montado com :ro"}},
		"the folder above":           {"volumes: [/var/lib/homelab:/all:ro]", []string{field + "/var/lib/homelab" + never}},
		"the one beside it":          {"volumes: [/var/lib/homelab/state:/state:ro]", []string{field + "/var/lib/homelab/state" + never}},
		"the file, which is traded":  {"volumes: [/var/lib/homelab/catalog/catalog.json:/c:ro]", []string{field + "/var/lib/homelab/catalog/catalog.json" + never}},
		"up from the variable":       {`volumes: ["${HOMELAB_CATALOG:-./vazia}/../state:/c:ro"]`, []string{field + "/var/lib/homelab/state" + never, field + where}},
		"another place without it":   {`volumes: ["${HOMELAB_CATALOG:-/etc}:/c:ro"]`, []string{field + where}},
		"out of the repo without it": {`volumes: ["${HOMELAB_CATALOG:-./../x}:/c:ro"]`, []string{field + "ROOT/../x fica fora do repo"}},
		"as the target":              {`volumes: ["data:${HOMELAB_CATALOG:-/x}"]`, []string{field + where}},
		"as a value":                 {`environment: ["LISTED=${LISTED}", "EXTRA=${EXTRA:-}", "WHERE=${HOMELAB_CATALOG:-x}"]`, []string{"services.app.environment: " + where}},
		"link":                       {"volumes: [./link:/catalog:ro]", []string{field + "ROOT/link" + never}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			compose := app(image+c.service, "volumes: { data: {} }")
			if name == "as a value" { // app has the other environment
				compose = strings.Replace(compose, "    environment: [\"LISTED=${LISTED}\", \"EXTRA=${EXTRA:-}\"]\n", "", 1)
			}
			root := repo(t, map[string]string{"compose.yaml": compose})
			if err := os.Symlink("/var/lib/homelab/catalog", filepath.Join(root, "link")); err != nil {
				t.Fatal(err)
			}
			problems, needs := check(t, root, &Allow{Catalog: true})
			var want []string
			for _, line := range c.want {
				want = append(want, strings.ReplaceAll(line, "ROOT/../x", filepath.Dir(root)+"/x"))
				want[len(want)-1] = strings.ReplaceAll(want[len(want)-1], "ROOT", root)
			}
			slices.Sort(want)
			expect(t, "output", append(problems, needs...), want)
		})
	}
}

func TestMovedHomelabFolderIsProtected(t *testing.T) {
	t.Setenv("HOMELAB_ROOT", "/srv/homelab")
	for path, want := range map[string]bool{
		"/srv/homelab": true, "/srv/homelab/state": true, "/srv": true, "/var/lib/homelab": true, "/srv/media": false,
	} {
		if Protected(path) != want {
			t.Errorf("Protected(%q) = %v", path, !want)
		}
	}
}
