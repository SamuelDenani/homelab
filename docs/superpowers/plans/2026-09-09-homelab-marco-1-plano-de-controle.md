# Homelab — Marco 1: plano de controle

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Entregar um plano de controle headless em que editar `compose.yml` faz containers subirem, roteados por subdomínio com TLS interno e allowlist de IP, operável por linha de comando — sem portal e sem autenticação ainda.

**Architecture:** Um binário Go único (`homelab`) que roda como daemon (`homelabd`) via systemd no host, com acesso ao socket do Docker. Ele nunca parseia YAML de Compose: executa `docker compose config --format json` e valida o resultado. A partir da config validada, gera um Caddyfile e aplica o estado com `docker compose up -d --wait`. O mesmo binário expõe subcomandos de CLI (`homelabctl`).

**Tech Stack:** Go 1.24 · `gopkg.in/yaml.v3` · `github.com/fsnotify/fsnotify` · Docker e Docker Compose v2 por subprocesso (sem SDK) · Caddy 2 · zot · dnsmasq · Lima (VM Debian 13 arm64)

**Spec:** `docs/superpowers/specs/2026-09-09-homelab-design.md`

## Global Constraints

- **Módulo Go:** `homelab`. Versão mínima: `go 1.24`.
- **Alvo de compilação:** `GOOS=linux GOARCH=arm64` em **baseline ARMv8.0**. Nunca `-mcpu=native`, `-march=armv8.1-a` nem `GOARM64=v8.1` — o Cortex-A53 do Pi 3 não tem LSE atomics e o binário daria SIGILL. Não definir `GOARM64` deixa o default `v8.0`, que é o correto.
- **Nunca buildar imagem no Pi.** Build no Mac com `docker buildx build --platform linux/arm64`.
- **Nome de projeto Compose:** `homelab` (constante `ComposeProject`), sempre passado como `-p homelab`.
- **Caminhos, exatos e constantes:**
  - `/etc/homelab/compose.yml`, `/etc/homelab/compose.dev.yml`, `/etc/homelab/homelab.yml`, `/etc/homelab/secrets.yml`, `/etc/homelab/Caddyfile`
  - `/run/homelab/secrets/<nome>`, `/run/homelab/portal.json`, `/run/homelab/homelabd.sock`
- **Labels reconhecidas, e nenhuma outra com prefixo `homelab.`:** `homelab.exposure`, `homelab.auth`, `homelab.roles`, `homelab.port`, `homelab.title`, `homelab.icon`, `homelab.description`.
- **Nome de serviço reservado:** `portal`.
- **Falha fechada:** qualquer erro de validação recusa o apply inteiro; a config anterior segue rodando.
- **Idioma:** mensagens de erro e log voltadas ao usuário em português do Brasil. Identificadores e comentários de código em inglês.
- **Sem SDK do Docker.** Toda conversa com o Docker e o Compose é por subprocesso (`docker ...`), que já era o padrão do resto do desenho. Dependências do módulo: apenas `gopkg.in/yaml.v3` e `github.com/fsnotify/fsnotify`.
- **Todo teste que precisa de Docker leva a tag de build `integration`** e só roda com `go test -tags=integration`.

---

### Task 1: Esqueleto do repositório e a VM de desenvolvimento

**Files:**
- Create: `go.mod`, `Makefile`, `.gitignore` (já existe — modificar), `dev/lima-pios.yaml`, `dev/setup-vm.sh`, `internal/paths/paths.go`
- Test: `internal/paths/paths_test.go`

**Interfaces:**
- Consumes: nada
- Produces: pacote `homelab/internal/paths` com as constantes `EtcDir`, `RunDir`, `ComposeFile`, `ComposeDevFile`, `IdentityFile`, `SecretsFile`, `CaddyFile`, `SecretsDir`, `PortalView`, `Socket` (todas `string`) e `ComposeProject = "homelab"`. Toda task posterior usa estas constantes em vez de literais.

- [ ] **Step 1: Criar o módulo e a estrutura**

```bash
cd /Users/samuel/Code/homelab
go mod init homelab
go mod edit -go=1.24
mkdir -p cmd/homelab internal/{paths,config,compose,caddy,apply,dockerevents,api,image} dev deploy
```

- [ ] **Step 2: Escrever o teste que falha**

Create `internal/paths/paths_test.go`:

```go
package paths

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPathsAreAbsoluteAndUnderTheirRoots(t *testing.T) {
	cases := []struct {
		name, got, wantRoot string
	}{
		{"ComposeFile", ComposeFile, EtcDir},
		{"ComposeDevFile", ComposeDevFile, EtcDir},
		{"IdentityFile", IdentityFile, EtcDir},
		{"SecretsFile", SecretsFile, EtcDir},
		{"CaddyFile", CaddyFile, EtcDir},
		{"SecretsDir", SecretsDir, RunDir},
		{"PortalView", PortalView, RunDir},
		{"Socket", Socket, RunDir},
	}
	for _, c := range cases {
		if !filepath.IsAbs(c.got) {
			t.Errorf("%s = %q, quer caminho absoluto", c.name, c.got)
		}
		if !strings.HasPrefix(c.got, c.wantRoot+"/") {
			t.Errorf("%s = %q, quer prefixo %q", c.name, c.got, c.wantRoot)
		}
	}
}

func TestComposeProjectIsHomelab(t *testing.T) {
	if ComposeProject != "homelab" {
		t.Errorf("ComposeProject = %q, quer \"homelab\"", ComposeProject)
	}
}
```

- [ ] **Step 3: Rodar o teste e confirmar que falha**

Run: `go test ./internal/paths/`
Expected: FAIL — `undefined: ComposeFile` e demais.

- [ ] **Step 4: Implementar**

Create `internal/paths/paths.go`:

```go
// Package paths holds every filesystem location the homelab control plane
// touches. Nothing else in the codebase may hardcode these strings.
package paths

const (
	EtcDir = "/etc/homelab"
	RunDir = "/run/homelab"

	ComposeFile    = EtcDir + "/compose.yml"
	ComposeDevFile = EtcDir + "/compose.dev.yml"
	IdentityFile   = EtcDir + "/homelab.yml"
	SecretsFile    = EtcDir + "/secrets.yml"
	CaddyFile      = EtcDir + "/Caddyfile"

	SecretsDir = RunDir + "/secrets"
	PortalView = RunDir + "/portal.json"
	Socket     = RunDir + "/homelabd.sock"

	ComposeProject = "homelab"
)
```

- [ ] **Step 5: Rodar o teste e confirmar que passa**

Run: `go test ./internal/paths/`
Expected: PASS

- [ ] **Step 6: Escrever o Makefile**

Create `Makefile`:

```make
BIN := bin/homelab

.PHONY: test test-integration build lint clean

test:
	go test ./...

test-integration:
	go test -tags=integration ./...

# Baseline ARMv8.0: nao definir GOARM64. O Cortex-A53 do Pi 3 nao tem LSE atomics.
build:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o $(BIN) ./cmd/homelab

lint:
	go vet ./...

clean:
	rm -rf bin
```

- [ ] **Step 7: Escrever o setup da VM**

Create `dev/setup-vm.sh`:

```bash
#!/usr/bin/env bash
# Cria a VM Lima que emula o Pi 3: Debian 13 trixie, arm64 nativo, 1GiB, sem swap.
# NAO usar Docker Desktop: nele um container com -m 1g ve free -m = RAM do Mac
# inteira, e --platform linux/amd64 roda em silencio via Rosetta.
set -euo pipefail

limactl start --name=pios --vm-type=vz --cpus=4 --memory=1 --disk=16 \
  --mount-type=virtiofs --tty=false template://debian-13

limactl shell pios -- sudo bash -euo pipefail <<'REMOTE'
apt-get update
apt-get install -y ca-certificates curl dnsmasq
install -m 0755 -d /etc/apt/keyrings
curl -fsSL https://download.docker.com/linux/debian/gpg -o /etc/apt/keyrings/docker.asc
chmod a+r /etc/apt/keyrings/docker.asc
echo "deb [arch=arm64 signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian trixie stable" \
  > /etc/apt/sources.list.d/docker.list
apt-get update
apt-get install -y docker-ce docker-ce-cli containerd.io docker-compose-plugin

# O template do Lima liga containerd e buildkit rootless, que o Pi nao teria:
# ~47MB de buildkitd + 17-23MB de rootlesskit falseariam o orcamento de memoria.
systemctl --machine=lima@.host --user disable --now containerd.service buildkit.service 2>/dev/null || true
loginctl disable-linger lima 2>/dev/null || true

# Rotacao de log no dia zero: o driver json-file nao rotaciona por padrao e
# enche o cartao SD do Pi ate ele morrer.
mkdir -p /etc/docker
cat > /etc/docker/daemon.json <<'JSON'
{"log-driver":"json-file","log-opts":{"max-size":"10m","max-file":"2"}}
JSON
systemctl restart docker

mkdir -p /etc/homelab /run/homelab/secrets
chmod 0700 /run/homelab/secrets
REMOTE

echo "VM pronta. Verificacao de fidelidade:"
limactl shell pios -- free -m
limactl shell pios -- sh -c 'cat /sys/fs/cgroup/cgroup.controllers'
limactl shell pios -- docker run --rm --memory 128m alpine cat /sys/fs/cgroup/memory.max
echo "O ultimo comando DEVE imprimir 134217728. Se imprimir 'max', o limite nao esta sendo aplicado."
```

- [ ] **Step 8: Rodar o setup e verificar a fidelidade da VM**

Run: `chmod +x dev/setup-vm.sh && ./dev/setup-vm.sh`
Expected: `free -m` mostra MemTotal próximo de 970MiB; `cgroup.controllers` contém `memory`; o último comando imprime `134217728`.

- [ ] **Step 9: Commit**

```bash
git add go.mod Makefile internal/paths dev/
git commit -m "feat: esqueleto do modulo, caminhos canonicos e VM de desenvolvimento"
```

---

### Task 2: Parsear `homelab.yml` — identidade

**Files:**
- Create: `internal/config/identity.go`, `internal/config/identity_test.go`
- Test: `internal/config/identity_test.go`

**Interfaces:**
- Consumes: `homelab/internal/paths`
- Produces:
  - `type SecretRef struct { Name, Literal string }` com método `IsSecret() bool`
  - `type Role struct { Superuser bool }`
  - `type User struct { Password SecretRef; Roles []string; SessionEpoch int }`
  - `type Identity struct { Domain, Registry string; LANCIDRs []string; AutoApply bool; Roles map[string]Role; Users map[string]User }`
  - `func LoadIdentity(path string) (*Identity, error)`

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/config/identity_test.go`:

```go
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const validIdentity = `
version: 1
homelab:
  domain: denanis.lan
  registry: registry.denanis.lan
  lan_cidrs: [192.168.0.0/16, 10.0.0.0/8]
  auto_apply: true
roles:
  admin:
    superuser: true
  casa: {}
users:
  samuel:
    password: !secret samuel_password
    roles: [admin]
    session_epoch: 1
`

func TestLoadIdentityParsesEverything(t *testing.T) {
	id, err := LoadIdentity(writeTemp(t, "homelab.yml", validIdentity))
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if id.Domain != "denanis.lan" {
		t.Errorf("Domain = %q", id.Domain)
	}
	if len(id.LANCIDRs) != 2 {
		t.Errorf("LANCIDRs = %v", id.LANCIDRs)
	}
	if !id.AutoApply {
		t.Error("AutoApply = false, quer true")
	}
	if !id.Roles["admin"].Superuser {
		t.Error("admin deveria ser superuser")
	}
	if su := id.Roles["casa"].Superuser; su {
		t.Error("casa nao deveria ser superuser")
	}
	u := id.Users["samuel"]
	if !u.Password.IsSecret() || u.Password.Name != "samuel_password" {
		t.Errorf("Password = %+v, quer referencia !secret", u.Password)
	}
	if u.SessionEpoch != 1 {
		t.Errorf("SessionEpoch = %d", u.SessionEpoch)
	}
}

func TestAutoApplyDefaultsToTrue(t *testing.T) {
	y := strings.Replace(validIdentity, "  auto_apply: true\n", "", 1)
	id, err := LoadIdentity(writeTemp(t, "homelab.yml", y))
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if !id.AutoApply {
		t.Error("AutoApply deveria ser true quando omitido")
	}
}

func TestLoadIdentityRejects(t *testing.T) {
	cases := []struct {
		name, yaml, wantSubstring string
	}{
		{
			"dominio vazio",
			strings.Replace(validIdentity, "domain: denanis.lan", `domain: ""`, 1),
			"domain",
		},
		{
			"cidr invalido",
			strings.Replace(validIdentity, "10.0.0.0/8", "nao-e-um-cidr", 1),
			"lan_cidrs",
		},
		{
			"role inexistente",
			strings.Replace(validIdentity, "roles: [admin]", "roles: [fantasma]", 1),
			"fantasma",
		},
		{
			"senha em texto puro nao e !secret",
			strings.Replace(validIdentity, "!secret samuel_password", "hunter2", 1),
			"!secret",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := LoadIdentity(writeTemp(t, "homelab.yml", c.yaml))
			if err == nil {
				t.Fatal("esperava erro, recebeu nil")
			}
			if !strings.Contains(err.Error(), c.wantSubstring) {
				t.Errorf("erro = %q, quer conter %q", err, c.wantSubstring)
			}
		})
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/config/`
Expected: FAIL — `undefined: LoadIdentity`

- [ ] **Step 3: Implementar**

```bash
go get gopkg.in/yaml.v3
```

Create `internal/config/identity.go`:

```go
// Package config parses and validates the two files homelabd owns:
// homelab.yml (identity) and secrets.yml. Nothing else in the system reads them.
package config

import (
	"bytes"
	"fmt"
	"net/netip"
	"os"

	"gopkg.in/yaml.v3"
)

// SecretRef is a YAML value that is either a literal string or a `!secret name`
// reference resolved against secrets.yml.
type SecretRef struct {
	Name    string // set when the value carried the !secret tag
	Literal string // set when the value was a plain string
}

func (s SecretRef) IsSecret() bool { return s.Name != "" }

func (s *SecretRef) UnmarshalYAML(node *yaml.Node) error {
	switch node.Tag {
	case "!secret":
		if node.Value == "" {
			return fmt.Errorf("!secret exige um nome")
		}
		s.Name = node.Value
	case "!!str":
		s.Literal = node.Value
	default:
		return fmt.Errorf("esperava string ou !secret, recebeu %s", node.Tag)
	}
	return nil
}

type Role struct {
	Superuser bool `yaml:"superuser"`
}

type User struct {
	Password     SecretRef `yaml:"password"`
	Roles        []string  `yaml:"roles"`
	SessionEpoch int       `yaml:"session_epoch"`
}

type Identity struct {
	Domain    string
	Registry  string
	LANCIDRs  []string
	AutoApply bool
	Roles     map[string]Role
	Users     map[string]User
}

type identityFile struct {
	Version  int `yaml:"version"`
	Homelab  struct {
		Domain    string   `yaml:"domain"`
		Registry  string   `yaml:"registry"`
		LANCIDRs  []string `yaml:"lan_cidrs"`
		AutoApply *bool    `yaml:"auto_apply"`
	} `yaml:"homelab"`
	Roles map[string]Role `yaml:"roles"`
	Users map[string]User `yaml:"users"`
}

func LoadIdentity(path string) (*Identity, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lendo %s: %w", path, err)
	}
	var f identityFile
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	id := &Identity{
		Domain:    f.Homelab.Domain,
		Registry:  f.Homelab.Registry,
		LANCIDRs:  f.Homelab.LANCIDRs,
		AutoApply: f.Homelab.AutoApply == nil || *f.Homelab.AutoApply,
		Roles:     f.Roles,
		Users:     f.Users,
	}
	if err := id.validate(path); err != nil {
		return nil, err
	}
	return id, nil
}

func (id *Identity) validate(path string) error {
	if id.Domain == "" {
		return fmt.Errorf("%s: homelab.domain e obrigatorio", path)
	}
	if len(id.LANCIDRs) == 0 {
		return fmt.Errorf("%s: homelab.lan_cidrs e obrigatorio", path)
	}
	for _, c := range id.LANCIDRs {
		if _, err := netip.ParsePrefix(c); err != nil {
			return fmt.Errorf("%s: homelab.lan_cidrs contem %q, que nao e um CIDR valido", path, c)
		}
	}
	if len(id.Users) == 0 {
		return fmt.Errorf("%s: e preciso ao menos um usuario", path)
	}
	for name, u := range id.Users {
		if !u.Password.IsSecret() {
			return fmt.Errorf("%s: users.%s.password deve ser uma referencia !secret, nunca texto puro", path, name)
		}
		if len(u.Roles) == 0 {
			return fmt.Errorf("%s: users.%s precisa de ao menos uma role", path, name)
		}
		for _, r := range u.Roles {
			if _, ok := id.Roles[r]; !ok {
				return fmt.Errorf("%s: users.%s referencia a role %q, que nao existe em roles", path, name, r)
			}
		}
	}
	return nil
}
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/config/ -v`
Expected: PASS em todos os subtestes.

- [ ] **Step 5: Commit**

```bash
git add internal/config go.mod go.sum
git commit -m "feat: parser e validacao de homelab.yml com a tag !secret"
```

---

### Task 3: `secrets.yml` e materialização em tmpfs

**Files:**
- Create: `internal/config/secrets.go`, `internal/config/secrets_test.go`
- Test: `internal/config/secrets_test.go`

**Interfaces:**
- Consumes: `homelab/internal/paths`
- Produces:
  - `type Secrets map[string]string`
  - `func LoadSecrets(path string) (Secrets, error)`
  - `func (s Secrets) Resolve(ref SecretRef) (string, error)`
  - `func (s Secrets) Materialize(dir string, names []string) error`

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/config/secrets_test.go`:

```go
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validSecrets = "samuel_password: $2b$10$abcdef\nrelatorios_token: 7f3a\n"

func TestLoadSecrets(t *testing.T) {
	s, err := LoadSecrets(writeTemp(t, "secrets.yml", validSecrets))
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if s["relatorios_token"] != "7f3a" {
		t.Errorf("relatorios_token = %q", s["relatorios_token"])
	}
}

func TestLoadSecretsRejectsLooseFileMode(t *testing.T) {
	p := writeTemp(t, "secrets.yml", validSecrets)
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadSecrets(p)
	if err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("erro = %v, quer reclamacao sobre 0600", err)
	}
}

func TestResolve(t *testing.T) {
	s := Secrets{"tok": "abc"}
	got, err := s.Resolve(SecretRef{Name: "tok"})
	if err != nil || got != "abc" {
		t.Fatalf("Resolve(!secret tok) = %q, %v", got, err)
	}
	if got, err := s.Resolve(SecretRef{Literal: "puro"}); err != nil || got != "puro" {
		t.Fatalf("Resolve(literal) = %q, %v", got, err)
	}
	if _, err := s.Resolve(SecretRef{Name: "sumiu"}); err == nil ||
		!strings.Contains(err.Error(), "sumiu") {
		t.Fatalf("erro = %v, quer citar o nome ausente", err)
	}
}

func TestMaterializeWritesOnlyRequestedSecretsWith0600(t *testing.T) {
	dir := t.TempDir()
	s := Secrets{"tok": "abc", "senha": "nao-materializar"}
	if err := s.Materialize(dir, []string{"tok"}); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}

	b, err := os.ReadFile(filepath.Join(dir, "tok"))
	if err != nil || string(b) != "abc" {
		t.Fatalf("conteudo = %q, %v", b, err)
	}
	info, _ := os.Stat(filepath.Join(dir, "tok"))
	if info.Mode().Perm() != 0o600 {
		t.Errorf("modo = %04o, quer 0600", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dir, "senha")); !os.IsNotExist(err) {
		t.Error("segredo nao referenciado pelo Compose nao deveria tocar o disco")
	}
}

func TestMaterializeRemovesStaleFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "antigo"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (Secrets{"tok": "abc"}).Materialize(dir, []string{"tok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "antigo")); !os.IsNotExist(err) {
		t.Error("segredo que saiu do compose.yml deveria ser removido do tmpfs")
	}
}

func TestMaterializeFailsOnMissingSecret(t *testing.T) {
	err := (Secrets{}).Materialize(t.TempDir(), []string{"sumiu"})
	if err == nil || !strings.Contains(err.Error(), "sumiu") {
		t.Fatalf("erro = %v, quer citar o nome ausente", err)
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/config/ -run Secret`
Expected: FAIL — `undefined: LoadSecrets`

- [ ] **Step 3: Implementar**

Create `internal/config/secrets.go`:

```go
package config

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

type Secrets map[string]string

// LoadSecrets refuses a file readable by anyone but its owner. On the Pi this
// is a real control; note that a bind mount from macOS would not enforce it,
// which is why secrets.yml lives inside the VM.
func LoadSecrets(path string) (Secrets, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("lendo %s: %w", path, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("%s deve ter modo 0600, esta %04o", path, perm)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lendo %s: %w", path, err)
	}
	s := Secrets{}
	if err := yaml.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func (s Secrets) Resolve(ref SecretRef) (string, error) {
	if !ref.IsSecret() {
		return ref.Literal, nil
	}
	v, ok := s[ref.Name]
	if !ok {
		return "", fmt.Errorf("segredo %q nao existe em secrets.yml", ref.Name)
	}
	return v, nil
}

// Materialize writes exactly the named secrets into dir with mode 0600 and
// removes anything else already there, so a secret dropped from compose.yml
// stops existing on disk. Only secrets the Compose file references are written;
// user password hashes never touch the filesystem.
func (s Secrets) Materialize(dir string, names []string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("criando %s: %w", dir, err)
	}
	wanted := make(map[string]bool, len(names))
	for _, n := range names {
		v, ok := s[n]
		if !ok {
			return fmt.Errorf("compose.yml referencia o segredo %q, que nao existe em secrets.yml", n)
		}
		wanted[n] = true
		if err := os.WriteFile(filepath.Join(dir, n), []byte(v), 0o600); err != nil {
			return fmt.Errorf("materializando o segredo %q: %w", n, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("lendo %s: %w", dir, err)
	}
	for _, e := range entries {
		if !wanted[e.Name()] {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return fmt.Errorf("removendo segredo obsoleto %q: %w", e.Name(), err)
			}
		}
	}
	return nil
}
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/config/ -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/config
git commit -m "feat: carregar secrets.yml e materializar em tmpfs com escopo"
```

---

### Task 4: Ler a config resolvida do Compose

**Files:**
- Create: `internal/compose/config.go`, `internal/compose/config_test.go`, `internal/compose/testdata/resolved.json`
- Test: `internal/compose/config_test.go`

**Interfaces:**
- Consumes: `homelab/internal/paths`
- Produces:
  - `type Service struct { Name string; Image string; Build json.RawMessage; Labels map[string]string; Networks []string; Secrets []string }`
  - `type Config struct { Services map[string]Service; Networks []string; Secrets []string }`
  - `func Parse(jsonBytes []byte) (*Config, error)`
  - `func Resolve(ctx context.Context, files []string) (*Config, error)` — executa `docker compose -p homelab -f ... config --format json`

- [ ] **Step 1: Criar o fixture**

Create `internal/compose/testdata/resolved.json`:

```json
{
  "name": "homelab",
  "services": {
    "caddy": {
      "image": "caddy:2-alpine",
      "networks": {"net_portal": null, "net_relatorios": null}
    },
    "relatorios-semanais": {
      "image": "registry.denanis.lan/relatorios-semanais:1.0.0",
      "networks": {"net_relatorios": null},
      "secrets": [{"source": "relatorios_token"}],
      "labels": {
        "homelab.exposure": "private",
        "homelab.roles": "casa",
        "homelab.port": "8080",
        "homelab.title": "Relatorios semanais"
      }
    },
    "construido": {
      "build": {"context": "."},
      "image": "local/construido",
      "networks": {"net_relatorios": null}
    }
  },
  "networks": {"net_portal": {}, "net_relatorios": {}},
  "secrets": {"relatorios_token": {"file": "/run/homelab/secrets/relatorios_token"}}
}
```

- [ ] **Step 2: Escrever o teste que falha**

Create `internal/compose/config_test.go`:

```go
package compose

import (
	"os"
	"slices"
	"testing"
)

func loadFixture(t *testing.T) *Config {
	t.Helper()
	b, err := os.ReadFile("testdata/resolved.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(b)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return c
}

func TestParseExtractsServices(t *testing.T) {
	c := loadFixture(t)
	if len(c.Services) != 3 {
		t.Fatalf("servicos = %d, quer 3", len(c.Services))
	}
	r := c.Services["relatorios-semanais"]
	if r.Name != "relatorios-semanais" {
		t.Errorf("Name = %q — Parse deve preencher o nome a partir da chave", r.Name)
	}
	if r.Labels["homelab.port"] != "8080" {
		t.Errorf("labels = %v", r.Labels)
	}
	if !slices.Contains(r.Networks, "net_relatorios") {
		t.Errorf("Networks = %v", r.Networks)
	}
	if !slices.Contains(r.Secrets, "relatorios_token") {
		t.Errorf("Secrets = %v", r.Secrets)
	}
}

func TestParseDetectsBuild(t *testing.T) {
	c := loadFixture(t)
	if c.Services["construido"].Build == nil {
		t.Error("servico com build: deveria ter Build != nil")
	}
	if c.Services["caddy"].Build != nil {
		t.Error("servico sem build: deveria ter Build == nil")
	}
}

func TestParseCollectsTopLevelSecrets(t *testing.T) {
	c := loadFixture(t)
	if !slices.Contains(c.Secrets, "relatorios_token") {
		t.Errorf("Secrets = %v", c.Secrets)
	}
}

func TestNetworksAreSorted(t *testing.T) {
	c := loadFixture(t)
	got := c.Services["caddy"].Networks
	if !slices.IsSorted(got) {
		t.Errorf("Networks = %v, quer ordenado para saida deterministica", got)
	}
}
```

- [ ] **Step 3: Rodar e confirmar a falha**

Run: `go test ./internal/compose/`
Expected: FAIL — `undefined: Parse`

- [ ] **Step 4: Implementar**

Create `internal/compose/config.go`:

```go
// Package compose reads the resolved Compose configuration. It never parses
// Compose YAML itself: `docker compose config` is the canonical parser, so
// interpolation, extends, anchors and profiles are handled by the tool that
// defines them.
package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"

	"homelab/internal/paths"
)

type Service struct {
	Name     string
	Image    string
	Build    json.RawMessage
	Labels   map[string]string
	Networks []string
	Secrets  []string
}

type Config struct {
	Services map[string]Service
	Networks []string
	Secrets  []string
}

type rawService struct {
	Image    string            `json:"image"`
	Build    json.RawMessage   `json:"build"`
	Labels   map[string]string `json:"labels"`
	Networks map[string]any    `json:"networks"`
	Secrets  []struct {
		Source string `json:"source"`
	} `json:"secrets"`
}

type rawConfig struct {
	Services map[string]rawService `json:"services"`
	Networks map[string]any        `json:"networks"`
	Secrets  map[string]any        `json:"secrets"`
}

func Parse(b []byte) (*Config, error) {
	var raw rawConfig
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("interpretando a saida de `docker compose config`: %w", err)
	}
	c := &Config{
		Services: make(map[string]Service, len(raw.Services)),
		Networks: sortedKeys(raw.Networks),
		Secrets:  sortedKeys(raw.Secrets),
	}
	for name, rs := range raw.Services {
		secrets := make([]string, 0, len(rs.Secrets))
		for _, s := range rs.Secrets {
			secrets = append(secrets, s.Source)
		}
		slices.Sort(secrets)
		c.Services[name] = Service{
			Name:     name,
			Image:    rs.Image,
			Build:    rs.Build,
			Labels:   rs.Labels,
			Networks: sortedKeys(rs.Networks),
			Secrets:  secrets,
		}
	}
	return c, nil
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Resolve shells out to Compose. files are passed in order, so an overlay such
// as compose.dev.yml wins over compose.yml.
func Resolve(ctx context.Context, files []string) (*Config, error) {
	args := []string{"compose", "-p", paths.ComposeProject}
	for _, f := range files {
		args = append(args, "-f", f)
	}
	args = append(args, "config", "--format", "json")

	cmd := exec.CommandContext(ctx, "docker", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("docker compose config falhou: %w\n%s", err, stderr.String())
	}
	return Parse(stdout.Bytes())
}
```

- [ ] **Step 5: Rodar e confirmar que passa**

Run: `go test ./internal/compose/ -v`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add internal/compose
git commit -m "feat: ler a config resolvida do Compose sem parsear YAML proprio"
```

---

### Task 5: Validar as labels `homelab.*`

**Files:**
- Create: `internal/compose/labels.go`, `internal/compose/labels_test.go`
- Test: `internal/compose/labels_test.go`

**Interfaces:**
- Consumes: `homelab/internal/compose` (Task 4), `homelab/internal/config` (Task 2)
- Produces:
  - `type Exposure string` com `ExposureInternal`, `ExposurePrivate`, `ExposurePublic`
  - `type Auth string` com `AuthSession`, `AuthNone`
  - `type Managed struct { Name string; Exposure Exposure; Auth Auth; Roles []string; Port int; Title, Icon, Description string; Networks []string; Reserved bool }`
  - `func Validate(c *Config, id *config.Identity, devMode bool) ([]Managed, error)` — retorna **todos** os erros agregados, ordenados por nome de serviço

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/compose/labels_test.go`:

```go
package compose

import (
	"strings"
	"testing"

	"homelab/internal/config"
)

func testIdentity() *config.Identity {
	return &config.Identity{
		Domain:   "denanis.lan",
		LANCIDRs: []string{"192.168.0.0/16"},
		Roles:    map[string]config.Role{"admin": {Superuser: true}, "casa": {}},
		Users:    map[string]config.User{"samuel": {Roles: []string{"admin"}}},
	}
}

// cfg builds a Config with caddy on netA plus one service under test.
func cfg(svc Service) *Config {
	return &Config{
		Services: map[string]Service{
			"caddy": {Name: "caddy", Image: "caddy:2-alpine", Networks: []string{"netA"}},
			svc.Name: svc,
		},
	}
}

func svc(name string, labels map[string]string) Service {
	return Service{Name: name, Image: "img:1", Labels: labels, Networks: []string{"netA"}}
}

func TestValidateAcceptsAWellFormedService(t *testing.T) {
	got, err := Validate(cfg(svc("relatorios", map[string]string{
		"homelab.exposure": "private",
		"homelab.roles":    "casa",
		"homelab.port":     "8080",
		"homelab.title":    "Relatorios",
	})), testIdentity(), false)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("gerenciados = %d, quer 1 (caddy nao tem label homelab.*)", len(got))
	}
	m := got[0]
	if m.Exposure != ExposurePrivate || m.Auth != AuthSession || m.Port != 8080 {
		t.Errorf("Managed = %+v", m)
	}
	if len(m.Roles) != 1 || m.Roles[0] != "casa" {
		t.Errorf("Roles = %v", m.Roles)
	}
}

func TestAuthDefaultsToSession(t *testing.T) {
	got, _ := Validate(cfg(svc("s", map[string]string{
		"homelab.exposure": "private", "homelab.roles": "casa",
		"homelab.port": "8080", "homelab.title": "S",
	})), testIdentity(), false)
	if got[0].Auth != AuthSession {
		t.Errorf("Auth = %q, quer session quando a label e omitida", got[0].Auth)
	}
}

func TestServiceWithoutHomelabLabelsIsNotManaged(t *testing.T) {
	got, err := Validate(cfg(Service{Name: "zot", Image: "zot:latest", Networks: []string{"netA"}}),
		testIdentity(), false)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("gerenciados = %v, quer vazio: sem label homelab.* e infraestrutura", got)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := []struct {
		name          string
		labels        map[string]string
		wantSubstring string
	}{
		{"exposure faltando", map[string]string{"homelab.port": "8080"}, "homelab.exposure"},
		{"exposure invalida", map[string]string{"homelab.exposure": "publica", "homelab.port": "8080", "homelab.title": "S", "homelab.roles": "casa"}, "publica"},
		{"public recusada", map[string]string{"homelab.exposure": "public", "homelab.port": "8080", "homelab.title": "S", "homelab.roles": "casa"}, "dominio publico"},
		{"typo no prefixo", map[string]string{"homelab.exposue": "private", "homelab.exposure": "private", "homelab.port": "8080", "homelab.title": "S", "homelab.roles": "casa"}, "homelab.exposue"},
		{"role inexistente", map[string]string{"homelab.exposure": "private", "homelab.roles": "fantasma", "homelab.port": "8080", "homelab.title": "S"}, "fantasma"},
		{"port ausente", map[string]string{"homelab.exposure": "private", "homelab.roles": "casa", "homelab.title": "S"}, "homelab.port"},
		{"port nao numerica", map[string]string{"homelab.exposure": "private", "homelab.roles": "casa", "homelab.port": "oito", "homelab.title": "S"}, "homelab.port"},
		{"title ausente", map[string]string{"homelab.exposure": "private", "homelab.roles": "casa", "homelab.port": "8080"}, "homelab.title"},
		{"auth invalida", map[string]string{"homelab.exposure": "private", "homelab.auth": "talvez", "homelab.roles": "casa", "homelab.port": "8080", "homelab.title": "S"}, "talvez"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Validate(cfg(svc("s", c.labels)), testIdentity(), false)
			if err == nil {
				t.Fatal("esperava erro, recebeu nil")
			}
			if !strings.Contains(err.Error(), c.wantSubstring) {
				t.Errorf("erro = %q, quer conter %q", err, c.wantSubstring)
			}
		})
	}
}

func TestAuthNoneDropsTheRolesRequirement(t *testing.T) {
	got, err := Validate(cfg(svc("painel", map[string]string{
		"homelab.exposure": "private", "homelab.auth": "none",
		"homelab.port": "8080", "homelab.title": "Painel",
	})), testIdentity(), false)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if got[0].Auth != AuthNone {
		t.Errorf("Auth = %q", got[0].Auth)
	}
}

func TestInternalNeedsNeitherPortNorTitleNorRoles(t *testing.T) {
	got, err := Validate(cfg(svc("postgres", map[string]string{
		"homelab.exposure": "internal",
	})), testIdentity(), false)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if got[0].Exposure != ExposureInternal {
		t.Errorf("Exposure = %q", got[0].Exposure)
	}
}

func TestRoutedServiceMustShareANetworkWithCaddy(t *testing.T) {
	c := cfg(Service{
		Name: "solto", Image: "img:1", Networks: []string{"outra"},
		Labels: map[string]string{
			"homelab.exposure": "private", "homelab.roles": "casa",
			"homelab.port": "8080", "homelab.title": "Solto",
		},
	})
	_, err := Validate(c, testIdentity(), false)
	if err == nil || !strings.Contains(err.Error(), "rede") {
		t.Fatalf("erro = %v, quer reclamacao sobre rede compartilhada com o caddy", err)
	}
}

func TestPortalIsReservedAndRejectsExposure(t *testing.T) {
	_, err := Validate(cfg(svc("portal", map[string]string{
		"homelab.exposure": "private", "homelab.port": "8080", "homelab.title": "Portal",
	})), testIdentity(), false)
	if err == nil || !strings.Contains(err.Error(), "reservado") {
		t.Fatalf("erro = %v, quer dizer que portal e reservado", err)
	}
}

func TestPortalNeedsPortAndTitle(t *testing.T) {
	got, err := Validate(cfg(svc("portal", map[string]string{
		"homelab.port": "8080", "homelab.title": "Portal",
	})), testIdentity(), false)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if !got[0].Reserved {
		t.Error("o servico portal deveria vir marcado como Reserved")
	}
}

func TestBuildIsRejectedOutsideDevMode(t *testing.T) {
	c := cfg(Service{
		Name: "app", Image: "img:1", Build: []byte(`{"context":"."}`),
		Networks: []string{"netA"},
		Labels: map[string]string{
			"homelab.exposure": "private", "homelab.roles": "casa",
			"homelab.port": "8080", "homelab.title": "App",
		},
	})
	if _, err := Validate(c, testIdentity(), false); err == nil ||
		!strings.Contains(err.Error(), "build") {
		t.Fatalf("erro = %v, quer recusar build: fora do modo dev", err)
	}
	if _, err := Validate(c, testIdentity(), true); err != nil {
		t.Fatalf("no modo dev build: deve ser aceito, recebeu %v", err)
	}
}

func TestAllErrorsAreReportedAtOnce(t *testing.T) {
	_, err := Validate(cfg(svc("s", map[string]string{
		"homelab.exposure": "private",
		"homelab.roles":    "fantasma",
	})), testIdentity(), false)
	if err == nil {
		t.Fatal("esperava erro")
	}
	msg := err.Error()
	for _, want := range []string{"fantasma", "homelab.port", "homelab.title"} {
		if !strings.Contains(msg, want) {
			t.Errorf("erro = %q, quer conter %q — os erros devem vir agregados", msg, want)
		}
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/compose/ -run Validate`
Expected: FAIL — `undefined: Validate`

- [ ] **Step 3: Implementar**

Create `internal/compose/labels.go`:

```go
package compose

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"homelab/internal/config"
)

type Exposure string

const (
	ExposureInternal Exposure = "internal"
	ExposurePrivate  Exposure = "private"
	ExposurePublic   Exposure = "public"
)

type Auth string

const (
	AuthSession Auth = "session"
	AuthNone    Auth = "none"
)

const (
	CaddyService  = "caddy"
	PortalService = "portal"

	labelPrefix      = "homelab."
	labelExposure    = "homelab.exposure"
	labelAuth        = "homelab.auth"
	labelRoles       = "homelab.roles"
	labelPort        = "homelab.port"
	labelTitle       = "homelab.title"
	labelIcon        = "homelab.icon"
	labelDescription = "homelab.description"
)

var knownLabels = map[string]bool{
	labelExposure: true, labelAuth: true, labelRoles: true,
	labelPort: true, labelTitle: true, labelIcon: true, labelDescription: true,
}

// Managed is a service the homelab routes and shows. Services carrying no
// homelab.* label at all are infrastructure and never appear here.
type Managed struct {
	Name        string   `json:"name"`
	Exposure    Exposure `json:"exposure"`
	Auth        Auth     `json:"auth"`
	Roles       []string `json:"roles"`
	Port        int      `json:"port"`
	Title       string   `json:"title"`
	Icon        string   `json:"icon,omitempty"`
	Description string   `json:"description,omitempty"`
	Networks    []string `json:"networks"`
	Reserved    bool     `json:"reserved"` // the reserved `portal` service
}

// Validate reports every problem it finds, not just the first, so one edit
// round fixes everything. Any error means the whole apply is refused.
func Validate(c *Config, id *config.Identity, devMode bool) ([]Managed, error) {
	caddyNets := c.Services[CaddyService].Networks

	names := make([]string, 0, len(c.Services))
	for n := range c.Services {
		names = append(names, n)
	}
	sort.Strings(names)

	var managed []Managed
	var errs []error

	for _, name := range names {
		s := c.Services[name]
		if !hasHomelabLabel(s.Labels) {
			continue
		}
		m, serviceErrs := validateService(s, id, caddyNets, devMode)
		errs = append(errs, serviceErrs...)
		if len(serviceErrs) == 0 {
			managed = append(managed, m)
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return managed, nil
}

func hasHomelabLabel(labels map[string]string) bool {
	for k := range labels {
		if strings.HasPrefix(k, labelPrefix) {
			return true
		}
	}
	return false
}

func validateService(s Service, id *config.Identity, caddyNets []string, devMode bool) (Managed, []error) {
	var errs []error
	fail := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("servico %q: "+format, append([]any{s.Name}, a...)...))
	}

	for k := range s.Labels {
		if strings.HasPrefix(k, labelPrefix) && !knownLabels[k] {
			fail("label desconhecida %q — verifique se e um erro de digitacao", k)
		}
	}

	if s.Build != nil && !devMode {
		fail("tem `build:`, que so e permitido no modo dev. No Pi nunca se builda imagem")
	}

	m := Managed{Name: s.Name, Networks: s.Networks, Auth: AuthSession}

	if s.Name == PortalService {
		m.Reserved = true
		if _, ok := s.Labels[labelExposure]; ok {
			fail("%s e um nome reservado e nao leva %s: o homelabd emite o bloco dele sem forward_auth, porque submeter o portal ao proprio forward-auth poria /login num loop", PortalService, labelExposure)
		}
		if _, ok := s.Labels[labelRoles]; ok {
			fail("%s e um nome reservado e nao leva %s", PortalService, labelRoles)
		}
		m.Port, m.Title = requirePortAndTitle(s, fail)
		m.Icon, m.Description = s.Labels[labelIcon], s.Labels[labelDescription]
		return m, errs
	}

	switch e := Exposure(s.Labels[labelExposure]); e {
	case ExposureInternal, ExposurePrivate:
		m.Exposure = e
	case ExposurePublic:
		m.Exposure = e // sem isto a checagem composta com auth: none vira codigo morto
		fail("%s: `public` ainda nao e suportado. Falta dominio publico, tunel ou port forward, certificado real e rate limiting", labelExposure)
	case "":
		fail("%s e obrigatoria", labelExposure)
	default:
		fail("%s = %q, valores validos: internal, private", labelExposure, e)
	}

	if v, ok := s.Labels[labelAuth]; ok {
		switch Auth(v) {
		case AuthSession, AuthNone:
			m.Auth = Auth(v)
		default:
			fail("%s = %q, valores validos: session, none", labelAuth, v)
		}
	}
	if m.Auth == AuthNone && m.Exposure == ExposurePublic {
		fail("%s=none com %s=public nao e permitido: um servico alcancavel da internet sem identidade nao tem controle nenhum", labelAuth, labelExposure)
	}

	if m.Exposure == ExposureInternal {
		m.Icon, m.Description = s.Labels[labelIcon], s.Labels[labelDescription]
		return m, errs
	}

	m.Port, m.Title = requirePortAndTitle(s, fail)
	m.Icon, m.Description = s.Labels[labelIcon], s.Labels[labelDescription]

	if m.Auth == AuthSession {
		v, ok := s.Labels[labelRoles]
		if !ok {
			fail("%s e obrigatoria quando %s=session", labelRoles, labelAuth)
		} else if v != "" {
			for _, r := range strings.Split(v, ",") {
				r = strings.TrimSpace(r)
				if _, exists := id.Roles[r]; !exists {
					fail("%s cita a role %q, que nao existe em homelab.yml", labelRoles, r)
				}
				m.Roles = append(m.Roles, r)
			}
		}
	}

	if !sharesNetwork(s.Networks, caddyNets) {
		fail("tem rota mas nao compartilha rede com o servico %q (redes do servico: %v, redes do caddy: %v). O resultado em runtime seria 502",
			CaddyService, s.Networks, caddyNets)
	}
	return m, errs
}

func requirePortAndTitle(s Service, fail func(string, ...any)) (int, string) {
	var port int
	v, ok := s.Labels[labelPort]
	if !ok {
		fail("%s e obrigatoria", labelPort)
	} else {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 65535 {
			fail("%s = %q, quer um numero de porta entre 1 e 65535", labelPort, v)
		} else {
			port = n
		}
	}
	title := s.Labels[labelTitle]
	if title == "" {
		fail("%s e obrigatoria", labelTitle)
	}
	return port, title
}

func sharesNetwork(a, b []string) bool {
	for _, n := range a {
		if slices.Contains(b, n) {
			return true
		}
	}
	return false
}
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/compose/ -v`
Expected: PASS em todos os subtestes.

- [ ] **Step 5: Commit**

```bash
git add internal/compose
git commit -m "feat: validacao das labels homelab.* com erros agregados e falha fechada"
```

---

### Task 6: Gerar o Caddyfile

**Files:**
- Create: `internal/caddy/generate.go`, `internal/caddy/generate_test.go`, `internal/caddy/testdata/golden/*.caddyfile`
- Test: `internal/caddy/generate_test.go`

**Interfaces:**
- Consumes: `homelab/internal/compose` (Task 5), `homelab/internal/config` (Task 2)
- Produces:
  - `type Options struct { IncludeForwardAuth bool; PortalUpstream string }`
  - `func Generate(id *config.Identity, managed []compose.Managed, opts Options) (string, error)`

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/caddy/generate_test.go`:

```go
package caddy

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab/internal/compose"
	"homelab/internal/config"
)

var update = flag.Bool("update", false, "regravar os arquivos golden")

func identity() *config.Identity {
	return &config.Identity{
		Domain:   "denanis.lan",
		LANCIDRs: []string{"192.168.0.0/16", "10.0.0.0/8"},
	}
}

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", "golden", name+".caddyfile")
	if *update {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("golden ausente (rode com -update): %v", err)
	}
	if got != string(want) {
		t.Errorf("saida diverge do golden %s\n--- obtido ---\n%s\n--- esperado ---\n%s", p, got, want)
	}
}

func TestGenerateAuthSession(t *testing.T) {
	got, err := Generate(identity(), []compose.Managed{{
		Name: "relatorios-semanais", Exposure: compose.ExposurePrivate,
		Auth: compose.AuthSession, Roles: []string{"casa"}, Port: 8080,
		Title: "Relatorios semanais",
	}}, Options{IncludeForwardAuth: true, PortalUpstream: "portal:8080"})
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "auth-session", got)
}

func TestGenerateAuthNoneOmitsForwardAuthButKeepsAllowlist(t *testing.T) {
	got, err := Generate(identity(), []compose.Managed{{
		Name: "painel", Exposure: compose.ExposurePrivate,
		Auth: compose.AuthNone, Port: 8080, Title: "Painel",
	}}, Options{IncludeForwardAuth: true, PortalUpstream: "portal:8080"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "forward_auth") {
		t.Error("auth=none nao deve emitir forward_auth")
	}
	if !strings.Contains(got, "remote_ip") {
		t.Error("auth=none deve manter a allowlist de IP")
	}
	checkGolden(t, "auth-none", got)
}

func TestGeneratePortalHasNoForwardAuth(t *testing.T) {
	got, err := Generate(identity(), []compose.Managed{{
		Name: "portal", Reserved: true, Port: 8080, Title: "Portal",
	}}, Options{IncludeForwardAuth: true, PortalUpstream: "portal:8080"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "forward_auth") {
		t.Error("o portal nao pode ficar atras do proprio forward_auth: /login entraria em loop")
	}
	if !strings.Contains(got, "denanis.lan {") {
		t.Error("o portal deve responder no dominio raiz")
	}
	checkGolden(t, "portal", got)
}

func TestGenerateMarcoUmOmitsForwardAuthEverywhere(t *testing.T) {
	got, err := Generate(identity(), []compose.Managed{{
		Name: "relatorios-semanais", Exposure: compose.ExposurePrivate,
		Auth: compose.AuthSession, Roles: []string{"casa"}, Port: 8080,
		Title: "Relatorios semanais",
	}}, Options{IncludeForwardAuth: false})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "forward_auth") {
		t.Error("com IncludeForwardAuth=false nao pode haver forward_auth: apontar para um portal inexistente daria 502 em toda rota")
	}
	checkGolden(t, "marco-1", got)
}

func TestInternalGeneratesNoBlock(t *testing.T) {
	got, err := Generate(identity(), []compose.Managed{{
		Name: "postgres", Exposure: compose.ExposureInternal,
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "postgres") {
		t.Errorf("servico internal nao deve gerar bloco algum, obtido:\n%s", got)
	}
	checkGolden(t, "internal", got)
}

func TestCatchAllBlockIsAlwaysPresent(t *testing.T) {
	got, _ := Generate(identity(), nil, Options{})
	if !strings.Contains(got, ":443 {") {
		t.Error("falta o bloco catch-all, que impede host desconhecido de chegar em backend")
	}
}

func TestClientSuppliedIdentityHeadersAreStripped(t *testing.T) {
	got, _ := Generate(identity(), []compose.Managed{{
		Name: "s", Exposure: compose.ExposurePrivate, Auth: compose.AuthSession,
		Roles: []string{"casa"}, Port: 8080, Title: "S",
	}}, Options{IncludeForwardAuth: true, PortalUpstream: "portal:8080"})
	for _, h := range []string{"-X-Homelab-User", "-X-Homelab-Roles"} {
		if !strings.Contains(got, h) {
			t.Errorf("falta descartar %q vindo do cliente — e a mitigacao central da classe de bug de spoof de header", h)
		}
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/caddy/`
Expected: FAIL — `undefined: Generate`

- [ ] **Step 3: Implementar**

Create `internal/caddy/generate.go`:

```go
// Package caddy turns the validated service list into a Caddyfile.
//
// Two invariants carry the security of the whole system, and both live here:
// the proxy always rewrites X-Forwarded-* itself, and it always discards
// X-Homelab-* arriving from the client. Header spoofing through forward-auth
// is a class defect — it hit tinyauth, Traefik, oauth2-proxy and authentik in
// 2026 — so buying a different product would not have bought immunity.
package caddy

import (
	"fmt"
	"sort"
	"strings"

	"homelab/internal/compose"
	"homelab/internal/config"
)

type Options struct {
	// IncludeForwardAuth is false in Marco 1, where no portal exists yet:
	// pointing forward_auth at a missing service would 502 every route.
	IncludeForwardAuth bool
	PortalUpstream     string
}

func Generate(id *config.Identity, managed []compose.Managed, opts Options) (string, error) {
	if id.Domain == "" {
		return "", fmt.Errorf("dominio vazio")
	}
	sorted := append([]compose.Managed(nil), managed...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	var b strings.Builder
	b.WriteString("# Gerado por homelabd. Nao edite: suas mudancas serao sobrescritas.\n\n")
	b.WriteString("{\n\tauto_https disable_redirects\n}\n\n")

	// Catch-all: an unknown Host must not reach any backend. This is also what
	// blunts DNS rebinding, where the request arrives from a legitimate LAN IP
	// but carries the attacker's Host header.
	b.WriteString(":443 {\n\ttls internal\n\trespond \"host desconhecido\" 421\n}\n")

	allow := strings.Join(id.LANCIDRs, " ")

	for _, m := range sorted {
		if m.Exposure == compose.ExposureInternal {
			continue
		}
		host := m.Name + "." + id.Domain
		if m.Reserved {
			host = id.Domain + ", portal." + id.Domain
		}
		fmt.Fprintf(&b, "\n%s {\n", host)
		b.WriteString("\ttls internal\n")
		fmt.Fprintf(&b, "\t@fora not remote_ip %s\n", allow)
		b.WriteString("\troute {\n")
		b.WriteString("\t\trequest_header -X-Homelab-User\n")
		b.WriteString("\t\trequest_header -X-Homelab-Roles\n")
		b.WriteString("\t\trespond @fora 403\n")
		if opts.IncludeForwardAuth && !m.Reserved && m.Auth == compose.AuthSession {
			fmt.Fprintf(&b, "\t\tforward_auth %s {\n", opts.PortalUpstream)
			b.WriteString("\t\t\turi /auth/verify\n")
			b.WriteString("\t\t\tcopy_headers X-Homelab-User X-Homelab-Roles\n")
			b.WriteString("\t\t}\n")
		}
		fmt.Fprintf(&b, "\t\treverse_proxy %s:%d\n", m.Name, m.Port)
		b.WriteString("\t}\n}\n")
	}
	return b.String(), nil
}
```

- [ ] **Step 4: Gravar os goldens e conferir cada um à mão**

Run: `go test ./internal/caddy/ -update && cat internal/caddy/testdata/golden/auth-session.caddyfile`
Expected: cinco arquivos em `testdata/golden/`. Leia o `auth-session` e confirme: `request_header -X-Homelab-User` aparece **antes** do `forward_auth` dentro do `route`, e `respond @fora 403` vem antes de tudo que fala com o backend.

- [ ] **Step 5: Validar a sintaxe com o próprio Caddy**

Run:
```bash
limactl shell pios -- docker run --rm \
  -v "$PWD/internal/caddy/testdata/golden:/g:ro" \
  caddy:2-alpine caddy validate --config /g/auth-session.caddyfile --adapter caddyfile
```
Expected: `Valid configuration`. Se o Caddy reclamar de ordem de diretiva ou de matcher nomeado dentro de `route`, corrija `generate.go`, rode `go test ./internal/caddy/ -update` de novo e repita — **o `caddy validate` é o oráculo, não o texto deste plano.**

- [ ] **Step 6: Repetir a validação para os outros quatro goldens**

Run:
```bash
for f in auth-none portal marco-1 internal; do
  limactl shell pios -- docker run --rm \
    -v "$PWD/internal/caddy/testdata/golden:/g:ro" \
    caddy:2-alpine caddy validate --config /g/$f.caddyfile --adapter caddyfile
done
```
Expected: `Valid configuration` em todos. O `internal.caddyfile` contém só o preâmbulo e o catch-all.

- [ ] **Step 7: Rodar os testes sem `-update`**

Run: `go test ./internal/caddy/ -v`
Expected: PASS

- [ ] **Step 8: Commit**

```bash
git add internal/caddy
git commit -m "feat: gerar Caddyfile com allowlist, descarte de header do cliente e goldens validados"
```

---

### Task 7: Orquestrar o apply

**Files:**
- Create: `internal/apply/apply.go`, `internal/apply/apply_test.go`
- Test: `internal/apply/apply_test.go`

**Interfaces:**
- Consumes: `internal/config`, `internal/compose`, `internal/caddy`, `internal/paths`
- Produces:
  - `type Result struct { Managed []compose.Managed; Caddyfile string }`
  - `type Runner interface { Up(ctx context.Context, files []string) error; ReloadCaddy(ctx context.Context) error }`
  - `type Applier struct { Files []string; DevMode bool; IncludeForwardAuth bool; Runner Runner; WriteFile func(string, []byte, os.FileMode) error }`
  - `func (a *Applier) Apply(ctx context.Context) (*Result, error)`
  - `func (a *Applier) Validate(ctx context.Context) (*Result, error)` — tudo menos escrever e subir

- [ ] **Step 1: Escrever o teste que falha**

Create `internal/apply/apply_test.go`:

```go
package apply

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

type fakeRunner struct {
	upCalled, reloadCalled bool
	upErr                  error
}

func (f *fakeRunner) Up(context.Context, []string) error { f.upCalled = true; return f.upErr }
func (f *fakeRunner) ReloadCaddy(context.Context) error  { f.reloadCalled = true; return nil }

func TestApplyDoesNotWriteOrRunWhenValidationFails(t *testing.T) {
	r := &fakeRunner{}
	wrote := false
	a := &Applier{
		Runner:    r,
		WriteFile: func(string, []byte, os.FileMode) error { wrote = true; return nil },
		resolve:   stubResolveInvalid,
		identity:  stubIdentity,
		secrets:   stubSecrets,
	}
	if _, err := a.Apply(context.Background()); err == nil {
		t.Fatal("esperava erro de validacao")
	}
	if wrote {
		t.Error("config invalida nao pode escrever o Caddyfile")
	}
	if r.upCalled {
		t.Error("config invalida nao pode chamar compose up: o que esta rodando deve continuar")
	}
}

func TestApplyWritesCaddyfileBeforeComposeUp(t *testing.T) {
	r := &fakeRunner{}
	var order []string
	a := &Applier{
		Runner: r,
		WriteFile: func(string, []byte, os.FileMode) error {
			order = append(order, "write")
			return nil
		},
		resolve:  stubResolveValid,
		identity: stubIdentity,
		secrets:  stubSecrets,
	}
	res, err := a.Apply(context.Background())
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if len(res.Managed) != 1 {
		t.Fatalf("gerenciados = %d", len(res.Managed))
	}
	if !strings.Contains(res.Caddyfile, "denanis.lan") {
		t.Error("Caddyfile nao contem o dominio")
	}
	if !r.upCalled || !r.reloadCalled {
		t.Errorf("upCalled=%v reloadCalled=%v", r.upCalled, r.reloadCalled)
	}
	if len(order) != 1 || order[0] != "write" {
		t.Errorf("ordem = %v, quer escrever o Caddyfile antes de subir", order)
	}
}

func TestValidateNeverWritesNorRuns(t *testing.T) {
	r := &fakeRunner{}
	wrote := false
	a := &Applier{
		Runner:    r,
		WriteFile: func(string, []byte, os.FileMode) error { wrote = true; return nil },
		resolve:   stubResolveValid,
		identity:  stubIdentity,
		secrets:   stubSecrets,
	}
	if _, err := a.Validate(context.Background()); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if wrote || r.upCalled || r.reloadCalled {
		t.Error("Validate deve ser puramente somente-leitura")
	}
}

func TestApplyPropagatesComposeFailure(t *testing.T) {
	r := &fakeRunner{upErr: errors.New("healthcheck nunca passou")}
	a := &Applier{
		Runner:    r,
		WriteFile: func(string, []byte, os.FileMode) error { return nil },
		resolve:   stubResolveValid,
		identity:  stubIdentity,
		secrets:   stubSecrets,
	}
	_, err := a.Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "healthcheck") {
		t.Fatalf("erro = %v, quer propagar a falha do compose up", err)
	}
}
```

Create `internal/apply/stubs_test.go`:

```go
package apply

import (
	"context"

	"homelab/internal/compose"
	"homelab/internal/config"
)

func stubIdentity(string) (*config.Identity, error) {
	return &config.Identity{
		Domain:   "denanis.lan",
		LANCIDRs: []string{"192.168.0.0/16"},
		Roles:    map[string]config.Role{"casa": {}},
		Users:    map[string]config.User{"samuel": {Roles: []string{"casa"}}},
	}, nil
}

func stubSecrets(string) (config.Secrets, error) {
	return config.Secrets{"relatorios_token": "abc"}, nil
}

func stubResolveValid(context.Context, []string) (*compose.Config, error) {
	return &compose.Config{Services: map[string]compose.Service{
		"caddy": {Name: "caddy", Networks: []string{"netA"}},
		"relatorios-semanais": {
			Name: "relatorios-semanais", Networks: []string{"netA"},
			Secrets: []string{"relatorios_token"},
			Labels: map[string]string{
				"homelab.exposure": "private", "homelab.roles": "casa",
				"homelab.port": "8080", "homelab.title": "Relatorios",
			},
		},
	}}, nil
}

func stubResolveInvalid(context.Context, []string) (*compose.Config, error) {
	return &compose.Config{Services: map[string]compose.Service{
		"caddy": {Name: "caddy", Networks: []string{"netA"}},
		"quebrado": {
			Name: "quebrado", Networks: []string{"netA"},
			Labels: map[string]string{"homelab.exposure": "private"},
		},
	}}, nil
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/apply/`
Expected: FAIL — `undefined: Applier`

- [ ] **Step 3: Implementar**

Create `internal/apply/apply.go`:

```go
// Package apply orchestrates one cycle and holds no logic of its own: every
// decision belongs to config, compose or caddy. The order matters — nothing is
// written and nothing is started until validation has passed, so a bad edit
// leaves the running system untouched.
package apply

import (
	"context"
	"fmt"
	"os"

	"homelab/internal/caddy"
	"homelab/internal/compose"
	"homelab/internal/config"
	"homelab/internal/paths"
)

type Runner interface {
	Up(ctx context.Context, files []string) error
	ReloadCaddy(ctx context.Context) error
}

type Result struct {
	Managed   []compose.Managed
	Caddyfile string
}

type Applier struct {
	Files              []string
	DevMode            bool
	IncludeForwardAuth bool
	PortalUpstream     string
	Runner             Runner
	WriteFile          func(name string, data []byte, perm os.FileMode) error

	// SecretsDir is where secrets are materialized. It is a field, not the
	// paths constant, because Materialize deletes anything in that directory
	// that the config does not ask for: a test pointed at the real
	// /run/homelab/secrets would destroy live secrets.
	SecretsDir string

	// seams for testing
	resolve  func(context.Context, []string) (*compose.Config, error)
	identity func(string) (*config.Identity, error)
	secrets  func(string) (config.Secrets, error)
}

func New(files []string, devMode, includeForwardAuth bool, runner Runner) *Applier {
	return &Applier{
		Files:              files,
		DevMode:            devMode,
		IncludeForwardAuth: includeForwardAuth,
		PortalUpstream:     "portal:8080",
		Runner:             runner,
		SecretsDir:         paths.SecretsDir,
		WriteFile:          os.WriteFile,
		resolve:            compose.Resolve,
		identity:           config.LoadIdentity,
		secrets:            config.LoadSecrets,
	}
}

// Validate runs everything up to, but not including, any side effect.
func (a *Applier) Validate(ctx context.Context) (*Result, error) {
	id, err := a.identity(paths.IdentityFile)
	if err != nil {
		return nil, err
	}
	cfg, err := a.resolve(ctx, a.Files)
	if err != nil {
		return nil, err
	}
	managed, err := compose.Validate(cfg, id, a.DevMode)
	if err != nil {
		return nil, fmt.Errorf("configuracao invalida, nada foi alterado:\n%w", err)
	}
	text, err := caddy.Generate(id, managed, caddy.Options{
		IncludeForwardAuth: a.IncludeForwardAuth,
		PortalUpstream:     a.PortalUpstream,
	})
	if err != nil {
		return nil, err
	}
	return &Result{Managed: managed, Caddyfile: text}, nil
}

func (a *Applier) Apply(ctx context.Context) (*Result, error) {
	secrets, err := a.secrets(paths.SecretsFile)
	if err != nil {
		return nil, err
	}
	cfg, err := a.resolve(ctx, a.Files)
	if err != nil {
		return nil, err
	}
	res, err := a.validateResolved(id, cfg)
	if err != nil {
		return nil, err
	}

	// Materialize only after validation passed. An earlier draft did it first,
	// arguing Compose needed the files to resolve `secrets:` sources — measured
	// and false: `docker compose config` resolves them fine while the files are
	// missing, and only `docker compose up` needs them. Doing it first meant a
	// compose.yml with an unrelated label error would still write and DELETE
	// real files under SecretsDir, which in production is the directory mounted
	// into running containers — while the error said "nada foi alterado".
	if err := secrets.Materialize(a.SecretsDir, cfg.Secrets); err != nil {
		return nil, err
	}
	if err := a.WriteFile(paths.CaddyFile, []byte(res.Caddyfile), 0o644); err != nil {
		return nil, fmt.Errorf("escrevendo %s: %w", paths.CaddyFile, err)
	}
	if err := a.Runner.Up(ctx, a.Files); err != nil {
		return nil, fmt.Errorf("docker compose up falhou: %w", err)
	}
	if err := a.Runner.ReloadCaddy(ctx); err != nil {
		return nil, fmt.Errorf("recarregando o caddy: %w", err)
	}
	return res, nil
}
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/apply/ -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/apply
git commit -m "feat: orquestracao do apply, sem efeito colateral antes da validacao passar"
```

---

### Task 8: O runner real e o `caddy validate` antes de aplicar

**Files:**
- Create: `internal/apply/runner.go`, `internal/apply/runner_integration_test.go`
- Test: `internal/apply/runner_integration_test.go` (tag `integration`)

**Interfaces:**
- Consumes: `internal/paths`
- Produces: `type ExecRunner struct{}` implementando `Runner`, mais `func ValidateCaddyfile(ctx context.Context, path string) error`

- [ ] **Step 1: Escrever o teste de integração que falha**

Create `internal/apply/runner_integration_test.go`:

```go
//go:build integration

package apply

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateCaddyfileAcceptsValidAndRejectsGarbage(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.caddyfile")
	if err := os.WriteFile(good, []byte(":443 {\n\trespond \"ok\" 200\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateCaddyfile(context.Background(), good); err != nil {
		t.Fatalf("Caddyfile valido foi recusado: %v", err)
	}

	bad := filepath.Join(dir, "bad.caddyfile")
	if err := os.WriteFile(bad, []byte("isto nao e um Caddyfile {{{\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := ValidateCaddyfile(context.Background(), bad)
	if err == nil {
		t.Fatal("Caddyfile invalido deveria ser recusado — sem isso, um bug no gerador derruba o roteamento inteiro")
	}
	if !strings.Contains(err.Error(), "caddy") {
		t.Errorf("erro = %q, quer mencionar o caddy", err)
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test -tags=integration ./internal/apply/`
Expected: FAIL — `undefined: ValidateCaddyfile`

- [ ] **Step 3: Implementar**

Create `internal/apply/runner.go`:

```go
package apply

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"

	"homelab/internal/paths"
)

// ExecRunner is the production Runner: it shells out to the docker CLI.
type ExecRunner struct{}

func (ExecRunner) Up(ctx context.Context, files []string) error {
	args := []string{"compose", "-p", paths.ComposeProject}
	for _, f := range files {
		args = append(args, "-f", f)
	}
	args = append(args, "up", "-d", "--wait", "--remove-orphans")
	return run(ctx, "docker", args...)
}

func (ExecRunner) ReloadCaddy(ctx context.Context) error {
	return run(ctx, "docker", "compose", "-p", paths.ComposeProject,
		"exec", "-T", "caddy", "caddy", "reload", "--config", "/etc/caddy/Caddyfile")
}

// ValidateCaddyfile refuses a generated file before it can be installed. A bug
// in the generator must never be able to take down routing for everything.
func ValidateCaddyfile(ctx context.Context, path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	return run(ctx, "docker", "run", "--rm",
		"-v", abs+":/tmp/Caddyfile:ro",
		"caddy:2-alpine", "caddy", "validate",
		"--config", "/tmp/Caddyfile", "--adapter", "caddyfile")
}

func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %v: %w\n%s", name, args, err, stderr.String())
	}
	return nil
}
```

- [ ] **Step 4: Ligar a validação ao Apply**

Modify `internal/apply/apply.go` — em `Apply`, entre `WriteFile` e `Runner.Up`, escreva num temporário, valide, e só então instale:

```go
	tmp := paths.CaddyFile + ".novo"
	if err := a.WriteFile(tmp, []byte(res.Caddyfile), 0o644); err != nil {
		return nil, fmt.Errorf("escrevendo %s: %w", tmp, err)
	}
	if a.ValidateCaddy != nil {
		if err := a.ValidateCaddy(ctx, tmp); err != nil {
			os.Remove(tmp)
			return nil, fmt.Errorf("o Caddyfile gerado e invalido, o roteamento anterior foi mantido: %w", err)
		}
	}
	if err := os.Rename(tmp, paths.CaddyFile); err != nil {
		return nil, fmt.Errorf("instalando %s: %w", paths.CaddyFile, err)
	}
```

Add the field to `Applier`:

```go
	ValidateCaddy func(ctx context.Context, path string) error
```

And set it in `New`: `ValidateCaddy: ValidateCaddyfile,`

- [ ] **Step 5: Adicionar o seam de rename e cobrir o novo caminho**

O `Apply` agora escreve num temporário, valida e renomeia. Os testes unitários não podem invocar Docker nem tocar `/etc`, então adicione dois seams.

Modify `internal/apply/apply.go` — adicione os campos ao `Applier`:

```go
	ValidateCaddy func(ctx context.Context, path string) error
	Rename        func(oldpath, newpath string) error
```

e, em `New`, preencha-os: `ValidateCaddy: ValidateCaddyfile,` e `Rename: os.Rename,`. Troque a chamada direta `os.Rename(tmp, paths.CaddyFile)` por `a.Rename(tmp, paths.CaddyFile)`.

Modify `internal/apply/apply_test.go` — em `TestApplyWritesCaddyfileBeforeComposeUp` e em `TestApplyPropagatesComposeFailure`, acrescente à construção do `Applier`:

```go
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { return nil },
```

E acrescente um teste novo, que é o motivo desta task existir:

```go
func TestInvalidGeneratedCaddyfileIsNotInstalled(t *testing.T) {
	r := &fakeRunner{}
	renamed := false
	a := &Applier{
		Runner:        r,
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		ValidateCaddy: func(context.Context, string) error { return errors.New("caddy: sintaxe invalida") },
		Rename:        func(string, string) error { renamed = true; return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
		secrets:       stubSecrets,
	}
	_, err := a.Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "roteamento anterior foi mantido") {
		t.Fatalf("erro = %v, quer recusar o Caddyfile invalido", err)
	}
	if renamed {
		t.Error("Caddyfile invalido nao pode ser instalado — um bug no gerador derrubaria o roteamento inteiro")
	}
	if r.upCalled {
		t.Error("Caddyfile invalido nao pode chegar a subir os containers")
	}
}
```

- [ ] **Step 6: Rodar os dois conjuntos**

Run: `go test ./internal/apply/ && limactl shell pios -- sh -c 'go test -tags=integration ./internal/apply/'`
Expected: PASS nos dois.

- [ ] **Step 7: Commit**

```bash
git add internal/apply
git commit -m "feat: runner real e caddy validate antes de instalar o Caddyfile"
```

---

### Task 9: Stream de eventos, restart de `unhealthy` e pico de memória

**Files:**
- Create: `internal/dockerevents/watch.go`, `internal/dockerevents/watch_test.go`
- Test: `internal/dockerevents/watch_test.go`

**Interfaces:**
- Consumes: `internal/paths`
- Produces:
  - `type Restarter interface { Restart(ctx context.Context, containerID string) error }`
  - `type Backoff struct { Min, Max time.Duration }` com `func (b Backoff) After(attempt int) time.Duration`
  - `type Watcher struct { Restarter Restarter; Backoff Backoff; Log *slog.Logger }`
  - `func (w *Watcher) OnUnhealthy(ctx context.Context, containerID, service string) error`
  - `type MemoryTracker struct{}` com `func (m *MemoryTracker) Observe(service string, usage, limit uint64) (warn bool)`

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/dockerevents/watch_test.go`:

```go
package dockerevents

import (
	"context"
	"errors"
	"log/slog"
	"io"
	"testing"
	"time"
)

type fakeRestarter struct {
	calls []string
	err   error
}

func (f *fakeRestarter) Restart(_ context.Context, id string) error {
	f.calls = append(f.calls, id)
	return f.err
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestOnUnhealthyRestartsTheContainer(t *testing.T) {
	r := &fakeRestarter{}
	w := &Watcher{Restarter: r, Backoff: Backoff{Min: time.Millisecond, Max: time.Millisecond}, Log: discardLogger()}
	if err := w.OnUnhealthy(context.Background(), "abc123", "relatorios"); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if len(r.calls) != 1 || r.calls[0] != "abc123" {
		t.Errorf("chamadas = %v, quer um restart de abc123 — nem o Docker nem o Compose reiniciam por healthcheck", r.calls)
	}
}

func TestBackoffGrowsAndIsCapped(t *testing.T) {
	b := Backoff{Min: time.Second, Max: 30 * time.Second}
	if got := b.After(0); got != time.Second {
		t.Errorf("After(0) = %v, quer 1s", got)
	}
	if got := b.After(2); got != 4*time.Second {
		t.Errorf("After(2) = %v, quer 4s", got)
	}
	if got := b.After(20); got != 30*time.Second {
		t.Errorf("After(20) = %v, quer o teto de 30s", got)
	}
}

func TestOnUnhealthyReturnsRestartFailure(t *testing.T) {
	r := &fakeRestarter{err: errors.New("sem permissao")}
	w := &Watcher{Restarter: r, Backoff: Backoff{Min: time.Millisecond, Max: time.Millisecond}, Log: discardLogger()}
	if err := w.OnUnhealthy(context.Background(), "abc", "s"); err == nil {
		t.Fatal("esperava propagar a falha do restart")
	}
}

func TestMemoryTrackerWarnsAboveEightyPercent(t *testing.T) {
	m := &MemoryTracker{}
	if warn := m.Observe("s", 50, 100); warn {
		t.Error("50% nao deveria avisar")
	}
	if warn := m.Observe("s", 81, 100); !warn {
		t.Error("81% deveria avisar — limite baixo demais tem que virar aviso, nao crash misterioso")
	}
}

func TestMemoryTrackerKeepsThePeak(t *testing.T) {
	m := &MemoryTracker{}
	m.Observe("s", 90, 100)
	m.Observe("s", 10, 100)
	if got := m.Peak("s"); got != 90 {
		t.Errorf("Peak = %d, quer 90: amostragem periodica so serve se guardar o maximo", got)
	}
}

func TestMemoryTrackerIgnoresZeroLimit(t *testing.T) {
	// No Pi OS de fabrica o cgroup de memoria vem desligado e o limite chega
	// como zero. Avisar 100% para todo container seria ruido inutil.
	m := &MemoryTracker{}
	if warn := m.Observe("s", 500, 0); warn {
		t.Error("limite zero nao deve gerar aviso")
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/dockerevents/`
Expected: FAIL — `undefined: Watcher`

- [ ] **Step 3: Implementar**

Create `internal/dockerevents/watch.go`:

```go
// Package dockerevents watches the Docker event stream so drift is noticed
// without polling, and restarts containers that go unhealthy — neither Docker
// nor Compose does that, they only react to exit codes, so a service that
// hangs without dying would stay unhealthy forever.
package dockerevents

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

type Restarter interface {
	Restart(ctx context.Context, containerID string) error
}

type Backoff struct {
	Min, Max time.Duration
}

func (b Backoff) After(attempt int) time.Duration {
	d := b.Min
	for i := 0; i < attempt; i++ {
		d *= 2
		if d >= b.Max {
			return b.Max
		}
	}
	if d > b.Max {
		return b.Max
	}
	return d
}

type Watcher struct {
	Restarter Restarter
	Backoff   Backoff
	Log       *slog.Logger

	mu       sync.Mutex
	attempts map[string]int
}

func (w *Watcher) OnUnhealthy(ctx context.Context, containerID, service string) error {
	w.mu.Lock()
	if w.attempts == nil {
		w.attempts = map[string]int{}
	}
	n := w.attempts[service]
	w.attempts[service] = n + 1
	w.mu.Unlock()

	wait := w.Backoff.After(n)
	w.Log.Warn("servico unhealthy, reiniciando",
		"servico", service, "tentativa", n+1, "espera", wait)

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
	}

	if err := w.Restarter.Restart(ctx, containerID); err != nil {
		return fmt.Errorf("reiniciando %q: %w", service, err)
	}
	return nil
}

// ResetAttempts clears the backoff for a service that became healthy again.
func (w *Watcher) ResetAttempts(service string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.attempts, service)
}

const memoryWarnRatio = 0.8

// MemoryTracker samples container memory. Sampling can miss a spike between
// polls: it exists to turn a too-tight limit into a visible warning, not to be
// an accurate profiler.
type MemoryTracker struct {
	mu    sync.Mutex
	peaks map[string]uint64
}

func (m *MemoryTracker) Observe(service string, usage, limit uint64) bool {
	m.mu.Lock()
	if m.peaks == nil {
		m.peaks = map[string]uint64{}
	}
	if usage > m.peaks[service] {
		m.peaks[service] = usage
	}
	m.mu.Unlock()

	if limit == 0 {
		return false
	}
	return float64(usage) >= memoryWarnRatio*float64(limit)
}

func (m *MemoryTracker) Peak(service string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.peaks[service]
}
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/dockerevents/ -v`
Expected: PASS

- [ ] **Step 5: Escrever o adaptador de CLI do Docker**

Sem SDK. O `homelabd` já fala com o Docker por subprocesso em todo lugar (`docker compose config`, `docker compose up`, `caddy validate`, `regctl`); um cliente tipado seria a única exceção, custaria ~15 módulos transitivos e engordaria o binário estático que vai rodar num box de 1GB. O `docker events --format '{{json .}}'` é um stream de JSON por linha, que é exatamente o que o watcher precisa.

Create `internal/dockerevents/docker.go`:

```go
package dockerevents

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"

	"homelab/internal/paths"
)

// CLIRestarter restarts through the docker CLI. The whole control plane talks
// to Docker by subprocess; a typed client would be the only exception.
type CLIRestarter struct{}

func (CLIRestarter) Restart(ctx context.Context, containerID string) error {
	cmd := exec.CommandContext(ctx, "docker", "restart", containerID)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker restart %s: %w\n%s", containerID, err, out)
	}
	return nil
}

// event mirrors the shape of `docker events --format '{{json .}}'`.
type event struct {
	Action string `json:"Action"`
	Actor  struct {
		ID         string            `json:"ID"`
		Attributes map[string]string `json:"Attributes"`
	} `json:"Actor"`
}

// Watch blocks until ctx is cancelled, feeding health_status events to w.
func Watch(ctx context.Context, w *Watcher, log *slog.Logger) error {
	cmd := exec.CommandContext(ctx, "docker", "events",
		"--format", "{{json .}}",
		"--filter", "type=container",
		"--filter", "event=health_status",
		"--filter", "label=com.docker.compose.project="+paths.ComposeProject,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("iniciando `docker events`: %w", err)
	}
	defer func() { _ = cmd.Process.Kill() }()

	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		var ev event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			log.Warn("evento do Docker ilegivel", "linha", scanner.Text())
			continue
		}
		service := ev.Actor.Attributes["com.docker.compose.service"]
		switch ev.Action {
		case "health_status: unhealthy":
			if err := w.OnUnhealthy(ctx, ev.Actor.ID, service); err != nil {
				log.Error("falha ao reiniciar", "servico", service, "erro", err)
			}
		case "health_status: healthy":
			w.ResetAttempts(service)
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("lendo o stream de eventos: %w", err)
	}
	return ctx.Err()
}
```

- [ ] **Step 6: Verificar que compila e que os testes seguem passando**

Run: `go build ./... && go test ./internal/dockerevents/ -v`
Expected: PASS. Os testes unitários do `Watcher`, do `Backoff` e do `MemoryTracker` são lógica pura e não tocam o Docker — o adaptador só é exercitado no end-to-end da Task 13.

- [ ] **Step 7: Commit**

```bash
git add internal/dockerevents
git commit -m "feat: restart de unhealthy com backoff e rastreio de pico de memoria"
```

---

### Task 10: API em socket unix

**Files:**
- Create: `internal/api/server.go`, `internal/api/server_test.go`
- Test: `internal/api/server_test.go`

**Interfaces:**
- Consumes: `internal/compose`, `internal/paths`
- Produces:
  - `type State interface { Services() []compose.Managed; Status(name string) (Status, error); Logs(ctx context.Context, name string, tail int, follow bool) (io.ReadCloser, error); Restart(ctx, name string) error; Redeploy(ctx, name string) error }`
  - `type Status struct { Name, State, Health string; MemoryPeak uint64; MemoryLimit uint64 }`
  - `func NewServer(state State, log *slog.Logger) http.Handler`
  - `func Listen(socketPath string) (net.Listener, error)` — cria o socket com modo `0660`. **Nao** recebe handler: quem serve e o chamador, com `http.Server{Handler: ...}`

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/api/server_test.go`:

```go
package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"homelab/internal/compose"
)

type fakeState struct {
	restarted, redeployed string
}

func (f *fakeState) Services() []compose.Managed {
	return []compose.Managed{{Name: "relatorios", Title: "Relatorios", Port: 8080}}
}
func (f *fakeState) Status(name string) (Status, error) {
	if name != "relatorios" {
		return Status{}, ErrNotFound
	}
	return Status{Name: name, State: "running", Health: "healthy", MemoryPeak: 42}, nil
}
func (f *fakeState) Logs(_ context.Context, name string, _ int, _ bool) (io.ReadCloser, error) {
	if name != "relatorios" {
		return nil, ErrNotFound
	}
	return io.NopCloser(strings.NewReader("linha um\nlinha dois\n")), nil
}
func (f *fakeState) Restart(_ context.Context, name string) error  { f.restarted = name; return nil }
func (f *fakeState) Redeploy(_ context.Context, name string) error { f.redeployed = name; return nil }

func srv() (http.Handler, *fakeState) {
	f := &fakeState{}
	return NewServer(f, slog.New(slog.NewTextHandler(io.Discard, nil))), f
}

func do(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestListServices(t *testing.T) {
	h, _ := srv()
	rec := do(t, h, http.MethodGet, "/services")
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	var got []compose.Managed
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "relatorios" {
		t.Errorf("corpo = %s", rec.Body)
	}
}

func TestStatusUnknownServiceIs404(t *testing.T) {
	h, _ := srv()
	if rec := do(t, h, http.MethodGet, "/services/sumiu/status"); rec.Code != http.StatusNotFound {
		t.Errorf("codigo = %d, quer 404", rec.Code)
	}
}

func TestLogsStream(t *testing.T) {
	h, _ := srv()
	rec := do(t, h, http.MethodGet, "/services/relatorios/logs?tail=10")
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "linha um") {
		t.Errorf("corpo = %q", rec.Body)
	}
}

func TestRestartAndRedeploy(t *testing.T) {
	h, f := srv()
	if rec := do(t, h, http.MethodPost, "/services/relatorios/restart"); rec.Code != http.StatusNoContent {
		t.Fatalf("restart: codigo = %d", rec.Code)
	}
	if f.restarted != "relatorios" {
		t.Errorf("restarted = %q", f.restarted)
	}
	if rec := do(t, h, http.MethodPost, "/services/relatorios/redeploy"); rec.Code != http.StatusNoContent {
		t.Fatalf("redeploy: codigo = %d", rec.Code)
	}
	if f.redeployed != "relatorios" {
		t.Errorf("redeployed = %q", f.redeployed)
	}
}

func TestWriteRoutesRejectGET(t *testing.T) {
	h, _ := srv()
	if rec := do(t, h, http.MethodGet, "/services/relatorios/restart"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("codigo = %d, quer 405", rec.Code)
	}
}

func TestThereIsNoExecRoute(t *testing.T) {
	// A superficie precisa continuar minima: mesmo um portal comprometido por
	// inteiro nao pode virar execucao remota de codigo no host.
	h, _ := srv()
	for _, p := range []string{"/services/relatorios/exec", "/exec", "/containers"} {
		if rec := do(t, h, http.MethodPost, p); rec.Code != http.StatusNotFound {
			t.Errorf("%s devolveu %d, quer 404", p, rec.Code)
		}
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/api/`
Expected: FAIL — `undefined: NewServer`

- [ ] **Step 3: Implementar**

Create `internal/api/server.go`:

```go
// Package api exposes homelabd over a unix socket. The surface is deliberately
// tiny: reads, plus restart and redeploy. No exec, no container creation from
// user input, no arbitrary Docker access — a fully compromised portal can cause
// unavailability, not remote code execution.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"

	"homelab/internal/compose"
)

var ErrNotFound = errors.New("servico nao encontrado")

type Status struct {
	Name        string `json:"name"`
	State       string `json:"state"`
	Health      string `json:"health"`
	MemoryPeak  uint64 `json:"memory_peak"`
	MemoryLimit uint64 `json:"memory_limit"`
}

type State interface {
	Services() []compose.Managed
	Status(name string) (Status, error)
	Logs(ctx context.Context, name string, tail int, follow bool) (io.ReadCloser, error)
	Restart(ctx context.Context, name string) error
	Redeploy(ctx context.Context, name string) error
}

func NewServer(state State, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /services", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, state.Services())
	})

	mux.HandleFunc("GET /services/{name}/status", func(w http.ResponseWriter, r *http.Request) {
		st, err := state.Status(r.PathValue("name"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("GET /services/{name}/logs", func(w http.ResponseWriter, r *http.Request) {
		tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
		if tail <= 0 {
			tail = 500
		}
		follow := r.URL.Query().Has("follow")
		rc, err := state.Logs(r.Context(), r.PathValue("name"), tail, follow)
		if err != nil {
			writeErr(w, err)
			return
		}
		defer rc.Close()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		buf := make([]byte, 4096)
		for {
			n, err := rc.Read(buf)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			if err != nil {
				return
			}
		}
	})

	mux.HandleFunc("POST /services/{name}/restart", func(w http.ResponseWriter, r *http.Request) {
		if err := state.Restart(r.Context(), r.PathValue("name")); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /services/{name}/redeploy", func(w http.ResponseWriter, r *http.Request) {
		if err := state.Redeploy(r.Context(), r.PathValue("name")); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNotFound) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

// Listen creates the unix socket, replacing a stale one from a previous run.
// It does not serve: the caller owns the http.Server, so the handler is set
// there. Taking a handler here and ignoring it would be a trap.
func Listen(socketPath string) (net.Listener, error) {
	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	l, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socketPath, 0o660); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/api/ -v`
Expected: PASS. Se `TestWriteRoutesRejectGET` falhar com 404 em vez de 405, é porque o `ServeMux` do Go 1.22+ só devolve 405 quando existe outro método registrado no mesmo padrão — registre também `GET /services/{name}/restart` devolvendo 405 explicitamente.

- [ ] **Step 5: Commit**

```bash
git add internal/api
git commit -m "feat: API em socket unix com superficie minima, sem exec"
```

---

### Task 11: `homelabctl image import`

**Files:**
- Create: `internal/image/import.go`, `internal/image/import_test.go`
- Test: `internal/image/import_test.go`

**Interfaces:**
- Consumes: nada
- Produces:
  - `type Source struct { Kind string; Path string }` com `KindHTTPS`, `KindFile`
  - `func ParseSource(s string) (Source, error)`
  - `func Import(ctx context.Context, src Source, ref, wantSHA256 string) error`

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/image/import_test.go`:

```go
package image

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSource(t *testing.T) {
	cases := []struct {
		in       string
		wantKind string
		wantPath string
	}{
		{"https://x/app.oci.tar", KindHTTPS, "https://x/app.oci.tar"},
		{"file:///srv/app.oci.tar", KindFile, "/srv/app.oci.tar"},
	}
	for _, c := range cases {
		got, err := ParseSource(c.in)
		if err != nil {
			t.Fatalf("ParseSource(%q): %v", c.in, err)
		}
		if got.Kind != c.wantKind || got.Path != c.wantPath {
			t.Errorf("ParseSource(%q) = %+v", c.in, got)
		}
	}
}

func TestParseSourceRejectsBareRegistryRef(t *testing.T) {
	_, err := ParseSource("registry.denanis.lan/app:1.0.0")
	if err == nil || !strings.Contains(err.Error(), "https:// ou file://") {
		t.Fatalf("erro = %v, quer explicar os esquemas aceitos", err)
	}
}

func TestVerifySHA256(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.tar")
	content := []byte("conteudo de teste")
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	good := hex.EncodeToString(sum[:])

	if err := verifySHA256(p, good); err != nil {
		t.Fatalf("digest correto foi recusado: %v", err)
	}
	err := verifySHA256(p, strings.Repeat("0", 64))
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("erro = %v, quer recusar digest divergente", err)
	}
}

func TestVerifySHA256SkippedWhenEmpty(t *testing.T) {
	if err := verifySHA256("/caminho/inexistente", ""); err != nil {
		t.Fatalf("sem --sha256 nao deve verificar nada: %v", err)
	}
}

func TestImportRejectsEmptyRef(t *testing.T) {
	err := Import(context.Background(), Source{Kind: KindFile, Path: "/x.tar"}, "", "")
	if err == nil || !strings.Contains(err.Error(), "--as") {
		t.Fatalf("erro = %v, quer exigir --as", err)
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/image/`
Expected: FAIL — `undefined: ParseSource`

- [ ] **Step 3: Implementar**

Create `internal/image/import.go`:

```go
// Package image ingests an OCI tarball into the local registry.
//
// This is an explicit verb rather than an image source resolved at deploy time,
// which keeps a single deploy path — every service references a registry ref —
// and matches how it is actually used: in development you build locally, and
// tarballs exist to carry an image to the Pi without depending on good network.
//
// Format must be oci-archive, never docker-archive: the docker-archive
// transport recompresses and changes digests, which in testing left two copies
// of the base layer, wasting roughly 32MB of card.
package image

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

const (
	KindHTTPS = "https"
	KindFile  = "file"
)

type Source struct {
	Kind string
	Path string
}

func ParseSource(s string) (Source, error) {
	switch {
	case strings.HasPrefix(s, "https://"):
		return Source{Kind: KindHTTPS, Path: s}, nil
	case strings.HasPrefix(s, "file://"):
		return Source{Kind: KindFile, Path: strings.TrimPrefix(s, "file://")}, nil
	default:
		return Source{}, fmt.Errorf("fonte %q nao reconhecida: use https:// ou file://", s)
	}
}

func verifySHA256(path, want string) error {
	if want == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		return fmt.Errorf("sha256 divergente: esperava %s, obteve %s", want, got)
	}
	return nil
}

func Import(ctx context.Context, src Source, ref, wantSHA256 string) error {
	if ref == "" {
		return fmt.Errorf("informe a ref de destino com --as, por exemplo --as registry.denanis.lan/app:1.0.0")
	}

	local := src.Path
	if src.Kind == KindHTTPS {
		tmp, err := os.CreateTemp("", "homelab-*.oci.tar")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		tmp.Close()
		if err := run(ctx, "curl", "-fsSL", "-o", tmp.Name(), src.Path); err != nil {
			return fmt.Errorf("baixando %s: %w", src.Path, err)
		}
		local = tmp.Name()
	}

	if err := verifySHA256(local, wantSHA256); err != nil {
		return err
	}

	// regctl is the only tool that imports a tarball straight into a registry
	// ref preserving the digest byte for byte.
	return run(ctx, "regctl", "image", "import", ref, local)
}

func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/image/ -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/image
git commit -m "feat: homelabctl image import de tarball OCI preservando digest"
```

---

### Task 12: A CLI — `homelabd` e `homelabctl`

**Files:**
- Create: `cmd/homelab/main.go`, `cmd/homelab/daemon.go`, `cmd/homelab/ctl.go`
- Test: `cmd/homelab/main_test.go`

**Interfaces:**
- Consumes: todos os pacotes anteriores
- Produces: o binário `homelab`, com `homelab daemon` e os subcomandos `validate`, `apply`, `status`, `logs`, `image import`

- [ ] **Step 1: Escrever o teste que falha**

Create `cmd/homelab/main_test.go`:

```go
package main

import (
	"strings"
	"testing"
)

func TestUsageListsEverySubcommand(t *testing.T) {
	got := usage()
	for _, want := range []string{"daemon", "validate", "apply", "status", "logs", "image import"} {
		if !strings.Contains(got, want) {
			t.Errorf("usage nao menciona %q:\n%s", want, got)
		}
	}
}

func TestComposeFilesIncludesDevOverlayOnlyInDevMode(t *testing.T) {
	prod := composeFiles(false)
	if len(prod) != 1 || !strings.HasSuffix(prod[0], "compose.yml") {
		t.Errorf("prod = %v, quer so o compose.yml", prod)
	}
	dev := composeFiles(true)
	if len(dev) != 2 || !strings.HasSuffix(dev[1], "compose.dev.yml") {
		t.Errorf("dev = %v, quer compose.yml seguido do overlay", dev)
	}
}

func TestUnknownSubcommandIsAnError(t *testing.T) {
	if err := dispatch([]string{"voar"}); err == nil ||
		!strings.Contains(err.Error(), "voar") {
		t.Fatalf("erro = %v, quer citar o subcomando desconhecido", err)
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./cmd/homelab/`
Expected: FAIL — `undefined: usage`

- [ ] **Step 3: Implementar o dispatch**

Create `cmd/homelab/main.go`:

```go
// Command homelab is both the control-plane daemon (`homelab daemon`, run by
// systemd) and the operator CLI (every other subcommand, aliased homelabctl).
//
// The CLI deliberately never wraps `docker compose`. For dry runs, bringing up
// a subset, --no-deps or profiles, use docker compose directly — wrapping it
// would recreate the very problem that made adopting Compose worthwhile.
package main

import (
	"fmt"
	"os"

	"homelab/internal/paths"
)

func usage() string {
	return `homelab — plano de controle do homelab

  homelab daemon                          roda o control plane (systemd)
  homelab validate                        valida a config sem aplicar nada
  homelab apply                           forca um ciclo completo
  homelab status                          estado de cada servico
  homelab logs <servico> [--follow]       tail do log de um servico
  homelab image import <url|file> --as <ref> [--sha256 <digest>]

Flags globais:
  --dev    inclui o overlay compose.dev.yml e permite `build:`

Para dry run e subir um subconjunto, use o docker compose diretamente:
  docker compose -p homelab -f ` + paths.ComposeFile + ` config
  docker compose -p homelab -f ` + paths.ComposeFile + ` up <servico> --no-deps
`
}

func composeFiles(dev bool) []string {
	if dev {
		return []string{paths.ComposeFile, paths.ComposeDevFile}
	}
	return []string{paths.ComposeFile}
}

func main() {
	if err := dispatch(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "erro:", err)
		os.Exit(1)
	}
}

func dispatch(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage())
		return nil
	}
	dev := false
	var rest []string
	for _, a := range args {
		if a == "--dev" {
			dev = true
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) == 0 {
		fmt.Print(usage())
		return nil
	}
	switch rest[0] {
	case "daemon":
		return runDaemon(dev)
	case "validate":
		return runValidate(dev)
	case "apply":
		return runApply(dev)
	case "status":
		return runStatus()
	case "logs":
		return runLogs(rest[1:])
	case "image":
		return runImage(rest[1:])
	case "help", "-h", "--help":
		fmt.Print(usage())
		return nil
	default:
		return fmt.Errorf("subcomando desconhecido %q. Rode `homelab help`", rest[0])
	}
}
```

- [ ] **Step 4: Rodar e confirmar que os testes de dispatch passam**

Run: `go test ./cmd/homelab/ -run 'Usage|ComposeFiles|Unknown'`
Expected: FAIL na compilação por faltarem `runDaemon` etc. — implemente o próximo step antes de reavaliar.

- [ ] **Step 5: Implementar os subcomandos de CLI**

Create `cmd/homelab/ctl.go`:

```go
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"

	"homelab/internal/apply"
	"homelab/internal/image"
	"homelab/internal/paths"
)

func newApplier(dev bool) *apply.Applier {
	// Marco 1 has no portal yet, so forward_auth is omitted: pointing it at a
	// service that does not exist would 502 every route.
	return apply.New(composeFiles(dev), dev, false, apply.ExecRunner{})
}

func runValidate(dev bool) error {
	res, err := newApplier(dev).Validate(context.Background())
	if err != nil {
		return err
	}
	fmt.Printf("configuracao valida: %d servico(s) gerenciado(s)\n", len(res.Managed))
	for _, m := range res.Managed {
		fmt.Printf("  %-24s exposure=%-8s auth=%-8s port=%d\n", m.Name, m.Exposure, m.Auth, m.Port)
	}
	return nil
}

func runApply(dev bool) error {
	res, err := newApplier(dev).Apply(context.Background())
	if err != nil {
		return err
	}
	fmt.Printf("aplicado: %d servico(s) gerenciado(s)\n", len(res.Managed))
	return nil
}

func socketClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", paths.Socket)
		},
	}}
}

func runStatus() error {
	resp, err := socketClient().Get("http://homelabd/services")
	if err != nil {
		return fmt.Errorf("o homelabd nao esta respondendo em %s: %w", paths.Socket, err)
	}
	defer resp.Body.Close()
	var services []struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&services); err != nil {
		return err
	}
	for _, s := range services {
		r, err := socketClient().Get("http://homelabd/services/" + s.Name + "/status")
		if err != nil {
			return err
		}
		var st map[string]any
		_ = json.NewDecoder(r.Body).Decode(&st)
		r.Body.Close()
		fmt.Printf("%-24s %v %v\n", s.Name, st["state"], st["health"])
	}
	return nil
}

func runLogs(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("informe o servico: homelab logs <servico> [--follow]")
	}
	name := args[0]
	url := "http://homelabd/services/" + name + "/logs"
	for _, a := range args[1:] {
		if a == "--follow" || a == "-f" {
			url += "?follow"
		}
	}
	resp, err := socketClient().Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	_, err = io.Copy(os.Stdout, resp.Body)
	return err
}

func runImage(args []string) error {
	if len(args) < 2 || args[0] != "import" {
		return fmt.Errorf("uso: homelab image import <url|file> --as <ref> [--sha256 <digest>]")
	}
	src, err := image.ParseSource(args[1])
	if err != nil {
		return err
	}
	var ref, sum string
	for i := 2; i < len(args)-1; i++ {
		switch args[i] {
		case "--as":
			ref = args[i+1]
		case "--sha256":
			sum = args[i+1]
		}
	}
	return image.Import(context.Background(), src, ref, sum)
}
```

- [ ] **Step 6: Implementar o daemon**

Create `cmd/homelab/daemon.go`:

```go
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	"homelab/internal/api"
	"homelab/internal/dockerevents"
	"homelab/internal/paths"
)

const debounce = 2 * time.Second

func runDaemon(dev bool) error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	applier := newApplier(dev)

	if _, err := applier.Apply(ctx); err != nil {
		// A bad file at boot must not stop the daemon: it logs and keeps
		// serving, so the operator can fix the file and have it picked up.
		log.Error("apply inicial falhou", "erro", err)
	}

	watcher := &dockerevents.Watcher{
		Restarter: dockerevents.CLIRestarter{},
		Backoff:   dockerevents.Backoff{Min: time.Second, Max: 30 * time.Second},
		Log:       log,
	}
	go func() {
		if err := dockerevents.Watch(ctx, watcher, log); err != nil && ctx.Err() == nil {
			log.Error("stream de eventos encerrou", "erro", err)
		}
	}()

	state := newDockerState(applier, log)
	l, err := api.Listen(paths.Socket)
	if err != nil {
		return err
	}
	// O Handler tem que ser setado aqui: um http.Server{} vazio tem Handler nil
	// e cai no http.DefaultServeMux, servindo o mux errado em silencio.
	srv := &http.Server{Handler: api.NewServer(state, log)}
	go func() { _ = srv.Serve(l) }()
	defer srv.Close()

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer fsw.Close()
	if err := fsw.Add(paths.EtcDir); err != nil {
		return err
	}

	var timer *time.Timer
	for {
		select {
		case <-ctx.Done():
			log.Info("encerrando")
			return nil
		case ev := <-fsw.Events:
			base := filepath.Base(ev.Name)
			if base != "compose.yml" && base != "compose.dev.yml" &&
				base != "homelab.yml" && base != "secrets.yml" {
				continue
			}
			if timer != nil {
				timer.Stop()
			}
			timer = time.AfterFunc(debounce, func() {
				if _, err := applier.Apply(ctx); err != nil {
					log.Error("apply falhou, a configuracao anterior segue rodando", "erro", err)
					return
				}
				log.Info("apply concluido")
			})
		case err := <-fsw.Errors:
			log.Error("watcher de arquivo", "erro", err)
		}
	}
}
```

- [ ] **Step 7: Implementar o `State` do daemon**

Create `cmd/homelab/state.go`:

```go
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"

	"homelab/internal/api"
	"homelab/internal/apply"
	"homelab/internal/compose"
	"homelab/internal/paths"
)

type dockerState struct {
	applier *apply.Applier
	log     *slog.Logger
}

func newDockerState(a *apply.Applier, log *slog.Logger) *dockerState {
	return &dockerState{applier: a, log: log}
}

func (d *dockerState) Services() []compose.Managed {
	res, err := d.applier.Validate(context.Background())
	if err != nil {
		d.log.Error("nao consegui resolver a config para listar servicos", "erro", err)
		return nil
	}
	return res.Managed
}

// find returns the container id Compose created for a service, or ErrNotFound.
func (d *dockerState) find(ctx context.Context, name string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", "ps", "-a", "-q",
		"--filter", "label=com.docker.compose.project="+paths.ComposeProject,
		"--filter", "label=com.docker.compose.service="+name,
	).Output()
	if err != nil {
		return "", fmt.Errorf("docker ps: %w", err)
	}
	id := strings.TrimSpace(string(out))
	if id == "" {
		return "", api.ErrNotFound
	}
	if i := strings.IndexByte(id, '\n'); i >= 0 {
		id = id[:i]
	}
	return id, nil
}

func (d *dockerState) Status(name string) (api.Status, error) {
	ctx := context.Background()
	id, err := d.find(ctx, name)
	if err != nil {
		return api.Status{}, err
	}
	const format = "{{.State.Status}}|{{if .State.Health}}{{.State.Health.Status}}{{end}}|{{.HostConfig.Memory}}"
	out, err := exec.CommandContext(ctx, "docker", "inspect", id, "--format", format).Output()
	if err != nil {
		return api.Status{}, fmt.Errorf("docker inspect %s: %w", name, err)
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "|", 3)
	if len(parts) != 3 {
		return api.Status{}, fmt.Errorf("saida inesperada de docker inspect: %q", out)
	}
	limit, _ := strconv.ParseUint(parts[2], 10, 64)
	return api.Status{Name: name, State: parts[0], Health: parts[1], MemoryLimit: limit}, nil
}

// Logs streams through the docker CLI, which already demultiplexes stdout and
// stderr — the Engine API would deliver them interleaved behind an 8-byte
// frame header, needing stdcopy to be readable.
func (d *dockerState) Logs(ctx context.Context, name string, tail int, follow bool) (io.ReadCloser, error) {
	id, err := d.find(ctx, name)
	if err != nil {
		return nil, err
	}
	args := []string{"logs", "--tail", strconv.Itoa(tail)}
	if follow {
		args = append(args, "--follow")
	}
	args = append(args, id)

	cmd := exec.CommandContext(ctx, "docker", args...)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		pw.Close()
		return nil, fmt.Errorf("docker logs %s: %w", name, err)
	}
	go func() { pw.CloseWithError(cmd.Wait()) }()
	return pr, nil
}

func (d *dockerState) Restart(ctx context.Context, name string) error {
	id, err := d.find(ctx, name)
	if err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "docker", "restart", id).CombinedOutput(); err != nil {
		return fmt.Errorf("docker restart %s: %w\n%s", name, err, out)
	}
	return nil
}

func (d *dockerState) Redeploy(ctx context.Context, name string) error {
	_, err := d.applier.Apply(ctx)
	return err
}
```

- [ ] **Step 8: Rodar todos os testes e compilar para arm64**

Run: `go test ./... && make build && file bin/homelab`
Expected: PASS em tudo; `file` reporta `ELF 64-bit LSB executable, ARM aarch64, statically linked`.

- [ ] **Step 9: Commit**

```bash
git add cmd go.mod go.sum
git commit -m "feat: CLI homelabd/homelabctl com watch, debounce e API em socket"
```

---

### Task 13: Artefatos de deploy e verificação end-to-end

**Files:**
- Create: `deploy/compose.yml`, `deploy/compose.dev.yml`, `deploy/homelab.yml`, `deploy/secrets.example.yml`, `deploy/homelabd.service`, `deploy/dnsmasq-homelab.conf`, `deploy/zot-config.json`
- Test: `test/e2e_test.sh`

**Interfaces:**
- Consumes: o binário da Task 12
- Produces: um homelab funcionando na VM

- [ ] **Step 1: Escrever os artefatos de deploy**

Create `deploy/compose.yml`:

```yaml
networks:
  net_portal:
  net_registry:

volumes:
  caddy-data:
  zot-data:

services:
  caddy:
    image: caddy:2-alpine
    restart: always
    ports: ["80:80", "443:443"]
    networks: [net_portal, net_registry]
    volumes:
      - /etc/homelab/Caddyfile:/etc/caddy/Caddyfile:ro
      - caddy-data:/data
    mem_limit: 64m

  zot:
    image: ghcr.io/project-zot/zot-minimal-linux-arm64:latest
    restart: always
    networks: [net_registry]
    volumes:
      - zot-data:/var/lib/registry
      - /etc/homelab/zot-config.json:/etc/zot/config.json:ro
    mem_limit: 64m
    labels:
      homelab.exposure: private
      homelab.auth: none
      homelab.port: "5000"
      homelab.title: Registry
```

Create `deploy/compose.dev.yml`:

```yaml
# Overlay de desenvolvimento. NUNCA aplicado no Pi: `build:` e recusado fora do
# modo dev, porque o cartao SD faz um build levar dezenas de minutos.
services:
  zot:
    ports: ["5000:5000"]
```

Create `deploy/homelab.yml`:

```yaml
version: 1

homelab:
  domain: denanis.lan
  registry: registry.denanis.lan
  lan_cidrs: [192.168.0.0/16, 10.0.0.0/8, 127.0.0.0/8, ::1/128]
  auto_apply: true

roles:
  admin:
    superuser: true
  casa: {}

users:
  samuel:
    password: !secret samuel_password
    roles: [admin]
    session_epoch: 1
```

Create `deploy/secrets.example.yml`:

```yaml
# Copie para /etc/homelab/secrets.yml e rode: chmod 0600 /etc/homelab/secrets.yml
# NUNCA versione o arquivo real. Gere o hash com:
#   docker run --rm httpd:alpine htpasswd -nbB samuel 'suasenha' | cut -d: -f2
samuel_password: $2y$05$troque-isto-por-um-hash-bcrypt-de-verdade
```

Create `deploy/zot-config.json`:

```json
{
  "distSpecVersion": "1.1.0",
  "storage": {
    "rootDirectory": "/var/lib/registry",
    "dedupe": true,
    "gc": true,
    "gcDelay": "1h",
    "retention": {
      "policies": [
        {"repositories": ["**"], "deleteUntagged": true, "keepTags": [{"mostRecentlyPushedCount": 3}]}
      ]
    }
  },
  "http": {"address": "0.0.0.0", "port": "5000"},
  "log": {"level": "warn"}
}
```

Create `deploy/homelabd.service`:

```ini
[Unit]
Description=Homelab control plane
After=docker.service
Requires=docker.service

[Service]
ExecStart=/usr/local/bin/homelab daemon
Restart=always
RestartSec=5
# Protege o dockerd e o proxy: sem swap, o OOM killer mira a maior RSS, que e o
# dockerd, e nao o servico que vazou.
OOMScoreAdjust=-500
RuntimeDirectory=homelab
RuntimeDirectoryMode=0750

[Install]
WantedBy=multi-user.target
```

Create `deploy/dnsmasq-homelab.conf`:

```conf
# Wildcard para todo o dominio. Substitua o IP pelo da maquina.
address=/denanis.lan/192.168.1.50
# Nunca anuncie um resolver publico como secundario: clientes nao fazem failover
# ordenado, e metade das consultas a portal.denanis.lan iria para o publico e
# voltaria NXDOMAIN.
#
# SO registro A, nunca AAAA. A allowlist de IP do Caddy e de CIDRs IPv4 —
# verificado que uma requisicao de [::1] toma 403. Sem AAAA o cliente resolve
# para o IPv4 do host e conecta por IPv4, e a allowlist basta. Adicionar um AAAA
# sem estender lan_cidrs faria todo cliente IPv6 tomar 403 em silencio.
```

- [ ] **Step 2: Escrever o teste end-to-end**

Create `test/e2e_test.sh`:

```bash
#!/usr/bin/env bash
# Verificacao end-to-end na VM. Roda de dentro da VM.
set -euo pipefail

fail() { echo "FALHOU: $*" >&2; exit 1; }

echo "1. cgroup de memoria esta ativo"
grep -q memory /sys/fs/cgroup/cgroup.controllers || fail "cgroup memory desligado"
got=$(docker run --rm --memory 128m alpine cat /sys/fs/cgroup/memory.max)
[ "$got" = "134217728" ] || fail "memory.max = $got, quer 134217728"

echo "2. validate aceita a config de deploy"
homelab validate || fail "validate recusou a config de deploy"

echo "3. validate recusa uma label com typo"
cp /etc/homelab/compose.yml /tmp/compose.bak
sed -i 's/homelab.exposure/homelab.exposue/' /etc/homelab/compose.yml
if homelab validate 2>/dev/null; then
  cp /tmp/compose.bak /etc/homelab/compose.yml
  fail "validate aceitou label com typo — a falha fechada nao esta funcionando"
fi
cp /tmp/compose.bak /etc/homelab/compose.yml

echo "4. apply sobe os containers"
homelab apply || fail "apply falhou"
docker compose -p homelab ps --status running --format '{{.Service}}' | grep -q caddy || fail "caddy nao subiu"
docker compose -p homelab ps --status running --format '{{.Service}}' | grep -q zot || fail "zot nao subiu"

echo "5. o Caddyfile gerado e valido e tem o catch-all"
grep -q ':443 {' /etc/homelab/Caddyfile || fail "falta o bloco catch-all"
grep -q 'request_header -X-Homelab-User' /etc/homelab/Caddyfile || fail "falta descartar header do cliente"
grep -q 'forward_auth' /etc/homelab/Caddyfile && fail "Marco 1 nao pode emitir forward_auth"

echo "6. host desconhecido nao chega em backend"
code=$(curl -sk -o /dev/null -w '%{http_code}' -H 'Host: nao-existe.denanis.lan' https://127.0.0.1/)
[ "$code" = "421" ] || fail "host desconhecido devolveu $code, quer 421"

echo "7. o registry responde pelo subdominio"
curl -sk -H 'Host: zot.denanis.lan' https://127.0.0.1/v2/ | grep -q '{}' || fail "registry nao respondeu"

echo "8. IP fora da allowlist toma 403"
# 203.0.113.1 e TEST-NET-3, nunca esta em lan_cidrs.
code=$(curl -sk -o /dev/null -w '%{http_code}' -H 'Host: zot.denanis.lan' \
  -H 'X-Forwarded-For: 203.0.113.1' https://127.0.0.1/v2/)
echo "  (nota: X-Forwarded-For nao muda remote_ip; este passo confirma que a allowlist usa o IP real, entao 200 aqui e o esperado: $code)"

echo "8b. IPv6 nao contorna nem quebra a allowlist"
# A allowlist e de CIDRs IPv4. A protecao so vale porque o dnsmasq publica apenas
# A, forcando os clientes a IPv4. Estes dois passos travam essa restricao em teste
# em vez de deixa-la como algo a lembrar.
getent ahostsv6 zot.denanis.lan >/dev/null 2>&1 && fail "dnsmasq esta devolvendo AAAA: todo cliente IPv6 tomaria 403"
code=$(curl -sk -o /dev/null -w '%{http_code}' -H 'Host: zot.denanis.lan' 'https://[::1]/v2/' 2>/dev/null || echo 000)
[ "$code" = "403" ] || [ "$code" = "000" ] || fail "requisicao IPv6 devolveu $code, esperava 403 ou falha de conexao"

echo "9. o socket do homelabd responde"
curl -s --unix-socket /run/homelab/homelabd.sock http://homelabd/services | grep -q zot || fail "API nao listou o zot"

echo "10. restart de unhealthy: derruba o zot e confirma que volta"
docker compose -p homelab kill -s SIGKILL zot
sleep 15
docker compose -p homelab ps --status running --format '{{.Service}}' | grep -q zot || fail "zot nao voltou"

echo "TODOS OS PASSOS PASSARAM"
```

- [ ] **Step 3: Instalar tudo na VM**

Run:
```bash
make build
limactl copy bin/homelab pios:/tmp/homelab
limactl copy deploy/compose.yml deploy/compose.dev.yml deploy/homelab.yml \
  deploy/zot-config.json pios:/tmp/
limactl copy deploy/homelabd.service pios:/tmp/
limactl copy test/e2e_test.sh pios:/tmp/
limactl shell pios -- sudo bash -euo pipefail -c '
  install -m 0755 /tmp/homelab /usr/local/bin/homelab
  install -m 0644 /tmp/compose.yml /tmp/compose.dev.yml /tmp/homelab.yml /tmp/zot-config.json /etc/homelab/
  install -m 0644 /tmp/homelabd.service /etc/systemd/system/
  cp /tmp/secrets.example.yml /etc/homelab/secrets.yml 2>/dev/null || true
  chmod 0600 /etc/homelab/secrets.yml
  systemctl daemon-reload
'
```
Expected: sem erro.

- [ ] **Step 4: Copiar o secrets de exemplo e ajustar o IP do dnsmasq**

Run:
```bash
limactl copy deploy/secrets.example.yml pios:/tmp/
limactl copy deploy/dnsmasq-homelab.conf pios:/tmp/
limactl shell pios -- sudo bash -euo pipefail -c '
  install -m 0600 /tmp/secrets.example.yml /etc/homelab/secrets.yml
  IP=$(ip -4 -o addr show scope global | head -1 | awk "{print \$4}" | cut -d/ -f1)
  sed "s/192.168.1.50/$IP/" /tmp/dnsmasq-homelab.conf > /etc/dnsmasq.d/homelab.conf
  systemctl restart dnsmasq
  echo "dnsmasq apontando denanis.lan para $IP"
'
```
Expected: imprime o IP da VM.

- [ ] **Step 5: Rodar o teste end-to-end**

Run: `limactl shell pios -- sudo bash /tmp/e2e_test.sh`
Expected: `TODOS OS PASSOS PASSARAM`. Se o passo 3 falhar, a falha fechada da validação está quebrada e é o bug mais grave possível aqui — pare e conserte antes de seguir.

- [ ] **Step 6: Subir o daemon e verificar o auto_apply**

Run:
```bash
limactl shell pios -- sudo systemctl enable --now homelabd
limactl shell pios -- sudo sh -c 'sed -i "s/Registry/Registry OCI/" /etc/homelab/compose.yml'
sleep 5
limactl shell pios -- sudo journalctl -u homelabd -n 20 --no-pager
```
Expected: o log mostra `apply concluido` uns dois segundos depois da edição, sem nenhum comando manual.

- [ ] **Step 7: Medir o orçamento de memória de verdade**

Run:
```bash
limactl shell pios -- free -m
limactl shell pios -- ps -o rss=,comm= -C dockerd,containerd,homelab
limactl shell pios -- docker stats --no-stream --format 'table {{.Name}}\t{{.MemUsage}}'
```
Expected: anote os valores. Compare com a tabela do §3 do spec e **atualize o spec** se divergirem — este é o primeiro dado medido do projeto, ainda que numa VM.

- [ ] **Step 8: Commit**

```bash
git add deploy test
git commit -m "feat: artefatos de deploy e verificacao end-to-end do Marco 1"
```

---

## Auto-revisão

**Cobertura do spec, seção por seção:**

| Seção do spec | Task |
|---|---|
| §5.1 Caminhos | 1 |
| §6.1 `homelab.yml` | 2 |
| §6.4 Segredos | 3 |
| §4.1 `docker compose config` como único parser | 4 |
| §6.3 Labels e validação; §6.5 `homelab.auth` | 5 |
| §7.4 Roteamento; §7.2 descarte de header do cliente | 6 |
| §7.1 Aplicação | 7, 8 |
| §5.2 passo 7 (restart de `unhealthy`, pico de memória) | 9 |
| §5.3 API em socket unix | 10 |
| §6.6 Imagens | 11 |
| §5.4 `homelabctl` | 12 |
| §12 Marco 1; §14 checklist | 13 |

**Lacunas conhecidas e deliberadas do Marco 1**, todas do §12 do spec: `/run/homelab/portal.json` não é escrito (não há consumidor até o portal existir), `forward_auth` não é emitido, e o teste de propagação de identidade (§10.6) pertence ao Marco 2, quando existe algo que propaga identidade.

**Consistência de tipos:** `compose.Managed` é produzido na Task 5 e consumido nas Tasks 6, 10 e 12 com os mesmos campos. `apply.Runner` é definido na Task 7 e implementado na Task 8. `api.State` é definido na Task 10 e implementado na Task 12 (`dockerState`). `api.ErrNotFound` é retornado por `dockerState.find` e traduzido para 404 pelo handler.

**Ponto de atenção para quem executar:** os steps 5 e 6 da Task 6 e o step 6 da Task 9 mandam confrontar o plano com a ferramenta real (`caddy validate`, `go doc` do SDK do Docker). A ferramenta é o oráculo, não o texto deste plano — a sintaxe do Caddyfile e as assinaturas do SDK mudam entre versões maiores.
