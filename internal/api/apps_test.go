package api

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeApps struct {
	asked     []string
	lines     []string
	err       error
	stopping  bool
	ended     chan struct{}
	cancelled []string
}

func (f *fakeApps) Start(command, app string, ask Ask) (string, func(func(string)) error, error) {
	if f.stopping {
		return "", nil, ErrStopping
	}
	b, _ := json.Marshal(ask)
	f.asked = append(f.asked, command+" "+app+" "+string(b))
	return "the-id", func(say func(string)) error {
		if f.ended != nil {
			defer close(f.ended)
		}
		for _, l := range f.lines {
			say(l)
		}
		return f.err
	}, nil
}

func (f *fakeApps) Cancel(id string) bool {
	f.cancelled = append(f.cancelled, id)
	return id == "the-id"
}

func appServer(f *fakeApps) http.Handler {
	return NewServer(&fakeState{}, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func post(h http.Handler, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	return rec
}

func TestCommandOnAnApp(t *testing.T) {
	for body, c := range map[string]struct {
		path, asked string
		err         error
		last        string
	}{
		"":                               {"/apps/demo/deploy", `deploy demo {}`, nil, `{"done":true}`},
		"{}":                             {"/apps/demo/rollback", `rollback demo {}`, errors.New("one\ntwo"), `{"done":true,"error":"one\ntwo"}`},
		`{"snapshot":"x-1","yes":true}`:  {"/apps/demo/restore", `restore demo {"snapshot":"x-1","yes":true}`, nil, `{"done":true}`},
		`{"snapshot":"x-1","yes":false}`: {"/apps/demo/restore", `restore demo {"snapshot":"x-1"}`, nil, `{"done":true}`},
		`{"commit":"abc","yes":true}`:    {"/apps/demo/adopt", `adopt demo {"yes":true,"commit":"abc"}`, nil, `{"done":true}`},
	} {
		f := &fakeApps{lines: []string{"first", "second"}, err: c.err}
		rec := post(appServer(f), c.path, body)
		want := `{"line":"first"}` + "\n" + `{"line":"second"}` + "\n" + c.last + "\n"
		if rec.Code != http.StatusOK || rec.Body.String() != want || rec.Header().Get(RunHeader) != "the-id" {
			t.Errorf("%s %s: %d, %q, %s", c.path, body, rec.Code, rec.Header().Get(RunHeader), rec.Body)
		}
		if len(f.asked) != 1 || f.asked[0] != c.asked {
			t.Errorf("asked = %q, want %q", f.asked, c.asked)
		}
	}
}

// Whoever reaches the socket must not be able to bring anything of their own.
func TestAsksThatAreRefused(t *testing.T) {
	for name, c := range map[string][2]string{
		"a list":                   {"/apps/demo/deploy", `{"apps":"/tmp/apps.yml"}`},
		"a path":                   {"/apps/demo/deploy", `{"path":"/tmp"}`},
		"a value":                  {"/apps/demo/deploy", `{"env":{"A":"b"}}`},
		"a commit":                 {"/apps/demo/deploy", `{"commit":"abc"}`},
		"a copy where there isn't": {"/apps/demo/rollback", `{"snapshot":"x"}`},
		"a commit in a restore":    {"/apps/demo/restore", `{"snapshot":"x","commit":"abc"}`},
		"a copy to adopt":          {"/apps/demo/adopt", `{"snapshot":"x"}`},
		"yes where there isn't":    {"/apps/demo/deploy", `{"yes":true}`},
		"no copy":                  {"/apps/demo/restore", `{"yes":true}`},
		"two objects":              {"/apps/demo/deploy", `{} {}`},
		"not JSON":                 {"/apps/demo/deploy", `yes`},
		"another type":             {"/apps/demo/restore", `{"snapshot":["x"]}`},
		"too long":                 {"/apps/demo/restore", `{"snapshot":"` + strings.Repeat("x", maxAsk) + `"}`},
		"an app that is a path":    {"/apps/..%2F..%2Fetc/deploy", ``},
		"an app in capitals":       {"/apps/Demo/deploy", ``},
	} {
		f := &fakeApps{}
		if rec := post(appServer(f), c[0], c[1]); rec.Code != http.StatusBadRequest || len(f.asked) > 0 {
			t.Errorf("%s: %d %s, asked %q", name, rec.Code, rec.Body, f.asked)
		}
	}
	f := &fakeApps{stopping: true}
	if rec := post(appServer(f), "/apps/demo/deploy", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("stopping: %d", rec.Code)
	}
	for _, path := range []string{"/apps/demo/remove", "/apps/demo"} {
		if rec := post(appServer(f), path, ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	if rec := do(t, appServer(f), http.MethodGet, "/apps/demo/deploy"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", rec.Code)
	}
}

func TestCancel(t *testing.T) {
	h := appServer(&fakeApps{})
	for id, want := range map[string]int{"the-id": http.StatusNoContent, "other": http.StatusNotFound} {
		if rec := do(t, h, http.MethodDelete, "/runs/"+id); rec.Code != want {
			t.Errorf("%s: %d", id, rec.Code)
		}
	}
}

// The command goes to its end without the client.
func TestClientThatLeaves(t *testing.T) {
	f := &fakeApps{ended: make(chan struct{})}
	for range 20000 {
		f.lines = append(f.lines, strings.Repeat("x", 100))
	}
	srv := httptest.NewServer(appServer(f))
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "POST /apps/demo/deploy HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || !strings.Contains(line, "200") {
		t.Fatalf("%q, %v", line, err)
	}
	conn.Close()
	select {
	case <-f.ended:
	case <-time.After(20 * time.Second):
		t.Error("the command is stuck on a client that left")
	}
}
