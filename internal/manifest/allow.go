package manifest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Allow is what the owner of the machine lets one app reach outside its own
// folder. It lives in the app list, never in the app's repo.
type Allow struct {
	LANPorts  []int    // host ports open to the network
	HostPaths []string // host folders, mounted read-only
	Devices   []string
	CapAdd    []string
	GPU       bool
	Names     []string // fixed names of volumes, networks and containers
	Public    []string // front.host values that may go to the internet
	Catalog   bool     // reads how every app of the machine is
}

// Entry is what the app list says about the app being read.
type Entry struct {
	Key   string
	Allow Allow
	// SecretsProject says whether the list names where the app's secrets are.
	SecretsProject bool
}

// Need is something the app asks for that only the app list can grant.
type Need struct {
	Problem
	Allow string // the line that grants it, as in "lan_ports: [1883]"
}

func (n Need) String() string {
	return fmt.Sprintf("precisa de allow.%s (%s)", n.Allow, n.Problem)
}

// need records something liftable. With no app list it is only a need; with
// one, it is a problem unless the list grants it.
func (r *report) need(granted func(Allow) bool, allow, field, format string, a ...any) {
	p := Problem{field, fmt.Sprintf(format, a...)}
	switch {
	case r.entry == nil:
		if n := (Need{p, allow}); !slices.Contains(r.needs, n) {
			r.needs = append(r.needs, n)
		}
	case !granted(r.entry.Allow):
		r.refuse(field, "%s. Libera: allow.%s", p.Message, allow)
	}
}

// refuse is add without repeating a line, for rules that see the same item more
// than once (a port open in tcp and in udp, say).
func (r *report) refuse(field, format string, a ...any) {
	if p := (Problem{field, fmt.Sprintf(format, a...)}); !slices.Contains(r.problems, p) {
		r.problems = append(r.problems, p)
	}
}

// normalCap writes a capability the way Docker compares it.
func normalCap(s string) string { return strings.TrimPrefix(strings.ToUpper(s), "CAP_") }

// inList writes one item as a YAML list, quoted only when it has to be, so that
// a line of output is always one line.
func inList(s string) string { return "[" + plain(s) + "]" }

func plain(s string) string {
	if plainItem.MatchString(s) {
		return s
	}
	return strconv.Quote(s)
}
