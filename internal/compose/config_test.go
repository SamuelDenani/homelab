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
	// Go randomiza a iteracao de mapa, entao uma implementacao sem ordenacao
	// so falharia de vez em quando. Parsear repetidamente transforma isso num
	// detector confiavel: os golden files do gerador de Caddyfile dependem de
	// esta ordem ser estavel.
	want := []string{"net_alpha", "net_portal", "net_relatorios"}
	for i := 0; i < 50; i++ {
		c := loadFixture(t)
		if got := c.Services["caddy"].Networks; !slices.Equal(got, want) {
			t.Fatalf("iteracao %d: Networks = %v, quer %v", i, got, want)
		}
	}
}
