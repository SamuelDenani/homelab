package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"homelab/internal/compose"
)

type fakeState struct {
	restarted, redeployed string
}

func (f *fakeState) Version() Version { return Version{Commit: "abc", Credential: true, Root: "/root"} }
func (f *fakeState) Services() ([]compose.Managed, error) {
	return []compose.Managed{{Name: "sample", Title: "Sample", Port: 8080}}, nil
}
func (f *fakeState) Status(name string) (Status, error) {
	if name != "sample" {
		return Status{}, ErrNotFound
	}
	return Status{Name: name, State: "running", Health: "healthy"}, nil
}
func (f *fakeState) Logs(_ context.Context, name string, _ int, _ bool) (io.ReadCloser, error) {
	if name != "sample" {
		return nil, ErrNotFound
	}
	return io.NopCloser(strings.NewReader("linha um\nlinha dois\n")), nil
}
func (f *fakeState) Restart(_ context.Context, name string) error  { f.restarted = name; return nil }
func (f *fakeState) Redeploy(_ context.Context, name string) error { f.redeployed = name; return nil }

func srv() (http.Handler, *fakeState) {
	f := &fakeState{}
	return NewServer(f, nil, slog.New(slog.NewTextHandler(io.Discard, nil))), f
}

func do(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestVersion(t *testing.T) {
	h, _ := srv()
	if rec := do(t, h, http.MethodGet, "/version"); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"commit":"abc","credential":true,"root":"/root"}` {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, http.MethodPost, "/version"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d", rec.Code)
	}
}

func TestListServices(t *testing.T) {
	h, _ := srv()
	rec := do(t, h, http.MethodGet, "/services")
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	var got []compose.Managed
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "sample" {
		t.Errorf("corpo = %s", rec.Body)
	}
}

func TestStatusUnknownServiceIs404(t *testing.T) {
	h, _ := srv()
	if rec := do(t, h, http.MethodGet, "/services/sumiu/status"); rec.Code != http.StatusNotFound {
		t.Errorf("codigo = %d, quer 404", rec.Code)
	}
}

func TestLogsStream(t *testing.T) {
	h, _ := srv()
	rec := do(t, h, http.MethodGet, "/services/sample/logs?tail=10")
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "linha um") {
		t.Errorf("corpo = %q", rec.Body)
	}
}

func TestRestartAndRedeploy(t *testing.T) {
	h, f := srv()
	if rec := do(t, h, http.MethodPost, "/services/sample/restart"); rec.Code != http.StatusNoContent {
		t.Fatalf("restart: codigo = %d", rec.Code)
	}
	if f.restarted != "sample" {
		t.Errorf("restarted = %q", f.restarted)
	}
	if rec := do(t, h, http.MethodPost, "/services/sample/redeploy"); rec.Code != http.StatusNoContent {
		t.Fatalf("redeploy: codigo = %d", rec.Code)
	}
	if f.redeployed != "sample" {
		t.Errorf("redeployed = %q", f.redeployed)
	}
}

func TestWriteRoutesRejectGET(t *testing.T) {
	h, _ := srv()
	if rec := do(t, h, http.MethodGet, "/services/sample/restart"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("codigo = %d, quer 405", rec.Code)
	}
}

func TestThereIsNoExecRoute(t *testing.T) {
	// A superficie precisa continuar minima: mesmo um cliente comprometido por
	// inteiro nao pode virar execucao remota de codigo no host.
	h, _ := srv()
	for _, p := range []string{"/services/sample/exec", "/exec", "/containers"} {
		if rec := do(t, h, http.MethodPost, p); rec.Code != http.StatusNotFound {
			t.Errorf("%s devolveu %d, quer 404", p, rec.Code)
		}
	}
}

// erroringServicesState embeds fakeState so every other method keeps working
// as before, and overrides only Services to fail — the shape of a broken
// compose.yml/homelab.yml, where dockerState.Services() re-resolves the
// config from disk and the resolve fails.
type erroringServicesState struct{ fakeState }

func (e *erroringServicesState) Services() ([]compose.Managed, error) {
	return nil, errors.New("configuracao invalida: servico X: homelab.port e obrigatoria")
}

// TestListServicesPropagatesResolveErrorAs500 is the fix for a real bug: with
// Services() returning only a slice, a broken config made the handler serve
// `null` with HTTP 200. The CLI decoded that into an empty slice and printed
// nothing with exit 0 — silence at exactly the moment an operator who just
// broke a label needs the loudest possible signal. A real error must reach
// the client as a real error.
func TestListServicesPropagatesResolveErrorAs500(t *testing.T) {
	h := NewServer(&erroringServicesState{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := do(t, h, http.MethodGet, "/services")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("codigo = %d, quer 500: config quebrada nao pode virar lista vazia com 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "homelab.port") {
		t.Errorf("corpo = %q, quer conter a mensagem de erro original", rec.Body.String())
	}
}
