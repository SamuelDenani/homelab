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
