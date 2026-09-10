package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"log/slog"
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
