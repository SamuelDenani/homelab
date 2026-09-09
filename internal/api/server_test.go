package api

import (
	"context"
	"encoding/json"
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

func (f *fakeState) Services() []compose.Managed {
	return []compose.Managed{{Name: "relatorios", Title: "Relatorios", Port: 8080}}
}
func (f *fakeState) Status(name string) (Status, error) {
	if name != "relatorios" {
		return Status{}, ErrNotFound
	}
	return Status{Name: name, State: "running", Health: "healthy", MemoryPeak: 42}, nil
}
func (f *fakeState) Logs(_ context.Context, name string, _ int, _ bool) (io.ReadCloser, error) {
	if name != "relatorios" {
		return nil, ErrNotFound
	}
	return io.NopCloser(strings.NewReader("linha um\nlinha dois\n")), nil
}
func (f *fakeState) Restart(_ context.Context, name string) error  { f.restarted = name; return nil }
func (f *fakeState) Redeploy(_ context.Context, name string) error { f.redeployed = name; return nil }

func srv() (http.Handler, *fakeState) {
	f := &fakeState{}
	return NewServer(f, slog.New(slog.NewTextHandler(io.Discard, nil))), f
}

func do(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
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
	if len(got) != 1 || got[0].Name != "relatorios" {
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
	rec := do(t, h, http.MethodGet, "/services/relatorios/logs?tail=10")
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "linha um") {
		t.Errorf("corpo = %q", rec.Body)
	}
}

func TestRestartAndRedeploy(t *testing.T) {
	h, f := srv()
	if rec := do(t, h, http.MethodPost, "/services/relatorios/restart"); rec.Code != http.StatusNoContent {
		t.Fatalf("restart: codigo = %d", rec.Code)
	}
	if f.restarted != "relatorios" {
		t.Errorf("restarted = %q", f.restarted)
	}
	if rec := do(t, h, http.MethodPost, "/services/relatorios/redeploy"); rec.Code != http.StatusNoContent {
		t.Fatalf("redeploy: codigo = %d", rec.Code)
	}
	if f.redeployed != "relatorios" {
		t.Errorf("redeployed = %q", f.redeployed)
	}
}

func TestWriteRoutesRejectGET(t *testing.T) {
	h, _ := srv()
	if rec := do(t, h, http.MethodGet, "/services/relatorios/restart"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("codigo = %d, quer 405", rec.Code)
	}
}

func TestThereIsNoExecRoute(t *testing.T) {
	// A superficie precisa continuar minima: mesmo um portal comprometido por
	// inteiro nao pode virar execucao remota de codigo no host.
	h, _ := srv()
	for _, p := range []string{"/services/relatorios/exec", "/exec", "/containers"} {
		if rec := do(t, h, http.MethodPost, p); rec.Code != http.StatusNotFound {
			t.Errorf("%s devolveu %d, quer 404", p, rec.Code)
		}
	}
}
