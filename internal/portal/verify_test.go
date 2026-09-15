package portal

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"homelab/internal/portalview"
	"homelab/internal/session"
)

func verifyReq(t *testing.T, h http.Handler, host string, cookie *http.Cookie, extra map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/auth/verify", nil)
	r.Header.Set("X-Forwarded-Host", host)
	r.Header.Set("X-Forwarded-Uri", "/algum/caminho")
	for k, v := range extra {
		r.Header.Set(k, v)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func sessionCookie(t *testing.T, user string, epoch int) *http.Cookie {
	t.Helper()
	tok, err := session.NewManager([]byte("chave-de-teste-com-tamanho-suficiente"), time.Hour).Issue(user, epoch)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: CookieName, Value: tok}
}

func TestVerifyAllowsAndInjectsIdentity(t *testing.T) {
	rec := verifyReq(t, srv(t), "zot.denanis.lan", sessionCookie(t, "fulano", 1), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200", rec.Code)
	}
	if got := rec.Header().Get("X-Homelab-User"); got != "fulano" {
		t.Errorf("X-Homelab-User = %q", got)
	}
	if got := rec.Header().Get("X-Homelab-Roles"); got != "casa" {
		t.Errorf("X-Homelab-Roles = %q", got)
	}
}

// TestVerifyCarriesNoStoreAndNosniffOnEveryOutcome fecha o Achado 6 da
// revisao final: /auth/verify decide ou carrega identidade em toda
// resposta -- inclusive quando nega -- e nenhuma delas pode ser guardada por
// um cache compartilhado nem sofrer sniffing de tipo de conteudo. Os
// headers sao setados no topo de verify() (verify.go), antes de qualquer
// ramo escrever um status, entao um caso de allow e um de deny bastam para
// provar que os dois ramos principais herdam o mesmo tratamento.
func TestVerifyCarriesNoStoreAndNosniffOnEveryOutcome(t *testing.T) {
	casos := map[string]*httptest.ResponseRecorder{
		"allow": verifyReq(t, srv(t), "zot.denanis.lan", sessionCookie(t, "fulano", 1), nil),
		"deny":  verifyReq(t, srv(t), "midias.denanis.lan", sessionCookie(t, "fulano", 1), nil),
	}
	for nome, rec := range casos {
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, quer no-store", nome, got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q, quer nosniff", nome, got)
		}
	}
}

func TestVerifyForbidsWithoutTheRole(t *testing.T) {
	rec := verifyReq(t, srv(t), "midias.denanis.lan", sessionCookie(t, "fulano", 1), nil)
	if rec.Code != http.StatusForbidden {
		t.Errorf("codigo = %d, quer 403: fulano nao tem a role midia", rec.Code)
	}
}

func TestVerifyDeniesUnknownHost(t *testing.T) {
	rec := verifyReq(t, srv(t), "nao-existe.denanis.lan", sessionCookie(t, "samuel", 1), nil)
	if rec.Code != http.StatusForbidden {
		t.Errorf("codigo = %d, quer 403 para host que nao e servico da view", rec.Code)
	}
}

func TestVerifyIgnoresClientSuppliedIdentityHeaders(t *testing.T) {
	// O Caddy ja descarta esses headers antes de chamar o verify, mas depender
	// so disso poe a garantia inteira numa linha de config. Aqui e defesa em
	// profundidade: o verify SEMPRE sobrescreve, nunca acrescenta.
	rec := verifyReq(t, srv(t), "zot.denanis.lan", sessionCookie(t, "fulano", 1), map[string]string{
		"X-Homelab-User":  "samuel",
		"X-Homelab-Roles": "admin",
	})
	if got := rec.Header().Get("X-Homelab-User"); got != "fulano" {
		t.Errorf("X-Homelab-User = %q: o header do cliente sobreviveu", got)
	}
	if got := rec.Header().Get("X-Homelab-Roles"); got != "casa" {
		t.Errorf("X-Homelab-Roles = %q: o header do cliente sobreviveu", got)
	}
}

func TestVerifyAllowsAuthNoneWithoutSession(t *testing.T) {
	rec := verifyReq(t, srvComPainel(t), "painel.denanis.lan", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("codigo = %d, quer 200 para servico com auth none", rec.Code)
	}
}

// TestVerifyOmitsIdentityHeadersWhenThereIsNoUser fecha o ponto 3 da revisao:
// um servico com auth: none, acessado sem sessao, nao tem usuario nenhum
// para anunciar. O header tem que estar AUSENTE, nao presente com valor
// vazio — um header ausente e o sinal honesto de "nenhuma identidade foi
// estabelecida"; um header presente e vazio poderia ser lido por um servico
// que so confere a presenca do header como "autenticado, so que em branco".
func TestVerifyOmitsIdentityHeadersWhenThereIsNoUser(t *testing.T) {
	rec := verifyReq(t, srvComPainel(t), "painel.denanis.lan", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200", rec.Code)
	}
	if _, ok := rec.Result().Header["X-Homelab-User"]; ok {
		t.Errorf("X-Homelab-User presente (%q) sem usuario nenhum: deveria estar ausente, nao vazio", rec.Header().Get("X-Homelab-User"))
	}
	if _, ok := rec.Result().Header["X-Homelab-Roles"]; ok {
		t.Errorf("X-Homelab-Roles presente (%q) sem usuario nenhum: deveria estar ausente, nao vazio", rec.Header().Get("X-Homelab-Roles"))
	}
}

// TestVerifyRolesHeaderIsCommaJoinedForMultipleRoles fecha uma lacuna que
// sobrava nos outros testes de identidade: todo usuario usado ali (fulano,
// samuel) tem exatamente uma role, entao juntar com "," ou com qualquer
// outro separador produzia a mesma string e nenhum teste percebia a
// diferenca. Aqui o usuario tem duas roles de proposito, para que so o
// separador correto ("," e nao ";" ou outra coisa) faca o teste passar.
func TestVerifyRolesHeaderIsCommaJoinedForMultipleRoles(t *testing.T) {
	v := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"casa": {}, "midia": {}},
		Users: map[string]portalview.User{
			"fulano": {Roles: []string{"casa", "midia"}, SessionEpoch: 1},
		},
		Services: []portalview.Service{
			{Name: "zot", Auth: "session", Roles: []string{"casa"}},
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
	rec := verifyReq(t, h, "zot.denanis.lan", sessionCookie(t, "fulano", 1), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200", rec.Code)
	}
	quer := "casa,midia"
	if got := rec.Header().Get("X-Homelab-Roles"); got != quer {
		t.Errorf("X-Homelab-Roles = %q, quer %q: roles multiplas tem que vir separadas por virgula", got, quer)
	}
}

func TestServiceFromHost(t *testing.T) {
	casos := []struct{ host, domain, quer string }{
		{"zot.denanis.lan", "denanis.lan", "zot"},
		{"zot.denanis.lan:443", "denanis.lan", "zot"},
		{"ZOT.DENANIS.LAN", "denanis.lan", "zot"},
		{"denanis.lan", "denanis.lan", "portal"},
		{"portal.denanis.lan", "denanis.lan", "portal"},
		{"outro.dominio.com", "denanis.lan", ""},
		{"a.b.denanis.lan", "denanis.lan", ""},
	}
	for _, c := range casos {
		if got := serviceFromHost(c.host, c.domain); got != c.quer {
			t.Errorf("serviceFromHost(%q, %q) = %q, quer %q", c.host, c.domain, got, c.quer)
		}
	}
}

// TestVerifyRedirectPreservesTheOriginalService fecha o ponto 1 da revisao:
// o redirect para o login tinha o bug de mandar so o caminho
// (X-Forwarded-Uri sozinho), que resolve contra o dominio do PORTAL, nao
// contra o servico original. Alguem tentando alcancar
// https://zot.denanis.lan/imagens tem que ser devolvido para esse mesmo
// host depois do login, nao para https://denanis.lan/imagens (uma pagina
// que nao existe).
//
// Achado D (rodada de correcao 1): este teste tambem incorpora a unica
// coisa que TestVerifyRedirectsToLoginWithoutSession (removido) provava
// alem do que ja esta aqui — que o caminho e mesmo /login — para que a
// remocao do teste fraco nao perca cobertura nenhuma.
//
// Accept: text/html marca a requisicao como vinda de um navegador (Achado
// B): sem esse header, DenyNoSession responde 401 em vez de redirecionar
// (ver TestVerifyRedirectsOnlyForHTMLClients), e este teste especificamente
// quer exercitar o ramo do redirect.
func TestVerifyRedirectPreservesTheOriginalService(t *testing.T) {
	rec := verifyReq(t, srv(t), "zot.denanis.lan", nil, map[string]string{"Accept": "text/html"})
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
	quer := "https://zot.denanis.lan/algum/caminho"
	if got := loc.Query().Get("redirect"); got != quer {
		t.Errorf("redirect = %q, quer %q: precisa apontar para o servico original, nao para a raiz do portal", got, quer)
	}
}

// TestVerifyDeniesRatherThanRedirectsWithoutAForwardedHost documenta um
// efeito colateral bem-vindo da consolidacao do ponto 2: com
// serviceFromHost sendo a UNICA fonte da analise de host, um
// X-Forwarded-Host ausente ja nao resolve para servico nenhum
// (serviceFromHost devolve ""). Desde o Achado E (rodada de correcao 1), o
// guard explicito de service == "" em verify nega isso (403) ANTES mesmo de
// chamar authz.Decide, sem depender de coincidencia nenhuma sobre os nomes
// que existem na view. O caminho de "monta o redirect e cai pra raiz"
// (returnURL, testado embaixo direto e tambem via
// TestVerifyRedirectFallsBackWhenTheUriIsMalformed) nunca chega a rodar
// aqui — o pedido ja foi negado por outro motivo, ainda mais cedo. Ainda
// assim fail-closed: nunca 200, nunca um redirect aberto.
func TestVerifyDeniesRatherThanRedirectsWithoutAForwardedHost(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/auth/verify", nil)
	r.Header.Set("X-Forwarded-Uri", "/algum/caminho")
	rec := httptest.NewRecorder()
	srv(t).ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Errorf("codigo = %d, quer 403: sem X-Forwarded-Host nao ha servico para resolver, e o Host desconhecido tem que negar", rec.Code)
	}
}

// TestVerifyDeniesRatherThanRedirectsWithAForeignForwardedHost e o mesmo
// raciocinio de TestVerifyDeniesRatherThanRedirectsWithoutAForwardedHost,
// para um X-Forwarded-Host forjado em vez de ausente: tambem nao resolve a
// servico nenhum da view, tambem nega pelo guard explicito de service == ""
// (Achado E) antes de alcancar authz.Decide ou o codigo do redirect.
func TestVerifyDeniesRatherThanRedirectsWithAForeignForwardedHost(t *testing.T) {
	rec := verifyReq(t, srv(t), "zot.denanis.lan", nil, map[string]string{"X-Forwarded-Host": "evil.example.com"})
	if rec.Code != http.StatusForbidden {
		t.Errorf("codigo = %d, quer 403: host fora do dominio nao resolve a servico nenhum", rec.Code)
	}
}

// TestVerifyRejectsAnEmptyServiceNameStructurally fecha o Achado E (rodada
// de correcao 1): sem o guard explicito de service == "" em verify, um
// X-Forwarded-Host que nao resolve a servico nenhum so nega porque, por
// coincidencia, nenhum servico de verdade se chama "" na view. Se a view
// alguma vez contiver um Service{Name: ""} — um bug em outra camada, nunca
// em operacao normal — essa entrada anomala ficaria alcancavel por
// QUALQUER Host que nao bata com servico nenhum. Aqui a view tem
// exatamente essa entrada, aberta a qualquer autenticado (Auth: session,
// Roles vazio), e o guard tem que barrar mesmo assim.
func TestVerifyRejectsAnEmptyServiceNameStructurally(t *testing.T) {
	v := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"casa": {}},
		Users: map[string]portalview.User{
			"fulano": {Roles: []string{"casa"}, SessionEpoch: 1},
		},
		Services: []portalview.Service{
			{Name: "", Auth: "session"},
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
	r := httptest.NewRequest(http.MethodGet, "/auth/verify", nil)
	r.AddCookie(sessionCookie(t, "fulano", 1))
	// De proposito, sem X-Forwarded-Host: serviceFromHost devolve "".
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Errorf("codigo = %d, quer 403: Host sem servico correspondente nao pode alcancar nenhuma entrada da view, nem por coincidencia de nome vazio", rec.Code)
	}
}

// TestVerifyRedirectsOnlyForHTMLClients fecha o Achado B (rodada de
// correcao 1): um navegador (Accept: text/html) continua recebendo 302 —
// ja coberto por TestVerifyRedirectPreservesTheOriginalService — mas um
// cliente que nao pede HTML (sem header Accept nenhum, ou pedindo
// application/json) recebe 401 com a URL de login num header, nao um
// redirect que "curl -L" seguiria silenciosamente ate um 200 com corpo
// HTML. Isso importa porque um CLI local e exatamente o tipo de cliente que
// este homelab pretende suportar, e um redirect seguido as cegas faria uma
// resposta de sucesso parecer autenticacao bem sucedida quando nao foi, e
// destruiria o corpo de um POST original ao virar GET no meio do caminho.
func TestVerifyRedirectsOnlyForHTMLClients(t *testing.T) {
	casos := []struct{ nome, accept string }{
		{"sem-accept-nenhum", ""},
		{"accept-json", "application/json"},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			extra := map[string]string{}
			if c.accept != "" {
				extra["Accept"] = c.accept
			}
			rec := verifyReq(t, srv(t), "zot.denanis.lan", nil, extra)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("codigo = %d, quer 401", rec.Code)
			}
			loginURL := rec.Header().Get("X-Homelab-Login")
			if loginURL == "" {
				t.Fatal("X-Homelab-Login ausente: um cliente que nao segue redirect as cegas nao tem como achar o login")
			}
			u, err := url.Parse(loginURL)
			if err != nil {
				t.Fatalf("X-Homelab-Login nao e uma URL valida: %v", err)
			}
			if u.Path != "/login" {
				t.Errorf("X-Homelab-Login aponta para o caminho %q, quer /login", u.Path)
			}
			quer := "https://zot.denanis.lan/algum/caminho"
			if got := u.Query().Get("redirect"); got != quer {
				t.Errorf("X-Homelab-Login = %q: redirect nao preserva o servico original (quer %q)", loginURL, quer)
			}
			if rec.Body.Len() == 0 {
				t.Error("corpo vazio: um cliente sem Accept: text/html ainda precisa de alguma explicacao textual")
			}
			if rec.Header().Get("Location") != "" {
				t.Errorf("Location = %q: nao deveria ser setado numa resposta 401", rec.Header().Get("Location"))
			}
		})
	}
}

// TestVerifyRedirectFallsBackWhenTheUriIsMalformed e o caminho de ponta a
// ponta que DE FATO alcanca o fallback de returnURL/safeRedirect dentro de
// verify: um X-Forwarded-Host valido, resolvendo a um servico real que exige
// sessao (DenyNoSession chega a rodar), combinado com um X-Forwarded-Uri com
// escape percentual invalido. "%zz" nao e um escape percentual valido, entao
// url.Parse falha ao montar a URL absoluta, e safeRedirect cai na raiz do
// portal em vez de propagar o erro ou quebrar o redirect.
func TestVerifyRedirectFallsBackWhenTheUriIsMalformed(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/auth/verify", nil)
	r.Header.Set("X-Forwarded-Host", "zot.denanis.lan")
	r.Header.Set("X-Forwarded-Uri", "/%zz")
	r.Header.Set("Accept", "text/html") // exercita o ramo do redirect (Achado B)
	rec := httptest.NewRecorder()
	srv(t).ServeHTTP(rec, r)
	if rec.Code != http.StatusFound {
		t.Fatalf("codigo = %d, quer 302", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := loc.Query().Get("redirect"); got != "/" {
		t.Errorf("redirect = %q, quer \"/\": URI com escape percentual invalido nao pode quebrar o redirect nem quer virar um aberto", got)
	}
}

// TestReturnURL testa returnURL isolado, sem servidor HTTP nem sessao — o
// mesmo espirito de TestSafeRedirect para safeRedirect. Os casos de host
// ausente e host estranho aqui nao sao alcancaveis atraves de verify() (ver
// os dois testes "DeniesRatherThanRedirects" acima: o pedido ja e negado
// antes por servico desconhecido), mas returnURL e uma funcao publica o
// bastante dentro do pacote para merecer sua propria garantia: se algum dia
// verify() ou outro chamador vier a invocar returnURL com esses insumos, o
// comportamento continua sendo cair na raiz, nunca um redirect aberto nem um
// erro.
func TestReturnURL(t *testing.T) {
	casos := []struct {
		nome, host, uri, quer string
	}{
		{"host-e-uri-validos", "zot.denanis.lan", "/imagens", "https://zot.denanis.lan/imagens"},
		{"uri-sem-barra-inicial", "zot.denanis.lan", "imagens", "https://zot.denanis.lan/imagens"},
		{"uri-vazia", "zot.denanis.lan", "", "https://zot.denanis.lan/"},
		{"host-ausente", "", "/imagens", "/"},
		{"host-estranho-ao-dominio", "evil.example.com", "/imagens", "/"},
		{"uri-com-escape-percentual-invalido", "zot.denanis.lan", "/%zz", "/"},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/auth/verify", nil)
			if c.host != "" {
				r.Header.Set("X-Forwarded-Host", c.host)
			}
			r.Header.Set("X-Forwarded-Uri", c.uri)
			got := returnURL(r, "denanis.lan")
			if got != c.quer {
				t.Errorf("returnURL(host=%q, uri=%q) = %q, quer %q", c.host, c.uri, got, c.quer)
			}
		})
	}
}

// TestVerifyFailsClosedWhenTheViewIsUnavailable confere que /auth/verify
// nunca responde 200 quando a view nao pode ser lida: sem view o portal nao
// sabe quem existe nem o que esta roteado.
func TestVerifyFailsClosedWhenTheViewIsUnavailable(t *testing.T) {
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
	rec := verifyReq(t, h, "zot.denanis.lan", sessionCookie(t, "samuel", 1), nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("codigo = %d, quer 503: e o que o codigo documenta para view indisponivel, nao so \"qualquer coisa que nao seja 200\"", rec.Code)
	}
}
