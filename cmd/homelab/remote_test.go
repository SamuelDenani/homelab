package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"homelab/internal/api"
)

// service answers the commands on a socket of its own.
type service struct {
	run      func(say func(string)) error
	canceled chan string
}

func (s *service) Start(string, string, api.Ask) (string, func(func(string)) error, error) {
	return "the-id", s.run, nil
}

func (s *service) Cancel(id string) bool { s.canceled <- id; return true }

func serve(t *testing.T, h http.Handler) (*http.Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}}, srv
}

func handler(s *service) http.Handler {
	return api.NewServer(nil, s, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestRemoteShowsWhatTheServiceSays(t *testing.T) {
	var out bytes.Buffer
	client, _ := serve(t, handler(&service{run: func(say func(string)) error { say("one"); say(""); say("two"); return nil }}))
	if err := remote(client, &out, "deploy", "demo", api.Ask{}); err != nil || out.String() != "one\n\ntwo\n" {
		t.Errorf("%v\n%s", err, &out)
	}
	client, _ = serve(t, handler(&service{run: func(func(string)) error { return io.ErrNoProgress }}))
	if err := remote(client, &out, "deploy", "demo", api.Ask{}); err == nil || err.Error() != io.ErrNoProgress.Error() {
		t.Errorf("err = %v", err)
	}
	if err := remote(client, &out, "restore", "demo", api.Ask{}); err == nil || !strings.Contains(err.Error(), "o servico recusou") {
		t.Errorf("err = %v", err)
	}
}

func TestRemoteNeverTakesASilentEndForSuccess(t *testing.T) {
	var srv *httptest.Server
	var client *http.Client
	client, srv = serve(t, handler(&service{run: func(say func(string)) error {
		say("subindo")
		srv.CloseClientConnections()
		return nil
	}}))
	if err := remote(client, io.Discard, "deploy", "demo", api.Ask{}); err == nil || !strings.Contains(err.Error(), "o servico parou no meio") {
		t.Errorf("err = %v", err)
	}
	client, _ = serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(api.RunHeader, "x")
		_, _ = io.WriteString(w, `{"line":"subindo"}`+"\n")
	}))
	if err := remote(client, io.Discard, "deploy", "demo", api.Ask{}); err == nil || !strings.Contains(err.Error(), "o servico parou no meio") {
		t.Errorf("err = %v", err)
	}
	client, _ = serve(t, http.NotFoundHandler())
	if err := remote(client, io.Discard, "deploy", "demo", api.Ask{}); err == nil || !strings.Contains(err.Error(), "self-update") {
		t.Errorf("err = %v", err)
	}
}

func TestInterruptAsksToStopAndWaits(t *testing.T) {
	s := &service{canceled: make(chan string, 1)}
	s.run = func(say func(string)) error {
		if err := syscall.Kill(syscall.Getpid(), syscall.SIGINT); err != nil {
			return err
		}
		select {
		case id := <-s.canceled:
			say("canceled " + id)
			say("back")
			return io.ErrNoProgress
		case <-time.After(10 * time.Second):
			return nil
		}
	}
	client, _ := serve(t, handler(s))
	var out bytes.Buffer
	if err := remote(client, &out, "deploy", "demo", api.Ask{}); err == nil || out.String() != "canceled the-id\nback\n" {
		t.Errorf("%v\n%s", err, &out)
	}
}
