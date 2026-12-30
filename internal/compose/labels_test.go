package compose

import (
	"strings"
	"testing"

	"homelab/internal/config"
)

func testIdentity() *config.Identity {
	return &config.Identity{
		Domain:   "example.test",
		LANCIDRs: []string{"192.168.0.0/16"},
		Roles:    map[string]config.Role{"admin": {Superuser: true}, "staff": {}},
		Users:    map[string]config.User{"alice": {Roles: []string{"admin"}}},
	}
}

// cfg builds a Config with caddy on netA plus one service under test.
func cfg(svc Service) *Config {
	return &Config{
		Services: map[string]Service{
			"caddy":  {Name: "caddy", Image: "caddy:2-alpine", Networks: []string{"netA"}},
			svc.Name: svc,
		},
	}
}

func svc(name string, labels map[string]string) Service {
	return Service{Name: name, Image: "img:1", Labels: labels, Networks: []string{"netA"}}
}

func TestValidateAcceptsAWellFormedService(t *testing.T) {
	got, err := Validate(cfg(svc("sample", map[string]string{
		"homelab.exposure": "private",
		"homelab.roles":    "staff",
		"homelab.port":     "8080",
		"homelab.title":    "Sample",
	})), testIdentity(), false)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("gerenciados = %d, quer 1 (caddy nao tem label homelab.*)", len(got))
	}
	m := got[0]
	if m.Exposure != ExposurePrivate || m.Auth != AuthSession || m.Port != 8080 {
		t.Errorf("Managed = %+v", m)
	}
	if len(m.Roles) != 1 || m.Roles[0] != "staff" {
		t.Errorf("Roles = %v", m.Roles)
	}
}

func TestAuthDefaultsToSession(t *testing.T) {
	got, _ := Validate(cfg(svc("s", map[string]string{
		"homelab.exposure": "private", "homelab.roles": "staff",
		"homelab.port": "8080", "homelab.title": "S",
	})), testIdentity(), false)
	if got[0].Auth != AuthSession {
		t.Errorf("Auth = %q, quer session quando a label e omitida", got[0].Auth)
	}
}

func TestServiceWithoutHomelabLabelsIsNotManaged(t *testing.T) {
	got, err := Validate(cfg(Service{Name: "infra", Image: "infra:latest", Networks: []string{"netA"}}),
		testIdentity(), false)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("gerenciados = %v, quer vazio: sem label homelab.* e infraestrutura", got)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := []struct {
		name          string
		labels        map[string]string
		wantSubstring string
	}{
		{"exposure faltando", map[string]string{"homelab.port": "8080"}, "homelab.exposure"},
		{"exposure invalida", map[string]string{"homelab.exposure": "publica", "homelab.port": "8080", "homelab.title": "S", "homelab.roles": "staff"}, "publica"},
		{"public recusada", map[string]string{"homelab.exposure": "public", "homelab.port": "8080", "homelab.title": "S", "homelab.roles": "staff"}, "dominio publico"},
		{"typo no prefixo", map[string]string{"homelab.exposue": "private", "homelab.exposure": "private", "homelab.port": "8080", "homelab.title": "S", "homelab.roles": "staff"}, "homelab.exposue"},
		{"role inexistente", map[string]string{"homelab.exposure": "private", "homelab.roles": "fantasma", "homelab.port": "8080", "homelab.title": "S"}, "fantasma"},
		{"port ausente", map[string]string{"homelab.exposure": "private", "homelab.roles": "staff", "homelab.title": "S"}, "homelab.port"},
		{"port nao numerica", map[string]string{"homelab.exposure": "private", "homelab.roles": "staff", "homelab.port": "oito", "homelab.title": "S"}, "homelab.port"},
		{"title ausente", map[string]string{"homelab.exposure": "private", "homelab.roles": "staff", "homelab.port": "8080"}, "homelab.title"},
		{"auth invalida", map[string]string{"homelab.exposure": "private", "homelab.auth": "talvez", "homelab.roles": "staff", "homelab.port": "8080", "homelab.title": "S"}, "talvez"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Validate(cfg(svc("s", c.labels)), testIdentity(), false)
			if err == nil {
				t.Fatal("esperava erro, recebeu nil")
			}
			if !strings.Contains(err.Error(), c.wantSubstring) {
				t.Errorf("erro = %q, quer conter %q", err, c.wantSubstring)
			}
		})
	}
}

func TestAuthNoneDropsTheRolesRequirement(t *testing.T) {
	got, err := Validate(cfg(svc("painel", map[string]string{
		"homelab.exposure": "private", "homelab.auth": "none",
		"homelab.port": "8080", "homelab.title": "Painel",
	})), testIdentity(), false)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if got[0].Auth != AuthNone {
		t.Errorf("Auth = %q", got[0].Auth)
	}
}

func TestInternalNeedsNeitherPortNorTitleNorRoles(t *testing.T) {
	got, err := Validate(cfg(svc("postgres", map[string]string{
		"homelab.exposure": "internal",
	})), testIdentity(), false)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if got[0].Exposure != ExposureInternal {
		t.Errorf("Exposure = %q", got[0].Exposure)
	}
}

func TestRoutedServiceMustShareANetworkWithCaddy(t *testing.T) {
	c := cfg(Service{
		Name: "solto", Image: "img:1", Networks: []string{"outra"},
		Labels: map[string]string{
			"homelab.exposure": "private", "homelab.roles": "staff",
			"homelab.port": "8080", "homelab.title": "Solto",
		},
	})
	_, err := Validate(c, testIdentity(), false)
	if err == nil || !strings.Contains(err.Error(), "rede") {
		t.Fatalf("erro = %v, quer reclamacao sobre rede compartilhada com o caddy", err)
	}
}

func TestPortalIsReservedAndRejectsExposure(t *testing.T) {
	_, err := Validate(cfg(svc("portal", map[string]string{
		"homelab.exposure": "private", "homelab.port": "8080", "homelab.title": "Portal",
	})), testIdentity(), false)
	if err == nil || !strings.Contains(err.Error(), "reservado") {
		t.Fatalf("erro = %v, quer dizer que portal e reservado", err)
	}
}

// TestPortalIsReservedAndRejectsRoles mirrors TestPortalIsReservedAndRejectsExposure
// but for homelab.roles, the other label the brief says portal must never
// carry. Without this test, deleting the homelab.roles check on the
// reserved-name path (while leaving the homelab.exposure check intact) would
// still pass every other test in this file.
func TestPortalIsReservedAndRejectsRoles(t *testing.T) {
	_, err := Validate(cfg(svc("portal", map[string]string{
		"homelab.roles": "staff", "homelab.port": "8080", "homelab.title": "Portal",
	})), testIdentity(), false)
	if err == nil || !strings.Contains(err.Error(), "reservado") {
		t.Fatalf("erro = %v, quer dizer que portal e reservado (nao leva homelab.roles)", err)
	}
}

func TestPortalNeedsPortAndTitle(t *testing.T) {
	got, err := Validate(cfg(svc("portal", map[string]string{
		"homelab.port": "8080", "homelab.title": "Portal",
	})), testIdentity(), false)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if !got[0].Reserved {
		t.Error("o servico portal deveria vir marcado como Reserved")
	}
}

func TestBuildIsRejectedOutsideDevMode(t *testing.T) {
	c := cfg(Service{
		Name: "app", Image: "img:1", Build: []byte(`{"context":"."}`),
		Networks: []string{"netA"},
		Labels: map[string]string{
			"homelab.exposure": "private", "homelab.roles": "staff",
			"homelab.port": "8080", "homelab.title": "App",
		},
	})
	if _, err := Validate(c, testIdentity(), false); err == nil ||
		!strings.Contains(err.Error(), "build") {
		t.Fatalf("erro = %v, quer recusar build: fora do modo dev", err)
	}
	if _, err := Validate(c, testIdentity(), true); err != nil {
		t.Fatalf("no modo dev build: deve ser aceito, recebeu %v", err)
	}
}

func TestAllErrorsAreReportedAtOnce(t *testing.T) {
	_, err := Validate(cfg(svc("s", map[string]string{
		"homelab.exposure": "private",
		"homelab.roles":    "fantasma",
	})), testIdentity(), false)
	if err == nil {
		t.Fatal("esperava erro")
	}
	msg := err.Error()
	for _, want := range []string{"fantasma", "homelab.port", "homelab.title"} {
		if !strings.Contains(msg, want) {
			t.Errorf("erro = %q, quer conter %q - os erros devem vir agregados", msg, want)
		}
	}
}

// TestAuthNoneWithExposurePublicIsRejected covers the fourth of the brief's
// tricky rules: auth: none plus exposure: public must always be refused.
// exposure: public is already unconditionally rejected on its own (see
// "public recusada" above), which makes it easy to implement the compound
// rule as dead code - a check against a field that never actually gets set
// to "public" because the switch that parses homelab.exposure only records
// the value for the branches it accepts. This test asserts on the specific
// compound-rule wording, not just on "some error happened", so it only
// passes if that second check is wired to a real value.
func TestAuthNoneWithExposurePublicIsRejected(t *testing.T) {
	_, err := Validate(cfg(svc("s", map[string]string{
		"homelab.exposure": "public", "homelab.auth": "none",
		"homelab.port": "8080", "homelab.title": "S",
	})), testIdentity(), false)
	if err == nil {
		t.Fatal("esperava erro")
	}
	msg := err.Error()
	if !strings.Contains(msg, "dominio publico") {
		t.Errorf("erro = %q, quer conter a rejeicao generica de exposure: public", msg)
	}
	if !strings.Contains(msg, "permitido") {
		t.Errorf("erro = %q, quer conter a rejeicao especifica de auth: none com exposure: public", msg)
	}
}

// TestAFailingServicePoisonsTheWholeApply is the single most important
// property described for this task: failing closed means one bad service
// refuses every managed service, not just its own - the previous, still
// running configuration stays authoritative until the whole new one checks
// out. Every other rejection test in this file discards Validate's first
// return value on the error path, so none of them would catch a change from
// "return nil managed services when anything is wrong" to "return the good
// services anyway, alongside the error".
func TestAFailingServicePoisonsTheWholeApply(t *testing.T) {
	c := &Config{
		Services: map[string]Service{
			"caddy": {Name: "caddy", Image: "caddy:2-alpine", Networks: []string{"netA"}},
			"bom": svc("bom", map[string]string{
				"homelab.exposure": "private", "homelab.roles": "staff",
				"homelab.port": "8080", "homelab.title": "Bom",
			}),
			"ruim": svc("ruim", map[string]string{
				"homelab.exposure": "private",
			}),
		},
	}
	got, err := Validate(c, testIdentity(), false)
	if err == nil {
		t.Fatal("esperava erro: 'ruim' esta sem homelab.port e homelab.title")
	}
	if got != nil {
		t.Errorf("got = %v, quer nil: um servico invalido deve derrubar o apply inteiro, nao so a si mesmo", got)
	}
}

func TestPortalWithoutPortOrTitleIsRejected(t *testing.T) {
	// Sem isto, remover requirePortAndTitle do bloco do portal passa na suite
	// inteira: TestPortalNeedsPortAndTitle so exercita o caminho feliz.
	for _, c := range []struct {
		name   string
		labels map[string]string
		want   string
	}{
		{"sem port", map[string]string{"homelab.title": "Portal"}, "homelab.port"},
		{"sem title", map[string]string{"homelab.port": "8080"}, "homelab.title"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Validate(cfg(svc("portal", c.labels)), testIdentity(), false)
			if err == nil {
				t.Fatal("esperava erro")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("erro = %q, quer conter %q", err, c.want)
			}
		})
	}
}

func TestInternalStillValidatesAuth(t *testing.T) {
	// A validacao de auth roda ANTES do retorno antecipado de internal. Mover
	// esse retorno para cima - um refactor plausivel de agrupamento - tornaria
	// homelab.auth codigo morto para todo servico internal, sem quebrar nada.
	_, err := Validate(cfg(svc("postgres", map[string]string{
		"homelab.exposure": "internal",
		"homelab.auth":     "talvez",
	})), testIdentity(), false)
	if err == nil || !strings.Contains(err.Error(), "talvez") {
		t.Fatalf("erro = %v, quer recusar auth invalida mesmo em servico internal", err)
	}
}

func TestErrorsAreOrderedByServiceName(t *testing.T) {
	// O spec exige erros agregados ordenados por nome de servico. Com iteracao
	// de mapa randomizada, sem o sort a ordem varia entre execucoes.
	c := cfg(svc("zebra", map[string]string{"homelab.exposure": "private"}))
	c.Services["abelha"] = svc("abelha", map[string]string{"homelab.exposure": "private"})
	_, err := Validate(c, testIdentity(), false)
	if err == nil {
		t.Fatal("esperava erro")
	}
	msg := err.Error()
	if strings.Index(msg, "abelha") > strings.Index(msg, "zebra") {
		t.Errorf("erros fora de ordem alfabetica:\n%s", msg)
	}
}

func TestServicesCollidingOnlyByCaseAreRejected(t *testing.T) {
	c := cfg(svc("App", map[string]string{
		"homelab.exposure": "private", "homelab.roles": "staff",
		"homelab.port": "8080", "homelab.title": "App",
	}))
	c.Services["app"] = svc("app", map[string]string{
		"homelab.exposure": "private", "homelab.roles": "staff",
		"homelab.port": "8081", "homelab.title": "app",
	})
	_, err := Validate(c, testIdentity(), false)
	if err == nil || !strings.Contains(err.Error(), "mesmo host") {
		t.Fatalf("erro = %v, quer recusar colisao de host por caixa", err)
	}
}

// TestAuthNoneStillValidatesCitedRoles closes the gap fixed in this round:
// homelab.roles used to only be READ (let alone validated) when
// auth=session, so a nonexistent role cited alongside auth: none passed
// silently. The label is still not required with auth: none — this only
// asserts that when it IS present, its content is checked like any other
// service.
func TestAuthNoneStillValidatesCitedRoles(t *testing.T) {
	_, err := Validate(cfg(svc("s", map[string]string{
		"homelab.exposure": "private", "homelab.auth": "none",
		"homelab.roles": "fantasma", "homelab.port": "8080", "homelab.title": "S",
	})), testIdentity(), false)
	if err == nil || !strings.Contains(err.Error(), "fantasma") {
		t.Fatalf("erro = %v, quer recusar a role inexistente mesmo com auth: none", err)
	}
}

// TestPortalMustShareANetworkWithCaddy closes the other gap: caddy/generate.go
// always routes a Reserved entry (the portal is never treated as
// internal-only, unlike every other service), but the reserved-name branch
// of validateService used to return before the sharesNetwork check — the
// only routed service without the guard against a guaranteed 502.
func TestPortalMustShareANetworkWithCaddy(t *testing.T) {
	c := cfg(Service{
		Name: "portal", Image: "img:1", Networks: []string{"outra"},
		Labels: map[string]string{"homelab.port": "8080", "homelab.title": "Portal"},
	})
	_, err := Validate(c, testIdentity(), false)
	if err == nil || !strings.Contains(err.Error(), "rede") {
		t.Fatalf("erro = %v, quer reclamacao sobre rede compartilhada com o caddy", err)
	}
}

func TestEmptyRolesMeansAnyAuthenticatedUser(t *testing.T) {
	// Vazio e diferente de ausente de proposito: vazio significa "qualquer
	// usuario autenticado", ausente e erro. Auth continua session, entao o
	// forward_auth ainda exige login - nao e rota aberta.
	got, err := Validate(cfg(svc("s", map[string]string{
		"homelab.exposure": "private", "homelab.roles": "",
		"homelab.port": "8080", "homelab.title": "S",
	})), testIdentity(), false)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if len(got[0].Roles) != 0 {
		t.Errorf("Roles = %v, quer vazio", got[0].Roles)
	}
	if got[0].Auth != AuthSession {
		t.Errorf("Auth = %q, quer session: vazio nao pode virar auth none por outro caminho", got[0].Auth)
	}
}
