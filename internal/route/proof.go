package route

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"time"
)

const (
	closed = http.StatusForbidden          // what the snippet says to a device it does not know
	noApp  = http.StatusMisdirectedRequest // what Caddy says for a name without an app
)

// answer is the status that came back, or why none did.
type answer struct {
	code int
	err  error
}

func (a answer) String() string {
	if a.err != nil {
		return "nao respondeu: " + a.err.Error()
	}
	return fmt.Sprintf("respondeu %d", a.code)
}

// opens tells whether the app itself answered a device that may come in.
func (a answer) opens() bool {
	switch a.code {
	case 0, closed, noApp, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return false
	}
	return true
}

// lets tells whether a device that nobody knows got past the snippet.
func (a answer) lets() bool { return a.code != 0 && a.code != closed && a.code != noApp }

// asBrowser is what a browser says of itself when somebody opens an address.
// An app may refuse a page to whoever does not say it, with the same 403 as the
// snippet.
var asBrowser = map[string]string{
	"Accept":         "text/html,*/*",
	"Sec-Fetch-Dest": "document",
	"Sec-Fetch-Mode": "navigate",
	"Sec-Fetch-Site": "none",
}

// ask opens the name through Caddy on the loopback, the way a browser does,
// saying that it comes from the device, by the header of the PROXY protocol, or
// saying nothing.
func (g *Gateway) ask(ctx context.Context, name string, device netip.Addr) answer {
	ctx, cancel := context.WithTimeout(ctx, g.Timeout)
	defer cancel()
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(g.Port)))
		if err == nil && device.IsValid() {
			if _, err = fmt.Fprintf(conn, "PROXY TCP4 %s 127.0.0.1 40000 443\r\n", device); err != nil {
				conn.Close()
			}
		}
		return conn, err
	}
	in, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+name+"/", nil)
	if err != nil {
		return answer{err: err}
	}
	for header, value := range asBrowser {
		in.Header.Set(header, value)
	}
	client := http.Client{
		Transport:     &http.Transport{DialContext: dial, DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: g.Roots}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	out, err := client.Do(in)
	if err != nil {
		var failed *url.Error
		if errors.As(err, &failed) {
			err = failed.Err // without the address, which the message has
		}
		return answer{err: err}
	}
	defer out.Body.Close()
	_, _ = io.CopyN(io.Discard, out.Body, 64<<10)
	return answer{code: out.StatusCode}
}

// proof asks once from each side. open is set when anybody gets in.
func (g *Gateway) proof(ctx context.Context, name string, ip netip.Addr) (open bool, err error) {
	if stranger := g.ask(ctx, name, netip.Addr{}); stranger.lets() {
		return true, fmt.Errorf("%s abre para qualquer aparelho, porque o homelab_app do Caddy nao recusa ninguem: a um estranho ele %s", name, stranger)
	} else if stranger.code != closed {
		return false, fmt.Errorf("%s nao ficou pronto: a um estranho o Caddy %s, e devia ser %d", name, stranger, closed)
	}
	if device := g.ask(ctx, name, ip); !device.opens() {
		return false, fmt.Errorf("%s nao abriu: a um aparelho da tailnet ele %s", name, device)
	}
	return false, nil
}

// prove repeats the proof until it is good. Caddy takes a moment to reload, so
// when somebody could already get in by what was there before, being open only
// counts once that moment has passed.
func (g *Gateway) prove(ctx context.Context, name string, ip netip.Addr, known bool) (open bool, err error) {
	start := time.Now()
	for limit := start.Add(g.Limit); ; {
		open, err = g.proof(ctx, name, ip)
		if err == nil || open && (known || time.Since(start) > g.Limit/3) {
			return open, err
		}
		if !g.pause(ctx, limit) {
			return open, errors.Join(ctx.Err(), err)
		}
	}
}

// pause waits for the next try, unless there is no time for one.
func (g *Gateway) pause(ctx context.Context, limit time.Time) bool {
	if time.Now().Add(g.Every).After(limit) {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(g.Every):
		return true
	}
}
