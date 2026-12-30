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
  domain: example.test
  registry: registry.example.test
  lan_cidrs: [192.168.0.0/16, 10.0.0.0/8]
  auto_apply: true
roles:
  admin:
    superuser: true
  staff: {}
users:
  alice:
    password: !secret alice_password
    roles: [admin]
    session_epoch: 1
`

func TestLoadIdentityParsesEverything(t *testing.T) {
	id, err := LoadIdentity(writeTemp(t, "homelab.yml", validIdentity))
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if id.Domain != "example.test" {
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
	if su := id.Roles["staff"].Superuser; su {
		t.Error("staff nao deveria ser superuser")
	}
	u := id.Users["alice"]
	if !u.Password.IsSecret() || u.Password.Name != "alice_password" {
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
			strings.Replace(validIdentity, "domain: example.test", `domain: ""`, 1),
			"domain",
		},
		{
			"cidr invalido",
			strings.Replace(validIdentity, "10.0.0.0/8", "nao-e-um-cidr", 1),
			"lan_cidrs",
		},
		{
			"dominio com espaco vira dois enderecos de site no Caddyfile",
			strings.Replace(validIdentity, "domain: example.test", "domain: example test", 1),
			"homelab.domain",
		},
		{
			"dominio com rotulo vazio",
			strings.Replace(validIdentity, "domain: example.test", "domain: example..test", 1),
			"homelab.domain",
		},
		{
			"dominio com virgula vira mais de um endereco de site no Caddyfile",
			strings.Replace(validIdentity, "domain: example.test", "domain: example.test,evil.com", 1),
			"homelab.domain",
		},
		{
			"role inexistente",
			strings.Replace(validIdentity, "roles: [admin]", "roles: [fantasma]", 1),
			"fantasma",
		},
		{
			"senha em texto puro nao e !secret",
			strings.Replace(validIdentity, "!secret alice_password", "hunter2", 1),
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
