package portal

import (
	"net/http"
	"strings"

	"homelab/internal/authz"
	"homelab/internal/portalview"
)

type catalogData struct {
	Title     string
	Dominio   string
	Usuario   string
	Roles     string
	Servicos  []portalview.Service
	Superuser bool
}

// sessionUser resolves the caller from the session cookie, or writes the
// redirect/denial itself and returns ok=false. It is the one place the
// cookie-then-verify-then-epoch dance lives: catalog needs it here, and a
// later task's diagnostics page needs the exact same resolution, so both
// call this instead of each keeping its own copy.
//
// Fail closed at every step: no view means no page (503, not an empty
// catalog), no cookie or a cookie that does not verify or an epoch that no
// longer matches all mean no session — the login page, never a sidebar
// rendered for nobody.
func (s *Server) sessionUser(w http.ResponseWriter, r *http.Request) (v *portalview.View, user string, epoch int, ok bool) {
	v = s.view()
	if v == nil {
		http.Error(w, "configuracao indisponivel", http.StatusServiceUnavailable)
		return nil, "", 0, false
	}
	c, err := r.Cookie(CookieName)
	if err != nil {
		http.Redirect(w, r, "/login", http.StatusFound)
		return nil, "", 0, false
	}
	user, epoch, err = s.opts.Sessions.Verify(c.Value)
	if err != nil {
		http.Redirect(w, r, "/login", http.StatusFound)
		return nil, "", 0, false
	}
	u, exists := v.Users[user]
	if !exists || u.SessionEpoch != epoch {
		http.Redirect(w, r, "/login", http.StatusFound)
		return nil, "", 0, false
	}
	return v, user, epoch, true
}

// visibleServices runs the exact same authorization decision the proxy runs
// through verify, so the sidebar can never offer a link that would then
// 403 — and can never hide a service the user can actually reach. The
// portal itself (Reserved) is left out: it is the page the user is already
// on, and linking to it from its own sidebar would only be noise.
func (s *Server) visibleServices(v *portalview.View, user string, epoch int, hasSession bool) []portalview.Service {
	var out []portalview.Service
	for _, svc := range v.Services {
		if svc.Reserved {
			continue
		}
		if d, _ := authz.Decide(v, user, epoch, hasSession, svc.Name); d == authz.Allow {
			out = append(out, svc)
		}
	}
	return out
}

// catalog serves "/", the page every logged-in user lands on: a sidebar
// listing only the tools their roles actually reach.
func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	v, user, epoch, ok := s.sessionUser(w, r)
	if !ok {
		return
	}
	s.render(w, http.StatusOK, "catalog.html", catalogData{
		Title:    "ferramentas",
		Dominio:  v.Domain,
		Usuario:  user,
		Roles:    strings.Join(v.Users[user].Roles, ", "),
		Servicos: s.visibleServices(v, user, epoch, true),
		// isSuperuser (diag.go) is the exact same check /diag itself gates
		// on. visibleServices already guarantees this sidebar never offers
		// a service link that would then 403 (see its own doc comment) -
		// the /diag link is held to that identical promise here, instead of
		// being the one link on the page that is an exception to it.
		Superuser: isSuperuser(v, user),
	})
}
