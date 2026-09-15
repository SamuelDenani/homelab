package authz

import (
	"slices"
	"testing"

	"homelab/internal/compose"
	"homelab/internal/portalview"
)

func view() *portalview.View {
	return &portalview.View{
		Domain: "denanis.lan",
		Roles:  map[string]portalview.Role{"admin": {Superuser: true}, "casa": {}, "midia": {}},
		Users: map[string]portalview.User{
			"samuel": {Roles: []string{"admin"}, SessionEpoch: 3},
			"fulano": {Roles: []string{"casa"}, SessionEpoch: 1},
		},
		Services: []portalview.Service{
			{Name: "zot", Auth: "session", Roles: []string{"casa"}},
			{Name: "painel", Auth: "none"},
			{Name: "midias", Auth: "session", Roles: []string{"midia"}},
			{Name: "aberto", Auth: "session", Roles: nil},
			{Name: "portal", Reserved: true},
		},
	}
}

func TestSuperuserReachesEverything(t *testing.T) {
	for _, svc := range []string{"zot", "midias", "aberto"} {
		d, _ := Decide(view(), "samuel", 3, true, svc)
		if d != Allow {
			t.Errorf("superuser negado em %q: %v", svc, d)
		}
	}
}

func TestRoleGatesPerService(t *testing.T) {
	if d, _ := Decide(view(), "fulano", 1, true, "zot"); d != Allow {
		t.Errorf("fulano tem a role casa e deveria alcancar o zot: %v", d)
	}
	if d, _ := Decide(view(), "fulano", 1, true, "midias"); d != DenyForbidden {
		t.Errorf("fulano nao tem a role midia: %v", d)
	}
}

func TestEmptyRolesMeansAnyAuthenticatedUser(t *testing.T) {
	// Vazio e diferente de ausente, e o spec documenta: qualquer usuario
	// autenticado passa, mas continua sendo preciso estar autenticado.
	if d, _ := Decide(view(), "fulano", 1, true, "aberto"); d != Allow {
		t.Errorf("roles vazio deveria admitir qualquer autenticado: %v", d)
	}
	if d, _ := Decide(view(), "", 0, false, "aberto"); d != DenyNoSession {
		t.Errorf("sem sessao = negar, mesmo com roles vazio: %v", d)
	}
}

func TestAuthNoneNeedsNoSession(t *testing.T) {
	if d, _ := Decide(view(), "", 0, false, "painel"); d != Allow {
		t.Errorf("auth none nao exige sessao: %v", d)
	}
}

func TestStaleEpochIsRejected(t *testing.T) {
	// Incrementar o session_epoch do usuario invalida todos os tokens dele.
	// E a unica forma de revogar uma sessao sem estado no servidor.
	if d, _ := Decide(view(), "samuel", 2, true, "zot"); d != DenyNoSession {
		t.Errorf("epoca antiga deveria invalidar a sessao: %v", d)
	}
}

// TestHasSessionFalseDeniesEvenWithAMatchingUser fecha uma lacuna que sobra
// nos outros testes de "sem sessao": TestEmptyRolesMeansAnyAuthenticatedUser
// e TestStaleEpochIsRejected so passam hasSession=false junto com um usuario
// vazio ou um epoch defasado, entao um Decide que descartasse a checagem de
// hasSession por inteiro ainda negaria por acidente, pelo caminho do lookup
// de usuario ou do epoch, e todo teste existente continuaria passando. Aqui
// usuario e epoch batem com uma entrada real da view; so hasSession e falso.
// So a propria checagem de hasSession pode produzir uma negacao aqui.
func TestHasSessionFalseDeniesEvenWithAMatchingUser(t *testing.T) {
	if d, _ := Decide(view(), "samuel", 3, false, "zot"); d != DenyNoSession {
		t.Errorf("samuel sem hasSession mas com user/epoch validos = %v, quer DenyNoSession: hasSession=false tem de negar por si so", d)
	}
}

func TestUnknownUserIsDeniedNotCrashed(t *testing.T) {
	// Um usuario removido do homelab.yml com um cookie ainda valido na mao.
	if d, _ := Decide(view(), "fantasma", 1, true, "zot"); d != DenyNoSession {
		t.Errorf("usuario inexistente: %v", d)
	}
}

// TestUnknownUserWithZeroEpochIsDenied fecha uma lacuna vizinha a
// TestUnknownUserIsDeniedNotCrashed. Aquele teste passa epoch=1 para
// "fantasma", que nao existe na view; um Decide que descartasse a checagem
// de !ok e ficasse so com a comparacao de epoch ainda negaria por acidente,
// porque um User zero value tem SessionEpoch 0, e 1 != 0. Aqui o epoch e 0,
// batendo com esse zero value, entao so a propria checagem de !ok pode
// produzir uma negacao — e ela tem de produzir, ou um usuario inexistente
// alcanca "aberto", um servico aberto a qualquer autenticado.
func TestUnknownUserWithZeroEpochIsDenied(t *testing.T) {
	if d, _ := Decide(view(), "fantasma", 0, true, "aberto"); d != DenyNoSession {
		t.Errorf("fantasma com epoch 0 = %v, quer DenyNoSession: usuario inexistente nao pode colar so por coincidir com o epoch zero", d)
	}
}

func TestUnknownServiceIsDenied(t *testing.T) {
	// Falha fechada: um Host que nao corresponde a servico nenhum na view nao
	// pode ser tratado como servico sem restricao.
	if d, _ := Decide(view(), "samuel", 3, true, "nao-existe"); d != DenyUnknownService {
		t.Errorf("servico desconhecido: %v", d)
	}
}

func TestEffectiveRolesAreReturnedForTheHeader(t *testing.T) {
	_, roles := Decide(view(), "samuel", 3, true, "zot")
	if !slices.Contains(roles, "admin") {
		t.Errorf("roles = %v, quer conter admin: e o que vai no X-Homelab-Roles", roles)
	}
}

func TestNilViewDenies(t *testing.T) {
	// A view pode nao existir ainda no primeiro boot. Nesse caso o portal nega
	// tudo em vez de abrir tudo.
	if d, _ := Decide(nil, "samuel", 3, true, "zot"); d != DenyUnknownService {
		t.Errorf("view ausente tem de negar: %v", d)
	}
}

// TestDecisionZeroValueIsNotAllow pina a ordem das constantes de Decision.
// DenyUnknownService fica em iota 0 de proposito: um Decision esquecido (uma
// variavel nunca atribuida, um campo de struct deixado no zero value) tem de
// sair como negacao, nunca como Allow. Reordenar as constantes — por exemplo
// pondo Allow primeiro — faz esse teste falhar, e e exatamente para isso que
// ele existe.
func TestDecisionZeroValueIsNotAllow(t *testing.T) {
	var zero Decision
	if zero == Allow {
		t.Errorf("Decision zero value = %v, quer uma negacao: um Decision esquecido tem de fechar o acesso, nao abrir", zero)
	}
}

// TestAuthNoneStringMatchesComposeConstant existe para pegar um desvio entre
// dois pacotes, nao para testar compose. Decide compara svc.Auth com o
// literal "none", mas esse valor nasce em compose.AuthNone
// (internal/compose/labels.go) e nada em codigo liga as duas pontas. Se
// compose.AuthNone mudasse de valor um dia, Decide passaria a exigir sessao
// para servicos pensados para ficar abertos — e nenhum teste dentro do
// pacote authz reclamaria, porque authz nao importa compose em producao.
// Importar compose aqui, so no arquivo de teste, mantem o pacote de producao
// sem essa dependencia e ainda assim prende a suposicao.
func TestAuthNoneStringMatchesComposeConstant(t *testing.T) {
	if got := string(compose.AuthNone); got != "none" {
		t.Errorf("compose.AuthNone = %q, quer %q: Decide compara svc.Auth com esse literal", got, "none")
	}
}

// TestReservedGetsNoSpecialCaseFromDecide documenta uma decisao deliberada:
// Decide nao olha para o campo Reserved. "portal" e o servico reservado na
// fixture (Reserved: true, Auth no zero value "", Roles vazio — o mesmo
// shape que Build produz para o servico portal de verdade, ja que o caminho
// reservado em internal/compose/labels.go nunca atribui homelab.auth nem
// homelab.roles).
//
// A protecao contra o loop de redirect do /login nao mora aqui: mora em
// internal/caddy/generate.go, que nunca emite um bloco forward_auth para um
// servico Reserved (`opts.IncludeForwardAuth && !m.Reserved && ...`). Isso
// quer dizer que, em operacao normal, o Caddy nunca chama /auth/verify para
// a rota do proprio portal — a questao "o que Decide faria" nem chega a
// surgir.
//
// Mas se /auth/verify fosse chamado para o servico reservado mesmo assim —
// por um bug em outra camada, ou por alguem batendo direto no endpoint —
// Decide trata "portal" como qualquer outro servico com Roles vazio: nega
// sem sessao valida, admite qualquer usuario autenticado com sessao valida.
// Nao ha atalho de "Reserved implica Allow" nem de "Reserved implica Deny"
// para adicionar aqui. Um atalho para Allow seria um furo: abriria uma
// dispensa de autenticacao exatamente no servico que fala com o resto do
// sistema. Um atalho para Deny nao tem motivo de existir, ja que a rota real
// do portal nunca passa por aqui. A camada de cima (Caddyfile) e a guarda; a
// camada de baixo (Decide) so continua fechando por omissao, do mesmo jeito
// que fecha para qualquer outro servico.
func TestReservedGetsNoSpecialCaseFromDecide(t *testing.T) {
	if d, _ := Decide(view(), "", 0, false, "portal"); d != DenyNoSession {
		t.Errorf("portal sem sessao = %v, quer DenyNoSession: Reserved nao e um passe livre", d)
	}
	if d, _ := Decide(view(), "fulano", 1, true, "portal"); d != Allow {
		t.Errorf("portal com fulano autenticado = %v, quer Allow: Roles vazio admite qualquer autenticado, igual a qualquer outro servico", d)
	}
}
