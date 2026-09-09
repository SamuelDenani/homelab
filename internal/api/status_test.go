package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

// These fill three gaps left by the brief's server_test.go:
//
//   - TestStatusUnknownServiceIs404 only exercises the error path of
//     GET /services/{name}/status; no test ever decodes a *successful*
//     status response, so a bug that silently dropped or mis-keyed a field
//     in that JSON body would pass the given suite.
//   - No test exercises GET /services/{name}/logs for an unknown service:
//     TestLogsStream only covers the happy path.
//   - TestWriteRoutesRejectGET only checks /restart; /redeploy uses the same
//     mechanism but was never itself asserted.

func TestStatusSuccess(t *testing.T) {
	h, _ := srv()
	rec := do(t, h, http.MethodGet, "/services/relatorios/status")
	if rec.Code != http.StatusOK {
		t.Fatalf("codigo = %d", rec.Code)
	}
	var got Status
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := Status{Name: "relatorios", State: "running", Health: "healthy", MemoryPeak: 42}
	if got != want {
		t.Errorf("status = %+v, quer %+v", got, want)
	}
}

func TestLogsUnknownServiceIs404(t *testing.T) {
	h, _ := srv()
	if rec := do(t, h, http.MethodGet, "/services/sumiu/logs"); rec.Code != http.StatusNotFound {
		t.Errorf("codigo = %d, quer 404", rec.Code)
	}
}

func TestRedeployRouteRejectsGET(t *testing.T) {
	h, _ := srv()
	rec := do(t, h, http.MethodGet, "/services/relatorios/redeploy")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("codigo = %d, quer 405", rec.Code)
	}
	if allow := rec.Header().Get("Allow"); allow != "POST" {
		t.Errorf("Allow = %q, quer \"POST\"", allow)
	}
}
