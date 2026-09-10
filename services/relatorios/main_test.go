package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func dirComArquivos(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for nome, conteudo := range map[string]string{
		"2026-w36.pdf": "conteudo w36",
		"2026-w35.pdf": "conteudo w35",
		"rascunho.tmp": "nao deve aparecer",
	} {
		if err := os.WriteFile(filepath.Join(d, nome), []byte(conteudo), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(d, "subpasta"), 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func srv(t *testing.T) http.Handler {
	t.Helper()
	return newServer(dirComArquivos(t), 8)
}

func TestListaMostraOsRelatoriosEmOrdemDecrescente(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Homelab-User", "samuel")
	srv(t).ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Index(body, "2026-w36.pdf") > strings.Index(body, "2026-w35.pdf") {
		t.Error("o mais recente deveria vir primeiro")
	}
	if strings.Contains(body, "rascunho.tmp") {
		t.Error("arquivo fora do padrao apareceu na lista")
	}
	if strings.Contains(body, "subpasta") {
		t.Error("diretorio apareceu na lista")
	}
}

func TestListaSaudaOUsuarioQueOProxyInjetou(t *testing.T) {
	// O app nao tem autenticacao NENHUMA. Ele confia no header porque o proxy
	// sempre o sobrescreve. Isto e o ponto do desenho inteiro.
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Homelab-User", "fulano")
	srv(t).ServeHTTP(rec, r)
	if !strings.Contains(rec.Body.String(), "fulano") {
		t.Error("a pagina nao mostrou quem e o usuario")
	}
}

func TestDownloadServeOArquivo(t *testing.T) {
	rec := httptest.NewRecorder()
	srv(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/arquivo/2026-w36.pdf", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	if rec.Body.String() != "conteudo w36" {
		t.Errorf("corpo = %q", rec.Body.String())
	}
}

func TestDownloadRecusaTravessiaDeCaminho(t *testing.T) {
	// O nome vem da URL. Sem esta recusa, /arquivo/../../etc/passwd serviria
	// qualquer coisa que o processo consiga ler.
	for _, nome := range []string{"../secrets.yml", "..%2Fsecrets.yml", "sub/pasta", "/etc/passwd"} {
		rec := httptest.NewRecorder()
		srv(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/arquivo/"+nome, nil))
		if rec.Code == http.StatusOK {
			t.Errorf("travessia aceita para %q", nome)
		}
	}
}

func TestDownloadDeArquivoInexistenteDa404(t *testing.T) {
	rec := httptest.NewRecorder()
	srv(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/arquivo/2026-w01.pdf", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("codigo = %d, quer 404", rec.Code)
	}
}

func TestRetencaoLimitaAListaSemApagarNada(t *testing.T) {
	// Retencao aqui e de EXIBICAO. Apagar arquivo de relatorio a partir de uma
	// variavel de ambiente seria destrutivo e irreversivel.
	d := dirComArquivos(t)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	newServer(d, 1).ServeHTTP(rec, r)
	body := rec.Body.String()
	if strings.Contains(body, "2026-w35.pdf") {
		t.Error("a retencao de exibicao nao limitou a lista")
	}
	if _, err := os.Stat(filepath.Join(d, "2026-w35.pdf")); err != nil {
		t.Error("o arquivo foi APAGADO: retencao aqui e so de exibicao")
	}
}

func TestHealthz(t *testing.T) {
	rec := httptest.NewRecorder()
	srv(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("codigo = %d", rec.Code)
	}
	_ = time.Now
}

// --- Cobertura acrescentada alem do que o brief pede verbatim ---
//
// As quatro tentativas de travessia do teste acima ja saem com codigo
// diferente de 200, mas a maioria delas nunca chega no handler: o
// http.ServeMux ja redireciona ou devolve 404 sozinho para "..", "//" e para
// um nome com barra, antes mesmo de rotear. O caso real que passa pelo mux
// intacto e o "..%2Fsecrets.yml": PathValue devolve "../secrets.yml" para o
// handler, e so a defesa estrutural do os.Root (nao uma checagem de string)
// e o que recusa esse nome. O teste abaixo prova exatamente essa defesa,
// usando uma extensao que passaria pelo filtro de "parece um relatorio" —
// se o handler dependesse so do regex de extensao, este caso passaria.

func TestDownloadRecusaTravessiaComExtensaoValida(t *testing.T) {
	// ".pdf" no fim faz o nome decodificado passar pelo filtro de extensao;
	// so o os.Root pode recusar isto, porque nada na extensao denuncia a
	// travessia. Um alvo de verdade e plantado um nivel acima de dir — o
	// exato lugar para onde "../secrets.pdf" apontaria — com um conteudo
	// identificavel. Sem isto, um 404 aqui nao provaria nada: um
	// filepath.Join ingenuo tambem devolveria 404 quando nao houvesse nada
	// de verdade naquele caminho para encontrar, e o teste passaria por
	// acidente.
	dir := dirComArquivos(t)
	alvo := filepath.Join(filepath.Dir(dir), "secrets.pdf")
	if err := os.WriteFile(alvo, []byte("conteudo secreto de fora de dir"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	newServer(dir, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/arquivo/..%2Fsecrets.pdf", nil))
	if rec.Code == http.StatusOK {
		t.Errorf("travessia com extensao valida aceita: codigo = %d", rec.Code)
	}
	if rec.Code != http.StatusNotFound {
		t.Errorf("codigo = %d, quer 404: nao encontrado e travessia recusada devem parecer iguais para quem pergunta", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "conteudo secreto de fora de dir") {
		t.Error("o conteudo do arquivo de fora vazou na resposta, mesmo sem status 200")
	}
}

// TestDownloadRecusaSymlinkQueApontaParaFora e o caso que pega uma
// implementacao ingenua: o nome do arquivo, sozinho, nao denuncia nada — ele
// bate certinho com o padrao de relatorio e existe de verdade dentro de
// DATA_DIR. So que e um link simbolico apontando para um arquivo fora do
// diretorio. filepath.Join mais os.Open serviria o alvo do link sem pestanejar;
// os.Root recusa, porque resolve o link e verifica onde ele realmente aponta.
func TestDownloadRecusaSymlinkQueApontaParaFora(t *testing.T) {
	dir := dirComArquivos(t)
	fora := t.TempDir()
	segredo := filepath.Join(fora, "segredo.pdf")
	if err := os.WriteFile(segredo, []byte("conteudo secreto, nunca deveria sair daqui"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "2026-w40.pdf")
	if err := os.Symlink(segredo, link); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	newServer(dir, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/arquivo/2026-w40.pdf", nil))
	if rec.Code == http.StatusOK {
		t.Fatalf("symlink para fora do diretorio foi servido: codigo = %d, corpo = %q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "conteudo secreto") {
		t.Error("o conteudo do arquivo de fora vazou na resposta, mesmo sem status 200")
	}
}

// TestListaEscapaNomeComMarcacao garante que um nome de arquivo com HTML
// dentro sai inerte na pagina. A asserção certa e que a FORMA ESCAPADA
// aparece — se o handler simplesmente tivesse descartado o arquivo da lista
// (por exemplo, por um filtro de nome excessivamente estrito), a forma crua
// tambem estaria ausente, e um teste que so checasse "a forma crua nao
// aparece" passaria por engano, sem provar escaping nenhum.
func TestListaEscapaNomeComMarcacao(t *testing.T) {
	dir := t.TempDir()
	// Sem "/" de proposito: e um separador de caminho no sistema de
	// arquivos, nao daria para criar o arquivo de teste com um. A marcacao
	// sem barra (um atributo com onmouseover, em vez de uma tag fechada)
	// ainda exercita o mesmo escaping de "<", ">", "&" e aspas.
	nomeMalicioso := "<b onmouseover=alert(1)>bold & 'quoted'.pdf"
	if err := os.WriteFile(filepath.Join(dir, nomeMalicioso), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	newServer(dir, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "<b onmouseover=alert(1)>") {
		t.Error("a marcacao crua apareceu na pagina, sem escaping")
	}
	if !strings.Contains(body, "&lt;b onmouseover=alert(1)&gt;") {
		t.Error("a forma escapada do nome nao apareceu: o arquivo pode ter sido descartado em vez de escapado, o que esconderia o problema em vez de resolve-lo")
	}
}

// TestListaComDataDirInexistenteDa500ComMensagemClara documenta a escolha do
// ponto 3: DATA_DIR ausente e um erro de implantacao, nao um "nenhum
// relatorio esta semana". O corpo tem que dizer isso, nao renderizar a lista
// vazia normal.
func TestListaComDataDirInexistenteDa500ComMensagemClara(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nao-existe")
	rec := httptest.NewRecorder()
	newServer(dir, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("codigo = %d, quer 500: DATA_DIR ausente e erro de implantacao", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "nenhum relatorio ainda") {
		t.Error("DATA_DIR ausente nao pode parecer identico a um diretorio vazio de verdade")
	}
}

// TestListaComDataDirVazioNaoEErro cobre o outro lado do ponto 3: um
// diretorio que existe, pode ser lido, e simplesmente nao tem relatorio
// nenhum dentro. Isso e normal — nao pode virar 500.
func TestListaComDataDirVazioNaoEErro(t *testing.T) {
	dir := t.TempDir()
	rec := httptest.NewRecorder()
	newServer(dir, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("codigo = %d, quer 200: diretorio vazio nao e erro", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "nenhum relatorio ainda") {
		t.Error("diretorio vazio deveria mostrar a mensagem de lista vazia")
	}
}

// TestDataDirComoArquivoDa500 cobre "unreadable" pelo angulo de um DATA_DIR
// que aponta para um caminho que existe mas nao e um diretorio — outro jeito
// comum de errar a configuracao.
func TestDataDirComoArquivoDa500(t *testing.T) {
	arquivo := filepath.Join(t.TempDir(), "isto-e-um-arquivo")
	if err := os.WriteFile(arquivo, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	newServer(arquivo, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("codigo = %d, quer 500: DATA_DIR apontando para um arquivo nao e um diretorio valido", rec.Code)
	}
}

// TestDoHealthcheckContraServidorDeVerdade e TestDoHealthcheckContraNadaOuvindo
// cobrem o nucleo testavel da flag -healthcheck: doHealthcheck e o que decide
// o codigo de saida do processo (0 ou 1) em main, e main em si (que chama
// os.Exit) nao da para testar diretamente sem derrubar o processo de teste.
func TestDoHealthcheckContraServidorDeVerdade(t *testing.T) {
	ts := httptest.NewServer(srv(t))
	defer ts.Close()
	if err := doHealthcheck(ts.URL + "/healthz"); err != nil {
		t.Errorf("healthcheck contra servidor de pe falhou: %v", err)
	}
}

func TestDoHealthcheckContraNadaOuvindo(t *testing.T) {
	// Porta baixa reservada: nada deveria estar escutando nela, e nao
	// exige encontrar uma porta livre para provar o caso de falha.
	if err := doHealthcheck("http://127.0.0.1:1/healthz"); err == nil {
		t.Error("healthcheck contra endereco sem ninguem escutando deveria falhar")
	}
}

func TestDoHealthcheckContraStatusDiferenteDe200(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer ts.Close()
	if err := doHealthcheck(ts.URL + "/healthz"); err == nil {
		t.Error("healthcheck contra um 503 deveria falhar, nao contar como saudavel")
	}
}
