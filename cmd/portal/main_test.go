package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"log/slog"

	"homelab/internal/portal"
	"homelab/internal/portalview"
	"homelab/internal/session"
)

func TestSessionKeyIsRequired(t *testing.T) {
	// Falha fechada: sem chave nao ha assinatura de sessao, e subir assim
	// significaria emitir cookies que qualquer um forja.
	if _, err := sessionKey(""); err == nil {
		t.Fatal("esperava recusa de chave vazia")
	}
}

func TestSessionKeyRejectsShort(t *testing.T) {
	if _, err := sessionKey("curta"); err == nil || !strings.Contains(err.Error(), "32") {
		t.Fatalf("erro = %v, quer citar o minimo de 32 bytes", err)
	}
}

func TestSessionKeyAcceptsLongEnough(t *testing.T) {
	k, err := sessionKey(strings.Repeat("a", 32))
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if len(k) != 32 {
		t.Errorf("len = %d", len(k))
	}
}

func TestTrustedProxiesEmptyOrUnsetYieldsNil(t *testing.T) {
	// Sem a variavel configurada, TrustedProxies tem que ser o valor zero
	// de Options.TrustedProxies (nil): confiar em ninguem, nunca em algo
	// que parece vazio mas na verdade nao e.
	for _, raw := range []string{"", "   ", "\t"} {
		if got := trustedProxies(raw); got != nil {
			t.Errorf("trustedProxies(%q) = %v, quer nil", raw, got)
		}
	}
}

func TestTrustedProxiesParsesCommaSeparatedCIDRs(t *testing.T) {
	got := trustedProxies("10.10.0.0/16, 192.168.1.0/24 ,172.20.0.0/16")
	want := []string{"10.10.0.0/16", "192.168.1.0/24", "172.20.0.0/16"}
	if len(got) != len(want) {
		t.Fatalf("trustedProxies = %v, quer %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("elemento %d = %q, quer %q", i, got[i], want[i])
		}
	}
}

func TestTrustedProxiesIgnoresEmptyEntriesFromStrayCommas(t *testing.T) {
	// Uma virgula sobrando (inicio, fim ou dupla) nao pode virar um CIDR
	// vazio na lista: isso quebraria parseTrustedProxies do lado do
	// pacote portal, que trata a lista inteira como invalida.
	got := trustedProxies("10.0.0.0/8,,192.168.0.0/16,")
	want := []string{"10.0.0.0/8", "192.168.0.0/16"}
	if len(got) != len(want) {
		t.Fatalf("trustedProxies = %v, quer %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("elemento %d = %q, quer %q", i, got[i], want[i])
		}
	}
}

func TestStatusWriterDefaultsTo200WhenWriteHeaderNeverCalled(t *testing.T) {
	// Um handler que so escreve corpo, sem chamar WriteHeader, responde
	// 200 -- o log de acesso tem que refletir isso, nao um valor zero.
	rec := httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: rec, status: http.StatusOK}
	if _, err := sw.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	if sw.status != http.StatusOK {
		t.Errorf("status = %d, quer %d", sw.status, http.StatusOK)
	}
}

func TestStatusWriterCapturesAnExplicitCode(t *testing.T) {
	rec := httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: rec, status: http.StatusOK}
	sw.WriteHeader(http.StatusForbidden)
	if sw.status != http.StatusForbidden {
		t.Errorf("status = %d, quer %d", sw.status, http.StatusForbidden)
	}
	if rec.Code != http.StatusForbidden {
		t.Errorf("codigo repassado ao ResponseWriter real = %d, quer %d", rec.Code, http.StatusForbidden)
	}
}

// TestStatusWriterUnwrapExposesTheRealResponseWriter isola o Unwrap de
// statusWriter do resto da cadeia (isso fica nos dois testes abaixo): tem
// que devolver exatamente o http.ResponseWriter original que entrou no
// wrapper, sem envolvimento nenhum de http.ResponseController pelo meio.
func TestStatusWriterUnwrapExposesTheRealResponseWriter(t *testing.T) {
	var w http.ResponseWriter = httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: w}
	if got := sw.Unwrap(); got != w {
		t.Errorf("Unwrap() = %v, quer o ResponseWriter original embrulhado (%v)", got, w)
	}
}

func TestWithAccessLogRecordsTheRealStatus(t *testing.T) {
	var buf strings.Builder
	log := slog.New(slog.NewTextHandler(&buf, nil))
	h := withAccessLog(log, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/qualquer", nil))
	out := buf.String()
	if !strings.Contains(out, "status=418") {
		t.Errorf("log = %q, quer conter status=418", out)
	}
}

// --- Achado 1 da revisao final: withAccessLog desligava, em producao, o
// flush e o deadline deslizante do stream de log de /diag/logs/{service}
// (internal/portal/diag.go). Nenhum teste unitario via
// httptest.ResponseRecorder direto via este caminho, porque
// internal/portal/diag_test.go nunca passa pelo withAccessLog daqui; o e2e
// nao toca /diag/logs. Os dois testes abaixo fecham essa lacuna: o primeiro
// isola o mecanismo (um http.ResponseController obtido dentro de um handler
// embrulhado por withAccessLog alcanca a conexao real), o segundo prova o
// efeito de ponta a ponta no handler de verdade (o stream chega ao cliente
// aos pedacos, nao tudo de uma vez no final).

// TestWithAccessLogLetsAResponseControllerReachTheRealConnection prova o
// mecanismo isolado do resto do stream de log (isso fica no teste
// seguinte): um http.ResponseController obtido DENTRO de um handler
// embrulhado por withAccessLog tem que alcancar a conexao de verdade por
// baixo do statusWriter, nao ficar preso no wrapper. httptest.NewServer (uma
// conexao TCP de verdade) e usado de proposito, nao httptest.NewRecorder:
// *httptest.ResponseRecorder implementa Flush() direto (embutido na
// biblioteca padrao), e por isso mascararia exatamente a falta do metodo
// Unwrap que este teste existe para pegar -- contra ele, tanto o codigo
// antigo (sem Unwrap) quanto o novo produziriam o mesmo resultado para o
// Flush, e so o SetWriteDeadline (que ResponseRecorder nunca implementou)
// denunciaria a falha. Contra uma conexao real, sem Unwrap,
// http.ResponseController devolve http.ErrNotSupported para AMBOS -- e e
// esse retorno que teria escondido em silencio, em producao, o deadline
// deslizante do qual o stream de log depende para nao vazar goroutine,
// conexao unix e processo `docker logs -f` atras de um cliente que parou de
// ler.
func TestWithAccessLogLetsAResponseControllerReachTheRealConnection(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		ddlErr := rc.SetWriteDeadline(time.Now().Add(time.Minute))
		flushErr := rc.Flush()
		fmt.Fprintf(w, "deadline=%v flush=%v", ddlErr, flushErr)
	})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ts := httptest.NewServer(withAccessLog(log, h))
	defer ts.Close()

	resp, err := ts.Client().Get(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	if !strings.Contains(got, "deadline=<nil>") {
		t.Errorf("corpo = %q: SetWriteDeadline atraves do statusWriter deveria ter alcancado a conexao de verdade (erro nil), nao ficar preso no wrapper sem Unwrap", got)
	}
	if !strings.Contains(got, "flush=<nil>") {
		t.Errorf("corpo = %q: Flush atraves do statusWriter deveria ter alcancado a conexao de verdade (erro nil), nao ficar preso no wrapper sem Unwrap", got)
	}
}

// fakeHomelabdSocket sobe um homelabd de mentira num socket unix de verdade
// (sem Docker nenhum por tras) e devolve o caminho do socket -- a mesma
// tecnica de internal/portal/diag_test.go's fakeHomelabd, reimplementada
// aqui porque este e outro pacote (main, nao portal) e o helper de la nao e
// exportado.
func fakeHomelabdSocket(t *testing.T, h http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hlabd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return sock
}

// TestWithAccessLogPreservesLiveFlushingOfTheLogStream e a versao de ponta a
// ponta do teste anterior, no caminho exato que quebrou em producao: o
// Server de verdade de internal/portal (via a API publica, sem tocar nenhum
// campo nao-exportado), embrulhado exatamente como main() embrulha
// (withAccessLog), servido sobre uma conexao TCP de verdade. Um homelabd de
// mentira escreve a primeira parte do log, libera (Flush), e so entao trava
// -- sem sleep nenhum, num canal -- antes de escrever a segunda parte. Se o
// Flush dentro do handler de log (internal/portal/diag.go) nao alcancasse a
// conexao de verdade atraves do statusWriter, o cliente nunca veria a
// primeira parte isolada: ou bufferiza ate a resposta inteira sair, ou (no
// pior caso de producao) nunca flusha nada de verdade e o navegador so
// atualiza quando ~2KB acumularem. A leitura do lado do cliente usa
// bufio.Reader.ReadString para pegar exatamente a primeira linha, sem ler
// alem dela, e so entao libera o backend para escrever a segunda parte --
// se as duas partes chegassem juntas, ReadString('\n') ja teria devolvido a
// primeira linha de qualquer forma, entao a prova de verdade esta em: nada
// trava esperando a primeira linha (senao o teste falharia por timeout do
// -timeout do go test), e o backend so escreve a segunda parte DEPOIS do
// teste ja ter lido e conferido a primeira.
func TestWithAccessLogPreservesLiveFlushingOfTheLogStream(t *testing.T) {
	proceed := make(chan struct{})
	backend := http.NewServeMux()
	backend.HandleFunc("GET /services/{name}/logs", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "parte um\n")
		w.(http.Flusher).Flush()
		<-proceed
		io.WriteString(w, "parte dois\n")
	})
	sock := fakeHomelabdSocket(t, backend)

	// Sem PasswordHash: este teste nunca passa por /login, so emite o token
	// de sessao direto via sessions.Issue mais abaixo -- a mesma tecnica de
	// internal/portal/diag_test.go's diagView/sessionCookie, que tambem
	// dispensa senha para testes que nao exercitam o formulario de login.
	v := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"admin": {Superuser: true}},
		Users: map[string]portalview.User{
			"samuel": {Roles: []string{"admin"}, SessionEpoch: 1},
		},
		Services: []portalview.Service{
			{Name: "svc", Auth: "session", Roles: []string{"admin"}},
		},
	}
	viewPath := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(viewPath, v); err != nil {
		t.Fatal(err)
	}

	key := []byte(strings.Repeat("k", 32))
	sessions := session.NewManager(key, time.Hour)
	h, err := portal.NewServer(portal.Options{
		ViewPath:       viewPath,
		Sessions:       sessions,
		Limiter:        portal.NewLimiter(100, time.Minute),
		HomelabdSocket: sock,
	})
	if err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ts := httptest.NewServer(withAccessLog(log, h))
	defer ts.Close()

	tok, err := sessions.Issue("samuel", 1)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/diag/logs/svc", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: portal.CookieName, Value: tok})

	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200", resp.StatusCode)
	}

	r := bufio.NewReader(resp.Body)
	primeira, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("nao consegui ler a primeira linha do stream: %v -- se isto for um timeout, o flush atraves do statusWriter nao esta alcancando a conexao real", err)
	}
	if !strings.Contains(primeira, "parte um") {
		t.Fatalf("primeira linha = %q, quer conter \"parte um\"", primeira)
	}

	close(proceed)
	resto, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resto), "parte dois") {
		t.Errorf("corpo apos a primeira linha = %q, quer conter \"parte dois\"", resto)
	}
}
