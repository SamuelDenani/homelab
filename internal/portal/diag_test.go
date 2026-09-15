package portal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab/internal/portalview"
	"homelab/internal/session"
)

func TestDiagRequiresSuperuser(t *testing.T) {
	// A aba completa mostra log de todo servico e o estado do reconciliador.
	// Ver log de um servico e ter acesso a ele; ver o de todos e ser admin.
	if rec := get(t, srv(t), "/diag", sessionCookie(t, "fulano", 1)); rec.Code != http.StatusForbidden {
		t.Errorf("nao-superuser: codigo = %d, quer 403", rec.Code)
	}
	if rec := get(t, srv(t), "/diag", sessionCookie(t, "samuel", 1)); rec.Code != http.StatusOK {
		t.Errorf("superuser: codigo = %d, quer 200", rec.Code)
	}
}

func TestDiagRedirectsAnonymous(t *testing.T) {
	if rec := get(t, srv(t), "/diag", nil); rec.Code != http.StatusFound {
		t.Errorf("codigo = %d, quer 302", rec.Code)
	}
}

// TestDiagSessionRedirectPreservesTheOriginalDestination fecha o Achado 4 da
// revisao final: sessionUser (catalog.go) mandava toda sessao ausente,
// invalida ou revogada para um "/login" nu, sem destino nenhum -- diferente
// de verify.go, que sempre preserva para onde o usuario ia (ver
// TestVerifyRedirectPreservesTheOriginalService). Uma sessao que expira
// enquanto o usuario esta em /diag caia na raiz do catalogo depois de logar
// de novo, nunca de volta em /diag. redirectToLogin agora usa a URL da
// PROPRIA requisicao como destino -- nao a de verify.go, que reconstroi um
// host diferente (o servico atras do proxy): aqui a requisicao ja e no
// proprio portal.
func TestDiagSessionRedirectPreservesTheOriginalDestination(t *testing.T) {
	rec := get(t, srv(t), "/diag", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("codigo = %d, quer 302", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Path != "/login" {
		t.Errorf("Location aponta para o caminho %q, quer /login", loc.Path)
	}
	if got := loc.Query().Get("redirect"); got != "/diag" {
		t.Errorf("redirect = %q, quer /diag: uma sessao que expira em /diag tem que voltar para /diag depois do login, nao para a raiz do catalogo", got)
	}
}

func TestLogStreamRequiresAccessToTheService(t *testing.T) {
	// fulano nao e superuser (barrado por isSuperuser sozinho, ver
	// TestLogStreamRequiresSuperuserEvenWithServiceAccess) E nao tem a role
	// que midias exige (barrado por authz.Decide sozinho). Este teste nao
	// isola qual dos dois motivos produz o 403 - so confere que pelo menos
	// um deles nega, o que continua verdade com a politica atual (logs
	// exigem superuser, nao so authz.Decide - ver o comentario de logs em
	// diag.go).
	if rec := get(t, srv(t), "/diag/logs/midias", sessionCookie(t, "fulano", 1)); rec.Code != http.StatusForbidden {
		t.Errorf("servico fora da role: codigo = %d, quer 403", rec.Code)
	}
}

func TestLogStreamRejectsUnknownService(t *testing.T) {
	if rec := get(t, srv(t), "/diag/logs/fantasma", sessionCookie(t, "samuel", 1)); rec.Code != http.StatusForbidden {
		t.Errorf("codigo = %d, quer 403", rec.Code)
	}
}

func TestDiagPageIsHTMLAndMentionsTheServices(t *testing.T) {
	rec := get(t, srv(t), "/diag", sessionCookie(t, "samuel", 1))
	body := rec.Body.String()
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(body, "zot") {
		t.Error("a pagina de diagnostico nao lista os servicos")
	}
}

// --- Achados alem do brief (ver task-9-report.md) ---

// diagView e a fixture das checagens de diag.go que precisam de servicos ou
// usuarios diferentes dos que viewFile (server_test.go) ja fornece. Sem
// hash de senha: nenhum destes testes passa por /login, so por
// sessionCookie direto.
func diagView() *portalview.View {
	return &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"admin": {Superuser: true}, "casa": {}},
		Users: map[string]portalview.User{
			"samuel": {Roles: []string{"admin"}, SessionEpoch: 1},
			"fulano": {Roles: []string{"casa"}, SessionEpoch: 1},
		},
		Services: []portalview.Service{
			{Name: "zot", Auth: "session", Roles: []string{"casa"}},
		},
	}
}

// diagServer e como srv(t), mas aceita uma view sob medida e um socket do
// homelabd (pode ser "" — o mesmo caso default de srv(t), sem homelabd
// configurado nenhum).
func diagServer(t *testing.T, v *portalview.View, socket string) http.Handler {
	t.Helper()
	p := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(p, v); err != nil {
		t.Fatal(err)
	}
	h, err := NewServer(Options{
		ViewPath:       p,
		Sessions:       session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:        NewLimiter(100, time.Minute),
		HomelabdSocket: socket,
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// fakeHomelabd sobe um homelabd de mentira num socket unix de verdade (sem
// Docker nenhum por tras) e devolve o caminho do socket. Serve exatamente
// para simular as respostas do homelabd real (internal/api) sem depender
// dele.
//
// O diretorio vem de os.MkdirTemp com um prefixo curto, nao de t.TempDir():
// t.TempDir() aninha sob o nome do teste, e um caminho de socket unix tem
// limite de tamanho no kernel (sun_path, ~104 bytes no Darwin) — o nome de
// alguns destes testes ja e comprido o bastante para estourar esse limite
// sozinho.
func fakeHomelabd(t *testing.T, h http.Handler) string {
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

// Achado 2: decidi que ler o log de UM servico exige a mesma role superuser
// que a pagina /diag inteira exige, nao so alcancar o servico. fulano tem a
// role casa e alcanca zot normalmente (aparece no catalogo, o proxy deixa
// passar) — mas um log de container costuma vazar mais do que o servico
// expoe (string de conexao num erro de start, token num trace de
// requisicao). Ler log bruto e uma acao de diagnostico de infraestrutura,
// igual a abrir a propria pagina /diag.
func TestLogStreamRequiresSuperuserEvenWithServiceAccess(t *testing.T) {
	h := diagServer(t, diagView(), "")
	rec := get(t, h, "/diag/logs/zot", sessionCookie(t, "fulano", 1))
	if rec.Code != http.StatusForbidden {
		t.Errorf("codigo = %d, quer 403: fulano alcanca zot mas nao e superuser", rec.Code)
	}
}

// Achado 1: o Content-Type do stream de log tem de bater com o escaping. O
// corpo sai escapado (para entrar como innerHTML dentro do <pre> no
// navegador), entao o tipo tem de ser text/html — servir como text/plain
// faria o navegador mostrar as entidades cruas ("&lt;script&gt;") em vez de
// as reduzir de volta ao texto literal que elas representam. A asercao
// positiva (forma escapada PRESENTE) importa mais que a negativa sozinha:
// um handler que so descartasse a linha hostil passaria numa checagem que so
// confere a ausencia da forma crua.
func TestLogStreamEscapesHostileLogLines(t *testing.T) {
	backend := http.NewServeMux()
	backend.HandleFunc("GET /services/{name}/logs", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "linha hostil: <script>alert(1)</script>\n")
	})
	socket := fakeHomelabd(t, backend)
	h := diagServer(t, diagView(), socket)

	rec := get(t, h, "/diag/logs/zot", sessionCookie(t, "samuel", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("Content-Type = %q, quer conter text/html", ct)
	}
	body := rec.Body.String()
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Error("a tag de script chegou crua no corpo: o log nao foi escapado")
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("a forma escapada nao apareceu no corpo (tem de estar presente, nao so a crua ausente):\n%s", body)
	}
}

// Achado 3: service vem de r.PathValue, e e controlado pelo cliente.
// authz.Decide ja barra qualquer nome que nao exista na view — a guarda de
// verdade — mas o nome ainda e interpolado na URL do homelabd, e sem
// url.PathEscape um nome como "a/b" viraria DOIS segmentos de path
// (.../services/a/b/logs), mudando de fato qual rota o homelabd recebe. Este
// teste prova o round trip: o servico "a/b" tem de chegar ao homelabd como
// um unico nome, nao como dois segmentos.
func TestLogStreamEscapesTheServiceNameInTheUpstreamURL(t *testing.T) {
	var recebido string
	backend := http.NewServeMux()
	backend.HandleFunc("GET /services/{name}/logs", func(w http.ResponseWriter, r *http.Request) {
		recebido = r.PathValue("name")
		io.WriteString(w, "ok\n")
	})
	socket := fakeHomelabd(t, backend)

	v := diagView()
	v.Services = append(v.Services, portalview.Service{Name: "a/b", Auth: "none"})
	h := diagServer(t, v, socket)

	rec := get(t, h, "/diag/logs/a%2Fb", sessionCookie(t, "samuel", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200: nome escapado corretamente tem de chegar ao homelabd como um unico segmento", rec.Code)
	}
	if recebido != "a/b" {
		t.Errorf("o homelabd recebeu name=%q, quer %q: a URL upstream nao preservou o nome do servico como um segmento so", recebido, "a/b")
	}
}

// flushRecorder embrulha httptest.ResponseRecorder e, a cada Flush, guarda
// uma copia do corpo escrito ate aquele instante e acorda quem estiver
// esperando em <-flushed. Existe para provar que o handler de log escreve e
// libera cada pedaco assim que chega, em vez de ler a resposta do homelabd
// inteira para a memoria antes de escrever qualquer coisa — o que importa
// numa caixa de 1GB de RAM.
type flushRecorder struct {
	*httptest.ResponseRecorder
	mu        sync.Mutex
	snapshots []string
	flushed   chan struct{}
}

func (f *flushRecorder) Flush() {
	f.mu.Lock()
	f.snapshots = append(f.snapshots, f.Body.String())
	f.mu.Unlock()
	select {
	case f.flushed <- struct{}{}:
	default:
	}
}

func (f *flushRecorder) snapshot(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snapshots[i]
}

// Achado do enunciado ("a stream de log nao pode bufferizar um log
// inteiro em memoria"): o backend de mentira escreve a primeira parte,
// libera (Flush), e so entao trava — sem sleep nenhum, num canal — antes de
// escrever a segunda parte. Se o handler do portal ja tivesse a resposta
// inteira bufferizada antes do primeiro Flush dele, o primeiro snapshot
// conteria as duas partes; ele so pode conter a primeira, porque a segunda
// fisicamente ainda nao foi escrita pelo backend nesse instante.
func TestLogStreamDoesNotBufferTheWholeLog(t *testing.T) {
	proceed := make(chan struct{})
	backend := http.NewServeMux()
	backend.HandleFunc("GET /services/{name}/logs", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "parte um\n")
		w.(http.Flusher).Flush()
		<-proceed
		io.WriteString(w, "parte dois\n")
	})
	socket := fakeHomelabd(t, backend)
	h := diagServer(t, diagView(), socket)

	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{}, 1)}
	r := httptest.NewRequest(http.MethodGet, "/diag/logs/zot", nil)
	r.AddCookie(sessionCookie(t, "samuel", 1))

	done := make(chan struct{})
	go func() {
		h.ServeHTTP(rec, r)
		close(done)
	}()

	<-rec.flushed // primeiro Flush do handler do portal, sem sleep nem polling

	primeiro := rec.snapshot(0)
	if !strings.Contains(primeiro, "parte um") {
		t.Fatalf("primeiro flush nao contem a primeira parte: %q", primeiro)
	}
	if strings.Contains(primeiro, "parte dois") {
		t.Fatal("o primeiro flush ja continha a segunda parte: o handler bufferizou a resposta inteira do homelabd antes de escrever qualquer coisa")
	}

	close(proceed)
	<-done

	rec.mu.Lock()
	final := rec.Body.String()
	rec.mu.Unlock()
	if !strings.Contains(final, "parte dois") {
		t.Errorf("corpo final nao contem a segunda parte: %q", final)
	}
}

// Achado 4: a razao de ser desta pagina e funcionar exatamente quando algo
// esta quebrado. Sem homelabd respondendo, a pagina tem de continuar
// mostrando a configuracao resolvida (a view) e avisar claramente que o
// estado de execucao esta indisponivel — nunca 502 a pagina inteira.
func TestDiagSurvivesWhenHomelabdSocketIsMissing(t *testing.T) {
	h := diagServer(t, diagView(), filepath.Join(t.TempDir(), "nao-existe.sock"))
	rec := get(t, h, "/diag", sessionCookie(t, "samuel", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200 mesmo sem homelabd", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "zot") {
		t.Error("a pagina perdeu a lista de servicos so porque o homelabd esta fora do ar")
	}
	if !strings.Contains(body, "indisponivel") {
		t.Error("a pagina nao avisa que o estado de execucao esta indisponivel")
	}
}

// Uma acao pontual (buscar o log de UM servico) pode falhar quando o
// homelabd esta fora do ar; a pagina inteira nunca pode. Isola essa
// diferenca: aqui SO /diag/logs pode responder 502.
func TestLogStreamFailsWithoutTakingDownThePage(t *testing.T) {
	h := diagServer(t, diagView(), filepath.Join(t.TempDir(), "nao-existe.sock"))
	rec := get(t, h, "/diag/logs/zot", sessionCookie(t, "samuel", 1))
	if rec.Code != http.StatusBadGateway {
		t.Errorf("codigo = %d, quer 502: uma acao pontual pode falhar, a pagina inteira nao pode", rec.Code)
	}
}

// Caminho feliz do Achado 4: com o homelabd respondendo, a pagina mostra o
// estado ao vivo de cada servico e NAO exibe o aviso de indisponibilidade.
// rowFor devolve o trecho do corpo entre "<td>NOME</td>" e o "</tr>" que o
// fecha, para uma asercao poder conferir o conteudo de UMA linha da tabela
// de estado, e nao so "o texto aparece em algum lugar do corpo" - o que
// passaria mesmo se o handler tivesse trocado o estado de dois servicos
// entre si, ou repetido a primeira linha para todas as outras.
func rowFor(t *testing.T, body, name string) string {
	t.Helper()
	marcador := "<td>" + name + "</td>"
	i := strings.Index(body, marcador)
	if i < 0 {
		t.Fatalf("linha da tabela para %q nao encontrada:\n%s", name, body)
	}
	j := strings.Index(body[i:], "</tr>")
	if j < 0 {
		t.Fatalf("linha da tabela para %q sem fechamento </tr>:\n%s", name, body)
	}
	return body[i : i+j]
}

// TestDiagShowsLiveStatusWhenHomelabdResponds usa dois servicos com valores
// bem distintos (sem um ser substring do outro) e confere CADA linha da
// tabela separadamente com rowFor - uma versao anterior deste teste usava um
// unico servico e so conferia se "running"/"healthy" apareciam em algum
// lugar do corpo, o que passaria mesmo com o handler tendo mapeado o estado
// errado para o servico errado.
func TestDiagShowsLiveStatusWhenHomelabdResponds(t *testing.T) {
	backend := http.NewServeMux()
	backend.HandleFunc("GET /services/{name}/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.PathValue("name") {
		case "zot":
			fmt.Fprint(w, `{"name":"zot","state":"running","health":"ok"}`)
		case "midias":
			fmt.Fprint(w, `{"name":"midias","state":"parado","health":"ruim"}`)
		default:
			http.NotFound(w, r)
		}
	})
	socket := fakeHomelabd(t, backend)

	v := diagView()
	v.Services = append(v.Services, portalview.Service{Name: "midias", Auth: "session", Roles: []string{"casa"}})
	h := diagServer(t, v, socket)

	rec := get(t, h, "/diag", sessionCookie(t, "samuel", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "indisponivel") {
		t.Error("a pagina marcou o estado como indisponivel com o homelabd respondendo")
	}

	zotRow := rowFor(t, body, "zot")
	if !strings.Contains(zotRow, "running") || !strings.Contains(zotRow, "ok") {
		t.Errorf("linha de zot nao tem o estado dela:\n%s", zotRow)
	}
	if strings.Contains(zotRow, "parado") || strings.Contains(zotRow, "ruim") {
		t.Errorf("linha de zot recebeu o estado de midias:\n%s", zotRow)
	}

	midiasRow := rowFor(t, body, "midias")
	if !strings.Contains(midiasRow, "parado") || !strings.Contains(midiasRow, "ruim") {
		t.Errorf("linha de midias nao tem o estado dela:\n%s", midiasRow)
	}
	if strings.Contains(midiasRow, "running") {
		t.Errorf("linha de midias recebeu o estado de zot:\n%s", midiasRow)
	}
}

// TestDiagShowsPartialStatusWhenOneServiceErrors cobre um galho que nao
// tinha teste nenhum antes desta rodada: o homelabd esta de pe e respondeu
// (para pelo menos um servico), mas UM servico especifico devolve um erro
// HTTP - por exemplo, o container sumiu entre a listagem e a consulta de
// status. Isso tem de deixar so aquela linha "desconhecido", sem acender o
// aviso de indisponibilidade geral: o daemon claramente respondeu, so nao
// para esse servico.
func TestDiagShowsPartialStatusWhenOneServiceErrors(t *testing.T) {
	backend := http.NewServeMux()
	backend.HandleFunc("GET /services/{name}/status", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("name") == "midias" {
			http.Error(w, "servico sumiu", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"name":"zot","state":"running","health":"ok"}`)
	})
	socket := fakeHomelabd(t, backend)

	v := diagView()
	v.Services = append(v.Services, portalview.Service{Name: "midias", Auth: "session", Roles: []string{"casa"}})
	h := diagServer(t, v, socket)

	rec := get(t, h, "/diag", sessionCookie(t, "samuel", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "indisponivel") {
		t.Error("um erro de UM servico nao pode acender o aviso geral: o daemon respondeu normalmente para zot")
	}
	zotRow := rowFor(t, body, "zot")
	if !strings.Contains(zotRow, "running") {
		t.Errorf("zot deveria mostrar o estado ao vivo dele: %s", zotRow)
	}
	midiasRow := rowFor(t, body, "midias")
	if !strings.Contains(midiasRow, "desconhecido") {
		t.Errorf("midias deveria aparecer como desconhecido, nao com um estado inventado: %s", midiasRow)
	}
}

// TestDiagShowsUnavailableWhenEveryServiceStatusFails cobre o outro lado da
// formula de disponibilidade: nenhuma chamada teve uma falha de discagem (o
// socket existe, o daemon aceitou a conexao), mas TODO servico devolveu um
// erro HTTP - zero sucessos. Isso ainda tem de acender o aviso: a pagina nao
// tem nenhum dado de verdade para mostrar, mesmo sem um unico erro de
// transporte no meio.
func TestDiagShowsUnavailableWhenEveryServiceStatusFails(t *testing.T) {
	backend := http.NewServeMux()
	backend.HandleFunc("GET /services/{name}/status", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "erro interno de mentira", http.StatusInternalServerError)
	})
	socket := fakeHomelabd(t, backend)
	h := diagServer(t, diagView(), socket)

	rec := get(t, h, "/diag", sessionCookie(t, "samuel", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "indisponivel") {
		t.Error("zero sucessos e zero dados reais: a pagina deveria avisar, mesmo sem falha de discagem")
	}
}

// TestFetchStatusesRunsCallsConcurrently prova que fetchStatuses nao
// serializa as N chamadas de status uma apos a outra. O handler de mentira
// so responde depois de ver as tres chamadas em voo ao mesmo tempo
// (coordenado por um canal, sem sleep nenhum); numa implementacao
// sequencial a primeira chamada nunca devolveria, porque ela so retorna
// depois que o handler libera, e o handler so libera depois de ver a
// segunda e a terceira chegarem - que nunca chegariam, porque a primeira
// ainda estaria segurando a vez. Isso trava, e quem pega esse travamento e
// o -timeout do `go test`, exatamente como em
// TestLogStreamDoesNotBufferTheWholeLog.
func TestFetchStatusesRunsCallsConcurrently(t *testing.T) {
	const n = 3
	var mu sync.Mutex
	inflight := 0
	release := make(chan struct{})

	backend := http.NewServeMux()
	backend.HandleFunc("GET /services/{name}/status", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inflight++
		ultima := inflight == n
		mu.Unlock()
		if ultima {
			close(release)
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"name":%q,"state":"running","health":"ok"}`, r.PathValue("name"))
	})
	socket := fakeHomelabd(t, backend)

	v := diagView()
	v.Services = []portalview.Service{
		{Name: "a", Auth: "none"},
		{Name: "b", Auth: "none"},
		{Name: "c", Auth: "none"},
	}
	h := diagServer(t, v, socket)

	rec := get(t, h, "/diag", sessionCookie(t, "samuel", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200", rec.Code)
	}
	body := rec.Body.String()
	for _, nome := range []string{"a", "b", "c"} {
		row := rowFor(t, body, nome)
		if !strings.Contains(row, "running") {
			t.Errorf("linha de %q sem o estado esperado:\n%s", nome, row)
		}
	}
}

// roundTripFunc deixa uma funcao comum servir de http.RoundTripper. So este
// teste usa: troca o transporte real de s.homelabd por um fake que roda
// inteiramente dentro do processo, sem socket nenhum por baixo (nem um de
// mentira como fakeHomelabd). Isso importa aqui especificamente: um socket
// unix de verdade poe uma folga real de agendamento do SO entre "a
// goroutine discou" e "o handler recebeu a conexao" — folga grande o
// bastante, como uma versao anterior deste teste provou na pratica (chegou
// a passar mesmo com o semaforo de fetchStatuses desligado de proposito),
// para as ultimas chamadas de uma rajada ainda nao terem chegado quando a
// fase 1 abaixo ja tinha lido o teto e passado a soltar todo mundo —
// escondendo exatamente a violacao que este teste existe para pegar. Sem
// socket nenhum, a unica fonte de nao-determinismo que resta e o scheduler
// do proprio Go, que sempre cede a vez para a proxima goroutine pronta
// assim que a atual bloqueia em <-release — entao as nServicos chamadas
// ficam garantidamente presas aqui dentro antes de qualquer uma poder
// terminar.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestFetchStatusesCapsConcurrencyAtMaxConcurrentStatusFetches e o oposto de
// TestFetchStatusesRunsCallsConcurrently logo acima: aquele prova que ate
// maxConcurrentStatusFetches chamadas rodam ao mesmo tempo; este prova que
// NUNCA rodam mais do que isso, mesmo com mais servicos disparando ao mesmo
// tempo. 5 servicos e o numero exato que a medicao na VM usou (ver o
// comentario de maxConcurrentStatusFetches em diag.go: cinco chamadas
// concorrentes de status, tres vezes seguidas, derrubaram o homelabd por
// OOM) — este teste prova que, com o limite em vigor, aquelas cinco nunca
// mais chegam a virar cinco chamadas simultaneas de verdade contra
// s.homelabd.
//
// Sem sleep nenhum: a sincronizacao inteira e por canal, e roundTripFunc
// (acima) tira o socket real do meio pelo motivo explicado la. A fase 1
// espera exatamente maxConcurrentStatusFetches chamadas entrarem no fake ao
// mesmo tempo antes de soltar qualquer uma — as (5 -
// maxConcurrentStatusFetches) restantes ficam presas no semaforo dentro de
// fetchStatuses, nem chegam a chamar o RoundTrip, entao nao tem como o pico
// observado nessa fase passar do teto por coincidencia de escalonamento.
func TestFetchStatusesCapsConcurrencyAtMaxConcurrentStatusFetches(t *testing.T) {
	const nServicos = 5 // o numero exato medido na VM que causou o OOM
	var mu sync.Mutex
	inflight, pico := 0, 0
	entered := make(chan struct{}, nServicos)
	release := make(chan struct{}, nServicos)

	v := diagView()
	v.Services = nil
	for i := 0; i < nServicos; i++ {
		v.Services = append(v.Services, portalview.Service{Name: fmt.Sprintf("s%d", i), Auth: "none"})
	}
	p := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(p, v); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(Options{
		ViewPath: p,
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
		// HomelabdSocket fica de fora de proposito: o Transport de
		// s.homelabd e trocado logo abaixo, e nenhuma discagem de verdade
		// chega a acontecer.
	})
	if err != nil {
		t.Fatal(err)
	}
	s.homelabd = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		inflight++
		if inflight > pico {
			pico = inflight
		}
		mu.Unlock()
		entered <- struct{}{}
		<-release
		mu.Lock()
		inflight--
		mu.Unlock()
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"name":"x","state":"running","health":"ok"}`)),
		}, nil
	})}

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.fetchStatuses(context.Background(), v.Services)
	}()

	// Fase 1: espera o teto inteiro de chamadas entrar no fake ao mesmo
	// tempo, sem soltar nenhuma ainda. Bloqueante, mas nunca trava: o teto
	// real de qualquer implementacao (certa ou quebrada) so pode ser >= o
	// pretendido, nunca menor por acidente de um bug de excesso de
	// concorrencia (a classe que este teste existe para pegar). Nesse
	// ponto o semaforo dentro de fetchStatuses esta estruturalmente CHEIO:
	// um canal Go com buffer N nunca aceita o (N+1)-esimo envio sem um
	// recebimento antes - garantia da linguagem, nao coincidencia de
	// tempo.
	for i := 0; i < maxConcurrentStatusFetches; i++ {
		<-entered
	}
	mu.Lock()
	picoNoTeto := pico
	mu.Unlock()
	if picoNoTeto != maxConcurrentStatusFetches {
		t.Fatalf("pico ao atingir o teto = %d, queria exatamente %d (maxConcurrentStatusFetches): o semaforo nao esta permitindo paralelismo ate o teto", picoNoTeto, maxConcurrentStatusFetches)
	}

	// Fase 2: as outras (nServicos - maxConcurrentStatusFetches) goroutines
	// ja foram criadas la em cima por fetchStatuses (ela dispara todas de
	// uma vez, no mesmo loop, exatamente como faz em producao) - so ainda
	// nao tiveram a vez do scheduler. Da a elas uma chance exaustiva, sem
	// relogio de parede nenhum (runtime.Gosched, nao time.Sleep), de
	// provar que conseguiriam entrar no fake apesar do semaforo cheio.
	// Numa implementacao correta isso e estruturalmente impossivel (ver o
	// paragrafo acima) e o loop so termina suas iteracoes sem achar nada;
	// numa implementacao quebrada as goroutines extras nao tem nenhum
	// obstaculo entre existir e chamar o fake, entao ceder o processador
	// centenas de milhares de vezes e mais que suficiente para uma delas
	// rodar e ser flagrada - confirmado empiricamente rodando este teste
	// repetidas vezes contra mutacoes de verdade (ver task-12-report.md).
	violou := false
	for i := 0; i < 200_000; i++ {
		select {
		case <-entered:
			violou = true
		default:
		}
		runtime.Gosched()
	}
	if violou {
		t.Fatalf("uma chamada extra entrou antes de qualquer vaga ser liberada: o semaforo de fetchStatuses nao esta segurando as chamadas alem do teto de %d", maxConcurrentStatusFetches)
	}
	mu.Lock()
	picoAposEsperar := pico
	mu.Unlock()
	if picoAposEsperar != picoNoTeto {
		t.Fatalf("pico mudou de %d para %d so de dar chance ao scheduler, sem liberar nada: o semaforo nao esta segurando as chamadas alem do teto", picoNoTeto, picoAposEsperar)
	}

	// Fase 3: libera todo mundo de uma vez; 'release' tem espaco de sobra
	// para as nServicos chamadas, entao os envios nunca travam.
	for i := 0; i < nServicos; i++ {
		release <- struct{}{}
	}
	<-done

	mu.Lock()
	picoFinal := pico
	mu.Unlock()
	if picoFinal > maxConcurrentStatusFetches {
		t.Errorf("pico de chamadas simultaneas contra s.homelabd = %d, nunca podia passar de %d (maxConcurrentStatusFetches): e exatamente essa concorrencia sem limite que derrubou o homelabd por OOM na VM", picoFinal, maxConcurrentStatusFetches)
	}
}

// TestFetchStatusDistinguishesATimeoutFromADialFailure exercita fetchStatus
// direto (nao a pagina inteira), com um contexto que ja nasce expirado -
// determinismo total, sem sleep nenhum e sem depender de quao rapido o
// socket de mentira responde de verdade. O homelabd de mentira aqui embaixo
// responde normalmente (nao ha falha de discagem nenhuma); o unico jeito do
// erro vir e o contexto ja estar vencido antes mesmo da chamada comecar.
// Confere que esse erro NAO e classificado como errHomelabdUnreachable: um
// deadline estourado e uma categoria diferente de uma falha de discagem de
// verdade (ver o comentario de fetchStatus em diag.go), e so a segunda pode
// acender o aviso de indisponibilidade da pagina inteira via fetchStatuses.
func TestFetchStatusDistinguishesATimeoutFromADialFailure(t *testing.T) {
	backend := http.NewServeMux()
	backend.HandleFunc("GET /services/{name}/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"name":"zot","state":"running","health":"ok"}`)
	})
	socket := fakeHomelabd(t, backend)

	p := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(p, diagView()); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(Options{
		ViewPath:       p,
		Sessions:       session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:        NewLimiter(100, time.Minute),
		HomelabdSocket: socket,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, statusErr := s.fetchStatus(ctx, "zot")
	if statusErr == nil {
		t.Fatal("esperava erro com um contexto ja expirado, nao consegui nem provocar a condicao que o teste existe para conferir")
	}
	if errors.Is(statusErr, errHomelabdUnreachable) {
		t.Error("um deadline estourado foi classificado como falha de discagem: as duas categorias tem de ficar separadas, uma so afeta este servico, a outra afeta a pagina inteira")
	}
}

// TestLogStreamEndsCleanlyWhenTheWriteDeadlineIsAlreadyPast e a versao
// deterministica do achado da Rodada 3: em vez de esperar um cliente parar
// de ler de verdade (o que levaria segundos, sem nenhum sleep disponivel
// para isso), s.logWriteDeadline e injetado com uma duracao negativa - um
// deadline que ja nasce no passado. A escrita seguinte falha na hora, sem
// precisar esperar nada, e o handler tem de RETORNAR (a conexao termina, com
// sucesso parcial ou com erro, tanto faz) em vez de ficar preso escrevendo
// para um cliente que nunca mais vai ler.
//
// httptest.ResponseRecorder (usado no resto deste arquivo via get()) nao
// serve para este teste: ele nao implementa a interface opcional de
// deadline que http.ResponseController precisa - SetWriteDeadline nele
// sempre devolve http.ErrNotSupported, que o handler tolera de proposito
// (ver o comentario em diag.go), entao o deadline nunca teria efeito
// nenhum de verdade contra um ResponseRecorder. Por isso este teste sobe um
// httptest.NewServer de verdade, com uma conexao TCP de verdade por baixo,
// em vez de bater direto num http.Handler com o get() de sempre.
func TestLogStreamEndsCleanlyWhenTheWriteDeadlineIsAlreadyPast(t *testing.T) {
	backend := http.NewServeMux()
	backend.HandleFunc("GET /services/{name}/logs", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "linha um\n")
		w.(http.Flusher).Flush()
		// Sem o deadline do portal entrando em acao, este handler de
		// mentira fica "vivo" para sempre - e exatamente o `docker logs
		// -f` que o achado original descreve preso atras de um cliente
		// que parou de ler sem fechar a conexao.
		<-r.Context().Done()
	})
	socket := fakeHomelabd(t, backend)

	p := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(p, diagView()); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(Options{
		ViewPath:       p,
		Sessions:       session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:        NewLimiter(100, time.Minute),
		HomelabdSocket: socket,
	})
	if err != nil {
		t.Fatal(err)
	}
	// O seam pedido pela rodada: um deadline que ja nasce vencido. Producao
	// nunca faz isso - newServer sempre usa defaultLogWriteDeadline (30s);
	// so um teste, escrevendo direto no campo nao exportado (mesmo
	// pacote), consegue injetar isto sem ramificacao nenhuma no caminho de
	// producao.
	s.logWriteDeadline = -1 * time.Second

	ts := httptest.NewServer(s.routes())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/diag/logs/zot", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(sessionCookie(t, "samuel", 1))

	// A asercao central nao e so "isto retorna dentro do ctx de 10s" - um
	// handler que travasse ate o ctx estourar tambem passaria nisso, e
	// esconderia exatamente a regressao que este teste existe para pegar.
	// A asercao de verdade e sobre QUANTO TEMPO levou: sob o comportamento
	// correto, com o deadline ja no passado desde antes da primeira
	// escrita, isto termina quase na hora (microssegundos a poucos
	// milissegundos) - nao perto dos 10s do ctx. limiteFolgado da uma
	// folga generosa (uma maquina lenta ou sob carga de mutacao ainda deve
	// terminar bem antes disso) sem se aproximar o bastante do ctx de 10s
	// para os dois ficarem indistinguiveis.
	const limiteFolgado = 5 * time.Second
	inicio := time.Now()
	resp, err := ts.Client().Do(req)
	if err != nil {
		// Conexao encerrada antes mesmo do cabecalho sair inteiro (o
		// deadline ja vencido pode derrubar a escrita ANTES do servidor
		// esvaziar o buffer que carrega o 200 junto com o primeiro pedaco -
		// Go agrupa os dois na mesma escrita na maioria das vezes): ainda
		// prova que o handler nao travou, contanto que tenha sido rapido.
		if decorrido := time.Since(inicio); decorrido > limiteFolgado {
			t.Fatalf("a conexao so terminou depois de %s: parece que travou ate o ctx do teste estourar, nao que o deadline agiu", decorrido)
		}
		return
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	if decorrido := time.Since(inicio); decorrido > limiteFolgado {
		t.Fatalf("a leitura completa so terminou depois de %s: parece que travou ate o ctx do teste estourar, nao que o deadline agiu", decorrido)
	}
}

// erroDeSetWriteDeadline e o erro sentinela que fakeDeadlineWriter devolve
// de SetWriteDeadline - deliberadamente NAO http.ErrNotSupported, para
// testar o outro lado da tolerancia que logs implementa: um erro GENUINO
// (a conexao esta num estado que o handler nao entende mais) tem de
// interromper a stream ANTES da escrita, nao ser silenciosamente ignorado
// do mesmo jeito que ErrNotSupported e.
var erroDeSetWriteDeadline = errors.New("falha de mentira no SetWriteDeadline")

// fakeDeadlineWriter embrulha httptest.ResponseRecorder e implementa
// SetWriteDeadline devolvendo sempre erroDeSetWriteDeadline.
// httptest.ResponseRecorder puro nao implementa esse metodo - por isso
// http.ResponseController devolve http.ErrNotSupported contra ele, o
// caminho que TestLogStreamEscapesHostileLogLines e companhia ja exercitam
// o tempo todo. Este tipo existe so para alcancar o caminho irmao: um erro
// que NAO e "deadline nao suportado".
type fakeDeadlineWriter struct {
	*httptest.ResponseRecorder
}

func (f *fakeDeadlineWriter) SetWriteDeadline(time.Time) error {
	return erroDeSetWriteDeadline
}

// TestLogStreamEndsWhenSetWriteDeadlineFailsForARealReason fecha a lacuna
// que a varredura de mutacao da Rodada 3 encontrou: neutralizar a checagem
// de erro de SetWriteDeadline (err != nil && !errors.Is(err,
// http.ErrNotSupported)) nao quebrava nenhum teste existente, porque nenhum
// deles jamais produzia um erro de SetWriteDeadline que NAO fosse
// ErrNotSupported. Aqui, sim: fakeDeadlineWriter sempre devolve um erro
// genuino, e a asercao confere que a escrita NUNCA chega a acontecer - o
// corpo tem de ficar vazio, provando que o handler retornou antes da
// escrita, nao que ele so ignorou o erro e escreveu de qualquer jeito.
func TestLogStreamEndsWhenSetWriteDeadlineFailsForARealReason(t *testing.T) {
	backend := http.NewServeMux()
	backend.HandleFunc("GET /services/{name}/logs", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "nao deveria chegar ao cliente\n")
		w.(http.Flusher).Flush()
	})
	socket := fakeHomelabd(t, backend)
	h := diagServer(t, diagView(), socket)

	rec := &fakeDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	r := httptest.NewRequest(http.MethodGet, "/diag/logs/zot", nil)
	r.AddCookie(sessionCookie(t, "samuel", 1))
	h.ServeHTTP(rec, r)

	if rec.Body.Len() != 0 {
		t.Errorf("corpo = %q, queria vazio: um erro genuino de SetWriteDeadline tem de abortar antes da escrita, nao ser ignorado", rec.Body.String())
	}
}

// TestNewServerWiresTheDefaultLogWriteDeadline confere que newServer de
// fato liga logWriteDeadline a defaultLogWriteDeadline. Nenhum outro teste
// deste arquivo prova isso: os testes de streaming contra
// httptest.ResponseRecorder toleram qualquer duracao (SetWriteDeadline
// sempre devolve ErrNotSupported ali, entao o valor exato nunca importa
// para eles), e TestLogStreamEndsCleanlyWhenTheWriteDeadlineIsAlreadyPast
// sobrescreve o campo direto, contornando esta linha por completo.
func TestNewServerWiresTheDefaultLogWriteDeadline(t *testing.T) {
	s := testServer(t, nil)
	if s.logWriteDeadline != defaultLogWriteDeadline {
		t.Errorf("logWriteDeadline = %v, quer %v (defaultLogWriteDeadline)", s.logWriteDeadline, defaultLogWriteDeadline)
	}
}

// TestDefaultLogWriteDeadlineIsPositive prende o valor da propria constante,
// independente de qualquer coisa derivada dela. TestNewServerWiresTheDefaultLogWriteDeadline
// nao pega isto: ele compara s.logWriteDeadline contra defaultLogWriteDeadline,
// entao se a constante mudasse para 0 os dois lados da comparacao andariam
// juntos e o teste continuaria passando.
//
// Zero e o valor perigoso aqui, nao o inofensivo: ele parece "sem timeout"
// (leitura ingenua do zero value de time.Duration), mas se comporta como
// "ja vencido" - time.Now().Add(0) e um deadline que ja chegou. Com
// defaultLogWriteDeadline = 0, TODA escrita de log falharia na hora, para
// todo mundo, em silencio: nenhum teste de streaming deste arquivo pegaria
// isso, porque todos eles usam httptest.ResponseRecorder, que nunca reforca
// deadline nenhum (SetWriteDeadline sempre devolve ErrNotSupported ali,
// tolerado de proposito - ver o comentario em diag.go), entao o valor exato
// da constante nunca chega a ser testado contra uma conexao de verdade a
// nao ser aqui.
func TestDefaultLogWriteDeadlineIsPositive(t *testing.T) {
	if defaultLogWriteDeadline <= 0 {
		t.Fatalf("defaultLogWriteDeadline = %v, quer um valor positivo: zero ou negativo derruba toda escrita na hora, para todo mundo, em silencio - nao e a mesma coisa que timeout desligado", defaultLogWriteDeadline)
	}
	// Um piso defensavel, nao so "maior que zero": um valor positivo mas
	// minusculo (1ns, 1ms) tambem derruba escritas legitimas quase toda
	// vez, so que de um jeito mais dificil de perceber em teste do que
	// zero. A escala pretendida e "dezenas de segundos" (ver o comentario
	// de defaultLogWriteDeadline); alguns segundos de folga abaixo disso
	// ainda e generoso o bastante para nunca falhar por engano contra um
	// cliente que esta de fato lendo.
	const piso = 5 * time.Second
	if defaultLogWriteDeadline < piso {
		t.Errorf("defaultLogWriteDeadline = %v, quer pelo menos %v: um valor positivo mas minusculo ainda deixa escritas legitimas vulneraveis a uma rede so um pouco mais lenta que o normal", defaultLogWriteDeadline, piso)
	}
}
