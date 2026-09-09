package api

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The brief's own test suite (server_test.go) never exercises Listen: it
// tests the http.Handler entirely through httptest, which never touches a
// real socket file. That leaves the one piece of this package with an actual
// security requirement — "cria o socket com modo 0660" — completely
// unverified. These tests close that gap.

// shortTempDir returns a temp directory with a short path. t.TempDir() uses
// macOS's TMPDIR, which produces paths around 112 bytes and overflows the
// 104-byte sun_path limit for AF_UNIX addresses on macOS — a test built on
// t.TempDir() would pass on Linux (108-byte limit, and t.TempDir() lands
// under /tmp there) and fail on macOS. /tmp itself is short on both.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestListenCreatesSocketWithMode0660(t *testing.T) {
	sockPath := filepath.Join(shortTempDir(t), "homelabd.sock")

	l, err := Listen(sockPath)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer l.Close()

	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat no socket: %v", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("modo = %v, nao e um socket", info.Mode())
	}
	if perm := info.Mode().Perm(); perm != 0o660 {
		t.Errorf("permissao do socket = %o, quer 0660", perm)
	}
}

func TestListenReplacesStaleSocket(t *testing.T) {
	sockPath := filepath.Join(shortTempDir(t), "homelabd.sock")

	// Simula o arquivo deixado por uma execucao anterior que morreu sem
	// limpar o proprio socket.
	if err := os.WriteFile(sockPath, []byte("obsoleto"), 0o644); err != nil {
		t.Fatalf("preparando socket obsoleto: %v", err)
	}

	l, err := Listen(sockPath)
	if err != nil {
		t.Fatalf("Listen com socket obsoleto presente: %v", err)
	}
	defer l.Close()

	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat no socket: %v", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		t.Errorf("arquivo obsoleto nao foi substituido por um socket de verdade")
	}
}

func TestListenServesOverTheSocket(t *testing.T) {
	sockPath := filepath.Join(shortTempDir(t), "homelabd.sock")

	h, _ := srv()
	l, err := Listen(sockPath)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer l.Close()

	// Mirrors the real caller: Listen only creates the socket, the caller
	// builds the *http.Server with the handler and serves it explicitly. A
	// bare http.Server{} (Handler left nil) would silently fall back to
	// http.DefaultServeMux and this test would get 404 for everything.
	httpSrv := &http.Server{Handler: h}
	srvErrs := make(chan error, 1)
	go func() { srvErrs <- httpSrv.Serve(l) }()

	client := http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}

	resp, err := client.Get("http://unix/services")
	if err != nil {
		t.Fatalf("GET sobre o socket unix: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("codigo = %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "relatorios") {
		t.Errorf("corpo = %s", body)
	}

	l.Close()
	<-srvErrs
}
