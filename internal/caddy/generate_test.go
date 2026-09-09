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
