package deploy

import (
	"context"
	"crypto/x509"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// front is an https server that stands in front of an app.
func front(t *testing.T, handler http.HandlerFunc) (address string, roots *x509.CertPool) {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	roots = x509.NewCertPool()
	roots.AddCert(server.Certificate())
	return server.URL, roots
}

func hang(_ http.ResponseWriter, in *http.Request) { <-in.Context().Done() }

func status(code int) http.HandlerFunc {
	return func(out http.ResponseWriter, _ *http.Request) { out.WriteHeader(code) }
}

func TestAnswers(t *testing.T) {
	t.Parallel()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refuses := "https://" + closed.Addr().String()
	closed.Close()
	silent, err := net.Listen("tcp", "127.0.0.1:0") // accepts, and never does its part of the TLS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { silent.Close() })

	serve := func(handler http.HandlerFunc) (string, Checks) {
		address, roots := front(t, handler)
		return address, Checks{Timeout: 500 * time.Millisecond, Roots: roots}
	}
	for name, c := range map[string]struct {
		handler   http.HandlerFunc
		address   string
		untrusted bool
		connected bool
		reason    string
	}{
		"200":                {handler: status(200), connected: true},
		"502":                {handler: status(502), connected: true, reason: "respondeu 502"},
		"204":                {handler: status(204), connected: true, reason: "respondeu 204"},
		"redirect":           {handler: func(out http.ResponseWriter, in *http.Request) { http.Redirect(out, in, "/there", 302) }, connected: true, reason: "respondeu 302"},
		"never answers":      {handler: hang, connected: true, reason: "conectou, mas nao respondeu em 500ms"},
		"hangs up":           {handler: func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, connected: true, reason: "conectou, mas a resposta nao veio"},
		"refuses":            {address: refuses, reason: "nao conectou: "},
		"no TLS":             {address: "https://" + silent.Addr().String(), reason: "nao conectou em 500ms"},
		"wrong certificate":  {handler: status(200), untrusted: true, reason: "nao conectou: "},
		"name with no owner": {address: "https://nobody.invalid", reason: "nao conectou"},
		"endless body": {handler: func(out http.ResponseWriter, in *http.Request) {
			for in.Context().Err() == nil {
				_, _ = out.Write(make([]byte, 4096))
			}
		}, connected: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			address, checks := c.address, Checks{Timeout: 500 * time.Millisecond}
			if c.handler != nil {
				address, checks = serve(c.handler)
			}
			if c.untrusted {
				checks.Roots = x509.NewCertPool()
			}
			x := checks.ask(context.Background(), address)
			if x.connected != c.connected || !strings.HasPrefix(x.reason, c.reason) || x.ok() != (c.reason == "") {
				t.Errorf("answer = %+v", x)
			}
			if strings.Contains(x.reason, "https://") {
				t.Errorf("the address is in the reason: %s", x.reason)
			}
		})
	}
}

func TestWhatIsAsked(t *testing.T) {
	t.Parallel()
	var lock sync.Mutex
	var from []string
	var tries int
	address, roots := front(t, func(out http.ResponseWriter, in *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		tries++
		from = append(from, in.RemoteAddr)
		if in.Method != http.MethodGet || in.Header.Get("Cache-Control") != "no-cache" || in.Header.Get("Cookie") != "" {
			t.Errorf("%s with %v", in.Method, in.Header)
		}
		http.SetCookie(out, &http.Cookie{Name: "a", Value: "b"})
		if tries < 3 {
			out.WriteHeader(503)
		}
	})
	c := Checks{Timeout: 5 * time.Second, Retry: time.Millisecond, Roots: roots}
	answers, err := c.before(context.Background(), []string{address})
	if err != nil || !answers[address].ok() || tries != 3 {
		t.Errorf("%+v, %v after %d tries", answers, err, tries)
	}
	if slices.Sort(from); len(slices.Compact(from)) != 3 {
		t.Errorf("a connection was used again: %v", from)
	}
	tries = -10
	if answers, _ = c.before(context.Background(), []string{address}); answers[address].reason != "respondeu 503" || tries != -7 {
		t.Errorf("%+v after %d tries", answers, tries+10)
	}
}

// The network going away later does not excuse what the app had answered.
func TestTheLastOneThatConnectedCounts(t *testing.T) {
	t.Parallel()
	server := httptest.NewUnstartedServer(nil)
	server.Config.Handler = http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
		out.WriteHeader(502)
		go server.Listener.Close()
	})
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	c := Checks{Timeout: 5 * time.Second, Every: 50 * time.Millisecond, Limit: 500 * time.Millisecond, Roots: roots}
	answers, err := c.after(context.Background(), []string{server.URL})
	if x := answers[server.URL]; err != nil || x.reason != "respondeu 502" {
		t.Errorf("answer = %+v, %v", x, err)
	}
}

func TestAddressesAreAskedAtTheSameTime(t *testing.T) {
	t.Parallel()
	address, roots := front(t, hang)
	var addresses []string
	for _, path := range strings.Split("abcdefghij", "") {
		addresses = append(addresses, address+"/"+path)
	}
	c := Checks{Timeout: 200 * time.Millisecond, Retry: time.Millisecond, Roots: roots}
	start := time.Now()
	if answers, err := c.before(context.Background(), addresses); err != nil || len(answers) != 10 {
		t.Errorf("%v, %v", answers, err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %s", took)
	}
}

// behind puts the app behind a front that looks at the version that is up.
func (w *world) behind(answer func(version string, out http.ResponseWriter, in *http.Request)) (address string) {
	w.Helper()
	address, roots := front(w.T, func(out http.ResponseWriter, in *http.Request) {
		answer(w.cat("app", "/version"), out, in)
	})
	w.d.Checks = Checks{Timeout: 5 * time.Second, Retry: 50 * time.Millisecond, Every: 200 * time.Millisecond, Limit: 2 * time.Second, Roots: roots}
	return address
}

func (w *world) checking(addresses ...string) string {
	return strings.Replace(w.withData(), "title: Demo", "title: Demo, checks: [\""+strings.Join(addresses, `", "`)+"\"]", 1)
}

func TestVersionThatStopsAnswering(t *testing.T) {
	w := newWorld(t)
	address := w.behind(func(version string, out http.ResponseWriter, in *http.Request) {
		if strings.Contains(version, "closed") && in.URL.Path == "/a" {
			out.WriteHeader(502)
		}
	})
	v1 := w.commit(map[string]string{"compose.yaml": w.checking(address+"/a", address+"/b"), "conf/text": "one"})
	w.must(w.deploy())
	v2 := w.commit(map[string]string{"version": "v2 closed"})
	w.fails(w.deploy(), "respondia antes da troca, e agora nao: "+address+"/a respondeu 502\n", "Voltou para a versao "+short(v1), "Os enderecos dela voltaram a responder")
	w.equal("version", w.cat("app", "/version"), "v1")
	s := w.state()
	if s.Failure == nil || s.Failure.Commit != v2 || !strings.Contains(s.Failure.Reason, address+"/a respondeu 502") || len(s.Unanswered) != 0 || s.Swap != nil {
		t.Errorf("state = %+v", s)
	}
	if strings.Contains(w.out.String(), "ainda nao cuida") {
		t.Errorf("output:\n%s", w.out)
	}
	// It is the version that is to blame, and not the data.
	if len(w.snapshots()) != 1 {
		t.Errorf("copies = %+v", w.snapshots())
	}
}

func TestAddressThatWasAlreadyOut(t *testing.T) {
	w := newWorld(t)
	address := w.behind(func(version string, out http.ResponseWriter, in *http.Request) {
		if in.URL.Path == "/out" {
			out.WriteHeader(502)
		}
	})
	w.commit(map[string]string{"compose.yaml": w.checking(address+"/out", address), "conf/text": "one"})
	for _, version := range []string{"v1", "v2"} { // nothing answers before the first one
		w.out.Reset()
		w.commit(map[string]string{"version": version, "notes.md": version})
		w.must(w.deploy())
		w.equal("version", w.cat("app", "/version"), version)
		if out := w.out.String(); !strings.Contains(out, "aviso: "+address+"/out respondeu 502, mas ja nao respondia") {
			t.Errorf("output:\n%s", out)
		}
		if s := w.state(); len(s.Unanswered) != 1 || s.Unanswered[0].URL != address+"/out" || s.Unanswered[0].Reason != "respondeu 502" || s.Failure != nil {
			t.Errorf("state = %+v", s)
		}
	}
	w.commit(map[string]string{"compose.yaml": w.withData()})
	w.must(w.deploy())
	if s := w.state(); len(s.Unanswered) != 0 {
		t.Errorf("state = %+v", s)
	}
}

func TestNetworkThatFailsKeepsTheNewVersion(t *testing.T) {
	w := newWorld(t)
	var server *httptest.Server
	server = httptest.NewUnstartedServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
		if w.cat("app", "/version") == "v1" {
			go server.Listener.Close() // the way in goes away after this answer
		}
	}))
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	w.commit(map[string]string{"compose.yaml": w.withData(), "conf/text": "one"})
	w.must(w.deploy())
	w.d.Checks = Checks{Timeout: 5 * time.Second, Retry: 50 * time.Millisecond, Every: 100 * time.Millisecond, Limit: time.Second, Roots: roots}
	w.commit(map[string]string{"compose.yaml": w.checking(server.URL), "version": "v2"})
	w.must(w.deploy())
	w.equal("version", w.cat("app", "/version"), "v2")
	if s := w.state(); len(s.Unanswered) != 1 || !strings.HasPrefix(s.Unanswered[0].Reason, "nao conectou") {
		t.Errorf("state = %+v", s)
	}
}

func TestAddressThatTakesTwoTries(t *testing.T) {
	w := newWorld(t)
	var lock sync.Mutex
	seen := map[string]int{}
	address := w.behind(func(version string, out http.ResponseWriter, _ *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		if seen[version]++; seen[version]%2 == 1 {
			out.WriteHeader(503)
		}
	})
	w.commit(map[string]string{"compose.yaml": w.checking(address), "conf/text": "one"})
	w.must(w.deploy())
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	w.commit(map[string]string{"version": "v3"})
	w.must(w.rollback())
	if lock.Lock(); seen["v1"] != 6 || seen["v2"] != 4 {
		t.Errorf("tries = %v", seen)
	}
	lock.Unlock()
	if s := w.state(); len(s.Unanswered) != 0 {
		t.Errorf("state = %+v", s)
	}
}

func TestGoodDeployDoesNotWait(t *testing.T) {
	w := newWorld(t)
	var lock sync.Mutex
	asked := 0
	address := w.behind(func(string, http.ResponseWriter, *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		asked++
	})
	w.d.Checks.Every, w.d.Checks.Limit = time.Hour, 2*time.Hour
	fake := w.bitwarden()
	fake.HasSecrets(w.secret("A", "a"))
	compose := strings.Replace(w.with("secrets: [A]", "A"), "title: Demo", "title: Demo, checks: [\""+address+"\"]", 1)
	w.commit(map[string]string{"compose.yaml": compose, "conf/text": "one"})
	count := func(what string, want int) {
		t.Helper()
		lock.Lock()
		defer lock.Unlock()
		if asked != want {
			t.Errorf("%s: asked %d times, want %d", what, asked, want)
		}
		asked = 0
	}
	w.must(w.deploy())
	count("first", 1)
	w.commit(map[string]string{"version": "v2"})
	w.must(w.deploy())
	count("another version", 2)
	w.commit(map[string]string{"notes.md": "words"})
	w.must(w.deploy())
	count("only the commit", 0)
	fake.HasSecrets(w.secret("A", "b"))
	w.must(w.deploy())
	count("another value", 2)
}

func TestCancelledWhileChecking(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	address := w.behind(func(version string, out http.ResponseWriter, _ *http.Request) {
		if version == "v2" {
			out.WriteHeader(502)
			cancel()
		}
	})
	w.d.Checks.Limit = time.Hour
	v1 := w.commit(map[string]string{"compose.yaml": w.checking(address), "conf/text": "one"})
	w.must(w.deploy())
	w.commit(map[string]string{"version": "v2"})
	w.fails(w.d.Deploy(ctx, w.key, w.appsFile), "o comando foi interrompido", "Voltou para a versao "+short(v1))
	w.equal("version", w.cat("app", "/version"), "v1")
}
