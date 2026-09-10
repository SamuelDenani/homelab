package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// discardLog is what every test that does not care about log output uses --
// most of this file. Tests that DO care (below, the TestLogRequisicao*
// family) build their own *slog.Logger over a buffer instead.
func discardLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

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
	return newServer(discardLog(), dirComArquivos(t), 8)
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
	newServer(discardLog(), d, 1).ServeHTTP(rec, r)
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
	newServer(discardLog(), dir, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/arquivo/..%2Fsecrets.pdf", nil))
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
	newServer(discardLog(), dir, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/arquivo/2026-w40.pdf", nil))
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
	newServer(discardLog(), dir, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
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
	newServer(discardLog(), dir, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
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
	newServer(discardLog(), dir, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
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
	newServer(discardLog(), arquivo, 8).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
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

// --- Log de requisicao (Task 14) ---
//
// Antes disto o processo registrava exatamente duas linhas em toda a vida
// dele -- uma no arranque, uma so em erro fatal. Sem log por requisicao, o
// e2e nao tinha como provar "o backend nunca foi alcancado" contra o piloto
// sem recorrer a bytes de rede do container, que se misturam com o trafego
// do proprio -healthcheck (GET periodico contra 127.0.0.1:8080/healthz).
// Estes testes provam a linha de log em si; o e2e (test/e2e_test.sh) passou
// a ler "docker logs" em vez de "docker stats".

// srvComLog e como srv, mas devolve um handler cujo *slog.Logger escreve
// JSON estruturado no buffer devolvido junto -- uma linha por chamada de
// log -- para os testes abaixo poderem decodificar e checar campos
// especificos, em vez de grepar texto formatado.
func srvComLog(t *testing.T) (http.Handler, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	return newServer(log, dirComArquivos(t), 8), &buf
}

// ultimaLinhaDeLog decodifica a ultima linha JSON completa do buffer -- a
// que a requisicao que acabou de rodar produziu -- num mapa, para um teste
// poder checar campos especificos sem depender da ordem das chaves nem do
// formato de texto exato que o slog usa.
func ultimaLinhaDeLog(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	linhas := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(linhas) == 0 || linhas[len(linhas)-1] == "" {
		t.Fatal("nenhuma linha de log foi escrita para esta requisicao")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(linhas[len(linhas)-1]), &m); err != nil {
		t.Fatalf("a ultima linha de log nao e JSON valido: %v (linha: %q)", err, linhas[len(linhas)-1])
	}
	return m
}

func TestLogRequisicaoRegistraMetodoCaminhoEStatus(t *testing.T) {
	h, buf := srvComLog(t)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/arquivo/2026-w36.pdf", nil))
	linha := ultimaLinhaDeLog(t, buf)
	if linha["metodo"] != "GET" {
		t.Errorf("metodo = %v, quer GET", linha["metodo"])
	}
	if linha["caminho"] != "/arquivo/2026-w36.pdf" {
		t.Errorf("caminho = %v, quer /arquivo/2026-w36.pdf", linha["caminho"])
	}
	// json.Unmarshal decodifica todo numero JSON como float64 por padrao.
	if linha["status"] != float64(http.StatusOK) {
		t.Errorf("status = %v, quer 200", linha["status"])
	}
}

// TestLogRequisicaoRegistraStatus200ViaWriteImplicito cobre a metade do
// statusRecorder que o teste acima NAO exercita: http.ServeContent (o
// handler de download, acima) chama w.WriteHeader explicitamente antes de
// escrever o corpo, entao um statusRecorder.Write() quebrado passaria
// despercebido ali. O handler da lista ("/") nunca chama WriteHeader -- so
// escreve o template direto, e o pacote net/http assume 200 no primeiro
// Write quando WriteHeader nao foi chamado antes. Esta lacuna foi achada por
// mutacao de verdade: remover o default de status em statusRecorder.Write()
// nao derrubava o teste acima, so este aqui -- ver o relatorio da Task 14.
func TestLogRequisicaoRegistraStatus200ViaWriteImplicito(t *testing.T) {
	h, buf := srvComLog(t)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	linha := ultimaLinhaDeLog(t, buf)
	if linha["caminho"] != "/" {
		t.Errorf("caminho = %v, quer /", linha["caminho"])
	}
	if linha["status"] != float64(http.StatusOK) {
		t.Errorf("status = %v, quer 200 (a lista nunca chama WriteHeader, so Write)", linha["status"])
	}
}

// TestLogRequisicaoOmiteUsuarioQuandoHeaderAusente e a asserção que o
// relatorio da Task 14 pediu para nao esquecer: a propria flag
// -healthcheck faz exatamente este tipo de requisicao (um GET local em
// /healthz, sem X-Homelab-User nenhum, porque nunca passa pelo proxy). A
// linha de log nao pode sugerir que uma identidade anonima foi concedida --
// a chave "usuario" tem que estar de fato AUSENTE do JSON, nao presente com
// valor "".
func TestLogRequisicaoOmiteUsuarioQuandoHeaderAusente(t *testing.T) {
	h, buf := srvComLog(t)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	linha := ultimaLinhaDeLog(t, buf)
	if _, existe := linha["usuario"]; existe {
		t.Errorf("a chave usuario apareceu no log mesmo sem X-Homelab-User no header: %v", linha)
	}
}

// TestStatusRecorderUnwrapExposesTheRealResponseWriter fecha, por simetria,
// a metade do Achado 1 da revisao final que se aplica a este servico:
// cmd/portal/main.go's statusWriter (o wrapper irmao deste, em outro
// processo) ficava sem um metodo Unwrap, e isso desligava, em silencio,
// tanto o flush quanto o deadline deslizante de qualquer handler que
// chamasse http.NewResponseController atraves dele -- exatamente o que
// aconteceu com o stream de log de /diag/logs (internal/portal/diag.go).
// Este servico nao serve stream nenhum hoje (ver o comentario do Unwrap em
// main.go), entao nao ha um handler de producao para expor a lacuna -- mas
// o metodo em si e testavel isolado, sem precisar de um handler que
// estraga: Unwrap tem que devolver exatamente o ResponseWriter original que
// entrou no wrapper, para que http.ResponseController consiga atravessar
// este wrapper no dia em que este servico ganhar uma resposta em stream.
func TestStatusRecorderUnwrapExposesTheRealResponseWriter(t *testing.T) {
	var w http.ResponseWriter = httptest.NewRecorder()
	rec := &statusRecorder{ResponseWriter: w}
	if got := rec.Unwrap(); got != w {
		t.Errorf("Unwrap() = %v, quer o ResponseWriter original embrulhado (%v)", got, w)
	}
}

func TestLogRequisicaoRegistraUsuarioQuandoHeaderPresente(t *testing.T) {
	h, buf := srvComLog(t)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Homelab-User", "fulano")
	h.ServeHTTP(httptest.NewRecorder(), r)
	linha := ultimaLinhaDeLog(t, buf)
	if linha["usuario"] != "fulano" {
		t.Errorf("usuario = %v, quer fulano", linha["usuario"])
	}
}
