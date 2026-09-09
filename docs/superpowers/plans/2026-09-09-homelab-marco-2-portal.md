# Homelab — Marco 2: portal, autenticação e o serviço piloto

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Entregar o portal em `denanis.lan` com login, RBAC por serviço, sidebar filtrada por role e aba de diagnóstico com log ao vivo — com o forward-auth ligado, de modo que nenhum serviço tenha código de autenticação — mais o app de relatórios semanais rodando atrás disso.

**Architecture:** Um segundo binário Go (`portal`) que serve HTML embutido e é, ao mesmo tempo, o endpoint de forward-auth do Caddy. Ele não lê YAML nem toca o socket do Docker: consome uma **view resolvida** que o `homelabd` escreve em `/run/homelab/portal.json` a cada apply bem-sucedido, e fala com o `homelabd` pelo socket unix para estado de runtime. A sessão é um cookie HMAC sem estado — o cookie carrega identidade, nunca autorização, e as roles são lidas frescas da view a cada requisição.

**Tech Stack:** Go 1.24 · `golang.org/x/crypto/bcrypt` · `html/template` + `embed` · HTMX servido do próprio binário · Caddy `forward_auth` · Docker Compose

**Spec:** `docs/superpowers/specs/2026-09-09-homelab-design.md`

## Global Constraints

- **Módulo Go:** `homelab`, `go 1.24`. Dependência nova permitida: **apenas** `golang.org/x/crypto` (para `bcrypt`). Nenhum import de `github.com/docker/...` ou `moby`.
- **Alvo:** `GOOS=linux GOARCH=arm64`, baseline ARMv8.0. Nunca `GOARM64=v8.1` — o Cortex-A53 não tem LSE atomics.
- **Sem passo de build de front.** HTML e HTMX vão embutidos no binário com `embed`. Nada de `node_modules`.
- **Mensagens ao usuário em pt-BR sem caracteres acentuados.** Identificadores e comentários de código em inglês. Em-dash (`—`) é permitido; acento não existe em nenhum literal Go do repositório.
- **bcrypt, nunca argon2** (spec §7.2, risco R2): argon2 produz pico de memória acionável por não-autenticado, e o A53 não tem extensão de criptografia.
- **O cookie carrega apenas identidade.** Autorização é resolvida fresca a cada requisição, para revogar acesso valer no próximo request e não no próximo login.
- **Falha fechada em tudo:** segredo de sessão ausente impede o portal de subir; view ausente ou ilegível faz `/auth/verify` negar, nunca permitir.
- **Caminhos:** `paths.PortalView` = `/run/homelab/portal.json`, `paths.Socket` = `/run/homelab/homelabd.sock`. Use as constantes, nunca literais.
- **Testes que precisam de Docker levam a tag `integration`.**

---

## Marcos internos

**2A — portal e autenticação.** Tasks 1 a 11. Entrega verificável: `denanis.lan` mostra o login, autentica, lista na sidebar só os serviços que a role alcança, o forward-auth barra quem não tem acesso, e a aba de diagnóstico mostra log ao vivo. O `zot` volta a ser roteado, agora com `auth: session`.

**2B — o serviço piloto.** Tasks 12 a 14. O app de relatórios semanais atrás do login, com role própria, provando que um serviço real não precisa de uma linha de autenticação.

---

### Task 1: A view resolvida — tipo, escrita e leitura

**Files:**
- Create: `internal/portalview/view.go`, `internal/portalview/view_test.go`
- Test: `internal/portalview/view_test.go`

**Interfaces:**
- Consumes: `homelab/internal/compose` (`Managed`), `homelab/internal/config` (`Identity`, `Secrets`), `homelab/internal/paths`
- Produces:
  - `type Role struct { Superuser bool }`
  - `type User struct { PasswordHash string; Roles []string; SessionEpoch int }`
  - `type Service struct { Name, Title, Icon, Description, Auth string; Roles []string; Reserved bool }`
  - `type View struct { Domain string; Roles map[string]Role; Users map[string]User; Services []Service }`
  - `func Build(id *config.Identity, secrets config.Secrets, managed []compose.Managed) (*View, error)`
  - `func Write(path string, v *View) error` — tmpfs, `0600`, escrita atômica por rename
  - `func Load(path string) (*View, error)`

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/portalview/view_test.go`:

```go
package portalview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab/internal/compose"
	"homelab/internal/config"
)

func fixtures(t *testing.T) (*config.Identity, config.Secrets, []compose.Managed) {
	t.Helper()
	id := &config.Identity{
		Domain: "denanis.lan",
		Roles:  map[string]config.Role{"admin": {Superuser: true}, "casa": {}},
		Users: map[string]config.User{
			"samuel": {Password: config.SecretRef{Name: "samuel_password"}, Roles: []string{"admin"}, SessionEpoch: 3},
		},
	}
	sec := config.Secrets{"samuel_password": "$2y$10$hashfalso", "outro": "nao-deve-vazar"}
	managed := []compose.Managed{
		{Name: "zot", Title: "Registry", Exposure: compose.ExposurePrivate, Auth: compose.AuthSession, Roles: []string{"casa"}, Port: 5000},
		{Name: "postgres", Exposure: compose.ExposureInternal},
		{Name: "portal", Title: "Portal", Reserved: true, Port: 8080},
	}
	return id, sec, managed
}

func TestBuildResolvesUsersAndServices(t *testing.T) {
	v, err := Build(fixtures(t))
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if v.Domain != "denanis.lan" {
		t.Errorf("Domain = %q", v.Domain)
	}
	u, ok := v.Users["samuel"]
	if !ok {
		t.Fatal("usuario samuel ausente")
	}
	if u.PasswordHash != "$2y$10$hashfalso" {
		t.Errorf("PasswordHash = %q, quer o valor resolvido do secrets.yml", u.PasswordHash)
	}
	if u.SessionEpoch != 3 {
		t.Errorf("SessionEpoch = %d", u.SessionEpoch)
	}
	if !v.Roles["admin"].Superuser {
		t.Error("admin deveria ser superuser")
	}
}

func TestBuildOmitsInternalServices(t *testing.T) {
	// Servico internal nao tem rota e nao aparece na sidebar: incluir seria
	// mostrar ao operador um link que nao existe.
	v, _ := Build(fixtures(t))
	for _, s := range v.Services {
		if s.Name == "postgres" {
			t.Error("servico internal nao pode entrar na view do portal")
		}
	}
}

func TestBuildCarriesNoSecretsBeyondPasswordHashes(t *testing.T) {
	// A view vai para um processo exposto a rede. So o hash de senha dos
	// usuarios pode atravessar; qualquer outro segredo do secrets.yml e
	// vazamento.
	v, _ := Build(fixtures(t))
	b, err := os.ReadFile(mustWriteTemp(t, v))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "nao-deve-vazar") {
		t.Error("a view carregou um segredo que nao e hash de senha")
	}
}

func mustWriteTemp(t *testing.T, v *View) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "portal.json")
	if err := Write(p, v); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWriteIsAtomicAndPrivate(t *testing.T) {
	v, _ := Build(fixtures(t))
	p := mustWriteTemp(t, v)
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("modo = %04o, quer 0600: a view carrega hash de senha", perm)
	}
	entries, _ := os.ReadDir(filepath.Dir(p))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".novo") {
			t.Error("sobrou o temporario da escrita atomica")
		}
	}
}

func TestRoundTrip(t *testing.T) {
	v, _ := Build(fixtures(t))
	got, err := Load(mustWriteTemp(t, v))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Users["samuel"].PasswordHash != v.Users["samuel"].PasswordHash {
		t.Error("hash nao sobreviveu ao round trip")
	}
	if len(got.Services) != len(v.Services) {
		t.Errorf("servicos = %d, quer %d", len(got.Services), len(v.Services))
	}
}

func TestBuildFailsWhenAPasswordSecretIsMissing(t *testing.T) {
	// Falha fechada: um usuario cujo !secret nao resolve nao pode virar um
	// usuario sem senha na view.
	id, _, managed := fixtures(t)
	_, err := Build(id, config.Secrets{}, managed)
	if err == nil || !strings.Contains(err.Error(), "samuel") {
		t.Fatalf("erro = %v, quer citar o usuario cujo segredo falta", err)
	}
}

func TestLoadRejectsMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nao-existe.json")); err == nil {
		t.Fatal("esperava erro: view ausente nao pode virar view vazia")
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/portalview/`
Expected: FAIL — `undefined: Build`

- [ ] **Step 3: Implementar**

Create `internal/portalview/view.go`:

```go
// Package portalview is the one-way channel from homelabd to the portal.
//
// homelabd is the only process that reads homelab.yml and secrets.yml. The
// portal is the process exposed to the network, so it gets a resolved view
// instead: exactly what it needs, and nothing else. Only user password hashes
// cross; every other secret stays behind.
package portalview

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"homelab/internal/compose"
	"homelab/internal/config"
)

type Role struct {
	Superuser bool `json:"superuser"`
}

type User struct {
	PasswordHash string   `json:"password_hash"`
	Roles        []string `json:"roles"`
	SessionEpoch int      `json:"session_epoch"`
}

type Service struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Icon        string   `json:"icon,omitempty"`
	Description string   `json:"description,omitempty"`
	Auth        string   `json:"auth"`
	Roles       []string `json:"roles"`
	Reserved    bool     `json:"reserved"`
}

type View struct {
	Domain   string          `json:"domain"`
	Roles    map[string]Role `json:"roles"`
	Users    map[string]User `json:"users"`
	Services []Service       `json:"services"`
}

func Build(id *config.Identity, secrets config.Secrets, managed []compose.Managed) (*View, error) {
	v := &View{
		Domain: id.Domain,
		Roles:  make(map[string]Role, len(id.Roles)),
		Users:  make(map[string]User, len(id.Users)),
	}
	for name, r := range id.Roles {
		v.Roles[name] = Role{Superuser: r.Superuser}
	}
	for name, u := range id.Users {
		hash, err := secrets.Resolve(u.Password)
		if err != nil {
			return nil, fmt.Errorf("resolvendo a senha de %q: %w", name, err)
		}
		v.Users[name] = User{PasswordHash: hash, Roles: u.Roles, SessionEpoch: u.SessionEpoch}
	}
	for _, m := range managed {
		// internal has no Caddy route: listing it would show the operator a
		// link that does not exist.
		if m.Exposure == compose.ExposureInternal {
			continue
		}
		v.Services = append(v.Services, Service{
			Name: m.Name, Title: m.Title, Icon: m.Icon, Description: m.Description,
			Auth: string(m.Auth), Roles: m.Roles, Reserved: m.Reserved,
		})
	}
	return v, nil
}

// Write installs the view atomically: the portal may read at any moment, and a
// half-written file would be parsed as a missing user or an empty catalog.
func Write(path string, v *View) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("criando %s: %w", filepath.Dir(path), err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("serializando a view: %w", err)
	}
	tmp := path + ".novo"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("escrevendo %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("instalando %s: %w", path, err)
	}
	return nil
}

func Load(path string) (*View, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lendo %s: %w", path, err)
	}
	var v View
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &v, nil
}
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/portalview/ -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/portalview
git commit -m "feat: view resolvida do homelabd para o portal"
```

---

### Task 2: O `homelabd` escreve a view a cada apply

**Files:**
- Modify: `internal/apply/apply.go`, `internal/apply/apply_test.go`
- Test: `internal/apply/apply_test.go`

**Interfaces:**
- Consumes: `homelab/internal/portalview` (Task 1)
- Produces: campo `PortalView string` no `Applier`, preenchido em `New` com `paths.PortalView`; `Apply` escreve a view depois do `reload` bem-sucedido

- [ ] **Step 1: Escrever o teste que falha**

Add to `internal/apply/apply_test.go`:

```go
func TestApplyWritesThePortalViewAfterSuccess(t *testing.T) {
	// O portal e outro processo e nao le YAML. A view e o unico canal, e ela
	// so pode refletir uma config que de fato subiu — por isso e escrita
	// depois do reload, nao antes.
	dir := t.TempDir()
	view := filepath.Join(dir, "portal.json")
	a := &Applier{
		Runner:        &fakeRunner{},
		SecretsDir:    t.TempDir(),
		LockFile:      filepath.Join(dir, "apply.lock"),
		CaddyFile:     existingCaddyfile(t),
		PortalView:    view,
		WriteFile:     os.WriteFile,
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        os.Rename,
		resolve:       stubResolveValid,
		identity:      stubIdentity,
		secrets:       stubSecrets,
	}
	if _, err := a.Apply(context.Background()); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	v, err := portalview.Load(view)
	if err != nil {
		t.Fatalf("view nao foi escrita: %v", err)
	}
	if v.Domain != "denanis.lan" {
		t.Errorf("Domain = %q", v.Domain)
	}
	if len(v.Users) == 0 {
		t.Error("view sem usuarios: o portal nao conseguiria autenticar ninguem")
	}
}

func TestApplyDoesNotWriteThePortalViewWhenValidationFails(t *testing.T) {
	// A view descreve o que esta roteado. Escreve-la a partir de uma config
	// recusada faria a sidebar anunciar servico que nao existe.
	dir := t.TempDir()
	view := filepath.Join(dir, "portal.json")
	a := &Applier{
		Runner:        &fakeRunner{},
		SecretsDir:    t.TempDir(),
		LockFile:      filepath.Join(dir, "apply.lock"),
		CaddyFile:     existingCaddyfile(t),
		PortalView:    view,
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { return nil },
		resolve:       stubResolveInvalid,
		identity:      stubIdentity,
		secrets:       stubSecrets,
	}
	if _, err := a.Apply(context.Background()); err == nil {
		t.Fatal("esperava erro de validacao")
	}
	if _, err := os.Stat(view); !os.IsNotExist(err) {
		t.Error("a view foi escrita apesar de a config ter sido recusada")
	}
}
```

Acrescente `"homelab/internal/portalview"` aos imports do arquivo de teste.

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/apply/ -run PortalView`
Expected: FAIL — `unknown field PortalView`

- [ ] **Step 3: Implementar**

Modify `internal/apply/apply.go` — acrescente o campo ao `Applier`, logo depois de `CaddyFile`:

```go
	// PortalView is where the resolved view for the portal is installed. A
	// field, like CaddyFile and SecretsDir, so a test never fights the
	// running daemon over the real path.
	PortalView string
```

Em `New`, acrescente `PortalView: paths.PortalView,`.

E, em `Apply`, **depois** do `Runner.ReloadCaddy` ter sucesso e antes do `return`:

```go
	// Written last, and only on success: the view describes what is routed and
	// serving. Writing it earlier would let the sidebar announce a service that
	// the apply then failed to bring up.
	view, err := portalview.Build(id, secrets, res.Managed)
	if err != nil {
		return nil, fmt.Errorf("montando a view do portal: %w", err)
	}
	if err := portalview.Write(a.PortalView, view); err != nil {
		return nil, fmt.Errorf("escrevendo a view do portal: %w", err)
	}
```

Acrescente `"homelab/internal/portalview"` aos imports.

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/apply/ -v -run PortalView`
Expected: PASS. Rode também `go test ./...` inteiro: os outros testes que chamam `Apply` vão precisar de `PortalView: filepath.Join(t.TempDir(), "portal.json")`, senão tentam escrever no caminho real. Acrescente a todos.

- [ ] **Step 5: Commit**

```bash
git add internal/apply internal/portalview
git commit -m "feat: homelabd escreve a view do portal depois de cada apply bem-sucedido"
```

---

### Task 3: Sessão — cookie HMAC sem estado

**Files:**
- Create: `internal/session/session.go`, `internal/session/session_test.go`
- Test: `internal/session/session_test.go`

**Interfaces:**
- Consumes: nada
- Produces:
  - `type Manager struct { Key []byte; TTL time.Duration; Now func() time.Time }`
  - `func NewManager(key []byte, ttl time.Duration) *Manager`
  - `func (m *Manager) Issue(user string, epoch int) (string, error)`
  - `func (m *Manager) Verify(token string) (user string, epoch int, err error)`
  - `var ErrExpired, ErrTampered error`

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/session/session_test.go`:

```go
package session

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func mgr() *Manager { return NewManager([]byte("chave-de-teste-com-tamanho-ok!!"), time.Hour) }

func TestIssueThenVerifyRoundTrips(t *testing.T) {
	m := mgr()
	tok, err := m.Issue("samuel", 3)
	if err != nil {
		t.Fatal(err)
	}
	user, epoch, err := m.Verify(tok)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if user != "samuel" || epoch != 3 {
		t.Errorf("user=%q epoch=%d", user, epoch)
	}
}

func TestVerifyRejectsATamperedPayload(t *testing.T) {
	// A assinatura e a unica coisa entre um cookie e uma escalacao de
	// privilegio: trocar o nome do usuario no payload tem que ser recusado.
	m := mgr()
	tok, _ := m.Issue("casa", 1)
	parts := strings.SplitN(tok, ".", 2)
	if len(parts) != 2 {
		t.Fatalf("formato inesperado: %q", tok)
	}
	forjado, _ := mgr().Issue("admin", 1)
	forjadoPayload := strings.SplitN(forjado, ".", 2)[0]
	if _, _, err := m.Verify(forjadoPayload + "." + parts[1]); !errors.Is(err, ErrTampered) {
		t.Fatalf("erro = %v, quer ErrTampered: payload trocado com assinatura antiga", err)
	}
}

func TestVerifyRejectsAnotherKey(t *testing.T) {
	tok, _ := NewManager([]byte("outra-chave-completamente-diferente"), time.Hour).Issue("samuel", 1)
	if _, _, err := mgr().Verify(tok); !errors.Is(err, ErrTampered) {
		t.Fatalf("erro = %v, quer ErrTampered", err)
	}
}

func TestVerifyRejectsExpired(t *testing.T) {
	m := mgr()
	m.Now = func() time.Time { return time.Now().Add(-2 * time.Hour) }
	tok, _ := m.Issue("samuel", 1)
	m.Now = time.Now
	if _, _, err := m.Verify(tok); !errors.Is(err, ErrExpired) {
		t.Fatalf("erro = %v, quer ErrExpired", err)
	}
}

func TestVerifyRejectsGarbage(t *testing.T) {
	for _, tok := range []string{"", "semponto", "a.b", "....", "!!!.???"} {
		if _, _, err := mgr().Verify(tok); err == nil {
			t.Errorf("Verify(%q) aceitou lixo", tok)
		}
	}
}

func TestIssueRefusesAShortKey(t *testing.T) {
	// Chave curta e o tipo de erro de configuracao que passa despercebido e
	// derruba a garantia inteira. Falha fechada, no construtor.
	if _, err := NewManager([]byte("curta"), time.Hour).Issue("samuel", 1); err == nil {
		t.Fatal("esperava recusa de chave curta")
	}
}

func TestTokenCarriesNoAuthorization(t *testing.T) {
	// O cookie carrega identidade, nunca autorizacao: revogar acesso tem de
	// valer no proximo request, nao no proximo login. Se uma role vazasse para
	// dentro do token, ela viraria autorizacao congelada.
	tok, _ := mgr().Issue("samuel", 3)
	for _, proibido := range []string{"admin", "casa", "role", "superuser"} {
		if strings.Contains(strings.ToLower(tok), proibido) {
			t.Errorf("token contem %q: autorizacao nao pode viajar no cookie", proibido)
		}
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/session/`
Expected: FAIL — `undefined: NewManager`

- [ ] **Step 3: Implementar**

Create `internal/session/session.go`:

```go
// Package session issues and verifies the portal's session cookie.
//
// The token is stateless and signed, never stored: it survives a portal
// restart and costs no memory. The price is that a specific session cannot be
// killed before it expires, which the per-user session_epoch buys back —
// bumping it invalidates every token that user holds.
//
// The payload carries identity only. Roles are resolved fresh from the view on
// every request, so revoking access takes effect on the next request instead of
// the next login.
package session

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrExpired  = errors.New("sessao expirada")
	ErrTampered = errors.New("assinatura invalida")
)

const minKeyLen = 32

type Manager struct {
	Key []byte
	TTL time.Duration
	Now func() time.Time
}

func NewManager(key []byte, ttl time.Duration) *Manager {
	return &Manager{Key: key, TTL: ttl, Now: time.Now}
}

type payload struct {
	U string `json:"u"`
	E int    `json:"e"`
	X int64  `json:"x"`
}

func (m *Manager) sign(b []byte) string {
	mac := hmac.New(sha256.New, m.Key)
	mac.Write(b)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (m *Manager) Issue(user string, epoch int) (string, error) {
	if len(m.Key) < minKeyLen {
		return "", fmt.Errorf("chave de sessao tem %d bytes, o minimo e %d", len(m.Key), minKeyLen)
	}
	b, err := json.Marshal(payload{U: user, E: epoch, X: m.Now().Add(m.TTL).Unix()})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding.EncodeToString(b)
	return enc + "." + m.sign([]byte(enc)), nil
}

func (m *Manager) Verify(token string) (string, int, error) {
	enc, sig, ok := strings.Cut(token, ".")
	if !ok || enc == "" || sig == "" {
		return "", 0, ErrTampered
	}
	// Constant time: a byte-by-byte comparison would leak the signature one
	// character at a time to anyone able to measure the response.
	if !hmac.Equal([]byte(sig), []byte(m.sign([]byte(enc)))) {
		return "", 0, ErrTampered
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return "", 0, ErrTampered
	}
	var p payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", 0, ErrTampered
	}
	if m.Now().Unix() > p.X {
		return "", 0, ErrExpired
	}
	return p.U, p.E, nil
}
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/session/ -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/session
git commit -m "feat: sessao por cookie HMAC sem estado, carregando so identidade"
```

---

### Task 4: Autorização — a decisão

**Files:**
- Create: `internal/authz/authz.go`, `internal/authz/authz_test.go`
- Test: `internal/authz/authz_test.go`

**Interfaces:**
- Consumes: `homelab/internal/portalview` (Task 1)
- Produces:
  - `type Decision int` com `Allow`, `DenyNoSession`, `DenyForbidden`, `DenyUnknownService`
  - `func Decide(v *portalview.View, user string, epoch int, hasSession bool, service string) (Decision, []string)` — devolve a decisão e as roles efetivas do usuário

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/authz/authz_test.go`:

```go
package authz

import (
	"slices"
	"testing"

	"homelab/internal/portalview"
)

func view() *portalview.View {
	return &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"admin": {Superuser: true}, "casa": {}, "midia": {}},
		Users: map[string]portalview.User{
			"samuel": {Roles: []string{"admin"}, SessionEpoch: 3},
			"fulano": {Roles: []string{"casa"}, SessionEpoch: 1},
		},
		Services: []portalview.Service{
			{Name: "zot", Auth: "session", Roles: []string{"casa"}},
			{Name: "painel", Auth: "none"},
			{Name: "midias", Auth: "session", Roles: []string{"midia"}},
			{Name: "aberto", Auth: "session", Roles: nil},
			{Name: "portal", Reserved: true},
		},
	}
}

func TestSuperuserReachesEverything(t *testing.T) {
	for _, svc := range []string{"zot", "midias", "aberto"} {
		d, _ := Decide(view(), "samuel", 3, true, svc)
		if d != Allow {
			t.Errorf("superuser negado em %q: %v", svc, d)
		}
	}
}

func TestRoleGatesPerService(t *testing.T) {
	if d, _ := Decide(view(), "fulano", 1, true, "zot"); d != Allow {
		t.Errorf("fulano tem a role casa e deveria alcancar o zot: %v", d)
	}
	if d, _ := Decide(view(), "fulano", 1, true, "midias"); d != DenyForbidden {
		t.Errorf("fulano nao tem a role midia: %v", d)
	}
}

func TestEmptyRolesMeansAnyAuthenticatedUser(t *testing.T) {
	// Vazio e diferente de ausente, e o spec documenta: qualquer usuario
	// autenticado passa, mas continua sendo preciso estar autenticado.
	if d, _ := Decide(view(), "fulano", 1, true, "aberto"); d != Allow {
		t.Errorf("roles vazio deveria admitir qualquer autenticado: %v", d)
	}
	if d, _ := Decide(view(), "", 0, false, "aberto"); d != DenyNoSession {
		t.Errorf("sem sessao = negar, mesmo com roles vazio: %v", d)
	}
}

func TestAuthNoneNeedsNoSession(t *testing.T) {
	if d, _ := Decide(view(), "", 0, false, "painel"); d != Allow {
		t.Errorf("auth none nao exige sessao: %v", d)
	}
}

func TestStaleEpochIsRejected(t *testing.T) {
	// Incrementar o session_epoch do usuario invalida todos os tokens dele.
	// E a unica forma de revogar uma sessao sem estado no servidor.
	if d, _ := Decide(view(), "samuel", 2, true, "zot"); d != DenyNoSession {
		t.Errorf("epoca antiga deveria invalidar a sessao: %v", d)
	}
}

func TestUnknownUserIsDeniedNotCrashed(t *testing.T) {
	// Um usuario removido do homelab.yml com um cookie ainda valido na mao.
	if d, _ := Decide(view(), "fantasma", 1, true, "zot"); d != DenyNoSession {
		t.Errorf("usuario inexistente: %v", d)
	}
}

func TestUnknownServiceIsDenied(t *testing.T) {
	// Falha fechada: um Host que nao corresponde a servico nenhum na view nao
	// pode ser tratado como servico sem restricao.
	if d, _ := Decide(view(), "samuel", 3, true, "nao-existe"); d != DenyUnknownService {
		t.Errorf("servico desconhecido: %v", d)
	}
}

func TestEffectiveRolesAreReturnedForTheHeader(t *testing.T) {
	_, roles := Decide(view(), "samuel", 3, true, "zot")
	if !slices.Contains(roles, "admin") {
		t.Errorf("roles = %v, quer conter admin: e o que vai no X-Homelab-Roles", roles)
	}
}

func TestNilViewDenies(t *testing.T) {
	// A view pode nao existir ainda no primeiro boot. Nesse caso o portal nega
	// tudo em vez de abrir tudo.
	if d, _ := Decide(nil, "samuel", 3, true, "zot"); d != DenyUnknownService {
		t.Errorf("view ausente tem de negar: %v", d)
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/authz/`
Expected: FAIL — `undefined: Decide`

- [ ] **Step 3: Implementar**

Create `internal/authz/authz.go`:

```go
// Package authz answers one question: may this user reach this service right
// now? It is pure logic on purpose — no HTTP, no I/O — because it is the
// security boundary of the whole system and pure logic can be tested
// exhaustively and cheaply.
//
// Every path that is not an explicit Allow denies. A view that does not exist,
// a user that no longer exists, a service the view does not know: all deny.
package authz

import "homelab/internal/portalview"

type Decision int

const (
	DenyUnknownService Decision = iota
	DenyNoSession
	DenyForbidden
	Allow
)

func (d Decision) String() string {
	switch d {
	case Allow:
		return "allow"
	case DenyNoSession:
		return "deny_no_session"
	case DenyForbidden:
		return "deny_forbidden"
	default:
		return "deny_unknown_service"
	}
}

// Decide also returns the user's effective roles, which the caller puts in
// X-Homelab-Roles. They are read from the view on every call, never from the
// token: revoking a role has to take effect on the next request.
func Decide(v *portalview.View, user string, epoch int, hasSession bool, service string) (Decision, []string) {
	if v == nil {
		return DenyUnknownService, nil
	}
	var svc *portalview.Service
	for i := range v.Services {
		if v.Services[i].Name == service {
			svc = &v.Services[i]
			break
		}
	}
	if svc == nil {
		return DenyUnknownService, nil
	}
	if svc.Auth == "none" {
		return Allow, nil
	}
	if !hasSession {
		return DenyNoSession, nil
	}
	u, ok := v.Users[user]
	if !ok || u.SessionEpoch != epoch {
		return DenyNoSession, nil
	}
	for _, r := range u.Roles {
		if v.Roles[r].Superuser {
			return Allow, u.Roles
		}
	}
	if len(svc.Roles) == 0 {
		return Allow, u.Roles
	}
	for _, want := range svc.Roles {
		for _, have := range u.Roles {
			if want == have {
				return Allow, u.Roles
			}
		}
	}
	return DenyForbidden, u.Roles
}
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/authz/ -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/authz
git commit -m "feat: decisao de autorizacao como logica pura, negando por omissao"
```

---

### Task 5: Rate limit no login

**Files:**
- Create: `internal/portal/ratelimit.go`, `internal/portal/ratelimit_test.go`
- Test: `internal/portal/ratelimit_test.go`

**Interfaces:**
- Consumes: nada
- Produces:
  - `type Limiter struct { Max int; Window time.Duration; Now func() time.Time }`
  - `func NewLimiter(max int, window time.Duration) *Limiter`
  - `func (l *Limiter) Allow(key string) bool`

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/portal/ratelimit_test.go`:

```go
package portal

import (
	"sync"
	"testing"
	"time"
)

func TestLimiterAllowsUpToMaxThenBlocks(t *testing.T) {
	l := NewLimiter(3, time.Minute)
	for i := 0; i < 3; i++ {
		if !l.Allow("1.2.3.4") {
			t.Fatalf("tentativa %d foi bloqueada antes do limite", i+1)
		}
	}
	if l.Allow("1.2.3.4") {
		t.Error("a quarta tentativa deveria ser bloqueada")
	}
}

func TestLimiterIsPerKey(t *testing.T) {
	l := NewLimiter(1, time.Minute)
	l.Allow("1.2.3.4")
	if !l.Allow("5.6.7.8") {
		t.Error("um IP nao pode consumir a cota de outro")
	}
}

func TestLimiterForgetsAfterTheWindow(t *testing.T) {
	l := NewLimiter(1, time.Minute)
	agora := time.Now()
	l.Now = func() time.Time { return agora }
	l.Allow("1.2.3.4")
	if l.Allow("1.2.3.4") {
		t.Fatal("dentro da janela deveria bloquear")
	}
	l.Now = func() time.Time { return agora.Add(2 * time.Minute) }
	if !l.Allow("1.2.3.4") {
		t.Error("passada a janela, deveria liberar")
	}
}

func TestLimiterIsSafeUnderConcurrency(t *testing.T) {
	// O handler de login e chamado de varias goroutines do net/http.
	l := NewLimiter(1000, time.Minute)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); l.Allow("1.2.3.4") }()
	}
	wg.Wait()
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/portal/`
Expected: FAIL — `undefined: NewLimiter`

- [ ] **Step 3: Implementar**

Create `internal/portal/ratelimit.go`:

```go
package portal

import (
	"sync"
	"time"
)

// Limiter is a fixed-window counter keyed by client IP, guarding POST /login.
//
// bcrypt already makes each attempt expensive, which is the point — but that
// cuts both ways on a 1GB box: a burst of guesses is a burst of CPU the Pi does
// not have. This caps it. Fixed window, not token bucket: the failure mode of a
// slightly generous boundary is one extra guess, and the simplicity is worth
// more than the precision here.
type Limiter struct {
	Max    int
	Window time.Duration
	Now    func() time.Time

	mu      sync.Mutex
	windows map[string]*window
}

type window struct {
	start time.Time
	count int
}

func NewLimiter(max int, w time.Duration) *Limiter {
	return &Limiter{Max: max, Window: w, Now: time.Now, windows: map[string]*window{}}
}

func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windows == nil {
		l.windows = map[string]*window{}
	}
	now := l.Now()
	w, ok := l.windows[key]
	if !ok || now.Sub(w.start) >= l.Window {
		l.windows[key] = &window{start: now, count: 1}
		return true
	}
	if w.count >= l.Max {
		return false
	}
	w.count++
	return true
}
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/portal/ -v && go test -race ./internal/portal/`
Expected: PASS nos dois.

- [ ] **Step 5: Commit**

```bash
git add internal/portal
git commit -m "feat: rate limit por IP no login, para bcrypt nao virar vetor de CPU"
```

---

### Task 6: `/login`, `/logout` e o servidor base

**Files:**
- Create: `internal/portal/server.go`, `internal/portal/login.go`, `internal/portal/server_test.go`, `internal/portal/templates/layout.html`, `internal/portal/templates/login.html`
- Test: `internal/portal/server_test.go`

**Interfaces:**
- Consumes: `internal/session` (T3), `internal/authz` (T4), `internal/portalview` (T1), `internal/portal.Limiter` (T5)
- Produces:
  - `type Options struct { ViewPath string; Sessions *session.Manager; Limiter *Limiter; Now func() time.Time }`
  - `func NewServer(opts Options) (http.Handler, error)`
  - `func (s *Server) view() *portalview.View` — recarrega do disco quando o arquivo muda

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/portal/server_test.go`:

```go
package portal

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"homelab/internal/portalview"
	"homelab/internal/session"
)

const senha = "hunter2"

func viewFile(t *testing.T) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(senha), 10)
	if err != nil {
		t.Fatal(err)
	}
	v := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"admin": {Superuser: true}, "casa": {}},
		Users: map[string]portalview.User{
			"samuel": {PasswordHash: string(hash), Roles: []string{"admin"}, SessionEpoch: 1},
			"fulano": {PasswordHash: string(hash), Roles: []string{"casa"}, SessionEpoch: 1},
		},
		Services: []portalview.Service{
			{Name: "zot", Title: "Registry", Auth: "session", Roles: []string{"casa"}},
			{Name: "midias", Title: "Midias", Auth: "session", Roles: []string{"midia"}},
			{Name: "portal", Title: "Portal", Reserved: true},
		},
	}
	p := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(p, v); err != nil {
		t.Fatal(err)
	}
	return p
}

func srv(t *testing.T) http.Handler {
	t.Helper()
	h, err := NewServer(Options{
		ViewPath: viewFile(t),
		Sessions: session.NewManager([]byte("chave-de-teste-com-tamanho-suficiente"), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func post(t *testing.T, h http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = "192.168.1.20:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestLoginPageRenders(t *testing.T) {
	rec := httptest.NewRecorder()
	srv(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "<form") {
		t.Error("a pagina de login nao tem formulario")
	}
}

func TestLoginWithGoodCredentialsSetsTheCookie(t *testing.T) {
	rec := post(t, srv(t), "/login", url.Values{"user": {"samuel"}, "password": {senha}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("codigo = %d, quer 303", rec.Code)
	}
	var c *http.Cookie
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == CookieName {
			c = ck
		}
	}
	if c == nil {
		t.Fatal("cookie de sessao nao foi setado")
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie sem as protecoes: HttpOnly=%v Secure=%v SameSite=%v", c.HttpOnly, c.Secure, c.SameSite)
	}
	if c.Domain != ".denanis.lan" {
		t.Errorf("Domain = %q, quer .denanis.lan: sem isso nao ha SSO entre subdominios", c.Domain)
	}
}

func TestLoginWithWrongPasswordDoesNotSetACookie(t *testing.T) {
	rec := post(t, srv(t), "/login", url.Values{"user": {"samuel"}, "password": {"errada"}})
	if rec.Code == http.StatusSeeOther {
		t.Fatal("senha errada nao pode redirecionar como sucesso")
	}
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == CookieName && ck.Value != "" {
			t.Fatal("senha errada setou cookie de sessao")
		}
	}
}

func TestLoginWithUnknownUserLooksTheSameAsAWrongPassword(t *testing.T) {
	// Mensagens diferentes entregariam quais usuarios existem.
	a := post(t, srv(t), "/login", url.Values{"user": {"samuel"}, "password": {"errada"}})
	b := post(t, srv(t), "/login", url.Values{"user": {"fantasma"}, "password": {"errada"}})
	if a.Code != b.Code {
		t.Errorf("codigos diferentes: %d vs %d", a.Code, b.Code)
	}
	if a.Body.String() != b.Body.String() {
		t.Error("corpos diferentes: a resposta revela se o usuario existe")
	}
}

func TestLoginIsRateLimited(t *testing.T) {
	h, err := NewServer(Options{
		ViewPath: viewFile(t),
		Sessions: session.NewManager([]byte("chave-de-teste-com-tamanho-suficiente"), time.Hour),
		Limiter:  NewLimiter(2, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {"errada"}})
	post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {"errada"}})
	rec := post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {senha}})
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("codigo = %d, quer 429 mesmo com a senha certa", rec.Code)
	}
}

func TestLogoutClearsTheCookie(t *testing.T) {
	rec := post(t, srv(t), "/logout", nil)
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == CookieName {
			if ck.MaxAge >= 0 && ck.Value != "" {
				t.Error("logout nao expirou o cookie")
			}
			return
		}
	}
	t.Error("logout nao mexeu no cookie")
}

func TestServerRefusesToStartWithoutAView(t *testing.T) {
	// Falha fechada: sem view o portal nao sabe quem existe nem o que esta
	// roteado, e subir assim seria servir um login que nunca autentica.
	_, err := NewServer(Options{
		ViewPath: filepath.Join(t.TempDir(), "nao-existe.json"),
		Sessions: session.NewManager([]byte("chave-de-teste-com-tamanho-suficiente"), time.Hour),
		Limiter:  NewLimiter(10, time.Minute),
	})
	if err == nil {
		t.Fatal("esperava recusa quando a view nao existe")
	}
	_ = os.Remove("")
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go get golang.org/x/crypto/bcrypt && go test ./internal/portal/`
Expected: FAIL — `undefined: NewServer`

- [ ] **Step 3: Escrever os templates**

Create `internal/portal/templates/layout.html`:

```html
{{define "layout"}}<!doctype html>
<html lang="pt-BR">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} — homelab</title>
<style>
:root { color-scheme: light dark; --bg: Canvas; --fg: CanvasText; --muted: color-mix(in srgb, CanvasText 55%, Canvas); --line: color-mix(in srgb, CanvasText 15%, Canvas); }
* { box-sizing: border-box; }
body { margin: 0; font: 15px/1.5 system-ui, sans-serif; background: var(--bg); color: var(--fg); }
.wrap { display: flex; min-height: 100vh; }
nav { width: 15rem; border-right: 1px solid var(--line); padding: 1rem; flex-shrink: 0; }
nav h1 { font-size: 1rem; margin: 0 0 1rem; }
nav a { display: block; padding: .4rem .5rem; border-radius: .3rem; color: inherit; text-decoration: none; }
nav a:hover { background: var(--line); }
nav .desc { color: var(--muted); font-size: .8rem; }
main { flex: 1; padding: 1.5rem; min-width: 0; }
form.login { max-width: 20rem; margin: 15vh auto; }
label { display: block; margin: .75rem 0 .25rem; }
input { width: 100%; padding: .5rem; border: 1px solid var(--line); border-radius: .3rem; background: var(--bg); color: var(--fg); }
button { margin-top: 1rem; padding: .5rem 1rem; border: 1px solid var(--line); border-radius: .3rem; background: var(--bg); color: var(--fg); cursor: pointer; }
.erro { color: #c00; margin-top: .75rem; }
pre.log { background: color-mix(in srgb, CanvasText 6%, Canvas); padding: .75rem; border-radius: .3rem; overflow-x: auto; max-height: 70vh; }
</style>
</head>
<body>{{template "body" .}}</body>
</html>{{end}}
```

Create `internal/portal/templates/login.html`:

```html
{{define "body"}}
<form class="login" method="post" action="/login">
  <h1>homelab</h1>
  <label for="user">usuario</label>
  <input id="user" name="user" autocomplete="username" autofocus required>
  <label for="password">senha</label>
  <input id="password" name="password" type="password" autocomplete="current-password" required>
  <button type="submit">entrar</button>
  {{if .Erro}}<p class="erro">{{.Erro}}</p>{{end}}
</form>
{{end}}
```

- [ ] **Step 4: Implementar o servidor e o login**

Create `internal/portal/server.go`:

```go
// Package portal serves the homelab's front door and is, at the same time, the
// forward-auth endpoint the proxy calls before every request.
//
// It never reads homelab.yml or secrets.yml, and never touches the Docker
// socket: it consumes the resolved view that homelabd writes, and talks to
// homelabd over a unix socket for runtime state. That is the whole reason the
// two are separate processes.
package portal

import (
	"embed"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"sync"
	"time"

	"homelab/internal/portalview"
	"homelab/internal/session"
)

//go:embed templates/*.html
var templatesFS embed.FS

// CookieName is also the name the proxy's forward_auth flow relies on.
const CookieName = "homelab_session"

type Options struct {
	ViewPath string
	Sessions *session.Manager
	Limiter  *Limiter
	Now      func() time.Time
}

type Server struct {
	opts  Options
	tmpl  *template.Template
	mu    sync.RWMutex
	cache *portalview.View
	mtime time.Time
}

func NewServer(opts Options) (http.Handler, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	tmpl, err := template.ParseFS(templatesFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("carregando templates: %w", err)
	}
	s := &Server{opts: opts, tmpl: tmpl}
	// Fail closed at startup: without a view the portal knows neither who
	// exists nor what is routed, and serving a login that can never
	// authenticate is worse than not starting.
	if _, err := s.reload(); err != nil {
		return nil, fmt.Errorf("view do portal indisponivel: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.loginSubmit)
	mux.HandleFunc("POST /logout", s.logout)
	return mux, nil
}

// reload re-reads the view when homelabd has replaced it. Cheap enough to do
// per request: one Stat, and a parse only when the mtime moved.
func (s *Server) reload() (*portalview.View, error) {
	info, err := os.Stat(s.opts.ViewPath)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	if s.cache != nil && info.ModTime().Equal(s.mtime) {
		v := s.cache
		s.mu.RUnlock()
		return v, nil
	}
	s.mu.RUnlock()

	v, err := portalview.Load(s.opts.ViewPath)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.cache, s.mtime = v, info.ModTime()
	s.mu.Unlock()
	return v, nil
}

// view returns nil when the view cannot be read. Every caller treats nil as
// deny — authz.Decide does exactly that.
func (s *Server) view() *portalview.View {
	v, err := s.reload()
	if err != nil {
		return nil
	}
	return v
}
```

Create `internal/portal/login.go`:

```go
package portal

import (
	"crypto/subtle"
	"net"
	"net/http"

	"golang.org/x/crypto/bcrypt"
)

// mensagemGenerica is deliberately the same for a wrong password and an unknown
// user: distinct messages would enumerate accounts.
const mensagemGenerica = "usuario ou senha invalidos"

type pageData struct {
	Title string
	Erro  string
}

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	s.renderLogin(w, http.StatusOK, "")
}

func (s *Server) renderLogin(w http.ResponseWriter, code int, erro string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = s.tmpl.ExecuteTemplate(w, "layout", pageData{Title: "entrar", Erro: erro})
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.opts.Limiter.Allow(clientIP(r)) {
		s.renderLogin(w, http.StatusTooManyRequests, "tentativas demais, espere um pouco")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderLogin(w, http.StatusBadRequest, mensagemGenerica)
		return
	}
	user := r.PostFormValue("user")
	pass := r.PostFormValue("password")

	v := s.view()
	if v == nil {
		s.renderLogin(w, http.StatusServiceUnavailable, "configuracao indisponivel, tente de novo")
		return
	}
	u, ok := v.Users[user]

	// Compare even when the user does not exist, against a fixed hash, so the
	// response time does not reveal which usernames are real.
	hash := u.PasswordHash
	if !ok {
		hash = "$2a$10$invalidinvalidinvalidinvalidinvalidinvalidinvalidinvalidin"
	}
	err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(pass))
	if !ok || err != nil || subtle.ConstantTimeCompare([]byte(user), []byte(user)) != 1 {
		s.renderLogin(w, http.StatusUnauthorized, mensagemGenerica)
		return
	}

	tok, err := s.opts.Sessions.Issue(user, u.SessionEpoch)
	if err != nil {
		s.renderLogin(w, http.StatusInternalServerError, "nao consegui abrir a sessao")
		return
	}
	http.SetCookie(w, s.cookie(v.Domain, tok, 0))
	dest := r.URL.Query().Get("redirect")
	if dest == "" || dest[0] != '/' {
		// Only same-site paths: an absolute URL here would be an open redirect.
		dest = "/"
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	v := s.view()
	domain := ""
	if v != nil {
		domain = v.Domain
	}
	http.SetCookie(w, s.cookie(domain, "", -1))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// cookie carries identity across every subdomain, which is what makes SSO work
// without any service knowing about authentication.
func (s *Server) cookie(domain, value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     CookieName,
		Value:    value,
		Path:     "/",
		Domain:   "." + domain,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}
```

- [ ] **Step 5: Rodar e confirmar que passa**

Run: `go test ./internal/portal/ -v`
Expected: PASS. Se `TestLoginWithUnknownUserLooksTheSameAsAWrongPassword` falhar, é porque o corpo difere — confira que os dois caminhos passam por `renderLogin` com a mesma mensagem e o mesmo código.

- [ ] **Step 6: Commit**

```bash
git add internal/portal go.mod go.sum
git commit -m "feat: login com bcrypt, cookie de sessao e resposta que nao enumera usuarios"
```

---

### Task 7: `/auth/verify` — o endpoint do forward-auth

**Files:**
- Create: `internal/portal/verify.go`, `internal/portal/verify_test.go`
- Modify: `internal/portal/server.go` (registrar a rota)
- Test: `internal/portal/verify_test.go`

**Interfaces:**
- Consumes: `internal/authz` (T4), `internal/session` (T3)
- Produces: rota `GET /auth/verify`, e a função `serviceFromHost(host, domain string) string`

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/portal/verify_test.go`:

```go
package portal

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"homelab/internal/session"
)

func verifyReq(t *testing.T, h http.Handler, host string, cookie *http.Cookie, extra map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/auth/verify", nil)
	r.Header.Set("X-Forwarded-Host", host)
	r.Header.Set("X-Forwarded-Uri", "/algum/caminho")
	for k, v := range extra {
		r.Header.Set(k, v)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func sessionCookie(t *testing.T, user string, epoch int) *http.Cookie {
	t.Helper()
	tok, err := session.NewManager([]byte("chave-de-teste-com-tamanho-suficiente"), time.Hour).Issue(user, epoch)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: CookieName, Value: tok}
}

func TestVerifyAllowsAndInjectsIdentity(t *testing.T) {
	rec := verifyReq(t, srv(t), "zot.denanis.lan", sessionCookie(t, "fulano", 1), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200", rec.Code)
	}
	if got := rec.Header().Get("X-Homelab-User"); got != "fulano" {
		t.Errorf("X-Homelab-User = %q", got)
	}
	if got := rec.Header().Get("X-Homelab-Roles"); got != "casa" {
		t.Errorf("X-Homelab-Roles = %q", got)
	}
}

func TestVerifyRedirectsToLoginWithoutSession(t *testing.T) {
	rec := verifyReq(t, srv(t), "zot.denanis.lan", nil, nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("codigo = %d, quer 302", rec.Code)
	}
	loc := rec.Header().Get("Location")
	if loc == "" || !containsAll(loc, "/login", "redirect=") {
		t.Errorf("Location = %q, quer levar ao login preservando o destino", loc)
	}
}

func TestVerifyForbidsWithoutTheRole(t *testing.T) {
	rec := verifyReq(t, srv(t), "midias.denanis.lan", sessionCookie(t, "fulano", 1), nil)
	if rec.Code != http.StatusForbidden {
		t.Errorf("codigo = %d, quer 403: fulano nao tem a role midia", rec.Code)
	}
}

func TestVerifyDeniesUnknownHost(t *testing.T) {
	rec := verifyReq(t, srv(t), "nao-existe.denanis.lan", sessionCookie(t, "samuel", 1), nil)
	if rec.Code != http.StatusForbidden {
		t.Errorf("codigo = %d, quer 403 para host que nao e servico da view", rec.Code)
	}
}

func TestVerifyIgnoresClientSuppliedIdentityHeaders(t *testing.T) {
	// O Caddy ja descarta esses headers antes de chamar o verify, mas depender
	// so disso poe a garantia inteira numa linha de config. Aqui e defesa em
	// profundidade: o verify SEMPRE sobrescreve, nunca acrescenta.
	rec := verifyReq(t, srv(t), "zot.denanis.lan", sessionCookie(t, "fulano", 1), map[string]string{
		"X-Homelab-User":  "samuel",
		"X-Homelab-Roles": "admin",
	})
	if got := rec.Header().Get("X-Homelab-User"); got != "fulano" {
		t.Errorf("X-Homelab-User = %q: o header do cliente sobreviveu", got)
	}
	if got := rec.Header().Get("X-Homelab-Roles"); got != "casa" {
		t.Errorf("X-Homelab-Roles = %q: o header do cliente sobreviveu", got)
	}
}

func TestVerifyAllowsAuthNoneWithoutSession(t *testing.T) {
	rec := verifyReq(t, srvComPainel(t), "painel.denanis.lan", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("codigo = %d, quer 200 para servico com auth none", rec.Code)
	}
}

func TestServiceFromHost(t *testing.T) {
	casos := []struct{ host, domain, quer string }{
		{"zot.denanis.lan", "denanis.lan", "zot"},
		{"zot.denanis.lan:443", "denanis.lan", "zot"},
		{"ZOT.DENANIS.LAN", "denanis.lan", "zot"},
		{"denanis.lan", "denanis.lan", "portal"},
		{"portal.denanis.lan", "denanis.lan", "portal"},
		{"outro.dominio.com", "denanis.lan", ""},
		{"a.b.denanis.lan", "denanis.lan", ""},
	}
	for _, c := range casos {
		if got := serviceFromHost(c.host, c.domain); got != c.quer {
			t.Errorf("serviceFromHost(%q, %q) = %q, quer %q", c.host, c.domain, got, c.quer)
		}
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
```

E acrescente ao `server_test.go` um helper que inclui um serviço `auth: none`:

```go
func srvComPainel(t *testing.T) http.Handler {
	t.Helper()
	hash, _ := bcrypt.GenerateFromPassword([]byte(senha), 10)
	v := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"casa": {}},
		Users:  map[string]portalview.User{"fulano": {PasswordHash: string(hash), Roles: []string{"casa"}, SessionEpoch: 1}},
		Services: []portalview.Service{
			{Name: "painel", Title: "Painel", Auth: "none"},
		},
	}
	p := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(p, v); err != nil {
		t.Fatal(err)
	}
	h, err := NewServer(Options{
		ViewPath: p,
		Sessions: session.NewManager([]byte("chave-de-teste-com-tamanho-suficiente"), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/portal/ -run Verify`
Expected: FAIL — rota inexistente, `undefined: serviceFromHost`

- [ ] **Step 3: Implementar**

Create `internal/portal/verify.go`:

```go
package portal

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"homelab/internal/authz"
)

// serviceFromHost maps a Host to a service name. Only a single label under the
// domain counts: `a.b.denanis.lan` is not a service, and treating it as one
// would let a crafted Host reach a decision it should not.
//
// The bare domain and `portal.<domain>` both mean the portal — the two names it
// answers on, per the generated Caddyfile.
func serviceFromHost(host, domain string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	domain = strings.ToLower(domain)
	if host == domain {
		return "portal"
	}
	sub, ok := strings.CutSuffix(host, "."+domain)
	if !ok || sub == "" || strings.Contains(sub, ".") {
		return ""
	}
	return sub
}

// verify is what the proxy calls before letting any request through. 200 means
// allow, and the identity headers it sets are the only ones a service ever
// sees: they are always assigned, never appended, so a header the client sent
// cannot survive even if the proxy stopped stripping it.
func (s *Server) verify(w http.ResponseWriter, r *http.Request) {
	v := s.view()
	if v == nil {
		http.Error(w, "configuracao indisponivel", http.StatusServiceUnavailable)
		return
	}
	service := serviceFromHost(r.Header.Get("X-Forwarded-Host"), v.Domain)

	user, epoch, hasSession := "", 0, false
	if c, err := r.Cookie(CookieName); err == nil {
		if u, e, err := s.opts.Sessions.Verify(c.Value); err == nil {
			user, epoch, hasSession = u, e, true
		}
	}

	decision, roles := authz.Decide(v, user, epoch, hasSession, service)
	switch decision {
	case authz.Allow:
		w.Header().Set("X-Homelab-User", user)
		w.Header().Set("X-Homelab-Roles", strings.Join(roles, ","))
		w.WriteHeader(http.StatusOK)
	case authz.DenyNoSession:
		dest := r.Header.Get("X-Forwarded-Uri")
		if dest == "" {
			dest = "/"
		}
		u := url.URL{
			Scheme:   "https",
			Host:     v.Domain,
			Path:     "/login",
			RawQuery: url.Values{"redirect": {dest}}.Encode(),
		}
		http.Redirect(w, r, u.String(), http.StatusFound)
	default:
		http.Error(w, "voce nao tem acesso a este servico", http.StatusForbidden)
	}
}
```

Modify `internal/portal/server.go` — registre a rota junto das outras:

```go
	mux.HandleFunc("GET /auth/verify", s.verify)
```

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./internal/portal/ -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/portal
git commit -m "feat: endpoint de forward-auth que sempre sobrescreve a identidade"
```

---

### Task 8: O catálogo — sidebar filtrada por role

**Files:**
- Create: `internal/portal/catalog.go`, `internal/portal/catalog_test.go`, `internal/portal/templates/catalog.html`
- Modify: `internal/portal/server.go`
- Test: `internal/portal/catalog_test.go`

**Interfaces:**
- Consumes: `internal/authz` (T4)
- Produces: rota `GET /`, e `func (s *Server) visibleServices(v *portalview.View, user string, epoch int, hasSession bool) []portalview.Service`

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/portal/catalog_test.go`:

```go
package portal

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func get(t *testing.T, h http.Handler, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestCatalogRedirectsAnonymousToLogin(t *testing.T) {
	rec := get(t, srv(t), "/", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("codigo = %d, quer 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/login") {
		t.Errorf("Location = %q", loc)
	}
}

func TestCatalogShowsOnlyWhatTheRoleReaches(t *testing.T) {
	// fulano tem a role casa: alcanca o zot, nao alcanca midias.
	rec := get(t, srv(t), "/", sessionCookie(t, "fulano", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Registry") {
		t.Error("a sidebar nao mostrou o zot, que fulano alcanca")
	}
	if strings.Contains(body, "Midias") {
		t.Error("a sidebar mostrou um servico que fulano nao alcanca")
	}
}

func TestCatalogShowsEverythingToSuperuser(t *testing.T) {
	body := get(t, srv(t), "/", sessionCookie(t, "samuel", 1)).Body.String()
	for _, quer := range []string{"Registry", "Midias"} {
		if !strings.Contains(body, quer) {
			t.Errorf("superuser nao viu %q", quer)
		}
	}
}

func TestCatalogNeverListsThePortalItself(t *testing.T) {
	// O portal e a pagina em que voce ja esta; lista-lo e ruido.
	body := get(t, srv(t), "/", sessionCookie(t, "samuel", 1)).Body.String()
	if strings.Contains(body, `href="https://portal.`) {
		t.Error("a sidebar linkou para o proprio portal")
	}
}

func TestCatalogLinksUseTheServiceSubdomain(t *testing.T) {
	body := get(t, srv(t), "/", sessionCookie(t, "fulano", 1)).Body.String()
	if !strings.Contains(body, `href="https://zot.denanis.lan/"`) {
		t.Errorf("link do zot ausente ou errado:\n%s", body)
	}
}

func TestCatalogEscapesServiceTitles(t *testing.T) {
	// O titulo vem de uma label do compose.yml. Se alguem puser HTML la, ele
	// tem de aparecer como texto, nao executar.
	h := srvComTituloHostil(t)
	body := get(t, h, "/", sessionCookie(t, "fulano", 1)).Body.String()
	if strings.Contains(body, "<script>alert") {
		t.Error("titulo de servico foi interpolado sem escape")
	}
}
```

E acrescente ao `server_test.go`:

```go
func srvComTituloHostil(t *testing.T) http.Handler {
	t.Helper()
	hash, _ := bcrypt.GenerateFromPassword([]byte(senha), 10)
	v := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"casa": {}},
		Users:  map[string]portalview.User{"fulano": {PasswordHash: string(hash), Roles: []string{"casa"}, SessionEpoch: 1}},
		Services: []portalview.Service{
			{Name: "x", Title: "<script>alert(1)</script>", Auth: "session", Roles: []string{"casa"}},
		},
	}
	p := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(p, v); err != nil {
		t.Fatal(err)
	}
	h, err := NewServer(Options{
		ViewPath: p,
		Sessions: session.NewManager([]byte("chave-de-teste-com-tamanho-suficiente"), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/portal/ -run Catalog`
Expected: FAIL — rota `/` inexistente

- [ ] **Step 3: Escrever o template**

Create `internal/portal/templates/catalog.html`:

```html
{{define "body"}}
<div class="wrap">
  <nav>
    <h1>homelab</h1>
    {{range .Servicos}}
      <a href="https://{{.Name}}.{{$.Dominio}}/">{{.Title}}
        {{if .Description}}<span class="desc">{{.Description}}</span>{{end}}
      </a>
    {{else}}
      <p class="desc">nenhuma ferramenta disponivel para as suas roles</p>
    {{end}}
    <hr>
    <a href="/diag">diagnostico</a>
    <form method="post" action="/logout"><button type="submit">sair</button></form>
  </nav>
  <main>
    <h2>ola, {{.Usuario}}</h2>
    <p class="desc">roles: {{.Roles}}</p>
  </main>
</div>
{{end}}
```

- [ ] **Step 4: Implementar**

Create `internal/portal/catalog.go`:

```go
package portal

import (
	"net/http"
	"strings"

	"homelab/internal/authz"
	"homelab/internal/portalview"
)

type catalogData struct {
	Title    string
	Dominio  string
	Usuario  string
	Roles    string
	Servicos []portalview.Service
}

// visibleServices runs the same authorization decision the proxy will run, so
// the sidebar can never offer a link that would then 403. The portal itself is
// left out: it is the page you are already on.
func (s *Server) visibleServices(v *portalview.View, user string, epoch int, hasSession bool) []portalview.Service {
	var out []portalview.Service
	for _, svc := range v.Services {
		if svc.Reserved {
			continue
		}
		if d, _ := authz.Decide(v, user, epoch, hasSession, svc.Name); d == authz.Allow {
			out = append(out, svc)
		}
	}
	return out
}

func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	v := s.view()
	if v == nil {
		http.Error(w, "configuracao indisponivel", http.StatusServiceUnavailable)
		return
	}
	c, err := r.Cookie(CookieName)
	if err != nil {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	user, epoch, err := s.opts.Sessions.Verify(c.Value)
	if err != nil {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	u, ok := v.Users[user]
	if !ok || u.SessionEpoch != epoch {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = s.tmpl.ExecuteTemplate(w, "layout", catalogData{
		Title:    "ferramentas",
		Dominio:  v.Domain,
		Usuario:  user,
		Roles:    strings.Join(u.Roles, ", "),
		Servicos: s.visibleServices(v, user, epoch, true),
	})
}
```

Modify `internal/portal/server.go` — registre `mux.HandleFunc("GET /{$}", s.catalog)`.

**Atenção ao template:** o `ParseFS` carrega `login.html` e `catalog.html`, que **ambos definem `body`** — o último vence, e as duas páginas sairiam iguais. Separe: renomeie os blocos para `body_login` e `body_catalog`, e faça o `layout` receber o nome do bloco, ou use um `template.Template` por página com `ParseFS(templatesFS, "templates/layout.html", "templates/<pagina>.html")`. **Escolha uma das duas e diga qual no relatório** — a segunda é mais simples e é a que eu recomendo.

- [ ] **Step 5: Rodar e confirmar que passa**

Run: `go test ./internal/portal/ -v`
Expected: PASS. Se `login` e `catalog` renderizarem a mesma coisa, é a colisão de blocos descrita acima.

- [ ] **Step 6: Commit**

```bash
git add internal/portal
git commit -m "feat: catalogo com sidebar filtrada pela mesma decisao que o proxy usa"
```

---

### Task 9: Diagnóstico — status, config e log ao vivo

**Files:**
- Create: `internal/portal/diag.go`, `internal/portal/diag_test.go`, `internal/portal/templates/diag.html`
- Modify: `internal/portal/server.go`
- Test: `internal/portal/diag_test.go`

**Interfaces:**
- Consumes: `internal/authz`, o socket unix do `homelabd`
- Produces:
  - campo `HomelabdSocket string` em `Options`
  - rotas `GET /diag` e `GET /diag/logs/{service}` (stream SSE)

- [ ] **Step 1: Escrever os testes que falham**

Create `internal/portal/diag_test.go`:

```go
package portal

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDiagRequiresSuperuser(t *testing.T) {
	// A aba completa mostra log de todo servico e o estado do reconciliador.
	// Ver log de um servico e ter acesso a ele; ver o de todos e ser admin.
	if rec := get(t, srv(t), "/diag", sessionCookie(t, "fulano", 1)); rec.Code != http.StatusForbidden {
		t.Errorf("nao-superuser: codigo = %d, quer 403", rec.Code)
	}
	if rec := get(t, srv(t), "/diag", sessionCookie(t, "samuel", 1)); rec.Code != http.StatusOK {
		t.Errorf("superuser: codigo = %d, quer 200", rec.Code)
	}
}

func TestDiagRedirectsAnonymous(t *testing.T) {
	if rec := get(t, srv(t), "/diag", nil); rec.Code != http.StatusFound {
		t.Errorf("codigo = %d, quer 302", rec.Code)
	}
}

func TestLogStreamRequiresAccessToTheService(t *testing.T) {
	// Log vaza informacao: ver o de um servico exige a mesma role que alcanca
	// o servico.
	if rec := get(t, srv(t), "/diag/logs/midias", sessionCookie(t, "fulano", 1)); rec.Code != http.StatusForbidden {
		t.Errorf("servico fora da role: codigo = %d, quer 403", rec.Code)
	}
}

func TestLogStreamRejectsUnknownService(t *testing.T) {
	if rec := get(t, srv(t), "/diag/logs/fantasma", sessionCookie(t, "samuel", 1)); rec.Code != http.StatusForbidden {
		t.Errorf("codigo = %d, quer 403", rec.Code)
	}
}

func TestDiagPageIsHTMLAndMentionsTheServices(t *testing.T) {
	rec := get(t, srv(t), "/diag", sessionCookie(t, "samuel", 1))
	body := rec.Body.String()
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(body, "zot") {
		t.Error("a pagina de diagnostico nao lista os servicos")
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./internal/portal/ -run Diag`
Expected: FAIL — rota inexistente

- [ ] **Step 3: Escrever o template**

Create `internal/portal/templates/diag.html`:

```html
{{define "body"}}
<div class="wrap">
  <nav>
    <h1>diagnostico</h1>
    <a href="/">voltar</a>
    <hr>
    {{range .Servicos}}
      <a href="#" hx-get="/diag/logs/{{.Name}}" hx-target="#log" hx-swap="innerHTML">{{.Name}}</a>
    {{end}}
  </nav>
  <main>
    <h2>log</h2>
    <pre class="log" id="log">escolha um servico na barra lateral</pre>
  </main>
</div>
<script src="/static/htmx.min.js"></script>
{{end}}
```

- [ ] **Step 4: Implementar**

Create `internal/portal/diag.go`:

```go
package portal

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"homelab/internal/authz"
	"homelab/internal/portalview"
)

// homelabdClient talks to the daemon over its unix socket. The portal has no
// Docker socket of its own, by design: the worst a compromised portal can do is
// read logs and restart services, never run code on the host.
func (s *Server) homelabdClient() *http.Client {
	return &http.Client{
		Timeout: 0, // log streaming is long-lived; the request context bounds it
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", s.opts.HomelabdSocket)
			},
		},
	}
}

// sessionUser resolves the caller, or writes the redirect/denial itself and
// returns ok=false.
func (s *Server) sessionUser(w http.ResponseWriter, r *http.Request) (*portalview.View, string, int, bool) {
	v := s.view()
	if v == nil {
		http.Error(w, "configuracao indisponivel", http.StatusServiceUnavailable)
		return nil, "", 0, false
	}
	c, err := r.Cookie(CookieName)
	if err != nil {
		http.Redirect(w, r, "/login", http.StatusFound)
		return nil, "", 0, false
	}
	user, epoch, err := s.opts.Sessions.Verify(c.Value)
	if err != nil {
		http.Redirect(w, r, "/login", http.StatusFound)
		return nil, "", 0, false
	}
	u, ok := v.Users[user]
	if !ok || u.SessionEpoch != epoch {
		http.Redirect(w, r, "/login", http.StatusFound)
		return nil, "", 0, false
	}
	return v, user, epoch, true
}

func (s *Server) isSuperuser(v *portalview.View, user string) bool {
	for _, r := range v.Users[user].Roles {
		if v.Roles[r].Superuser {
			return true
		}
	}
	return false
}

func (s *Server) diag(w http.ResponseWriter, r *http.Request) {
	v, user, _, ok := s.sessionUser(w, r)
	if !ok {
		return
	}
	if !s.isSuperuser(v, user) {
		http.Error(w, "o diagnostico completo exige uma role superuser", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = s.tmpl.ExecuteTemplate(w, "layout", catalogData{
		Title:    "diagnostico",
		Dominio:  v.Domain,
		Usuario:  user,
		Servicos: v.Services,
	})
}

// logs proxies the daemon's stream. Authorization is the same rule as reaching
// the service: seeing a service's log is seeing the service.
func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	v, user, epoch, ok := s.sessionUser(w, r)
	if !ok {
		return
	}
	service := r.PathValue("service")
	if d, _ := authz.Decide(v, user, epoch, true, service); d != authz.Allow {
		http.Error(w, "voce nao tem acesso ao log deste servico", http.StatusForbidden)
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet,
		"http://homelabd/services/"+service+"/logs?tail=200", nil)
	if err != nil {
		http.Error(w, "nao consegui montar a requisicao", http.StatusInternalServerError)
		return
	}
	resp, err := s.homelabdClient().Do(req)
	if err != nil {
		http.Error(w, "o homelabd nao respondeu", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			// Escaped: log content is untrusted text and lands inside <pre>.
			if _, werr := io.WriteString(w, escapeForPre(string(buf[:n]))); werr != nil {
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
}

var preEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func escapeForPre(s string) string { return preEscaper.Replace(s) }
```

Modify `internal/portal/server.go` — acrescente ao `Options` o campo `HomelabdSocket string`, e registre:

```go
	mux.HandleFunc("GET /diag", s.diag)
	mux.HandleFunc("GET /diag/logs/{service}", s.logs)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))
```

E acrescente o embed do HTMX:

```go
//go:embed static/htmx.min.js
var staticFS embed.FS
```

- [ ] **Step 5: Baixar o HTMX para dentro do repositório**

Run:
```bash
mkdir -p internal/portal/static
curl -fsSL -o internal/portal/static/htmx.min.js https://unpkg.com/htmx.org@2.0.4/dist/htmx.min.js
ls -la internal/portal/static/htmx.min.js
```
Expected: um arquivo de ~48KB. **Ele é versionado de propósito**: o portal não pode depender de CDN — a rede do homelab é local, e um script externo quebraria o portal exatamente quando a internet cair.

- [ ] **Step 6: Rodar e confirmar que passa**

Run: `go test ./internal/portal/ -v`
Expected: PASS

- [ ] **Step 7: Commit**

```bash
git add internal/portal
git commit -m "feat: aba de diagnostico com log ao vivo, HTMX servido do proprio binario"
```

---

### Task 10: O binário do portal

**Files:**
- Create: `cmd/portal/main.go`, `cmd/portal/main_test.go`
- Test: `cmd/portal/main_test.go`

**Interfaces:**
- Consumes: `internal/portal`, `internal/session`, `internal/paths`
- Produces: o binário `portal`, que lê a chave de sessão da variável `HOMELAB_SESSION_KEY`

- [ ] **Step 1: Escrever o teste que falha**

Create `cmd/portal/main_test.go`:

```go
package main

import (
	"strings"
	"testing"
)

func TestSessionKeyIsRequired(t *testing.T) {
	// Falha fechada: sem chave nao ha assinatura de sessao, e subir assim
	// significaria emitir cookies que qualquer um forja.
	if _, err := sessionKey(""); err == nil {
		t.Fatal("esperava recusa de chave vazia")
	}
}

func TestSessionKeyRejectsShort(t *testing.T) {
	if _, err := sessionKey("curta"); err == nil || !strings.Contains(err.Error(), "32") {
		t.Fatalf("erro = %v, quer citar o minimo de 32 bytes", err)
	}
}

func TestSessionKeyAcceptsLongEnough(t *testing.T) {
	k, err := sessionKey(strings.Repeat("a", 32))
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if len(k) != 32 {
		t.Errorf("len = %d", len(k))
	}
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./cmd/portal/`
Expected: FAIL — `undefined: sessionKey`

- [ ] **Step 3: Implementar**

Create `cmd/portal/main.go`:

```go
// Command portal serves the homelab's front door and answers the proxy's
// forward-auth calls. It runs in a container with no Docker socket: the only
// things it can reach are the resolved view and the daemon's unix socket.
package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"homelab/internal/paths"
	"homelab/internal/portal"
	"homelab/internal/session"
)

const sessionTTL = 7 * 24 * time.Hour

func sessionKey(raw string) ([]byte, error) {
	if len(raw) < 32 {
		return nil, fmt.Errorf("HOMELAB_SESSION_KEY tem %d bytes, o minimo e 32", len(raw))
	}
	return []byte(raw), nil
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	// The key arrives as a file mounted by Compose secrets, never as an env
	// var: docker inspect shows .Config.Env in plain text.
	raw, err := os.ReadFile("/run/secrets/session_key")
	if err != nil {
		log.Error("nao consegui ler /run/secrets/session_key", "erro", err)
		os.Exit(1)
	}
	key, err := sessionKey(string(raw))
	if err != nil {
		log.Error("chave de sessao invalida", "erro", err)
		os.Exit(1)
	}

	h, err := portal.NewServer(portal.Options{
		ViewPath:       paths.PortalView,
		HomelabdSocket: paths.Socket,
		Sessions:       session.NewManager(key, sessionTTL),
		Limiter:        portal.NewLimiter(10, time.Minute),
	})
	if err != nil {
		log.Error("portal nao subiu", "erro", err)
		os.Exit(1)
	}

	srv := &http.Server{Addr: ":8080", Handler: h, ReadHeaderTimeout: 10 * time.Second}
	log.Info("portal ouvindo", "addr", ":8080")
	if err := srv.ListenAndServe(); err != nil {
		log.Error("portal encerrou", "erro", err)
		os.Exit(1)
	}
}
```

Note que `sessionKey` recebe o conteúdo já lido: o teste exercita a validação sem tocar o filesystem.

- [ ] **Step 4: Rodar e confirmar que passa**

Run: `go test ./cmd/portal/ -v && go build ./...`
Expected: PASS e build limpo.

- [ ] **Step 5: Commit**

```bash
git add cmd/portal
git commit -m "feat: binario do portal, com a chave de sessao vindo de arquivo e nunca de env"
```

---

### Task 11: Ligar o forward-auth e publicar o portal

**Files:**
- Modify: `cmd/homelab/ctl.go`, `deploy/compose.yml`, `deploy/homelab.yml`, `deploy/secrets.example.yml`, `deploy/README.md`, `Makefile`
- Create: `deploy/portal.Dockerfile`

**Interfaces:**
- Consumes: tudo das tasks anteriores
- Produces: o `apply` passa a emitir `forward_auth`; o serviço `portal` existe no compose; o `zot` volta a ser roteado com `auth: session`

- [ ] **Step 1: Ligar o forward-auth**

Modify `cmd/homelab/ctl.go` — no `newApplier`, troque o `false` de `includeForwardAuth` por `true`, e reescreva o comentário:

```go
func newApplier(dev bool) *apply.Applier {
	// Marco 2: o portal existe, entao o forward_auth passa a ser emitido. No
	// Marco 1 isto era false porque apontar para um servico inexistente daria
	// 502 em toda rota.
	return apply.New(composeFiles(dev), dev, true, apply.ExecRunner{})
}
```

- [ ] **Step 2: Rodar os testes de golden do Caddyfile**

Run: `go test ./internal/caddy/ -v`
Expected: PASS — os goldens `auth-session`, `auth-none` e `portal` já cobrem o caminho com `IncludeForwardAuth: true`; o golden `marco-1` cobre o desligado e continua válido como caso de teste.

- [ ] **Step 3: Escrever o Dockerfile do portal**

Create `deploy/portal.Dockerfile`:

```dockerfile
# Imagem minima: o binario e estatico e nao precisa de nada em volta. Buildada
# no Mac com buildx --platform linux/arm64 e empurrada para o registry — nunca
# no Pi, onde o cartao SD faria um build levar dezenas de minutos.
FROM scratch
COPY portal /portal
EXPOSE 8080
ENTRYPOINT ["/portal"]
```

E acrescente ao `Makefile`:

```make
build-portal:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o bin/portal ./cmd/portal

image-portal: build-portal
	cp deploy/portal.Dockerfile bin/Dockerfile
	docker buildx build --platform linux/arm64 -t registry.denanis.lan/portal:dev --load -f bin/Dockerfile bin
```

- [ ] **Step 4: Declarar o portal e devolver a rota do zot**

Modify `deploy/compose.yml` — acrescente o serviço e a rede, e devolva o `zot` para roteado com sessão:

```yaml
  portal:
    image: registry.denanis.lan/portal:dev
    restart: always
    networks: [net_portal, net_registry]
    oom_score_adj: -500
    mem_limit: 64m
    environment:
      GOMEMLIMIT: 57MiB
    volumes:
      # Somente leitura: o portal consome a view, nunca a escreve.
      - /run/homelab/portal.json:/run/homelab/portal.json:ro
      - /run/homelab/homelabd.sock:/run/homelab/homelabd.sock
    secrets: [session_key]
    labels:
      homelab.port: "8080"
      homelab.title: Portal

  zot:
    # Volta a ser roteado agora que existe forward-auth. Deixou de ser
    # `auth: none` no Marco 1 porque um registry e alvo de ESCRITA, e o 6.5
    # exige servico somente leitura para dispensar autenticacao.
    labels:
      homelab.exposure: private
      homelab.auth: session
      homelab.roles: admin
      homelab.port: "5000"
      homelab.title: Registry
```

E o bloco de topo:

```yaml
secrets:
  session_key:
    file: /run/homelab/secrets/session_key
```

**Atenção:** o `portal.json` é montado como **arquivo**, e o `Write` da Task 1 instala por rename — o mesmo bind mount de arquivo que congelou o inode do Caddyfile no Marco 1. **Monte o diretório**, não o arquivo:

```yaml
      - /run/homelab:/run/homelab:ro
```

Mas isso exporia `secrets/` inteiro ao portal. **Decida e justifique no relatório:** ou o `portal.json` ganha diretório próprio (`/run/homelab/view/`), seguindo o precedente do `CaddyDir`, ou o portal relê por caminho a cada requisição sem depender do inode. **A primeira é a que eu recomendo**, pelo mesmo motivo que valeu para o Caddyfile — e exige mudar `paths.PortalView` para `RunDir + "/view/portal.json"`.

- [ ] **Step 5: Declarar o segredo e o usuário**

Modify `deploy/secrets.example.yml`:

```yaml
# Copie para /etc/homelab/secrets.yml e rode: chmod 0600 /etc/homelab/secrets.yml
# NUNCA versione o arquivo real.
#
# Hash de senha (bcrypt cost 10):
#   docker run --rm httpd:alpine htpasswd -nbB -C 10 samuel 'suasenha' | cut -d: -f2
# Chave de sessao (minimo 32 bytes; trocar invalida todas as sessoes):
#   openssl rand -base64 48
samuel_password: $2y$10$troque-isto-por-um-hash-bcrypt-de-verdade
session_key: troque-isto-por-pelo-menos-32-bytes-aleatorios
```

- [ ] **Step 6: Documentar no runbook**

Modify `deploy/README.md` — acrescente uma seção "Marco 2" cobrindo: buildar e empurrar a imagem do portal (`make image-portal` mais o push), gerar a `session_key`, e o aviso de que trocar a chave desloga todo mundo.

- [ ] **Step 7: Verificar de ponta a ponta na VM**

Run:
```bash
make build build-portal
limactl copy bin/homelab pios:/tmp/homelab
limactl copy deploy/compose.yml deploy/homelab.yml pios:/tmp/
limactl shell pios -- sudo bash -c '
  install -m 0755 /tmp/homelab /usr/local/bin/homelab
  install -m 0644 /tmp/compose.yml /tmp/homelab.yml /etc/homelab/
  homelab validate'
```
Expected: `configuracao valida`, listando `portal` e `zot`. Se reclamar de rede não compartilhada com o `caddy`, é a checagem `sharesNetwork` fazendo o trabalho dela — acrescente as redes que faltam.

- [ ] **Step 8: Commit**

```bash
git add cmd deploy Makefile internal
git commit -m "feat: ligar o forward-auth, publicar o portal e devolver o zot com auth session"
```

---

### Task 12: O teste de propagação de identidade — o mais importante do projeto

**Files:**
- Modify: `test/e2e_test.sh`, `deploy/compose.dev.yml`
- Test: `test/e2e_test.sh`

**Interfaces:**
- Consumes: tudo do marco 2A
- Produces: passos de e2e que provam o fluxo de autenticação de ponta a ponta

**Por que esta task existe e por que ela não pode ser um teste unitário.** O spec §10.6 nomeia isto como o teste que mais importa, e o motivo é específico: existe uma variante desta classe de bug em que o proxy responde **200 normalmente** e simplesmente **não propaga a identidade**, sem log de erro nenhum. Um teste que checasse só o status code passaria com o RBAC completamente quebrado. Por isso a sonda tem que **ecoar os headers que recebeu**, e a asserção tem que ser sobre o conteúdo deles.

- [ ] **Step 1: Fazer a sonda ecoar os headers recebidos**

Modify `deploy/compose.dev.yml` — troque o comando da sonda por um que devolva os headers da requisição:

```yaml
    # Ecoa os headers recebidos. E o que torna possivel afirmar PROPAGACAO DE
    # IDENTIDADE em vez de status code: existe uma variante desta classe de bug
    # em que o proxy responde 200 e simplesmente nao propaga, sem erro nenhum.
    command: sh -c "mkdir -p /www/cgi-bin && printf '#!/bin/sh\nprintf \"Content-type: text/plain\\\\n\\\\n\"\nprintf \"user=%%s\\\\n\" \"$$HTTP_X_HOMELAB_USER\"\nprintf \"roles=%%s\\\\n\" \"$$HTTP_X_HOMELAB_ROLES\"\n' > /www/cgi-bin/eco && chmod +x /www/cgi-bin/eco && httpd -f -p 8080 -h /www"
```

**Se o `httpd` do busybox não repassar os headers como `HTTP_*` para o CGI**, troque a sonda por um binário Go minúsculo em `services/eco/` que faça o mesmo — e **diga no relatório qual caminho você seguiu**. O que não pode acontecer é o passo virar uma asserção de status code.

- [ ] **Step 2: Escrever os passos de e2e**

Modify `test/e2e_test.sh` — acrescente depois do passo 9:

```bash
echo "14. login: credencial errada nao abre sessao, credencial certa abre"
code=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -o /dev/null -w '%{http_code}' \
  -X POST -d 'user=samuel&password=errada' https://denanis.lan/login 2>/dev/null || true)
[ "${code:-000}" = "401" ] || fail "senha errada devolveu ${code:-000}, quer 401"

jar=$(mktemp)
code=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -c "$jar" -o /dev/null -w '%{http_code}' \
  -X POST -d "user=samuel&password=$E2E_SENHA" https://denanis.lan/login 2>/dev/null || true)
[ "${code:-000}" = "303" ] || fail "senha certa devolveu ${code:-000}, quer 303"
grep -q homelab_session "$jar" || fail "o login nao gravou o cookie de sessao"

echo "15. sem sessao, o forward-auth manda para o login em vez de deixar passar"
code=$(curl -sk --resolve probe.denanis.lan:443:127.0.0.1 -o /dev/null -w '%{http_code}' \
  https://probe.denanis.lan/cgi-bin/eco 2>/dev/null || true)
[ "${code:-000}" = "302" ] || fail "sem sessao devolveu ${code:-000}, quer 302 para o login"

echo "16. PROPAGACAO DE IDENTIDADE: o servico recebe quem e o usuario"
# Este e o passo que o spec 10.6 chama de mais importante do projeto. Um teste
# de status code passaria com o RBAC quebrado: existe variante em que o proxy
# responde 200 e nao propaga nada.
corpo=$(curl -sk --resolve probe.denanis.lan:443:127.0.0.1 -b "$jar" \
  https://probe.denanis.lan/cgi-bin/eco 2>/dev/null || true)
echo "$corpo" | grep -q '^user=samuel$' \
  || fail "o servico nao recebeu a identidade. Recebeu: $corpo"
echo "$corpo" | grep -q '^roles=.*admin' \
  || fail "o servico nao recebeu as roles. Recebeu: $corpo"

echo "17. header forjado pelo cliente NAO sobrevive"
# A outra metade da mesma invariante. Sem isto, qualquer um vira admin mandando
# um header.
corpo=$(curl -sk --resolve probe.denanis.lan:443:127.0.0.1 -b "$jar" \
  -H 'X-Homelab-User: root' -H 'X-Homelab-Roles: superuser' \
  https://probe.denanis.lan/cgi-bin/eco 2>/dev/null || true)
echo "$corpo" | grep -q '^user=samuel$' \
  || fail "o header forjado pelo cliente sobreviveu. Recebeu: $corpo"
echo "$corpo" | grep -qv 'superuser' \
  || fail "as roles forjadas pelo cliente sobreviveram. Recebeu: $corpo"
echo "  identidade propagada pelo proxy e header do cliente descartado"

echo "18. a sidebar mostra so o que a role alcanca"
corpo=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -b "$jar" https://denanis.lan/ 2>/dev/null || true)
echo "$corpo" | grep -q 'Registry' || fail "o superuser nao viu o Registry na sidebar"

echo "19. logout invalida a sessao"
curl -sk --resolve denanis.lan:443:127.0.0.1 -b "$jar" -c "$jar" \
  -X POST -o /dev/null https://denanis.lan/logout 2>/dev/null || true
code=$(curl -sk --resolve probe.denanis.lan:443:127.0.0.1 -b "$jar" -o /dev/null -w '%{http_code}' \
  https://probe.denanis.lan/cgi-bin/eco 2>/dev/null || true)
[ "${code:-000}" = "302" ] || fail "depois do logout o acesso devolveu ${code:-000}, quer 302"
rm -f "$jar"
```

- [ ] **Step 3: Dar ao script uma senha conhecida**

Modify `test/e2e_test.sh` — no topo, junto das outras variáveis:

```bash
# Senha de teste. O passo de bootstrap grava o hash correspondente no
# secrets.yml da VM, para o e2e conseguir autenticar de verdade.
E2E_SENHA="senha-de-teste-do-e2e"
```

E no passo que prepara o ambiente, gere o hash e escreva no `secrets.yml` da VM junto com uma `session_key`:

```bash
hash=$(docker run --rm httpd:alpine htpasswd -nbB -C 10 samuel "$E2E_SENHA" | cut -d: -f2)
{
  printf 'samuel_password: %s\n' "$hash"
  printf 'session_key: %s\n' "$(head -c 48 /dev/urandom | base64 | tr -d '\n')"
} > /etc/homelab/secrets.yml
chmod 0600 /etc/homelab/secrets.yml
```

- [ ] **Step 4: Rodar o end-to-end**

Run:
```bash
make build build-portal
# instale os artefatos e a imagem do portal conforme o deploy/README.md
limactl shell pios -- sudo bash /tmp/e2e_test.sh
```
Expected: `TODOS OS PASSOS PASSARAM`. **Se o passo 16 ou 17 falhar, pare e me traga a saída** — são as duas metades da invariante que sustenta a segurança do sistema inteiro, e um deles falhando significa que serviço nenhum pode confiar nos headers.

- [ ] **Step 5: Commit**

```bash
git add test deploy
git commit -m "test: propagacao de identidade end-to-end, com o servico ecoando o que recebeu"
```

---

### Task 13: O app de relatórios semanais

**Files:**
- Create: `services/relatorios/main.go`, `services/relatorios/main_test.go`, `services/relatorios/Dockerfile`, `services/relatorios/templates/lista.html`
- Modify: `Makefile`
- Test: `services/relatorios/main_test.go`

**Interfaces:**
- Consumes: nada do resto do repositório — é um serviço independente, e isso é o ponto
- Produces: um binário que lista e serve arquivos de `DATA_DIR`, **sem uma linha de autenticação**

**A propriedade que esta task existe para demonstrar.** O app não sabe o que é login, sessão ou role. Ele lê `X-Homelab-User` para saber quem chegou, e confia — porque o proxy já validou e sempre sobrescreve esse header. Se você se pegar escrevendo checagem de senha aqui, o desenho falhou.

- [ ] **Step 1: Escrever os testes que falham**

Create `services/relatorios/main_test.go`:

```go
package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func dirComArquivos(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for nome, conteudo := range map[string]string{
		"2026-w36.pdf": "conteudo w36",
		"2026-w35.pdf": "conteudo w35",
		"rascunho.tmp": "nao deve aparecer",
	} {
		if err := os.WriteFile(filepath.Join(d, nome), []byte(conteudo), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(d, "subpasta"), 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func srv(t *testing.T) http.Handler {
	t.Helper()
	return newServer(dirComArquivos(t), 8)
}

func TestListaMostraOsRelatoriosEmOrdemDecrescente(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Homelab-User", "samuel")
	srv(t).ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Index(body, "2026-w36.pdf") > strings.Index(body, "2026-w35.pdf") {
		t.Error("o mais recente deveria vir primeiro")
	}
	if strings.Contains(body, "rascunho.tmp") {
		t.Error("arquivo fora do padrao apareceu na lista")
	}
	if strings.Contains(body, "subpasta") {
		t.Error("diretorio apareceu na lista")
	}
}

func TestListaSaudaOUsuarioQueOProxyInjetou(t *testing.T) {
	// O app nao tem autenticacao NENHUMA. Ele confia no header porque o proxy
	// sempre o sobrescreve. Isto e o ponto do desenho inteiro.
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Homelab-User", "fulano")
	srv(t).ServeHTTP(rec, r)
	if !strings.Contains(rec.Body.String(), "fulano") {
		t.Error("a pagina nao mostrou quem e o usuario")
	}
}

func TestDownloadServeOArquivo(t *testing.T) {
	rec := httptest.NewRecorder()
	srv(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/arquivo/2026-w36.pdf", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	if rec.Body.String() != "conteudo w36" {
		t.Errorf("corpo = %q", rec.Body.String())
	}
}

func TestDownloadRecusaTravessiaDeCaminho(t *testing.T) {
	// O nome vem da URL. Sem esta recusa, /arquivo/../../etc/passwd serviria
	// qualquer coisa que o processo consiga ler.
	for _, nome := range []string{"../secrets.yml", "..%2Fsecrets.yml", "sub/pasta", "/etc/passwd"} {
		rec := httptest.NewRecorder()
		srv(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/arquivo/"+nome, nil))
		if rec.Code == http.StatusOK {
			t.Errorf("travessia aceita para %q", nome)
		}
	}
}

func TestDownloadDeArquivoInexistenteDa404(t *testing.T) {
	rec := httptest.NewRecorder()
	srv(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/arquivo/2026-w01.pdf", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("codigo = %d, quer 404", rec.Code)
	}
}

func TestRetencaoLimitaAListaSemApagarNada(t *testing.T) {
	// Retencao aqui e de EXIBICAO. Apagar arquivo de relatorio a partir de uma
	// variavel de ambiente seria destrutivo e irreversivel.
	d := dirComArquivos(t)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	newServer(d, 1).ServeHTTP(rec, r)
	body := rec.Body.String()
	if strings.Contains(body, "2026-w35.pdf") {
		t.Error("a retencao de exibicao nao limitou a lista")
	}
	if _, err := os.Stat(filepath.Join(d, "2026-w35.pdf")); err != nil {
		t.Error("o arquivo foi APAGADO: retencao aqui e so de exibicao")
	}
}

func TestHealthz(t *testing.T) {
	rec := httptest.NewRecorder()
	srv(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("codigo = %d", rec.Code)
	}
	_ = time.Now
}
```

- [ ] **Step 2: Rodar e confirmar a falha**

Run: `go test ./services/relatorios/`
Expected: FAIL — `undefined: newServer`

- [ ] **Step 3: Escrever o template**

Create `services/relatorios/templates/lista.html`:

```html
<!doctype html>
<html lang="pt-BR">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>relatorios semanais</title>
<style>
:root { color-scheme: light dark; }
body { margin: 0; font: 15px/1.6 system-ui, sans-serif; padding: 1.5rem; }
ul { list-style: none; padding: 0; max-width: 30rem; }
li { border-bottom: 1px solid color-mix(in srgb, CanvasText 15%, Canvas); padding: .5rem 0; }
a { color: inherit; }
.quem { color: color-mix(in srgb, CanvasText 55%, Canvas); font-size: .85rem; }
</style>
</head>
<body>
<h1>relatorios semanais</h1>
<p class="quem">{{if .Usuario}}voce entrou como {{.Usuario}}{{else}}sem identidade no header{{end}}</p>
<ul>
{{range .Arquivos}}<li><a href="/arquivo/{{.Nome}}">{{.Nome}}</a> <span class="quem">{{.Tamanho}}</span></li>{{else}}<li class="quem">nenhum relatorio ainda</li>{{end}}
</ul>
</body>
</html>
```

- [ ] **Step 4: Implementar**

Create `services/relatorios/main.go`:

```go
// Command relatorios lists and serves the weekly report files.
//
// It has no authentication code, on purpose, and that is the whole point of the
// homelab's design: the proxy validated the session before this process saw the
// request, and always overwrites X-Homelab-User. Reading that header is safe
// precisely because a client cannot set it.
package main

import (
	"embed"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
)

//go:embed templates/lista.html
var templatesFS embed.FS

// Only files that look like a weekly report are listed. A directory listing
// that shows whatever happens to be in the folder would leak the operator's
// scratch files.
var nomeRelatorio = regexp.MustCompile(`^\d{4}-w\d{2}\.[A-Za-z0-9]+$`)

type arquivo struct {
	Nome     string
	Tamanho  string
}

type dados struct {
	Usuario  string
	Arquivos []arquivo
}

func newServer(dir string, reter int) http.Handler {
	tmpl := template.Must(template.ParseFS(templatesFS, "templates/lista.html"))
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			http.Error(w, "nao consegui ler o diretorio de relatorios", http.StatusInternalServerError)
			return
		}
		var lista []arquivo
		for _, e := range entries {
			if e.IsDir() || !nomeRelatorio.MatchString(e.Name()) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			lista = append(lista, arquivo{Nome: e.Name(), Tamanho: humano(info.Size())})
		}
		// Newest first: the name sorts lexicographically by year and week.
		sort.Slice(lista, func(i, j int) bool { return lista[i].Nome > lista[j].Nome })
		if reter > 0 && len(lista) > reter {
			lista = lista[:reter]
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = tmpl.Execute(w, dados{Usuario: r.Header.Get("X-Homelab-User"), Arquivos: lista})
	})

	mux.HandleFunc("GET /arquivo/{nome}", func(w http.ResponseWriter, r *http.Request) {
		nome := r.PathValue("nome")
		// The name comes from the URL. Matching the report pattern rejects path
		// traversal by construction: no separator, no dots, survives any
		// encoding the router already decoded.
		if !nomeRelatorio.MatchString(nome) {
			http.Error(w, "nome de arquivo invalido", http.StatusBadRequest)
			return
		}
		caminho := filepath.Join(dir, nome)
		f, err := os.Open(caminho)
		if err != nil {
			http.Error(w, "relatorio nao encontrado", http.StatusNotFound)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.Error(w, "relatorio nao encontrado", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", nome))
		http.ServeContent(w, r, nome, info.ModTime(), f)
	})

	return mux
}

func humano(n int64) string {
	const unidade = 1024
	if n < unidade {
		return strconv.FormatInt(n, 10) + " B"
	}
	div, exp := int64(unidade), 0
	for n/div >= unidade {
		div *= unidade
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGT"[exp])
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		log.Error("DATA_DIR nao definido")
		os.Exit(1)
	}
	reter, _ := strconv.Atoi(os.Getenv("RETENTION_WEEKS"))

	srv := &http.Server{Addr: ":8080", Handler: newServer(dir, reter)}
	log.Info("relatorios ouvindo", "addr", ":8080", "dir", dir, "reter", reter)
	if err := srv.ListenAndServe(); err != nil {
		log.Error("encerrou", "erro", err)
		os.Exit(1)
	}
}
```

Create `services/relatorios/Dockerfile`:

```dockerfile
FROM scratch
COPY relatorios /relatorios
EXPOSE 8080
ENTRYPOINT ["/relatorios"]
```

E acrescente ao `Makefile`:

```make
build-relatorios:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o bin/relatorios ./services/relatorios
```

- [ ] **Step 5: Rodar e confirmar que passa**

Run: `go test ./services/relatorios/ -v`
Expected: PASS

- [ ] **Step 6: Confirmar que o app não tem autenticação**

Run: `grep -riE 'senha|password|bcrypt|session|cookie|login|token' services/relatorios/*.go`
Expected: **nenhuma ocorrência**. Se houver, o desenho falhou: o serviço não pode saber o que é autenticação.

- [ ] **Step 7: Commit**

```bash
git add services Makefile
git commit -m "feat: app de relatorios semanais, sem uma linha de autenticacao"
```

---

### Task 14: O piloto atrás do login, de ponta a ponta

**Files:**
- Modify: `deploy/compose.yml`, `deploy/homelab.yml`, `test/e2e_test.sh`, `deploy/README.md`

**Interfaces:**
- Consumes: tudo
- Produces: o serviço piloto rodando, com role própria, verificado de ponta a ponta

- [ ] **Step 1: Declarar a role e o serviço**

Modify `deploy/homelab.yml` — acrescente a role `casa` e um segundo usuário, para o e2e conseguir provar que a role de fato barra:

```yaml
roles:
  admin:
    superuser: true
  casa: {}

users:
  samuel:
    password: !secret samuel_password
    roles: [admin]
    session_epoch: 1
  fulano:
    password: !secret fulano_password
    roles: [casa]
    session_epoch: 1
```

Modify `deploy/compose.yml`:

```yaml
volumes:
  relatorios-data:

  relatorios:
    image: registry.denanis.lan/relatorios:dev
    restart: always
    networks: [net_relatorios]
    mem_limit: 64m
    environment:
      GOMEMLIMIT: 57MiB
      TZ: America/Sao_Paulo
      DATA_DIR: /data
      RETENTION_WEEKS: "8"
    volumes:
      - relatorios-data:/data
    healthcheck:
      test: ["CMD", "/relatorios", "-healthcheck"]
      interval: 30s
    labels:
      homelab.exposure: private
      homelab.auth: session
      homelab.roles: casa
      homelab.port: "8080"
      homelab.title: Relatorios semanais
```

E acrescente `net_relatorios` às redes do `caddy` e ao bloco `networks` de topo.

**Atenção ao healthcheck:** a imagem é `FROM scratch` e não tem shell nem `wget`. O `CMD` acima chama o próprio binário com uma flag que ele **ainda não tem**. Ou você acrescenta essa flag ao `services/relatorios/main.go` (um `flag.Bool("healthcheck", ...)` que faz um GET em `127.0.0.1:8080/healthz` e sai com o código certo), ou remove o healthcheck. **Escolha e diga no relatório** — a primeira é a que eu recomendo, porque o healthcheck é o que ativa o `OnUnhealthy`, que é código nosso e o e2e já exercita.

- [ ] **Step 2: Escrever os passos de e2e**

Modify `test/e2e_test.sh` — acrescente ao fim, antes do `TODOS OS PASSOS PASSARAM`:

```bash
echo "20. o piloto so aparece e so responde para quem tem a role"
docker exec homelab-relatorios-1 sh -c 'true' 2>/dev/null || true
# Popula o volume com um relatorio, do jeito que o gerador semanal faria.
docker run --rm -v homelab_relatorios-data:/data busybox:latest \
  sh -c 'echo "relatorio de teste" > /data/2026-w36.pdf'

jar_fulano=$(mktemp)
curl -sk --resolve denanis.lan:443:127.0.0.1 -c "$jar_fulano" -o /dev/null \
  -X POST -d "user=fulano&password=$E2E_SENHA" https://denanis.lan/login 2>/dev/null || true
grep -q homelab_session "$jar_fulano" || fail "fulano nao conseguiu logar"

corpo=$(curl -sk --resolve relatorios.denanis.lan:443:127.0.0.1 -b "$jar_fulano" \
  https://relatorios.denanis.lan/ 2>/dev/null || true)
echo "$corpo" | grep -q '2026-w36.pdf' || fail "fulano tem a role casa e nao viu o relatorio. Recebeu: $corpo"
echo "$corpo" | grep -q 'fulano' || fail "o app nao recebeu a identidade de fulano"

echo "21. o download funciona atraves do proxy"
conteudo=$(curl -sk --resolve relatorios.denanis.lan:443:127.0.0.1 -b "$jar_fulano" \
  https://relatorios.denanis.lan/arquivo/2026-w36.pdf 2>/dev/null || true)
[ "$conteudo" = "relatorio de teste" ] || fail "download pelo proxy devolveu: $conteudo"

echo "22. quem NAO tem a role toma 403 no mesmo servico"
jar_sem=$(mktemp)
# samuel e superuser, entao alcanca tudo — para provar a barreira precisamos de
# um usuario sem a role. Usamos o cookie de fulano contra um servico cuja role
# ele nao tem: o zot exige admin.
code=$(curl -sk --resolve zot.denanis.lan:443:127.0.0.1 -b "$jar_fulano" -o /dev/null -w '%{http_code}' \
  https://zot.denanis.lan/v2/_catalog 2>/dev/null || true)
[ "${code:-000}" = "403" ] || fail "fulano alcancou o zot, que exige admin: ${code:-000}"
echo "  a role barra de verdade, e o app piloto nao tem uma linha de autenticacao"
rm -f "$jar_fulano" "$jar_sem"
```

- [ ] **Step 3: Gerar o hash do segundo usuário no bootstrap**

Modify `test/e2e_test.sh` — no bloco que escreve o `secrets.yml`, acrescente `fulano_password` com o mesmo `E2E_SENHA`.

- [ ] **Step 4: Rodar o end-to-end completo**

Run:
```bash
make build build-portal build-relatorios
# construa e empurre as imagens conforme o deploy/README.md, instale os
# artefatos, e entao:
limactl shell pios -- sudo bash /tmp/e2e_test.sh
```
Expected: `TODOS OS PASSOS PASSARAM`, com os 22 passos.

- [ ] **Step 5: Medir o orçamento de memória com o stack completo**

Run:
```bash
limactl shell pios -- free -m
limactl shell pios -- docker stats --no-stream --format 'table {{.Name}}\t{{.MemUsage}}'
```
Expected: anote os valores e **atualize o §3 do spec**. O Marco 1 mediu 473MB usados com caddy, zot e o canário; agora entram o portal e o piloto. Se a folga cair abaixo de ~300MB, diga — é sinal de que o Pi real vai apertar.

- [ ] **Step 6: Commit**

```bash
git add deploy test docs
git commit -m "feat: o piloto atras do login, com role propria, verificado de ponta a ponta"
```

---

## Auto-revisão

**Cobertura do spec, seção por seção:**

| Seção do spec | Task |
|---|---|
| §5.1 view resolvida em `portal.json` | 1, 2 |
| §5.5 auth e portal no mesmo processo, separados do `homelabd` | 6, 7, 10 |
| §6.5 `homelab.auth` respeitado na decisão | 4, 7 |
| §7.2 cookie só com identidade, roles frescas, `session_epoch`, bcrypt, rate limit, `SameSite=Lax` | 3, 4, 5, 6 |
| §7.2 forward-auth reescrevendo identidade | 7, 12 |
| §7.3 log com autorização por serviço, diagnóstico completo só para superuser | 9 |
| §7.4 `forward_auth` emitido, `/login` fora dele | 11 |
| §10.6 **teste de propagação de identidade** | 12 |
| §11 portal, catálogo com sidebar, diagnóstico, serviço piloto | 8, 9, 13, 14 |
| §12 Marco 2 | todas |

**Fora de escopo, e é decisão:** o token de CLI (`Authorization: Bearer`) continua **definido no spec e não implementado** — o §11 já o lista como adiado, e o desenho de `authz.Decide` o acomoda sem cirurgia, bastando o `verify` aceitar um Bearer antes do cookie. O rastreio de pico de memória e os avisos de 80% (§5.2.7, §6.7) seguem adiados, como o Marco 1 registrou. Os botões de restart e redeploy no portal não entram: a API do `homelabd` os expõe, mas a aba de diagnóstico deste marco é somente leitura, e ligar escrita a partir do navegador merece a sua confirmação antes.

**Consistência de tipos:** `portalview.View/User/Role/Service` são produzidos na Task 1 e consumidos nas 2, 4, 6, 7, 8, 9. `session.Manager.Issue/Verify` é definido na 3 e usado na 6, 7, 8, 9. `authz.Decide` é definido na 4 e usado na 7, 8, 9. `portal.Options` cresce na 9 com `HomelabdSocket` — os testes das tasks 6 a 8 não o preenchem, e não precisam, porque só o `/diag/logs` o usa.

**Três pontos onde eu mandei o implementador decidir e reportar, em vez de fingir que sei:** a colisão de blocos `body` entre os templates (Task 8), o bind mount do `portal.json` que repete a armadilha de inode do Marco 1 (Task 11), e o healthcheck de uma imagem `FROM scratch` sem shell (Task 14). Os três têm minha recomendação escrita ao lado.
