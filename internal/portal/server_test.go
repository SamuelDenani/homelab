package portal

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"homelab/internal/portalview"
	"homelab/internal/session"
)

const senha = "hunter2"
const chaveDeTeste = "chave-de-teste-com-tamanho-suficiente"

func viewFile(t *testing.T) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(senha), 10)
	if err != nil {
		t.Fatal(err)
	}
	v := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"admin": {Superuser: true}, "casa": {}},
		Users: map[string]portalview.User{
			"samuel": {PasswordHash: string(hash), Roles: []string{"admin"}, SessionEpoch: 1},
			"fulano": {PasswordHash: string(hash), Roles: []string{"casa"}, SessionEpoch: 1},
		},
		Services: []portalview.Service{
			{Name: "zot", Title: "Registry", Auth: "session", Roles: []string{"casa"}},
			{Name: "midias", Title: "Midias", Auth: "session", Roles: []string{"midia"}},
			{Name: "portal", Title: "Portal", Reserved: true},
		},
	}
	p := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(p, v); err != nil {
		t.Fatal(err)
	}
	return p
}

func srv(t *testing.T) http.Handler {
	t.Helper()
	h, err := NewServer(Options{
		ViewPath: viewFile(t),
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// testServer da acesso ao *Server por baixo do http.Handler, para os testes
// que precisam olhar campos internos (pages, decoyHash) em vez de so bater
// requisicoes na fachada HTTP.
func testServer(t *testing.T, limiter *Limiter) *Server {
	t.Helper()
	if limiter == nil {
		limiter = NewLimiter(100, time.Minute)
	}
	s, err := newServer(Options{
		ViewPath: viewFile(t),
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  limiter,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func post(t *testing.T, h http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = "192.168.1.20:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestLoginPageRenders(t *testing.T) {
	rec := httptest.NewRecorder()
	srv(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "<form") {
		t.Error("a pagina de login nao tem formulario")
	}
}

func TestLoginWithGoodCredentialsSetsTheCookie(t *testing.T) {
	rec := post(t, srv(t), "/login", url.Values{"user": {"samuel"}, "password": {senha}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("codigo = %d, quer 303", rec.Code)
	}
	var c *http.Cookie
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == CookieName {
			c = ck
		}
	}
	if c == nil {
		t.Fatal("cookie de sessao nao foi setado")
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie sem as protecoes: HttpOnly=%v Secure=%v SameSite=%v", c.HttpOnly, c.Secure, c.SameSite)
	}
	// net/http remove o ponto inicial do atributo Domain ao escrever o
	// cabecalho Set-Cookie (RFC 6265 secao 5.2.3: o ponto e ignorado na
	// comparacao, entao ele nao precisa ser enviado) — o codigo de producao
	// continua montando o cookie com ".denanis.lan", mas o que chega na rede
	// (e o que Cookies() decodifica de volta aqui) e sempre sem o ponto. Os
	// subdominios continuam cobertos de qualquer jeito: "Domain=denanis.lan"
	// ja cobre denanis.lan e todo *.denanis.lan pela propria RFC.
	if c.Domain != "denanis.lan" {
		t.Errorf("Domain = %q, quer denanis.lan: sem isso nao ha SSO entre subdominios", c.Domain)
	}
}

func TestLoginWithWrongPasswordDoesNotSetACookie(t *testing.T) {
	rec := post(t, srv(t), "/login", url.Values{"user": {"samuel"}, "password": {"errada"}})
	if rec.Code == http.StatusSeeOther {
		t.Fatal("senha errada nao pode redirecionar como sucesso")
	}
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == CookieName && ck.Value != "" {
			t.Fatal("senha errada setou cookie de sessao")
		}
	}
}

func TestLoginWithUnknownUserLooksTheSameAsAWrongPassword(t *testing.T) {
	// Mensagens diferentes entregariam quais usuarios existem.
	a := post(t, srv(t), "/login", url.Values{"user": {"samuel"}, "password": {"errada"}})
	b := post(t, srv(t), "/login", url.Values{"user": {"fantasma"}, "password": {"errada"}})
	if a.Code != b.Code {
		t.Errorf("codigos diferentes: %d vs %d", a.Code, b.Code)
	}
	if a.Body.String() != b.Body.String() {
		t.Error("corpos diferentes: a resposta revela se o usuario existe")
	}
}

// TestUnknownUserCannotLoginEvenIfThePasswordMatchesTheDecoyHash cobre a
// outra metade da guarda "!ok || err != nil": a defesa de timing do D1 faz o
// usuario desconhecido comparar contra um bcrypt de verdade, gerado a partir
// de decoyPassword. Isso levanta uma pergunta separada da de tempo: se
// alguem mandar exatamente essa senha, o login nao pode ter sucesso so
// porque bcrypt bateu — o usuario continua nao existindo, e a checagem de
// existencia (!ok) tem que valer por si so, independente do resultado do
// bcrypt.
func TestUnknownUserCannotLoginEvenIfThePasswordMatchesTheDecoyHash(t *testing.T) {
	rec := post(t, srv(t), "/login", url.Values{"user": {"fantasma"}, "password": {decoyPassword}})
	if rec.Code == http.StatusSeeOther {
		t.Fatal("login com um usuario que nao existe teve sucesso so porque a senha bateu com o hash de decoy")
	}
}

// TestDecoyHashIsARealBcryptHash fecha o D1: um hash de decoy que nao e um
// bcrypt de verdade (por exemplo um literal de 65 caracteres, quando bcrypt
// tem exatamente 60) faz CompareHashAndPassword rejeitar por FORMATO,
// devolvendo na hora, sem fazer o trabalho caro do algoritmo. Isso reabre
// exatamente o canal de tempo que a defesa promete fechar: usuario que
// existe custa um bcrypt inteiro, usuario que nao existe custa zero, e da
// para descobrir quais contas sao reais so medindo o relogio. Um teste que
// so confere "login falha para usuario desconhecido" passaria com o decoy
// quebrado — por isso este teste ataca o hash diretamente.
func TestDecoyHashIsARealBcryptHash(t *testing.T) {
	s := testServer(t, nil)
	err := bcrypt.CompareHashAndPassword(s.decoyHash, []byte("qualquer-senha"))
	if err == nil {
		t.Fatal("decoyHash aceitou uma senha qualquer, nao pode ser um hash de verdade")
	}
	if err == bcrypt.ErrHashTooShort {
		t.Fatal("decoyHash rejeitado por tamanho — nao e um bcrypt valido, e um literal mal formado")
	}
	if _, ok := err.(bcrypt.InvalidHashPrefixError); ok {
		t.Fatalf("decoyHash rejeitado por prefixo invalido: %v — nao e um bcrypt valido", err)
	}
	if err != bcrypt.ErrMismatchedHashAndPassword {
		t.Fatalf("erro = %v (%T), quer bcrypt.ErrMismatchedHashAndPassword — qualquer outro erro indica que CompareHashAndPassword rejeitou por formato, sem fazer o trabalho do algoritmo", err, err)
	}
}

// TestDecoyHashUsesTheSameCostAsRealHashes fecha a outra metade do D1: a
// defesa de tempo so funciona se o hash de decoy custar o MESMO bcrypt que
// um hash de usuario real. Um decoy valido mas mais barato ainda seria mais
// rapido de rejeitar do que comparar contra um usuario de verdade,
// reabrindo uma versao mais fraca do mesmo canal de tempo.
func TestDecoyHashUsesTheSameCostAsRealHashes(t *testing.T) {
	s := testServer(t, nil)
	custo, err := bcrypt.Cost(s.decoyHash)
	if err != nil {
		t.Fatal(err)
	}
	if custo != bcrypt.DefaultCost {
		t.Errorf("custo do decoy = %d, quer %d (bcrypt.DefaultCost — o mesmo custo dos hashes reais)", custo, bcrypt.DefaultCost)
	}
}

// TestLoginRedirectGuardsAgainstOpenRedirect fecha o D2: o guard original
// (dest[0] != '/') deixa passar "//evil.example.com", uma URL
// protocolo-relativa que comeca com '/' mas que o navegador resolve como
// absoluta, para outro host. "/\evil.example.com" e a mesma armadilha: alguns
// navegadores normalizam a barra invertida como se fosse uma barra normal.
func TestLoginRedirectGuardsAgainstOpenRedirect(t *testing.T) {
	casos := []struct {
		nome, dest, quer string
	}{
		{"protocolo-relativo", "//evil.example.com", "/"},
		{"barra-invertida", "/\\evil.example.com", "/"},
		{"url-absoluta", "https://evil.example.com", "/"},
		{"vazia", "", "/"},
		{"caminho-legitimo", "/diag", "/diag"},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			h := srv(t)
			path := "/login?redirect=" + url.QueryEscape(c.dest)
			rec := post(t, h, path, url.Values{"user": {"samuel"}, "password": {senha}})
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("codigo = %d, quer 303 (login com senha certa)", rec.Code)
			}
			loc := rec.Result().Header.Get("Location")
			if loc != c.quer {
				t.Errorf("Location = %q, quer %q", loc, c.quer)
			}
		})
	}
}

func TestLoginIsRateLimited(t *testing.T) {
	h, err := NewServer(Options{
		ViewPath: viewFile(t),
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(2, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {"errada"}})
	post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {"errada"}})
	rec := post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {senha}})
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("codigo = %d, quer 429 mesmo com a senha certa", rec.Code)
	}
}

// TestLoginRateLimitIsKeyedByForwardedForNotProxyAddress fecha o D5: atras do
// Caddy, r.RemoteAddr e sempre o endereco do CONTAINER do proxy, o mesmo para
// todo mundo. Se o limiter usasse RemoteAddr como chave, dois clientes
// diferentes por tras do mesmo Caddy dividiriam a mesma cota — um atacante
// trancaria todo mundo de uma vez so.
func TestLoginRateLimitIsKeyedByForwardedForNotProxyAddress(t *testing.T) {
	h, err := NewServer(Options{
		ViewPath: viewFile(t),
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(1, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	tentativa := func(xff string) *httptest.ResponseRecorder {
		form := url.Values{"user": {"samuel"}, "password": {"errada"}}
		r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = "10.10.10.10:9999" // sempre o mesmo endereco do proxy
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	a := tentativa("203.0.113.1")
	b := tentativa("203.0.113.2")
	if a.Code == http.StatusTooManyRequests {
		t.Fatalf("primeiro cliente (203.0.113.1) ja veio bloqueado: %d", a.Code)
	}
	if b.Code == http.StatusTooManyRequests {
		t.Errorf("segundo cliente (203.0.113.2) foi bloqueado pela cota do primeiro — RemoteAddr do proxy nao pode virar a chave do limiter: codigo = %d", b.Code)
	}
}

// TestClientIPUsesTheLastForwardedForEntry testa clientIP isolado: um so
// valor no cabecalho, um cabecalho com prefixo forjado pelo cliente (as
// entradas antes da ultima sao suspeitas, a ultima e sempre a observacao do
// proprio proxy), e a ausencia total do cabecalho caindo no RemoteAddr.
func TestClientIPUsesTheLastForwardedForEntry(t *testing.T) {
	casos := []struct {
		nome, xff, remoteAddr, quer string
	}{
		{"um-valor-so", "203.0.113.9", "10.0.0.5:12345", "203.0.113.9"},
		{"prefixo-forjado-pelo-cliente", "6.6.6.6, 203.0.113.9", "10.0.0.5:12345", "203.0.113.9"},
		{"sem-cabecalho-cai-no-remoteaddr", "", "203.0.113.9:54321", "203.0.113.9"},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/login", nil)
			r.RemoteAddr = c.remoteAddr
			if c.xff != "" {
				r.Header.Set("X-Forwarded-For", c.xff)
			}
			got := clientIP(r)
			if got != c.quer {
				t.Errorf("clientIP = %q, quer %q", got, c.quer)
			}
		})
	}
}

func TestLogoutClearsTheCookie(t *testing.T) {
	rec := post(t, srv(t), "/logout", nil)
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == CookieName {
			if ck.MaxAge >= 0 && ck.Value != "" {
				t.Error("logout nao expirou o cookie")
			}
			return
		}
	}
	t.Error("logout nao mexeu no cookie")
}

// TestLogoutClearsTheCookieEvenWhenTheViewIsGone fecha o D4: quando a view
// fica indisponivel, "Domain: \".\" + domain" vira so "." — um atributo
// Domain de um caractere so, que nao e um dominio valido. O teste comeca com
// uma view valida, apaga o arquivo (simulando a view sumir por baixo do
// portal) e confere que o logout ainda produz um cookie bem formado o
// suficiente para o navegador de fato limpar.
func TestLogoutClearsTheCookieEvenWhenTheViewIsGone(t *testing.T) {
	path := viewFile(t)
	h, err := NewServer(Options{
		ViewPath: path,
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	rec := post(t, h, "/logout", nil)
	var c *http.Cookie
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == CookieName {
			c = ck
		}
	}
	if c == nil {
		t.Fatal("logout nao mexeu no cookie quando a view sumiu")
	}
	if c.Domain == "." {
		t.Errorf("Domain = %q — um dominio de um ponto so e invalido, o navegador pode nao limpar o cookie", c.Domain)
	}
	if c.MaxAge >= 0 {
		t.Error("logout nao expirou o cookie quando a view sumiu")
	}
}

// TestCookieDomainIsWellFormedWhenDomainIsEmpty fecha o D4 numa camada mais
// baixa que TestLogoutClearsTheCookieEvenWhenTheViewIsGone: o net/http tem
// uma rede de seguranca propria na hora de ESCREVER o cabecalho Set-Cookie —
// um Domain invalido (como ".") e descartado ali, so com um aviso no log,
// nunca chega a sair pela rede. Isso mascara o sintoma de quem so olha o
// cookie depois de ida e volta pelo servidor de teste. Este teste olha o
// *http.Cookie que Server.cookie devolve diretamente, antes dessa rede de
// seguranca do net/http entrar em acao.
func TestCookieDomainIsWellFormedWhenDomainIsEmpty(t *testing.T) {
	s := testServer(t, nil)
	c := s.cookie("", "", -1)
	if c.Domain == "." {
		t.Errorf("Domain = %q, quer vazio (nunca um ponto sozinho) quando nao ha dominio conhecido", c.Domain)
	}
}

func TestServerRefusesToStartWithoutAView(t *testing.T) {
	// Falha fechada: sem view o portal nao sabe quem existe nem o que esta
	// roteado, e subir assim seria servir um login que nunca autentica.
	_, err := NewServer(Options{
		ViewPath: filepath.Join(t.TempDir(), "nao-existe.json"),
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(10, time.Minute),
	})
	if err == nil {
		t.Fatal("esperava recusa quando a view nao existe")
	}
}

// TestLoginFailsClosedWhenTheViewBecomesUnreadable garante que a falha
// fechada nao e so na largada: se a view some DEPOIS do servidor ja estar de
// pe, o login tem que responder que a configuracao esta indisponivel, nao
// degradar silenciosamente para uma view vazia (o que faria todo login
// parecer so "usuario ou senha invalidos", escondendo que a maquina esta
// numa configuracao quebrada).
func TestLoginFailsClosedWhenTheViewBecomesUnreadable(t *testing.T) {
	path := viewFile(t)
	h, err := NewServer(Options{
		ViewPath: path,
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	rec := post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {senha}})
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("codigo = %d, quer 503 quando a view fica ilegivel — nao pode degradar para uma view vazia", rec.Code)
	}
}

// TestViewReloadsWhenTheFileChanges garante que o cache nao e para sempre: a
// view pode ser trocada por baixo do portal (homelabd reescreve
// portal.json), e o servidor tem que perceber a mudanca de mtime e carregar
// a versao nova.
func TestViewReloadsWhenTheFileChanges(t *testing.T) {
	path := viewFile(t)
	h, err := NewServer(Options{
		ViewPath: path,
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {senha}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login antes da troca: codigo = %d, quer 303", rec.Code)
	}

	novo := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{},
		Users:  map[string]portalview.User{},
	}
	if err := portalview.Write(path, novo); err != nil {
		t.Fatal(err)
	}
	// Forca o mtime para adiante, para nao depender da resolucao de tempo do
	// sistema de arquivos (que em alguns casos e de 1 segundo inteiro).
	futuro := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, futuro, futuro); err != nil {
		t.Fatal(err)
	}

	rec2 := post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {senha}})
	if rec2.Code == http.StatusSeeOther {
		t.Error("login funcionou depois da troca da view, mas samuel nao existe mais nela — o portal ficou servindo o cache antigo")
	}
}

// TestPageTemplatesDoNotCollide fecha o D6: template.ParseFS num conjunto so
// faz a ultima definicao de {{define "body"}} vencer, entao login.html mais
// os arquivos futuros de catalogo e diagnostico (que tambem definem "body")
// se substituiriam silenciosamente. Este teste falha sob a colisao: exige um
// item no mapa por arquivo de template que nao seja layout.html, exige que
// layout.html nao seja ele mesmo uma pagina, e confere que renderizar
// login.html produz mesmo o formulario de login.
func TestPageTemplatesDoNotCollide(t *testing.T) {
	s := testServer(t, nil)

	entries, err := fs.ReadDir(templatesFS, "templates")
	if err != nil {
		t.Fatal(err)
	}
	querPaginas := 0
	for _, e := range entries {
		if e.Name() == "layout.html" {
			continue
		}
		querPaginas++
	}
	if querPaginas == 0 {
		t.Fatal("nenhum arquivo de pagina encontrado em templates/ alem de layout.html")
	}
	if len(s.pages) != querPaginas {
		t.Fatalf("len(s.pages) = %d, quer %d — um por arquivo de template que nao seja layout.html", len(s.pages), querPaginas)
	}
	if _, ok := s.pages["layout.html"]; ok {
		t.Error("layout.html nao pode aparecer como pagina, ele e a moldura de todas")
	}

	rec := httptest.NewRecorder()
	s.render(rec, http.StatusOK, "login.html", pageData{Title: "entrar"})
	if !strings.Contains(rec.Body.String(), "<form") {
		t.Error("renderizar login.html nao produziu o formulario de login")
	}
}

// TestRenderPanicsForAnUnknownPage garante que pedir uma pagina que nao
// existe falha alto, nao produz uma resposta em branco que passaria
// despercebida em producao. A mensagem recuperada tem que vir da checagem
// explicita ("pagina desconhecida"), nao de um acidente qualquer: um mapa
// que devolve o *template.Template zero (nil) sem essa checagem tambem
// entra em panico ao ser executado — so que com o panico generico do Go de
// ponteiro nulo, sem dizer qual pagina faltou. So exigir "entrou em panico"
// nao distingue os dois casos, entao a asercao confere o texto.
func TestRenderPanicsForAnUnknownPage(t *testing.T) {
	s := testServer(t, nil)
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("render deveria ter entrado em panico para uma pagina desconhecida, nao renderizado em silencio")
		}
		msg, ok := r.(string)
		if !ok || !strings.Contains(msg, "desconhecida") {
			t.Errorf("panico = %v, quer uma mensagem com \"desconhecida\" dizendo qual pagina faltou — nao um panico generico de ponteiro nulo", r)
		}
	}()
	rec := httptest.NewRecorder()
	s.render(rec, http.StatusOK, "pagina-que-nao-existe.html", nil)
}
