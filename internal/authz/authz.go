// Package authz answers one question: may this user reach this service right
// now? It is pure logic on purpose — no HTTP, no I/O — because it is the
// security boundary of the whole system and pure logic can be tested
// exhaustively and cheaply.
//
// Every path that is not an explicit Allow denies. A view that does not exist,
// a user that no longer exists, a service the view does not know: all deny.
package authz

import "homelab/internal/portalview"

type Decision int

// DenyUnknownService sits at iota 0 on purpose: the zero value of Decision
// must be a deny, never Allow. A caller that forgets to assign a Decision, or
// a struct field left unset, then reads as a denial instead of silently
// granting access. Reordering these constants breaks that guarantee — see
// TestDecisionZeroValueIsNotAllow.
const (
	DenyUnknownService Decision = iota
	DenyNoSession
	DenyForbidden
	Allow
)

func (d Decision) String() string {
	switch d {
	case Allow:
		return "allow"
	case DenyNoSession:
		return "deny_no_session"
	case DenyForbidden:
		return "deny_forbidden"
	default:
		return "deny_unknown_service"
	}
}

// Decide also returns the user's effective roles, which the caller puts in
// X-Homelab-Roles. They are read from the view on every call, never from the
// token: revoking a role has to take effect on the next request.
func Decide(v *portalview.View, user string, epoch int, hasSession bool, service string) (Decision, []string) {
	if v == nil {
		return DenyUnknownService, nil
	}
	var svc *portalview.Service
	for i := range v.Services {
		if v.Services[i].Name == service {
			svc = &v.Services[i]
			break
		}
	}
	if svc == nil {
		return DenyUnknownService, nil
	}
	if svc.Auth == "none" {
		return Allow, nil
	}
	if !hasSession {
		return DenyNoSession, nil
	}
	u, ok := v.Users[user]
	if !ok || u.SessionEpoch != epoch {
		return DenyNoSession, nil
	}
	for _, r := range u.Roles {
		if v.Roles[r].Superuser {
			return Allow, u.Roles
		}
	}
	if len(svc.Roles) == 0 {
		return Allow, u.Roles
	}
	for _, want := range svc.Roles {
		for _, have := range u.Roles {
			if want == have {
				return Allow, u.Roles
			}
		}
	}
	return DenyForbidden, u.Roles
}
