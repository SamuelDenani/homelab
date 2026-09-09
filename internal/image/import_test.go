package image

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSource(t *testing.T) {
	cases := []struct {
		in       string
		wantKind string
		wantPath string
	}{
		{"https://x/app.oci.tar", KindHTTPS, "https://x/app.oci.tar"},
		{"file:///srv/app.oci.tar", KindFile, "/srv/app.oci.tar"},
	}
	for _, c := range cases {
		got, err := ParseSource(c.in)
		if err != nil {
			t.Fatalf("ParseSource(%q): %v", c.in, err)
		}
		if got.Kind != c.wantKind || got.Path != c.wantPath {
			t.Errorf("ParseSource(%q) = %+v", c.in, got)
		}
	}
}

func TestParseSourceRejectsBareRegistryRef(t *testing.T) {
	_, err := ParseSource("registry.denanis.lan/app:1.0.0")
	if err == nil || !strings.Contains(err.Error(), "https:// ou file://") {
		t.Fatalf("erro = %v, quer explicar os esquemas aceitos", err)
	}
}

func TestVerifySHA256(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.tar")
	content := []byte("conteudo de teste")
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	good := hex.EncodeToString(sum[:])

	if err := verifySHA256(p, good); err != nil {
		t.Fatalf("digest correto foi recusado: %v", err)
	}
	err := verifySHA256(p, strings.Repeat("0", 64))
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("erro = %v, quer recusar digest divergente", err)
	}
}

func TestVerifySHA256SkippedWhenEmpty(t *testing.T) {
	if err := verifySHA256("/caminho/inexistente", ""); err != nil {
		t.Fatalf("sem --sha256 nao deve verificar nada: %v", err)
	}
}

func TestImportRejectsEmptyRef(t *testing.T) {
	err := Import(context.Background(), Source{Kind: KindFile, Path: "/x.tar"}, "", "")
	if err == nil || !strings.Contains(err.Error(), "--as") {
		t.Fatalf("erro = %v, quer exigir --as", err)
	}
}

func TestImportErrorNamesTheToolAndTheRef(t *testing.T) {
	// Teste fraco, documentado como fraco: regctl nao esta instalado neste
	// ambiente, entao a falha vem de exec.Error antes de qualquer processo
	// rodar, e a mensagem desse erro ja contem "regctl" por conta propria,
	// sem depender de wrap nenhum. A ref aparece por dois caminhos redundantes
	// (o strings.Join(args, " ") dentro de run, e o wrap externo em Import),
	// entao este teste passa mesmo removendo qualquer um dos dois wraps
	// isoladamente — ele nao distingue as duas camadas. O que ele cobre de
	// fato e so: com a ferramenta ausente, alguma camada cita a ferramenta e
	// a ref. A cobertura da parte que importa — capturar o stderr de uma
	// ferramenta que existe e falha — esta em TestRunPutsTheToolStderrInTheError.
	dir := t.TempDir()
	p := filepath.Join(dir, "a.oci.tar")
	if err := os.WriteFile(p, []byte("conteudo"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := Import(context.Background(), Source{Kind: KindFile, Path: p},
		"registry.denanis.lan/app:1.0.0", "")
	if err == nil {
		t.Fatal("esperava erro")
	}
	for _, want := range []string{"regctl", "registry.denanis.lan/app:1.0.0"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("erro = %q, quer conter %q", err, want)
		}
	}
}

func TestRunPutsTheToolStderrInTheError(t *testing.T) {
	// A correcao que importa e capturar o stderr de uma ferramenta que EXISTE
	// e falha. Testar via Import nao alcanca esse caminho: regctl nao esta
	// instalado, entao o erro vem de exec.Error antes de qualquer processo
	// rodar. Com `sh`, o processo roda de verdade e escreve em stderr.
	err := run(context.Background(), "sh", "-c", "echo motivo-real >&2; exit 3")
	if err == nil {
		t.Fatal("esperava erro")
	}
	for _, want := range []string{"sh", "motivo-real", "exit status 3"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("erro = %q, quer conter %q", err, want)
		}
	}
}
