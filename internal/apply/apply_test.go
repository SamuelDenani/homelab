package apply

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
		Runner:     r,
		SecretsDir: t.TempDir(),
		WriteFile:  func(string, []byte, os.FileMode) error { wrote = true; return nil },
		resolve:    stubResolveInvalid,
		identity:   stubIdentity,
		secrets:    stubSecrets,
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

func TestApplyDoesNotTouchSecretsWhenValidationFails(t *testing.T) {
	// A mensagem de erro promete "nada foi alterado". Este teste e o que torna
	// essa promessa verdadeira: com config invalida, o diretorio de segredos
	// nao pode ganhar nem perder arquivo nenhum.
	dir := t.TempDir()
	obsoleto := filepath.Join(dir, "sobrou-de-antes")
	if err := os.WriteFile(obsoleto, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &Applier{
		Runner:        &fakeRunner{},
		SecretsDir:    dir,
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
	if _, err := os.Stat(obsoleto); err != nil {
		t.Error("config invalida apagou um segredo existente - a ordem foi violada")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("diretorio de segredos tem %d arquivos, quer 1: nada pode ter sido escrito", len(entries))
	}
}

// TestApplyWritesCaddyfileBeforeComposeUp exercises the success path of
// Apply end to end (Managed/Caddyfile content, WriteFile called, Up and
// ReloadCaddy called). Despite its name it does not, by itself, prove any
// relative order between WriteFile and Runner.Up/ReloadCaddy: fakeRunner.Up
// and fakeRunner.ReloadCaddy only flip booleans, so this test would still
// pass if Apply called Runner.Up before WriteFile. TestApplyOrdersWriteThenUpThenRenameThenReload
// is the test that actually catches an inversion.
func TestApplyWritesCaddyfileBeforeComposeUp(t *testing.T) {
	r := &fakeRunner{}
	var order []string
	a := &Applier{
		Runner:     r,
		SecretsDir: t.TempDir(),
		WriteFile: func(string, []byte, os.FileMode) error {
			order = append(order, "write")
			return nil
		},
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
		secrets:       stubSecrets,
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
		t.Errorf("ordem = %v, quer escrever o Caddyfile", order)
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
		Runner:        r,
		SecretsDir:    t.TempDir(),
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
		secrets:       stubSecrets,
	}
	_, err := a.Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "healthcheck") {
		t.Fatalf("erro = %v, quer propagar a falha do compose up", err)
	}
}

// orderingRunner exists because fakeRunner cannot catch a swapped order
// between writing the Caddyfile and starting containers: fakeRunner.Up and
// fakeRunner.ReloadCaddy only flip booleans, so
// TestApplyWritesCaddyfileBeforeComposeUp still passes even if Apply called
// Runner.Up before WriteFile, as long as WriteFile ran at some point. This
// runner records every call it receives into the same order slice the
// WriteFile stub writes into, so the relative order is actually observable.
type orderingRunner struct {
	record func(string)
}

func (r *orderingRunner) Up(context.Context, []string) error { r.record("up"); return nil }
func (r *orderingRunner) ReloadCaddy(context.Context) error  { r.record("reload"); return nil }

// TestApplyOrdersWriteThenUpThenRenameThenReload also records Rename into the
// same order slice, not just Up/ReloadCaddy: Up must run before Rename (Up
// depends only on a.Files, never on the Caddyfile, and installing the
// candidate before Up confirms success would leave a broken Caddyfile on
// disk for a cold start to pick up if the container restarted for an
// unrelated reason - see TestFailedComposeUpLeavesTheActiveCaddyfileUntouched).
// Without tracking Rename here, this test would keep passing even if Rename
// moved back to before Up, because neither WriteFile nor Runner ever observe
// Rename running.
func TestApplyOrdersWriteThenUpThenRenameThenReload(t *testing.T) {
	var order []string
	r := &orderingRunner{record: func(s string) { order = append(order, s) }}
	a := &Applier{
		Runner:     r,
		SecretsDir: t.TempDir(),
		WriteFile: func(string, []byte, os.FileMode) error {
			order = append(order, "write")
			return nil
		},
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename: func(string, string) error {
			order = append(order, "rename")
			return nil
		},
		resolve:  stubResolveValid,
		identity: stubIdentity,
		secrets:  stubSecrets,
	}
	if _, err := a.Apply(context.Background()); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	want := []string{"write", "up", "rename", "reload"}
	if len(order) != len(want) {
		t.Fatalf("ordem = %v, quer %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("ordem = %v, quer %v", order, want)
		}
	}
}

// TestApplyMaterializesIntoTheConfiguredDirectory is a security property, not
// a convenience one: Materialize deletes anything in its target directory
// that the config does not ask for, so a test (or a misconfigured Applier)
// pointed at the real /run/homelab/secrets would destroy live secrets.
// SecretsDir must be configurable, and Apply must actually use it instead of
// the paths constant.
func TestApplyMaterializesIntoTheConfiguredDirectory(t *testing.T) {
	dir := t.TempDir()
	r := &fakeRunner{}
	a := &Applier{
		Runner:        r,
		SecretsDir:    dir,
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
		secrets:       stubSecrets,
	}
	if _, err := a.Apply(context.Background()); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if _, err := os.Stat("/run/homelab/secrets"); err == nil {
		t.Error("Apply tocou o diretorio real de segredos em vez do configurado")
	}
}

// TestApplyWritesTheResolvedSecretToDisk closes a gap a mutation found: with
// stubResolveValid leaving the top-level Config.Secrets nil, swapping
// Materialize(a.SecretsDir, cfg.Secrets) for Materialize(a.SecretsDir, nil)
// passed the whole suite. Without this test, nothing proves Apply forwards
// the right list or that the content actually reaches disk.
func TestApplyWritesTheResolvedSecretToDisk(t *testing.T) {
	dir := t.TempDir()
	a := &Applier{
		Runner:        &fakeRunner{},
		SecretsDir:    dir,
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
		secrets:       stubSecrets,
	}
	if _, err := a.Apply(context.Background()); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "relatorios_token"))
	if err != nil {
		t.Fatalf("segredo nao chegou ao disco: %v", err)
	}
	if string(b) != "abc" {
		t.Errorf("conteudo = %q, quer %q", b, "abc")
	}
}

// TestInvalidGeneratedCaddyfileIsNotInstalled is the reason this task exists:
// a bug in the Caddyfile generator must never be able to take down routing
// for everything. Apply writes the candidate to a temporary path first;
// ValidateCaddy here simulates `caddy validate` refusing it, and the test
// confirms the candidate is never renamed over the live Caddyfile and never
// reaches Runner.Up.
func TestInvalidGeneratedCaddyfileIsNotInstalled(t *testing.T) {
	r := &fakeRunner{}
	renamed := false
	a := &Applier{
		Runner:        r,
		SecretsDir:    t.TempDir(),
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

func TestFailedComposeUpLeavesTheActiveCaddyfileUntouched(t *testing.T) {
	// O caddy em memoria nao e afetado na hora, porque ReloadCaddy nao chega a
	// rodar. Mas se o container reiniciar por motivo externo — OOM, reboot, ou
	// o restart-de-unhealthy da Task 9 — ele le o Caddyfile DO DISCO no cold
	// start. Instalar antes de o up confirmar deixaria a config quebrada
	// esperando um evento nao relacionado para se manifestar.
	renamed := false
	a := &Applier{
		Runner:        &fakeRunner{upErr: errors.New("healthcheck nunca passou")},
		SecretsDir:    t.TempDir(),
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { renamed = true; return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
		secrets:       stubSecrets,
	}
	if _, err := a.Apply(context.Background()); err == nil {
		t.Fatal("esperava a falha do compose up")
	}
	if renamed {
		t.Error("o Caddyfile ativo foi substituido apesar de o compose up ter falhado")
	}
}
