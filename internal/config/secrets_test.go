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

func TestMaterializeWritesNothingWhenAnyNameIsMissing(t *testing.T) {
	// Fail closed: if a name is missing, no file may be written -- not even
	// the ones that came before it in the list.
	dir := t.TempDir()
	s := Secrets{"tokA": "a"}
	if err := s.Materialize(dir, []string{"tokA", "sumiu"}); err == nil {
		t.Fatal("esperava erro")
	}
	if _, err := os.Stat(filepath.Join(dir, "tokA")); !os.IsNotExist(err) {
		t.Error("nenhum segredo pode ter sido escrito quando um nome esta ausente")
	}
}

func TestMaterializeCreatesTheParentDirectoryAt0750(t *testing.T) {
	// /run/homelab so existe depois que o systemd sobe o homelabd. Um
	// `homelab apply` manual durante o bootstrap e o primeiro comando que o
	// operador digita, e MkdirAll aplicaria o mesmo modo a pai e filho se nao
	// fosse feito em duas chamadas - trancando irmaos como portal.json e o
	// socket da API atras de um 0700 que o operador nunca escolheu.
	base := t.TempDir()
	dir := filepath.Join(base, "homelab", "secrets")
	if err := (Secrets{"tok": "abc"}).Materialize(dir, []string{"tok"}); err != nil {
		t.Fatalf("Materialize falhou com o pai ausente: %v", err)
	}

	parent, err := os.Stat(filepath.Dir(dir))
	if err != nil {
		t.Fatalf("diretorio pai nao foi criado: %v", err)
	}
	if perm := parent.Mode().Perm(); perm != 0o750 {
		t.Errorf("modo do pai = %04o, quer 0750 (igual ao RuntimeDirectoryMode)", perm)
	}

	leaf, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("diretorio de segredos nao foi criado: %v", err)
	}
	if perm := leaf.Mode().Perm(); perm != 0o700 {
		t.Errorf("modo do diretorio de segredos = %04o, quer 0700", perm)
	}
}

func TestLoadSecretsRejectsEmptyValue(t *testing.T) {
	// `tok:` with no value decodes to an empty string without erroring. In a
	// secrets file, that is a security bug by omission.
	_, err := LoadSecrets(writeTemp(t, "secrets.yml", "tok:\n"))
	if err == nil || !strings.Contains(err.Error(), "vazio") {
		t.Fatalf("erro = %v, quer recusar segredo vazio", err)
	}
}
