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
