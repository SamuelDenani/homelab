package session

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// The brief's original test key ("chave-de-teste-com-tamanho-ok!!") is 31
// bytes, one short of minKeyLen (32) — it would make Issue refuse every
// token minted through mgr(), which is used by nearly every test below.
// Extended by one byte to actually clear the guard it is meant to exercise.
func mgr() *Manager { return NewManager([]byte("chave-de-teste-com-tamanho-ok!!!"), time.Hour) }

func TestIssueThenVerifyRoundTrips(t *testing.T) {
	m := mgr()
	tok, err := m.Issue("samuel", 3)
	if err != nil {
		t.Fatal(err)
	}
	user, epoch, err := m.Verify(tok)
	if err != nil {
		t.Fatalf("Verify retornou erro: %v", err)
	}
	if user != "samuel" || epoch != 3 {
		t.Errorf("user=%q epoch=%d, quer user=\"samuel\" epoch=3", user, epoch)
	}
}

func TestVerifyRejectsATamperedPayload(t *testing.T) {
	// The signature is the only thing standing between a cookie and a
	// privilege escalation: swapping the username in the payload must be
	// rejected.
	m := mgr()
	tok, _ := m.Issue("casa", 1)
	parts := strings.SplitN(tok, ".", 2)
	if len(parts) != 2 {
		t.Fatalf("formato inesperado: %q", tok)
	}
	forged, _ := mgr().Issue("admin", 1)
	forgedPayload := strings.SplitN(forged, ".", 2)[0]
	if _, _, err := m.Verify(forgedPayload + "." + parts[1]); !errors.Is(err, ErrTampered) {
		t.Fatalf("erro = %v, quer ErrTampered: payload trocado com a assinatura antiga", err)
	}
}

func TestVerifyRejectsAnotherKey(t *testing.T) {
	tok, _ := NewManager([]byte("outra-chave-completamente-diferente"), time.Hour).Issue("samuel", 1)
	if _, _, err := mgr().Verify(tok); !errors.Is(err, ErrTampered) {
		t.Fatalf("erro = %v, quer ErrTampered", err)
	}
}

func TestVerifyRejectsExpired(t *testing.T) {
	m := mgr()
	m.Now = func() time.Time { return time.Now().Add(-2 * time.Hour) }
	tok, _ := m.Issue("samuel", 1)
	m.Now = time.Now
	if _, _, err := m.Verify(tok); !errors.Is(err, ErrExpired) {
		t.Fatalf("erro = %v, quer ErrExpired", err)
	}
}

func TestVerifyRejectsGarbage(t *testing.T) {
	for _, tok := range []string{"", "semponto", "a.b", "....", "!!!.???"} {
		if _, _, err := mgr().Verify(tok); err == nil {
			t.Errorf("Verify(%q) aceitou lixo", tok)
		}
	}
}

func TestIssueRefusesAShortKey(t *testing.T) {
	// A short key is the kind of configuration mistake that goes unnoticed
	// and undermines the whole guarantee. Fail closed, in the constructor.
	if _, err := NewManager([]byte("curta"), time.Hour).Issue("samuel", 1); err == nil {
		t.Fatal("esperava recusa de chave curta")
	}
}

func TestVerifyRefusesAShortKey(t *testing.T) {
	// Issue refuses to mint a token with a short key, so Verify can only be
	// exercised by building a token by hand — reproducing exactly what Issue
	// would have produced if it hadn't refused. A Manager built with a
	// one-byte key must not authenticate anyone, even holding a signature
	// that Manager itself would call valid: the guard belongs to the whole
	// Manager, not just to Issue.
	m := &Manager{Key: []byte("curta"), TTL: time.Hour, Now: time.Now}
	b, err := json.Marshal(payload{U: "samuel", E: 1, X: m.Now().Add(m.TTL).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString(b)
	tok := enc + "." + m.sign([]byte(enc))
	if _, _, err := m.Verify(tok); !errors.Is(err, ErrTampered) {
		t.Fatalf("erro = %v, quer ErrTampered: chave curta deve ser recusada mesmo com assinatura valida", err)
	}
}

func TestVerifyRejectsAPayloadThatIsNotJSON(t *testing.T) {
	// A validly-signed payload that fails to parse must come back as
	// ErrTampered, not ErrExpired. If json.Unmarshal's error were ignored,
	// the struct would stay zero-valued (X == 0), which the expiry check
	// would read as a session from 1970 and report as expired — the wrong
	// sentinel for the wrong reason. The two errors exist so the login
	// handler can tell a lapsed session from a forged one; this path must
	// not blur that line.
	m := mgr()
	enc := base64.RawURLEncoding.EncodeToString([]byte("isto nao e json"))
	tok := enc + "." + m.sign([]byte(enc))
	_, _, err := m.Verify(tok)
	if !errors.Is(err, ErrTampered) {
		t.Fatalf("erro = %v, quer ErrTampered: payload valido em base64 mas invalido em json", err)
	}
	if errors.Is(err, ErrExpired) {
		t.Fatalf("erro = %v, nao pode ser ErrExpired: payload que nao parseia nao e uma sessao expirada", err)
	}
}

func TestTokenCarriesNoAuthorization(t *testing.T) {
	// The cookie carries identity, never authorization: revoking access has
	// to take effect on the next request, not the next login. If a role
	// leaked into the token, it would become frozen authorization.
	tok, _ := mgr().Issue("samuel", 3)
	for _, forbidden := range []string{"admin", "casa", "role", "superuser"} {
		if strings.Contains(strings.ToLower(tok), forbidden) {
			t.Errorf("token contem %q: autorizacao nao pode viajar no cookie", forbidden)
		}
	}
}

func TestTokenPayloadHasOnlyIdentityFields(t *testing.T) {
	// The substring check above only catches a leaked value that happens to
	// stay readable through base64 — it would miss a field like Role int or
	// Perms []string, or even Role string = "admin", since base64 does not
	// preserve substrings of the JSON it encodes. Decoding the payload and
	// checking its exact key set catches any added field regardless of what
	// value it carries.
	tok, err := mgr().Issue("samuel", 3)
	if err != nil {
		t.Fatal(err)
	}
	enc, _, ok := strings.Cut(tok, ".")
	if !ok {
		t.Fatalf("formato inesperado: %q", tok)
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"u": true, "e": true, "x": true}
	for k := range fields {
		if !allowed[k] {
			t.Errorf("payload tem campo inesperado %q: so identidade (u, e, x) pode viajar no token", k)
		}
	}
	if len(fields) != len(allowed) {
		t.Errorf("payload tem %d campos, quer exatamente %d (u, e, x)", len(fields), len(allowed))
	}
}
