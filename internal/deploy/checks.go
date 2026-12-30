package deploy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const configHashLabel = "com.docker.compose.config-hash"

// Checks says how the addresses of an app are asked for, around a swap.
type Checks struct {
	Timeout time.Duration  // for one answer
	Retry   time.Duration  // between the three tries before the swap
	Every   time.Duration  // between tries after it
	Limit   time.Duration  // how long all the tries after it may take
	Roots   *x509.CertPool // nil for the ones of the system
}

func defaultChecks() Checks {
	return Checks{Timeout: 10 * time.Second, Retry: 2 * time.Second, Every: 5 * time.Second, Limit: 2 * time.Minute}
}

// Unanswered is an address that gave no 200 after the last swap, and did not
// make the version go back.
type Unanswered struct {
	URL    string    `json:"url"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

// answer is what came of asking for an address: 200 has no reason.
type answer struct {
	reason    string
	connected bool // it got as far as the app, or what is in front of it
}

func (x answer) ok() bool { return x.reason == "" }

// ask sends one request, from a connection of its own, and follows nothing.
func (c Checks) ask(ctx context.Context, address string) answer {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	var x answer
	// With https, a connection is only had once the TLS is done.
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { x.connected = true }})
	in, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		x.reason = "nao e um endereco"
		return x
	}
	in.Header.Set("Cache-Control", "no-cache")
	client := http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: c.Roots}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	out, err := client.Do(in)
	if err == nil {
		_, _ = io.CopyN(io.Discard, out.Body, 64<<10)
		out.Body.Close()
		if out.StatusCode != http.StatusOK {
			x.reason = fmt.Sprintf("respondeu %d", out.StatusCode)
		}
		return x
	}
	var failed *url.Error
	if errors.As(err, &failed) {
		err = failed.Err // without the address, which goes in the message anyway
	}
	switch {
	case !x.connected && ctx.Err() != nil:
		x.reason = fmt.Sprintf("nao conectou em %s", c.Timeout)
	case !x.connected:
		x.reason = fmt.Sprintf("nao conectou: %s", err)
	case ctx.Err() != nil:
		x.reason = fmt.Sprintf("conectou, mas nao respondeu em %s", c.Timeout)
	default:
		x.reason = fmt.Sprintf("conectou, mas a resposta nao veio: %s", err)
	}
	return x
}

// until asks for each address, all at the same time, until it gives a 200 or
// more says that it is enough. Of the tries that failed, the last one that
// connected is the one that counts: a network that fails later does not take
// back what the app had answered.
func (c Checks) until(ctx context.Context, addresses []string, pause time.Duration, more func(tries int) bool) (map[string]answer, error) {
	answers := map[string]answer{}
	var lock sync.Mutex
	var all sync.WaitGroup
	for _, address := range addresses {
		all.Add(1)
		go func() {
			defer all.Done()
			var last answer
			for tries := 1; ; tries++ {
				if now := c.ask(ctx, address); now.ok() || now.connected || !last.connected {
					last = now
				}
				if last.ok() || !more(tries) {
					break
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(pause):
				}
			}
			lock.Lock()
			defer lock.Unlock()
			answers[address] = last
		}()
	}
	all.Wait()
	return answers, ctx.Err()
}

// before asks up to three times, with nothing stopped yet.
func (c Checks) before(ctx context.Context, addresses []string) (map[string]answer, error) {
	return c.until(ctx, addresses, c.Retry, func(tries int) bool { return tries < 3 })
}

// after gives them the time that a version that just came up may take.
func (c Checks) after(ctx context.Context, addresses []string) (map[string]answer, error) {
	limit := time.Now().Add(c.Limit)
	return c.until(ctx, addresses, c.Every, func(int) bool { return time.Now().Add(c.Every).Before(limit) })
}

// touches reports whether putting r up would change any container. It is asked
// of Compose, because a secret that changed is nowhere else to be seen.
func (a *app) touches(ctx context.Context, r, back *release) bool {
	if back == nil || back.Fingerprint != r.Fingerprint {
		return true
	}
	// With the same fingerprint, what is in src is the same too, and the path
	// is part of what Compose compares.
	out, err := a.compose(ctx, r, filepath.Join(a.dir, src), filepath.Join(a.dir, overrideFile), "config", "--hash", "*")
	if err != nil {
		return true
	}
	running, err := a.containers(ctx)
	if err != nil {
		return true
	}
	missing := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		service, hash, _ := strings.Cut(strings.TrimSpace(line), " ")
		missing[service] = hash
	}
	hashes := map[string]string{}
	for service, hash := range missing {
		hashes[service] = hash
	}
	for _, c := range running {
		if !c.State.Running || c.Config.Labels[configHashLabel] != hashes[c.service()] {
			return true
		}
		delete(missing, c.service())
	}
	return len(missing) > 0
}

// answeredBefore finds out which addresses of the new version answer while the
// old one is still up. The others cannot tell a good version from a bad one.
func (a *app) answeredBefore(ctx context.Context, r, back *release) (map[string]answer, error) {
	if back == nil {
		return map[string]answer{}, nil // nobody answered before the first one
	}
	return a.Checks.before(ctx, r.manifest.Checks)
}

// verify asks for the addresses with the new version up. The error is for one
// that answered before and now gives a wrong answer; everything else only gets
// said, because it is not the version's doing, or nobody can tell.
func (a *app) verify(ctx context.Context, r *release, before map[string]answer) error {
	var had, others []string
	for _, address := range r.manifest.Checks {
		if x, asked := before[address]; asked && x.ok() {
			had = append(had, address)
		} else {
			others = append(others, address)
		}
	}
	if len(had) > 0 {
		a.say("conferindo os enderecos do app")
	}
	now, err := a.Checks.after(ctx, had)
	if err != nil {
		return err
	}
	var wrong []string
	a.state.Unanswered = nil
	for _, address := range had {
		switch x := now[address]; {
		case x.ok():
		case x.connected:
			wrong = append(wrong, fmt.Sprintf("%s %s", address, x.reason))
		default:
			a.unanswered(address, x.reason, "e a versao nova fica, porque a falha nao parece ser dela")
		}
	}
	if len(wrong) > 0 {
		slices.Sort(wrong)
		return fmt.Errorf("respondia antes da troca, e agora nao: %s", strings.Join(wrong, "; "))
	}
	if now, err = a.Checks.before(ctx, others); err != nil {
		return err
	}
	for _, address := range others {
		if x := now[address]; !x.ok() {
			a.unanswered(address, x.reason, "mas ja nao respondia antes da troca")
		}
	}
	return nil
}

func (a *app) unanswered(address, reason, but string) {
	a.say("aviso: %s %s, %s", address, reason, but)
	a.state.Unanswered = append(a.state.Unanswered, Unanswered{URL: address, Reason: reason, At: time.Now().UTC()})
}

// verifyBack says whether the addresses answer again with the old version.
// Nothing goes back because of it.
func (a *app) verifyBack(ctx context.Context, before map[string]answer) string {
	var had, still []string
	for address, x := range before {
		if x.ok() {
			had = append(had, address)
		}
	}
	if len(had) == 0 {
		return ""
	}
	slices.Sort(had)
	now, err := a.Checks.after(ctx, had)
	if err != nil {
		return "" // it was a Ctrl+C, and the app is already up
	}
	a.state.Unanswered = nil
	for _, address := range had {
		if x := now[address]; !x.ok() {
			still = append(still, fmt.Sprintf("%s %s", address, x.reason))
			a.state.Unanswered = append(a.state.Unanswered, Unanswered{URL: address, Reason: x.reason, At: time.Now().UTC()})
		}
	}
	if err := a.save(); err != nil {
		a.say("aviso: %s", err)
	}
	if len(still) > 0 {
		return "\nMas nem com ela os enderecos voltaram a responder: " + strings.Join(still, "; ")
	}
	return "\nOs enderecos dela voltaram a responder"
}
