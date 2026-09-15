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

// testServerWithTrustedProxies e testServer, mas com TrustedProxies
// configurado — para os testes do Achado D, que precisam de um endereco de
// verdade confiavel para exercitar a leitura de X-Forwarded-For.
func testServerWithTrustedProxies(t *testing.T, cidrs []string) *Server {
	t.Helper()
	s, err := newServer(Options{
		ViewPath:       viewFile(t),
		Sessions:       session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:        NewLimiter(100, time.Minute),
		TrustedProxies: cidrs,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// srvComPainel e como srv, mas com um servico extra de auth: none ("painel")
// na view — para os testes de verify.go que precisam de um servico sem
// exigencia de sessao.
func srvComPainel(t *testing.T) http.Handler {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(senha), 10)
	if err != nil {
		t.Fatal(err)
	}
	v := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"casa": {}},
		Users:  map[string]portalview.User{"fulano": {PasswordHash: string(hash), Roles: []string{"casa"}, SessionEpoch: 1}},
		Services: []portalview.Service{
			{Name: "painel", Title: "Painel", Auth: "none"},
		},
	}
	p := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(p, v); err != nil {
		t.Fatal(err)
	}
	h, err := NewServer(Options{
		ViewPath: p,
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// srvComTituloHostil e como srv, mas com um servico cujo Title carrega
// marcacao HTML — para o teste de escaping de catalog_test.go, que confere
// que um titulo hostil (vindo de uma label do compose.yml, que um operador
// escreve) sai como texto, nunca executa.
func srvComTituloHostil(t *testing.T) http.Handler {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(senha), 10)
	if err != nil {
		t.Fatal(err)
	}
	v := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"casa": {}},
		Users:  map[string]portalview.User{"fulano": {PasswordHash: string(hash), Roles: []string{"casa"}, SessionEpoch: 1}},
		Services: []portalview.Service{
			{Name: "x", Title: "<script>alert(1)</script>", Auth: "session", Roles: []string{"casa"}},
		},
	}
	p := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(p, v); err != nil {
		t.Fatal(err)
	}
	h, err := NewServer(Options{
		ViewPath: p,
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// srvComUsuarioDeDuasRoles e como srv, mas com um usuario que tem duas
// roles — para o teste que confere o texto "roles:" que o catalogo
// renderiza. Um usuario de role unica (fulano, samuel, ambos na fixture de
// srv) nao pega uma troca de separador: strings.Join com "," ou com ", "
// produz a mesma string de uma letra so quando ha um elemento so.
func srvComUsuarioDeDuasRoles(t *testing.T) http.Handler {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(senha), 10)
	if err != nil {
		t.Fatal(err)
	}
	v := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"casa": {}, "midia": {}},
		Users:  map[string]portalview.User{"multi": {PasswordHash: string(hash), Roles: []string{"casa", "midia"}, SessionEpoch: 1}},
	}
	p := filepath.Join(t.TempDir(), "portal.json")
	if err := portalview.Write(p, v); err != nil {
		t.Fatal(err)
	}
	h, err := NewServer(Options{
		ViewPath: p,
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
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

// TestLoginCookieMaxAgeMatchesTheSessionTTL fecha o Achado 5 da revisao
// final: MaxAge: 0 era um literal fixo, hardcoded -- valor que, no
// Set-Cookie que sai pela rede, significa "sem atributo Max-Age nenhum", ou
// seja, um cookie de sessao do NAVEGADOR: fechar a aba desloga o usuario,
// nao importa quanto reste do TTL de sete dias do token por baixo. Isso foi
// um descuido, nao uma decisao (ver o comentario em login.go): nada no
// resto do desenho argumenta por um cookie so-de-sessao. Este teste usa um
// TTL diferente do default (sessionTTL, definido em cmd/portal/main.go, que
// este pacote nem importa) de proposito, para nao passar por coincidencia
// caso o campo MaxAge algum dia fosse preenchido com um numero fixo
// qualquer em vez de derivado do TTL de verdade.
func TestLoginCookieMaxAgeMatchesTheSessionTTL(t *testing.T) {
	ttl := 3 * time.Hour
	h, err := NewServer(Options{
		ViewPath: viewFile(t),
		Sessions: session.NewManager([]byte(chaveDeTeste), ttl),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {senha}})
	var c *http.Cookie
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == CookieName {
			c = ck
		}
	}
	if c == nil {
		t.Fatal("cookie de sessao nao foi setado")
	}
	if quer := int(ttl.Seconds()); c.MaxAge != quer {
		t.Errorf("MaxAge = %d, quer %d (o TTL do gerenciador de sessao em segundos): sem isto o cookie vira um cookie de sessao do navegador e o TTL de sete dias fica decorativo", c.MaxAge, quer)
	}
}

// TestLoginResponsesCarryNoStoreAndNosniff fecha o Achado 6 da revisao
// final: a pagina de login carrega um formulario de senha em toda resposta
// (ou esta a uma submissao de ter carregado uma), e nao pode ser guardada
// por um cache compartilhado nem sofrer sniffing de tipo de conteudo pelo
// navegador. GET /login e POST /login com senha errada passam os dois por
// renderLogin (login.go), o unico choke point das respostas desta pagina --
// por isso um caso de cada basta para provar que o choke point aplica os
// dois headers, em vez de precisar cobrir toda combinacao de codigo de
// resposta.
func TestLoginResponsesCarryNoStoreAndNosniff(t *testing.T) {
	checa := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, quer no-store", got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, quer nosniff", got)
		}
	}
	t.Run("get", func(t *testing.T) {
		rec := httptest.NewRecorder()
		srv(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
		checa(t, rec)
	})
	t.Run("post-senha-errada", func(t *testing.T) {
		checa(t, post(t, srv(t), "/login", url.Values{"user": {"samuel"}, "password": {"errada"}}))
	})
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

// TestDecoyHashUsesTheSameCostAsRealHashes fecha a outra metade do D1 (e o
// Achado E da rodada de correcao 1): a defesa de tempo so funciona se o hash
// de decoy custar o MESMO bcrypt que um hash de usuario real. O custo
// esperado vem de um hash de verdade tirado da propria fixture (viewFile),
// via bcrypt.Cost — nao de bcrypt.DefaultCost citado direto. Se o custo dos
// hashes reais mudar um dia (por exemplo para 12), este teste continua
// comparando contra o que esta realmente em uso, em vez de ficar verde por
// acidente enquanto o canal de tempo do D1 reabre em silencio.
func TestDecoyHashUsesTheSameCostAsRealHashes(t *testing.T) {
	s := testServer(t, nil)
	v := s.view()
	if v == nil {
		t.Fatal("view indisponivel, teste nao tem um hash real para comparar")
	}
	hashReal := []byte(v.Users["samuel"].PasswordHash)
	custoReal, err := bcrypt.Cost(hashReal)
	if err != nil {
		t.Fatal(err)
	}
	custoDecoy, err := bcrypt.Cost(s.decoyHash)
	if err != nil {
		t.Fatal(err)
	}
	if custoDecoy != custoReal {
		t.Errorf("custo do decoy = %d, custo real (da fixture) = %d — tem que ser igual", custoDecoy, custoReal)
	}
}

// TestSafeRedirect fecha o D2 e os Achados C, H, I e J chamando safeRedirect
// direto, sem servidor HTTP nem bcrypt — a versao anterior desta tabela
// vivia dentro de TestLoginRedirectGuardsAgainstOpenRedirect, e cada um dos
// 12 casos pagava um login de verdade so para chegar na mesma logica pura.
//
// D2: o guard original (dest[0] != '/') deixa passar "//evil.example.com",
// uma URL protocolo-relativa que comeca com '/' mas que o navegador resolve
// como absoluta, para outro host; "/\evil.example.com" e a mesma armadilha,
// via normalizacao de barra invertida por alguns navegadores.
//
// Achado C: uma URL absoluta LEGITIMA — o mesmo dominio do portal, ou
// exatamente um subdominio dele — tem que ser aceita (o forward-auth de uma
// task futura manda exatamente isso), e sosias (host que so termina com o
// dominio, ou que usa o dominio como prefixo de outro) tem que ser
// rejeitados mesmo sendo https.
//
// Achado H: DNS nao diferencia maiusculas de minusculas, e o Host que chega
// aqui pode vir em qualquer caixa — um subdominio, o proprio dominio, ou o
// sufixo, cada um testado maiusculo em separado.
//
// Achado I: um rotulo vazio por causa de um ponto de abertura
// (".denanis.lan") nao pode contar como subdominio valido.
//
// Achado J: a metade H so cobria o HOST vindo maiusculo; o DOMINIO (o
// segundo argumento de safeRedirect, tirado de v.Domain) tambem pode chegar
// maiusculo — validHostname em internal/config/identity.go aceita A-Z em
// homelab.domain, entao "Denanis.LAN" e uma configuracao valida de verdade,
// nao um caso hipotetico. Sem dobrar esse lado, TODO redirect entre
// subdominios quebraria para quem tiver uma letra maiuscula no dominio do
// homelab.yml — exatamente o bug que H corrigiu do outro lado, reintroduzido
// por uma letra maiuscula num arquivo de config.
func TestSafeRedirect(t *testing.T) {
	casos := []struct {
		nome, dest, dominio, quer string
	}{
		{"protocolo-relativo", "//evil.example.com", "denanis.lan", "/"},
		{"barra-invertida", "/\\evil.example.com", "denanis.lan", "/"},
		{"url-absoluta", "https://evil.example.com", "denanis.lan", "/"},
		{"vazia", "", "denanis.lan", "/"},
		{"caminho-legitimo", "/diag", "denanis.lan", "/diag"},
		{"dominio-exato-https", "https://denanis.lan/painel", "denanis.lan", "https://denanis.lan/painel"},
		{"subdominio-direto-https", "https://zot.denanis.lan/algo", "denanis.lan", "https://zot.denanis.lan/algo"},
		{"subdominio-de-dois-niveis-rejeitado", "https://a.b.denanis.lan/x", "denanis.lan", "/"},
		{"sosia-sem-fronteira-de-ponto", "https://evildenanis.lan/x", "denanis.lan", "/"},
		{"sosia-como-prefixo-de-outro-dominio", "https://denanis.lan.evil.com/x", "denanis.lan", "/"},
		{"esquema-http-nao-https", "http://denanis.lan/x", "denanis.lan", "/"},
		{"userinfo-no-host", "https://usuario:senha@denanis.lan/x", "denanis.lan", "/"},
		{"subdominio-maiusculo", "https://ZOT.denanis.lan/x", "denanis.lan", "https://ZOT.denanis.lan/x"},
		{"dominio-maiusculo-no-final", "https://zot.DENANIS.LAN/x", "denanis.lan", "https://zot.DENANIS.LAN/x"},
		{"dominio-exato-maiusculo", "https://Denanis.lan/diag", "denanis.lan", "https://Denanis.lan/diag"},
		{"rotulo-vazio-com-ponto-de-abertura", "https://.denanis.lan/x", "denanis.lan", "/"},
		{"subdominio-com-dominio-de-config-maiusculo", "https://zot.denanis.lan/x", "Denanis.LAN", "https://zot.denanis.lan/x"},
		{"dominio-exato-com-dominio-de-config-maiusculo", "https://denanis.lan/painel", "Denanis.LAN", "https://denanis.lan/painel"},
		// Achado C (rodada de correcao 1 da T7): a consolidacao de
		// isPortalHost com serviceFromHost (verify.go) muda o tratamento de
		// ponto final em cada lado de forma assimetrica, e nenhuma direcao
		// tinha teste. u.Hostname() preserva o ponto final de um host como
		// "zot.denanis.lan." (confirmado com um programa descartavel) —
		// serviceFromHost agora tira esse ponto do HOST antes de comparar,
		// entao esse caso, que a isPortalHost antiga rejeitava (o
		// CutSuffix original nunca tirava o ponto de nenhum dos lados),
		// passa a ser aceito. Estritamente mais permissivo, nunca menos —
		// ainda exige a mesma fronteira de rotulo unico, so aceita mais uma
		// forma valida de escrever o mesmo host.
		{"host-com-ponto-final-agora-aceito", "https://zot.denanis.lan./x", "denanis.lan", "https://zot.denanis.lan./x"},
		// O oposto: serviceFromHost so tira o ponto final do HOST, nunca do
		// DOMINIO. Um dominio de configuracao com ponto final, combinado
		// com um host que tambem carrega o mesmo ponto final, batia na
		// isPortalHost antiga (comparacao de string literal, os dois pontos
		// se cancelavam) e agora nao bate mais (host chega sem ponto depois
		// do trim, dominio continua com ponto, os sufixos nao se alinham
		// mais). Mais estrito, nunca menos — nenhum host de verdade que
		// batia antes SEM depender de carregar o mesmo ponto final deixou
		// de bater.
		{"dominio-de-config-com-ponto-final-agora-rejeitado", "https://zot.denanis.lan./x", "denanis.lan.", "/"},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			got := safeRedirect(c.dest, c.dominio)
			if got != c.quer {
				t.Errorf("safeRedirect(%q, %q) = %q, quer %q", c.dest, c.dominio, got, c.quer)
			}
		})
	}
}

// TestLoginRedirectGuardsAgainstOpenRedirect confere, de ponta a ponta, que
// loginSubmit de fato usa safeRedirect com o dominio tirado da view e poe o
// resultado no cabecalho Location. TestSafeRedirect e a autoridade sobre o
// COMPORTAMENTO de safeRedirect (D2, C, H, I, J) — ela chama a funcao direto
// e nao precisa de bcrypt nem de servidor HTTP, entao e ali que um caso novo
// de validacao de redirect deve entrar. Este teste aqui so prova a FIACAO:
// que loginSubmit realmente chama safeRedirect com o argumento certo e
// realmente usa o resultado no Location.
//
// Achado K: os dois casos originais (`//evil.example.com` e `/diag`) caem
// os dois no ramo `dest[0] == '/'` de safeRedirect, que nunca le o
// argumento domain. Ou seja, nenhum teste de ponta a ponta exercitava o
// ramo de URL ABSOLUTA atraves de loginSubmit, e nada provava que o
// handler passa v.Domain (em vez de "" ou um literal errado) — alguem
// poderia ter hardcoded ou derrubado esse argumento no call site e a suite
// inteira continuaria verde. Por isso este teste tem que manter pelo menos
// um caso em CADA ramo da funcao (o de caminho relativo e o de URL
// absoluta entre subdominios), nunca so um deles — e continua sendo so
// isso: nao adicione as outras combinacoes de volta aqui, isso so
// reintroduziria o custo de bcrypt por caso que a divisao das duas tabelas
// existe para evitar, sem cobrir nada que TestSafeRedirect ja nao cubra.
func TestLoginRedirectGuardsAgainstOpenRedirect(t *testing.T) {
	casos := []struct {
		nome, dest, quer string
	}{
		{"protocolo-relativo-e-rejeitado", "//evil.example.com", "/"},
		{"caminho-legitimo-e-preservado", "/diag", "/diag"},
		{"url-absoluta-entre-subdominios-usa-o-dominio-da-view", "https://zot.denanis.lan/x", "https://zot.denanis.lan/x"},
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
// trancaria todo mundo de uma vez so. TrustedProxies precisa incluir o
// endereco do "Caddy" simulado (Achado D): sem isso o cabecalho seria
// ignorado e o teste nem exercitaria o caminho que o D5 corrigiu.
func TestLoginRateLimitIsKeyedByForwardedForNotProxyAddress(t *testing.T) {
	h, err := NewServer(Options{
		ViewPath:       viewFile(t),
		Sessions:       session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:        NewLimiter(1, time.Minute),
		TrustedProxies: []string{"10.10.10.10/32"},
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

// TestLastForwardedForEntryReturnsTheLastValue testa lastForwardedFor
// isolado da decisao de confianca: um so valor no cabecalho, um cabecalho
// com prefixo forjado pelo cliente (as entradas antes da ultima sao
// suspeitas, a ultima e sempre a observacao do proprio proxy), e a ausencia
// total do cabecalho.
func TestLastForwardedForEntryReturnsTheLastValue(t *testing.T) {
	casos := []struct {
		nome, xff, quer string
	}{
		{"um-valor-so", "203.0.113.9", "203.0.113.9"},
		{"prefixo-forjado-pelo-cliente", "6.6.6.6, 203.0.113.9", "203.0.113.9"},
		{"sem-cabecalho", "", ""},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/login", nil)
			if c.xff != "" {
				r.Header.Set("X-Forwarded-For", c.xff)
			}
			got := lastForwardedFor(r)
			if got != c.quer {
				t.Errorf("lastForwardedFor = %q, quer %q", got, c.quer)
			}
		})
	}
}

// TestClientIPIgnoresForwardedForFromAnUntrustedAddress fecha o Achado D: o
// portal fica num Compose network compartilhado, nao so atras do Caddy —
// qualquer outro container que alcance a porta direto pode mandar
// X-Forwarded-For. Um endereco fora de TrustedProxies nao pode ter o
// cabecalho honrado, custe o que custar: rotacionar o cabecalho daria
// tentativas de bcrypt ilimitadas, e fixar o endereco de uma vitima
// trancaria essa pessoa fora.
func TestClientIPIgnoresForwardedForFromAnUntrustedAddress(t *testing.T) {
	s := testServerWithTrustedProxies(t, []string{"10.0.0.0/8"})
	r := httptest.NewRequest(http.MethodGet, "/login", nil)
	r.RemoteAddr = "203.0.113.50:4444" // fora da faixa confiavel
	r.Header.Set("X-Forwarded-For", "9.9.9.9")
	got := s.clientIP(r)
	if got != "203.0.113.50" {
		t.Errorf("clientIP = %q, quer o RemoteAddr (203.0.113.50) — X-Forwarded-For de um endereco nao confiavel nao pode ser usado", got)
	}
}

// TestClientIPHonorsForwardedForFromATrustedAddress confere a outra metade:
// um endereco de fato dentro de TrustedProxies tem o cabecalho honrado.
func TestClientIPHonorsForwardedForFromATrustedAddress(t *testing.T) {
	s := testServerWithTrustedProxies(t, []string{"10.0.0.0/8"})
	r := httptest.NewRequest(http.MethodGet, "/login", nil)
	r.RemoteAddr = "10.1.2.3:4444" // dentro da faixa confiavel
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	got := s.clientIP(r)
	if got != "203.0.113.9" {
		t.Errorf("clientIP = %q, quer 203.0.113.9 — endereco confiavel deveria ter o X-Forwarded-For honrado", got)
	}
}

// TestClientIPWithNoTrustedProxiesIgnoresForwardedForEntirely confere a
// falha fechada: TrustedProxies vazio (o valor zero de Options) tem que
// ignorar o cabecalho sempre, mesmo vindo de um endereco que, num sistema
// configurado, seria confiavel.
func TestClientIPWithNoTrustedProxiesIgnoresForwardedForEntirely(t *testing.T) {
	s := testServer(t, nil) // TrustedProxies vazio
	r := httptest.NewRequest(http.MethodGet, "/login", nil)
	r.RemoteAddr = "10.1.2.3:4444"
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	got := s.clientIP(r)
	if got != "10.1.2.3" {
		t.Errorf("clientIP = %q, quer o RemoteAddr (10.1.2.3) — sem TrustedProxies configurado, nada e confiavel", got)
	}
}

// TestNewServerRejectsAMalformedTrustedProxyCIDR confere que um CIDR
// malformado em TrustedProxies e rejeitado na construcao do servidor, nao
// descoberto por requisicao dentro de clientIP.
func TestNewServerRejectsAMalformedTrustedProxyCIDR(t *testing.T) {
	_, err := NewServer(Options{
		ViewPath:       viewFile(t),
		Sessions:       session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:        NewLimiter(100, time.Minute),
		TrustedProxies: []string{"isso-nao-e-um-cidr"},
	})
	if err == nil {
		t.Fatal("esperava erro na construcao com um CIDR malformado em TrustedProxies")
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

// TestLogoutStillNamesTheDomainWhenTheViewIsGone fecha o Achado A (rodada de
// correcao 1): se logout so soubesse o dominio pela leitura ATUAL da view,
// um disco cheio, uma view no meio da escrita, ou o arquivo removido bem na
// hora do logout faria o cookie que o login setou com Domain=denanis.lan
// NUNCA ser limpo — so uma entrada host-only DIFERENTE seria apagada (o
// formato ficaria bem formado, o D4 original ja garantia isso, mas o
// dominio errado nao limpa a entrada que o navegador de fato tem), e o
// navegador continuaria mandando a sessao valida para denanis.lan e todo
// *.denanis.lan ate a view voltar. logout agora usa s.domain(), que guarda
// o ultimo dominio lido com sucesso, entao continua sabendo o nome certo
// mesmo com a leitura atual falhando.
func TestLogoutStillNamesTheDomainWhenTheViewIsGone(t *testing.T) {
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
	var achouComDominio bool
	for _, ck := range rec.Result().Cookies() {
		if ck.Name != CookieName {
			continue
		}
		if ck.Domain == "." {
			t.Errorf("Domain = %q — um dominio de um ponto so e invalido", ck.Domain)
		}
		if ck.Domain == "denanis.lan" {
			achouComDominio = true
			if ck.MaxAge >= 0 {
				t.Errorf("MaxAge = %d, quer negativo (cookie de exclusao)", ck.MaxAge)
			}
		}
	}
	if !achouComDominio {
		t.Error("logout nao emitiu o cookie de exclusao com Domain=denanis.lan mesmo com a view indisponivel — o dominio conhecido de antes deveria ter sido reaproveitado")
	}
}

// TestLogoutCookieDomainMatchesWhatLoginSet fecha o Achado B: o teste
// anterior a esta rodada so conferia Domain != "." — "..denanis.lan" ou
// "null" tambem passariam nessa checagem sem realmente limpar a entrada
// certa do navegador. Este confere a propriedade que importa de verdade: o
// Domain do cookie de exclusao tem que ser IGUAL ao que o login setou, e a
// exclusao tem que vir expressa por um MaxAge negativo.
func TestLogoutCookieDomainMatchesWhatLoginSet(t *testing.T) {
	h := srv(t)
	loginRec := post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {senha}})
	var domainDoLogin string
	for _, ck := range loginRec.Result().Cookies() {
		if ck.Name == CookieName {
			domainDoLogin = ck.Domain
		}
	}
	if domainDoLogin == "" {
		t.Fatal("login nao setou Domain no cookie, teste nao tem base de comparacao")
	}

	logoutRec := post(t, h, "/logout", nil)
	var achou bool
	for _, ck := range logoutRec.Result().Cookies() {
		if ck.Name == CookieName && ck.Domain == domainDoLogin {
			achou = true
			if ck.MaxAge >= 0 {
				t.Errorf("MaxAge = %d, quer negativo (cookie de exclusao)", ck.MaxAge)
			}
		}
	}
	if !achou {
		t.Errorf("nenhum cookie do logout tem Domain = %q, o mesmo que o login setou — essa entrada do navegador nunca seria limpa", domainDoLogin)
	}
}

// TestLogoutClearsBothTheDomainScopedAndHostOnlyCookieForms fecha a segunda
// metade do Achado A: o navegador guarda um cookie por (nome, dominio, flag
// host-only, path) — um cookie com dominio e outro host-only, mesmo com o
// mesmo nome, sao entradas DIFERENTES. Se o logout so limpar uma forma, a
// outra, se existir, continua valida.
func TestLogoutClearsBothTheDomainScopedAndHostOnlyCookieForms(t *testing.T) {
	rec := post(t, srv(t), "/logout", nil)
	var temDominio, temHostOnly bool
	for _, ck := range rec.Result().Cookies() {
		if ck.Name != CookieName {
			continue
		}
		if ck.MaxAge >= 0 {
			t.Errorf("cookie com Domain=%q nao foi expirado: MaxAge=%d", ck.Domain, ck.MaxAge)
		}
		if ck.Domain == "" {
			temHostOnly = true
		} else {
			temDominio = true
		}
	}
	if !temDominio {
		t.Error("logout nao emitiu a forma com dominio")
	}
	if !temHostOnly {
		t.Error("logout nao emitiu a forma host-only")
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

// TestViewReloadsWhenSizeChangesEvenIfMtimeDoesNot fecha o Achado G (rodada
// de correcao 1): duas escritas dentro do mesmo tick de mtime nao podem
// prender uma view velha em cache — um SessionEpoch bumped (o mecanismo de
// revogacao) tem que valer mesmo que o sistema de arquivos nao tenha
// resolucao fina o bastante para o mtime mudar entre as duas escritas.
func TestViewReloadsWhenSizeChangesEvenIfMtimeDoesNot(t *testing.T) {
	path := viewFile(t)
	h, err := NewServer(Options{
		ViewPath: path,
		Sessions: session.NewManager([]byte(chaveDeTeste), time.Hour),
		Limiter:  NewLimiter(100, time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}

	infoAntes, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	mtimeFixo := infoAntes.ModTime()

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
	// Crava o mtime de volta ao valor original, simulando duas escritas
	// dentro do mesmo tick do sistema de arquivos.
	if err := os.Chtimes(path, mtimeFixo, mtimeFixo); err != nil {
		t.Fatal(err)
	}

	infoDepois, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !infoDepois.ModTime().Equal(mtimeFixo) {
		t.Fatalf("mtime nao ficou igual ao original, teste nao testa o que devia: %v vs %v", infoDepois.ModTime(), mtimeFixo)
	}
	if infoDepois.Size() == infoAntes.Size() {
		t.Fatalf("tamanho nao mudou entre as duas escritas, teste nao tem base de comparacao: %d", infoDepois.Size())
	}

	rec2 := post(t, h, "/login", url.Values{"user": {"samuel"}, "password": {senha}})
	if rec2.Code == http.StatusSeeOther {
		t.Error("login funcionou depois da troca mesmo com o mtime igual — o cache deveria ter percebido pela mudanca de tamanho")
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

// TestRenderDoesNotEmitATruncated200WhenExecutionFails fecha o Achado F
// (rodada de correcao 1): T8 e T9 acrescentam paginas orientadas a dados, e
// ExecuteTemplate pode falhar no meio (por exemplo um dado sem os campos que
// o template pede). Antes, render escrevia o cabecalho de status e comecava
// a mandar bytes antes de executar o template — uma falha nesse ponto vira
// um 200 truncado, nao um erro de verdade. render agora executa num buffer
// primeiro.
func TestRenderDoesNotEmitATruncated200WhenExecutionFails(t *testing.T) {
	s := testServer(t, nil)
	rec := httptest.NewRecorder()
	s.render(rec, http.StatusOK, "login.html", struct{}{}) // nao tem Title nem Erro
	if rec.Code == http.StatusOK {
		t.Errorf("codigo = %d, quer um erro — a execucao do template falhou e nao pode virar 200 truncado", rec.Code)
	}
}
