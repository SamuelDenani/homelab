package apply

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeRunner struct {
	upCalled, reloadCalled bool
	upErr                  error
	reloadErr              error
}

func (f *fakeRunner) Up(context.Context, []string) error { f.upCalled = true; return f.upErr }
func (f *fakeRunner) ReloadCaddy(context.Context) error {
	f.reloadCalled = true
	return f.reloadErr
}

func TestApplyDoesNotWriteOrRunWhenValidationFails(t *testing.T) {
	r := &fakeRunner{}
	wrote := false
	a := &Applier{
		Runner:    r,
		LockFile:  filepath.Join(t.TempDir(), "apply.lock"),
		CaddyFile: existingCaddyfile(t),
		WriteFile: func(string, []byte, os.FileMode) error { wrote = true; return nil },
		resolve:   stubResolveInvalid,
		identity:  stubIdentity,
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

// TestApplySuccessPathCallsWriteUpAndReload exercises the success path of
// Apply end to end (Managed/Caddyfile content, WriteFile called, Up and
// ReloadCaddy called). It does NOT prove any relative order between
// WriteFile and Runner.Up/ReloadCaddy — an earlier name for this test
// ("...WritesCaddyfileBeforeComposeUp") claimed exactly that ordering, which
// was false: fakeRunner.Up and fakeRunner.ReloadCaddy only flip booleans, so
// this test would still pass if Apply called Runner.Up before WriteFile.
// TestApplyOrdersValidateThenUpThenRegister is the test that actually
// catches an inversion.
func TestApplySuccessPathCallsWriteUpAndReload(t *testing.T) {
	r := &fakeRunner{}
	var order []string
	a := &Applier{
		Runner:    r,
		LockFile:  filepath.Join(t.TempDir(), "apply.lock"),
		CaddyFile: existingCaddyfile(t),
		WriteFile: func(string, []byte, os.FileMode) error {
			order = append(order, "write")
			return nil
		},
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
	}
	res, err := a.Apply(context.Background())
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if len(res.Managed) != 1 {
		t.Fatalf("gerenciados = %d", len(res.Managed))
	}
	if !strings.Contains(res.Caddyfile, "example.test") {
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
		LockFile:      filepath.Join(t.TempDir(), "apply.lock"),
		CaddyFile:     existingCaddyfile(t),
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
	}
	_, err := a.Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "healthcheck") {
		t.Fatalf("erro = %v, quer propagar a falha do compose up", err)
	}
}

// orderingRunner exists because fakeRunner cannot catch a swapped order
// between writing the Caddyfile and starting containers: fakeRunner.Up and
// fakeRunner.ReloadCaddy only flip booleans, so
// TestApplySuccessPathCallsWriteUpAndReload still passes even if Apply
// called Runner.Up before WriteFile, as long as WriteFile ran at some point.
// This runner records every call it receives into the same order slice the
// WriteFile stub writes into, so the relative order is actually observable.
type orderingRunner struct {
	record func(string)
}

func (r *orderingRunner) Up(context.Context, []string) error { r.record("up"); return nil }
func (r *orderingRunner) ReloadCaddy(context.Context) error  { r.record("reload"); return nil }

// TestApplyOrdersValidateThenUpThenRegister records validation and Rename into
// the same order slice, not just Up/ReloadCaddy: Up must run before Rename (Up
// depends only on a.Files, never on the Caddyfile, and installing the
// candidate before Up confirms success would leave a broken Caddyfile on
// disk for a cold start to pick up if the container restarted for an
// unrelated reason - see TestFailedComposeUpLeavesTheActiveCaddyfileUntouched).
// Without tracking Rename here, this test would keep passing even if Rename
// moved back to before Up, because neither WriteFile nor Runner ever observe
// Rename running.
func TestApplyOrdersValidateThenUpThenRegister(t *testing.T) {
	var order []string
	r := &orderingRunner{record: func(s string) { order = append(order, s) }}
	a := &Applier{
		Runner:    r,
		LockFile:  filepath.Join(t.TempDir(), "apply.lock"),
		CaddyFile: existingCaddyfile(t),
		WriteFile: func(string, []byte, os.FileMode) error {
			order = append(order, "write")
			return nil
		},
		ValidateCaddy: func(context.Context, string) error {
			order = append(order, "validate")
			return nil
		},
		Rename: func(string, string) error {
			order = append(order, "rename")
			return nil
		},
		resolve:  stubResolveValid,
		identity: stubIdentity,
	}
	if _, err := a.Apply(context.Background()); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	want := []string{"write", "validate", "up", "rename", "reload"}
	if len(order) != len(want) {
		t.Fatalf("ordem = %v, quer %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("ordem = %v, quer %v", order, want)
		}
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
		LockFile:      filepath.Join(t.TempDir(), "apply.lock"),
		CaddyFile:     existingCaddyfile(t),
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		ValidateCaddy: func(context.Context, string) error { return errors.New("caddy: sintaxe invalida") },
		Rename:        func(string, string) error { renamed = true; return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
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
	// o restart-de-unhealthy — ele le o Caddyfile DO DISCO no cold
	// start. Instalar antes de o up confirmar deixaria a config quebrada
	// esperando um evento nao relacionado para se manifestar.
	renamed := false
	a := &Applier{
		Runner:        &fakeRunner{upErr: errors.New("healthcheck nunca passou")},
		LockFile:      filepath.Join(t.TempDir(), "apply.lock"),
		CaddyFile:     existingCaddyfile(t),
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { renamed = true; return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
	}
	if _, err := a.Apply(context.Background()); err == nil {
		t.Fatal("esperava a falha do compose up")
	}
	if renamed {
		t.Error("o Caddyfile ativo foi substituido apesar de o compose up ter falhado")
	}
}

func TestApplyIsSerializedAgainstItself(t *testing.T) {
	// O daemon chama Apply de duas goroutines independentes: o timer de
	// debounce e o handler de Redeploy da API. O mutex faz a segunda ESPERAR e
	// depois aplicar o estado mais recente. Sem ele o flock, que e nao
	// bloqueante, faria a segunda FALHAR - e o pico continuaria 1, entao
	// afirmar so o pico nao distingue as duas camadas.
	dir := t.TempDir()
	var ativos, pico int32
	a := &Applier{
		Runner:    &fakeRunner{},
		LockFile:  filepath.Join(dir, "apply.lock"),
		CaddyFile: existingCaddyfile(t),
		WriteFile: func(string, []byte, os.FileMode) error {
			n := atomic.AddInt32(&ativos, 1)
			if n > atomic.LoadInt32(&pico) {
				atomic.StoreInt32(&pico, n)
			}
			time.Sleep(20 * time.Millisecond)
			atomic.AddInt32(&ativos, -1)
			return nil
		},
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
	}

	const n = 4
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); _, errs[i] = a.Apply(context.Background()) }(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("Apply %d falhou em vez de esperar sua vez: %v", i, err)
		}
	}
	if p := atomic.LoadInt32(&pico); p != 1 {
		t.Errorf("pico de Apply concorrentes = %d, quer 1", p)
	}
}

func TestApplyRefusesWhenAnotherProcessHoldsTheLock(t *testing.T) {
	// Um `homelab apply` por SSH e outro processo: o mutex nao o enxerga.
	// Falhar rapido com mensagem clara e melhor que travar.
	dir := t.TempDir()
	lock := filepath.Join(dir, "apply.lock")
	unlock, err := lockApply(lock)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	a := &Applier{
		Runner:        &fakeRunner{},
		LockFile:      lock,
		CaddyFile:     existingCaddyfile(t),
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
	}
	_, err = a.Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "apply em andamento") {
		t.Fatalf("erro = %v, quer recusar por lock de outro processo", err)
	}
}

func TestLockApplyCreatesTheParentDirectory(t *testing.T) {
	// /run/homelab so existe depois que o systemd sobe o homelabd. Um
	// `homelab apply` manual durante o bootstrap e o primeiro comando que o
	// operador digita, e O_CREATE nao cria diretorio pai.
	base := t.TempDir()
	lock := filepath.Join(base, "homelab", "apply.lock")
	unlock, err := lockApply(lock)
	if err != nil {
		t.Fatalf("lockApply falhou com o pai ausente: %v", err)
	}
	defer unlock()

	info, err := os.Stat(filepath.Dir(lock))
	if err != nil {
		t.Fatalf("diretorio pai nao foi criado: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o750 {
		t.Errorf("modo do pai = %04o, quer 0750 (igual ao RuntimeDirectoryMode)", perm)
	}
}

func TestApplyWritesABootstrapCaddyfileOnFirstRun(t *testing.T) {
	// O caddy nao sobe sem arquivo de config, e o container precisa estar de pe
	// para o Up ter sucesso. Na primeira aplicacao nao ha config anterior a
	// proteger, entao escrever aqui nao viola a invariante — e o conteudo e o
	// catch-all sozinho, para um Up que falhe deixar o disco recusando todo host
	// em vez de rotear para servicos que nunca subiram.
	dir := t.TempDir()
	caddyfile := filepath.Join(dir, "caddy", "Caddyfile")

	var existiaAntesDoUp bool
	escritos := map[string]string{}
	a := &Applier{
		Runner: &orderingRunner{record: func(passo string) {
			if passo == "up" {
				_, err := os.Stat(caddyfile)
				existiaAntesDoUp = err == nil
			}
		}},
		LockFile:  filepath.Join(dir, "apply.lock"),
		CaddyFile: caddyfile,
		WriteFile: func(name string, b []byte, _ os.FileMode) error {
			escritos[name] = string(b)
			return os.WriteFile(name, b, 0o644)
		},
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        os.Rename,
		resolve:       stubResolveValid,
		identity:      stubIdentity,
	}
	if _, err := a.Apply(context.Background()); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if !existiaAntesDoUp {
		t.Error("o Caddyfile nao existia quando o Up rodou: o Docker criaria um diretorio no lugar")
	}
	boot := escritos[caddyfile]
	if boot == "" {
		t.Fatal("nenhum Caddyfile de bootstrap foi escrito")
	}
	if !strings.Contains(boot, ":443 {") {
		t.Errorf("o bootstrap nao tem o bloco catch-all:\n%s", boot)
	}
	if strings.Contains(boot, "sample-app") {
		t.Errorf("o bootstrap contem servico: um Up que falhasse deixaria rota para container que nao subiu:\n%s", boot)
	}
}

func TestApplyPropagatesReloadFailure(t *testing.T) {
	a := &Applier{
		Runner:        &fakeRunner{reloadErr: errors.New("reload timed out")},
		LockFile:      filepath.Join(t.TempDir(), "apply.lock"),
		CaddyFile:     existingCaddyfile(t),
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		ValidateCaddy: func(context.Context, string) error { return nil },
		Rename:        func(string, string) error { return nil },
		resolve:       stubResolveValid,
		identity:      stubIdentity,
	}
	_, err := a.Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "reload timed out") {
		t.Fatalf("error = %v, want the reload failure", err)
	}
}

// existingCaddyfile devolve o caminho de um Caddyfile ja escrito. Os testes que
// afirmam a ORDEM do regime permanente nao podem tambem disparar a escrita de
// bootstrap da primeira aplicacao, senao o registro de passos vira
// [write write validate up rename reload] e a assercao passa a medir duas coisas.
func existingCaddyfile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "Caddyfile")
	if err := os.WriteFile(p, []byte("# ja existia\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}
