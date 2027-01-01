package route

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
)

// What needs a Caddy is tested with the deploy.

func TestWhereANameLeads(t *testing.T) {
	gone := &net.DNSError{IsNotFound: true}
	for name, c := range map[string]struct {
		ips  string
		err  error
		want string
	}{
		"in the tailnet":              {ips: "100.64.0.9", want: "100.64.0.9"},
		"the last one of the range":   {ips: "100.127.255.254", want: "100.127.255.254"},
		"with its IPv6":               {ips: "fd7a:115c:a1e0::9 100.64.0.9", want: "100.64.0.9"},
		"mapped":                      {ips: "::ffff:100.64.0.9", want: "100.64.0.9"},
		"just out of the range":       {ips: "100.128.0.1", want: "ja tem dono"},
		"on the internet":             {ips: "192.0.2.1", want: "ja tem dono"},
		"in both":                     {ips: "100.64.0.9 192.0.2.1", want: "ja tem dono"},
		"on the internet by IPv6":     {ips: "100.64.0.9 2001:db8::1", want: "ja tem dono"},
		"this very machine":           {ips: "127.0.0.1", want: "ja tem dono"},
		"only IPv6":                   {ips: "fd7a:115c:a1e0::9", want: "ainda nao aponta"},
		"nowhere":                     {err: gone, want: "ainda nao existe no DNS"},
		"and nobody could be reached": {err: errors.New("timeout"), want: "o DNS nao respondeu"},
	} {
		g := &Gateway{Settings: Settings{Resolve: func(context.Context, string) (all []netip.Addr, _ error) {
			for _, ip := range strings.Fields(c.ips) {
				all = append(all, netip.MustParseAddr(ip))
			}
			return all, c.err
		}}}
		ip, err := g.resolve(context.Background(), "panel.example.test")
		got := ip.String()
		if err != nil {
			got = err.Error()
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestReasonOfARefusal(t *testing.T) {
	for said, want := range map[string]string{
		`{"level":"info","msg":"using config from file"}` + "\n" + `{"level":"error","msg":"adapting config using caddyfile: ambiguous site definition: panel.example.test"}`: "ambiguous site definition: panel.example.test",
		"Error: adapting config using caddyfile: /etc/caddy/devices.caddy:5: unrecognized directive: me@example.test":                                                         "/etc/caddy/devices.caddy:5: unrecognized directive: ***",
		`{"level":"error","msg":"loading","error":"invalid IP address: '100.64.0.9/99' or fd7a:115c:a1e0::9 of \"me@example.test\""}`:                                         `loading: invalid IP address: '***/99' or *** of "***"`,
	} {
		if got := refusal(said); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
