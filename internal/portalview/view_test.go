package portalview

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
			// maria is not a superuser. She is the fixture that matters for
			// Roles specifically: an authz check that special-cases superusers
			// could pass every test that only looks at samuel even if Build
			// dropped Roles entirely, because samuel would still get in via
			// Superuser. maria would not.
			"maria": {Password: config.SecretRef{Name: "maria_password"}, Roles: []string{"casa"}, SessionEpoch: 1},
		},
	}
	sec := config.Secrets{
		"samuel_password": "$2y$10$hashfalso",
		"maria_password":  "$2y$10$hashoutrafalsa",
		"outro":           "nao-deve-vazar",
	}
	managed := []compose.Managed{
		{Name: "zot", Title: "Registry", Icon: "database", Description: "Registro de imagens do homelab", Exposure: compose.ExposurePrivate, Auth: compose.AuthSession, Roles: []string{"casa"}, Port: 5000},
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
	if len(u.Roles) != 1 || u.Roles[0] != "admin" {
		t.Errorf("samuel.Roles = %v, quer [admin]", u.Roles)
	}
	if !v.Roles["admin"].Superuser {
		t.Error("admin deveria ser superuser")
	}

	// v.Roles["admin"].Superuser, checado acima, e a tabela de roles - nao diz
	// nada sobre a matricula do usuario nela. samuel e superuser, entao um
	// authz.Decide (Task 4) que ignorasse Roles para ele passaria por acidente
	// mesmo com Build derrubando o campo. maria nao e superuser: se Roles
	// sumir, ela perde acesso a tudo que depende da role casa, e isso vira um
	// 403 misterioso sem nada de errado em log nenhum.
	maria, ok := v.Users["maria"]
	if !ok {
		t.Fatal("usuario maria ausente")
	}
	if len(maria.Roles) != 1 || maria.Roles[0] != "casa" {
		t.Errorf("maria.Roles = %v, quer [casa]", maria.Roles)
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

func TestBuildSetsAllServiceFields(t *testing.T) {
	// A hardcoded zero value for any Service field in Build passes every other
	// test in this file: TestBuildResolvesUsersAndServices never reads
	// v.Services at all, and TestBuildOmitsInternalServices / TestRoundTrip
	// only check which services are present or how many, never their content.
	// Reserved is the sharpest example - internal/compose/labels.go exists
	// specifically to keep the portal's own route out of forward-auth so
	// /login never loops, and a silently-dropped Reserved here would only
	// show up later as a broken login page, not as a failing test.
	v, err := Build(fixtures(t))
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}

	zot := findService(t, v, "zot")
	if zot.Title != "Registry" {
		t.Errorf("zot.Title = %q, quer %q", zot.Title, "Registry")
	}
	if zot.Icon != "database" {
		t.Errorf("zot.Icon = %q, quer %q", zot.Icon, "database")
	}
	if zot.Description != "Registro de imagens do homelab" {
		t.Errorf("zot.Description = %q, quer %q", zot.Description, "Registro de imagens do homelab")
	}
	if zot.Auth != "session" {
		t.Errorf("zot.Auth = %q, quer %q", zot.Auth, "session")
	}
	if len(zot.Roles) != 1 || zot.Roles[0] != "casa" {
		t.Errorf("zot.Roles = %v, quer [casa]", zot.Roles)
	}
	if zot.Reserved {
		t.Error("zot.Reserved = true, quer false: zot nao e o servico reservado")
	}

	portal := findService(t, v, "portal")
	if portal.Title != "Portal" {
		t.Errorf("portal.Title = %q, quer %q", portal.Title, "Portal")
	}
	if !portal.Reserved {
		t.Error("portal.Reserved = false, quer true: sem isso o forward-auth submeteria o proprio /login, causando loop de redirect")
	}
}

// findService fails the test immediately if name is absent, instead of
// returning a zero Service that would make every field assertion after it
// fail with a confusing message pointing at the wrong cause.
func findService(t *testing.T, v *View, name string) Service {
	t.Helper()
	for _, s := range v.Services {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("servico %q nao encontrado na view", name)
	return Service{}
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

func TestWriteInstallsByRenameNotByTruncating(t *testing.T) {
	// This is the exact failure Marco 1 measured on the VM: a bind mount of a
	// FILE pins the inode. If Write ever truncated the destination in place
	// instead of writing a temp file and renaming it over the target, a
	// container with the view's directory bind-mounted would go on serving
	// the stale content forever, while both the write and any reload kept
	// reporting success. Content and mode look identical either way - the
	// inode is the only thing that tells rename and truncate-in-place apart.
	v, _ := Build(fixtures(t))
	p := filepath.Join(t.TempDir(), "portal.json")
	if err := os.WriteFile(p, []byte("conteudo antigo"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	inoBefore := before.Sys().(*syscall.Stat_t).Ino

	if err := Write(p, v); err != nil {
		t.Fatalf("Write: %v", err)
	}

	after, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	inoAfter := after.Sys().(*syscall.Stat_t).Ino
	if inoBefore == inoAfter {
		t.Error("inode nao mudou: Write truncou o destino em vez de instalar por rename")
	}
}

func TestWriteCreatesParentDirectory(t *testing.T) {
	// "outro componente cria o diretorio antes" e uma suposicao, nao uma
	// garantia: um `homelab apply` manual durante o bootstrap pode rodar
	// antes de qualquer outra coisa ter criado /run/homelab/view.
	v, _ := Build(fixtures(t))
	p := filepath.Join(t.TempDir(), "view", "portal.json")
	if err := Write(p, v); err != nil {
		t.Fatalf("Write com diretorio pai ausente: %v", err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("arquivo nao foi criado: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("modo = %04o, quer 0600", perm)
	}
	dirInfo, err := os.Stat(filepath.Dir(p))
	if err != nil {
		t.Fatalf("diretorio pai nao foi criado: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o750 {
		t.Errorf("modo do diretorio = %04o, quer 0750", perm)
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
	//
	// Com secrets vazio, tanto samuel quanto maria ficam sem segredo, e a
	// ordem de iteracao de um map em Go nao e deterministica - entao o erro
	// pode citar qualquer um dos dois primeiro. O teste aceita os dois nomes
	// de proposito, em vez de travar em qual usuario Build visita primeiro.
	id, _, managed := fixtures(t)
	_, err := Build(id, config.Secrets{}, managed)
	if err == nil || (!strings.Contains(err.Error(), "samuel") && !strings.Contains(err.Error(), "maria")) {
		t.Fatalf("erro = %v, quer citar o usuario cujo segredo falta", err)
	}
}

func TestLoadRejectsMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nao-existe.json")); err == nil {
		t.Fatal("esperava erro: view ausente nao pode virar view vazia")
	}
}
