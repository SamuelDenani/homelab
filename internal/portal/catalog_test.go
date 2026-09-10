package portal

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"homelab/internal/authz"
	"homelab/internal/portalview"
	"homelab/internal/session"
)

func get(t *testing.T, h http.Handler, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestCatalogRedirectsAnonymousToLogin(t *testing.T) {
	rec := get(t, srv(t), "/", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("codigo = %d, quer 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/login") {
		t.Errorf("Location = %q", loc)
	}
}

// TestCatalogCarriesNoStoreAndNosniff fecha o Achado 6 da revisao final: o
// catalogo mostra a identidade e as roles do usuario logado, e nao pode ser
// guardado por um cache compartilhado nem sofrer sniffing de tipo de
// conteudo.
func TestCatalogCarriesNoStoreAndNosniff(t *testing.T) {
	rec := get(t, srv(t), "/", sessionCookie(t, "fulano", 1))
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, quer no-store", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, quer nosniff", got)
	}
}

func TestCatalogShowsOnlyWhatTheRoleReaches(t *testing.T) {
	// fulano tem a role casa: alcanca o zot, nao alcanca midias.
	rec := get(t, srv(t), "/", sessionCookie(t, "fulano", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Registry") {
		t.Error("a sidebar nao mostrou o zot, que fulano alcanca")
	}
	if strings.Contains(body, "Midias") {
		t.Error("a sidebar mostrou um servico que fulano nao alcanca")
	}
}

func TestCatalogShowsEverythingToSuperuser(t *testing.T) {
	body := get(t, srv(t), "/", sessionCookie(t, "samuel", 1)).Body.String()
	for _, quer := range []string{"Registry", "Midias"} {
		if !strings.Contains(body, quer) {
			t.Errorf("superuser nao viu %q", quer)
		}
	}
}

// TestCatalogHidesDiagnosticsLinkFromNonSuperusers fecha o Achado E da
// rodada 1 de revisao da Task 9: visibleServices ja promete, no seu proprio
// comentario, que a sidebar "nunca pode oferecer um link que depois de 403"
// - mas o link estatico para /diag no template quebrava essa promessa para
// quem nao e superuser, ja que /diag exige superuser. fulano (role casa,
// nao superuser na fixture de viewFile) nao pode ver esse link.
func TestCatalogHidesDiagnosticsLinkFromNonSuperusers(t *testing.T) {
	body := get(t, srv(t), "/", sessionCookie(t, "fulano", 1)).Body.String()
	if strings.Contains(body, `href="/diag"`) {
		t.Error("a sidebar de um nao-superuser mostrou o link de diagnostico, que ia dar 403")
	}
}

// TestCatalogShowsDiagnosticsLinkToSuperuser e o outro lado da mesma
// garantia: para quem de fato alcanca /diag, o link tem de continuar
// presente.
func TestCatalogShowsDiagnosticsLinkToSuperuser(t *testing.T) {
	body := get(t, srv(t), "/", sessionCookie(t, "samuel", 1)).Body.String()
	if !strings.Contains(body, `href="/diag"`) {
		t.Error("a sidebar de um superuser nao mostrou o link de diagnostico")
	}
}

func TestCatalogNeverListsThePortalItself(t *testing.T) {
	// O portal e a pagina em que voce ja esta; lista-lo e ruido.
	body := get(t, srv(t), "/", sessionCookie(t, "samuel", 1)).Body.String()
	if strings.Contains(body, `href="https://portal.`) {
		t.Error("a sidebar linkou para o proprio portal")
	}
}

func TestCatalogLinksUseTheServiceSubdomain(t *testing.T) {
	body := get(t, srv(t), "/", sessionCookie(t, "fulano", 1)).Body.String()
	if !strings.Contains(body, `href="https://zot.denanis.lan/"`) {
		t.Errorf("link do zot ausente ou errado:\n%s", body)
	}
}

func TestCatalogEscapesServiceTitles(t *testing.T) {
	// O titulo vem de uma label do compose.yml. Se alguem puser HTML la, ele
	// tem de SOBREVIVER como texto neutralizado, nao sumir e nao executar —
	// por isso a asercao positiva abaixo, alem da negativa: um titulo que
	// fosse simplesmente descartado (em vez de escapado) passaria na
	// checagem negativa sozinha sem provar a propriedade que interessa.
	h := srvComTituloHostil(t)
	rec := get(t, h, "/", sessionCookie(t, "fulano", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d, quer 200", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "<script>alert") {
		t.Error("titulo de servico foi interpolado sem escape")
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("titulo hostil nao apareceu escapado (neutralizado, nao ausente) no corpo:\n%s", body)
	}
}

// TestCatalogShowsAuthNoneServices confere que um servico auth: none entra
// na sidebar mesmo sem checagem de role: Decide admite sem sessao, e um
// servico aberto continua sendo uma ferramenta do usuario.
func TestCatalogShowsAuthNoneServices(t *testing.T) {
	h := srvComPainel(t)
	body := get(t, h, "/", sessionCookie(t, "fulano", 1)).Body.String()
	if !strings.Contains(body, "Painel") {
		t.Error("servico auth:none nao apareceu na sidebar")
	}
}

// TestCatalogRendersTheRolesTextForAMultiRoleUser confere o texto "roles:"
// que catalog.html renderiza a partir de strings.Join(v.Users[user].Roles,
// ", "). Um usuario de role unica nao pega uma troca de separador (","
// contra ", " produzem a mesma string de uma letra so quando ha um
// elemento so) — este plano ja teve um bug de separador escondido atras de
// uma fixture de elemento unico numa task anterior (X-Homelab-Roles em
// verify.go).
func TestCatalogRendersTheRolesTextForAMultiRoleUser(t *testing.T) {
	body := get(t, srvComUsuarioDeDuasRoles(t), "/", sessionCookie(t, "multi", 1)).Body.String()
	if !strings.Contains(body, "roles: casa, midia") {
		t.Errorf("texto de roles ausente ou errado:\n%s", body)
	}
}

// TestCatalogRedirectsWhenSessionCookieDoesNotVerify confere o segundo dos
// tres caminhos de sessionUser que levam a /login: um cookie presente, mas
// cujo valor nao passa em Sessions.Verify (lixo, assinatura de outra chave,
// token adulterado).
func TestCatalogRedirectsWhenSessionCookieDoesNotVerify(t *testing.T) {
	rec := get(t, srv(t), "/", &http.Cookie{Name: CookieName, Value: "lixo-que-nao-e-um-token-valido"})
	if rec.Code != http.StatusFound {
		t.Fatalf("codigo = %d, quer 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/login") {
		t.Errorf("Location = %q", loc)
	}
}

// TestCatalogRejectsAnUnverifiedCookieEvenIfAnEmptyUserWouldMatch prende o
// primeiro dos dois caminhos separadamente do terceiro: um cookie que nao
// verifica (lixo, assinatura errada) nao pode nunca autenticar como se
// fosse um usuario de nome vazio com epoch 0 — mesmo que, por uma
// coincidencia de configuracao, um usuario assim exista na view. Sem a
// checagem do proprio erro de Sessions.Verify, user e epoch ficam nos
// valores zero apos a falha, e so a checagem seguinte (usuario
// desconhecido) tentaria barrar — mas ela nao bloqueia essa entrada
// especifica, porque a chave vazia bate. So a checagem do erro de Verify,
// isolada, fecha esse buraco.
func TestCatalogRejectsAnUnverifiedCookieEvenIfAnEmptyUserWouldMatch(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte(senha), 10)
	if err != nil {
		t.Fatal(err)
	}
	v := &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"casa": {}},
		Users: map[string]portalview.User{
			"": {PasswordHash: string(hash), Roles: []string{"casa"}, SessionEpoch: 0},
		},
		Services: []portalview.Service{
			{Name: "zot", Title: "Registry", Auth: "session", Roles: []string{"casa"}},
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
	rec := get(t, h, "/", &http.Cookie{Name: CookieName, Value: "lixo-que-nao-e-um-token-valido"})
	if rec.Code != http.StatusFound {
		t.Fatalf("codigo = %d, quer 302: um cookie que nao verifica nao pode autenticar como o usuario de nome vazio", rec.Code)
	}
}

// TestCatalogRedirectsForAnUnknownUser confere o terceiro caminho de
// sessionUser: um token que verifica (assinatura e prazo ok) mas cujo
// usuario nao existe mais na view — por exemplo, alguem removido do
// homelab.yml que ainda carrega um cookie antigo.
func TestCatalogRedirectsForAnUnknownUser(t *testing.T) {
	rec := get(t, srv(t), "/", sessionCookie(t, "fantasma", 1))
	if rec.Code != http.StatusFound {
		t.Fatalf("codigo = %d, quer 302", rec.Code)
	}
}

// TestCatalogRedirectsForAnUnknownUserWithZeroEpoch espelha
// authz.TestUnknownUserWithZeroEpochIsDenied um nivel acima: v.Users[user]
// para uma chave ausente devolve o portalview.User zero value, cujo
// SessionEpoch e 0. TestCatalogRedirectsForAnUnknownUser (acima) usa epoch
// 1, entao a comparacao de epoch (0 != 1) barra sozinha mesmo se a checagem
// de !exists fosse removida — esse teste nao prova que !exists faz algum
// trabalho. Aqui o cookie carrega epoch 0, o mesmo valor do zero value: a
// comparacao de epoch (0 != 0) nao pode negar por si so, entao so a
// checagem de !exists pode produzir o redirect.
func TestCatalogRedirectsForAnUnknownUserWithZeroEpoch(t *testing.T) {
	rec := get(t, srv(t), "/", sessionCookie(t, "fantasma", 0))
	if rec.Code != http.StatusFound {
		t.Fatalf("codigo = %d, quer 302: usuario inexistente com epoch 0 nao pode colar so por coincidir com o epoch zero do zero value", rec.Code)
	}
}

// TestCatalogRedirectsWhenSessionEpochIsStale e a outra metade do terceiro
// caminho: o usuario existe, mas o SessionEpoch do token nao bate com o da
// view — a forma como uma sessao e revogada sem estado no servidor.
func TestCatalogRedirectsWhenSessionEpochIsStale(t *testing.T) {
	// SessionEpoch de fulano na fixture (viewFile) e 1.
	rec := get(t, srv(t), "/", sessionCookie(t, "fulano", 99))
	if rec.Code != http.StatusFound {
		t.Fatalf("codigo = %d, quer 302", rec.Code)
	}
}

// TestCatalogFailsClosedWhenTheViewBecomesUnreadable confere o caminho de
// view nula de sessionUser: se a view desaparece depois do servidor ja
// estar de pe, "/" tem de responder 503, nunca renderizar uma sidebar vazia
// nem cair num ponteiro nulo.
func TestCatalogFailsClosedWhenTheViewBecomesUnreadable(t *testing.T) {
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

	rec := get(t, h, "/", sessionCookie(t, "samuel", 1))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("codigo = %d, quer 503 quando a view fica ilegivel", rec.Code)
	}
}

// TestVisibleServicesAgreesWithDecide pina a garantia central desta tarefa:
// visibleServices e authz.Decide nunca podem discordar. Para todo servico
// nao reservado da view, ou os dois concordam que o usuario alcanca (o
// servico aparece na lista E Decide devolve Allow), ou os dois concordam que
// nao alcanca (o servico fica fora da lista E Decide nao devolve Allow). Se
// algum dia discordarem, ou a sidebar mostra um link que 403, ou pior, esconde
// um servico que o usuario podia mesmo acessar.
func TestVisibleServicesAgreesWithDecide(t *testing.T) {
	s := testServer(t, nil)
	v := s.view()
	if v == nil {
		t.Fatal("view indisponivel")
	}
	for _, caso := range []struct {
		user       string
		epoch      int
		hasSession bool
	}{
		{"samuel", 1, true},
		{"fulano", 1, true},
		{"", 0, false},
	} {
		listados := make(map[string]bool)
		for _, svc := range s.visibleServices(v, caso.user, caso.epoch, caso.hasSession) {
			listados[svc.Name] = true
		}
		for _, svc := range v.Services {
			d, _ := authz.Decide(v, caso.user, caso.epoch, caso.hasSession, svc.Name)
			estaListado := listados[svc.Name]
			if svc.Reserved {
				if estaListado {
					t.Errorf("usuario=%q servico=%q: reservado nao pode aparecer na lista", caso.user, svc.Name)
				}
				continue
			}
			if estaListado && d != authz.Allow {
				t.Errorf("usuario=%q servico=%q: listado mas Decide = %v, quer Allow", caso.user, svc.Name, d)
			}
			if !estaListado && d == authz.Allow {
				t.Errorf("usuario=%q servico=%q: Decide = Allow mas nao foi listado", caso.user, svc.Name)
			}
		}
	}
}
