// Package portalview is the one-way channel from homelabd to the portal.
//
// homelabd is the only process that reads homelab.yml and secrets.yml. The
// portal is the process exposed to the network, so it gets a resolved view
// instead: exactly what it needs, and nothing else. Only user password hashes
// cross; every other secret stays behind.
package portalview

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"homelab/internal/compose"
	"homelab/internal/config"
)

type Role struct {
	Superuser bool `json:"superuser"`
}

type User struct {
	PasswordHash string   `json:"password_hash"`
	Roles        []string `json:"roles"`
	SessionEpoch int      `json:"session_epoch"`
}

type Service struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Icon        string   `json:"icon,omitempty"`
	Description string   `json:"description,omitempty"`
	Auth        string   `json:"auth"`
	Roles       []string `json:"roles"`
	Reserved    bool     `json:"reserved"`
}

type View struct {
	Domain   string          `json:"domain"`
	Roles    map[string]Role `json:"roles"`
	Users    map[string]User `json:"users"`
	Services []Service       `json:"services"`
}

// Build resolves everything the portal needs out of the two files only
// homelabd may read. It fails closed: a user whose !secret does not resolve
// must never turn into a user with an empty password hash in the view.
func Build(id *config.Identity, secrets config.Secrets, managed []compose.Managed) (*View, error) {
	v := &View{
		Domain: id.Domain,
		Roles:  make(map[string]Role, len(id.Roles)),
		Users:  make(map[string]User, len(id.Users)),
	}
	for name, r := range id.Roles {
		v.Roles[name] = Role{Superuser: r.Superuser}
	}
	for name, u := range id.Users {
		hash, err := secrets.Resolve(u.Password)
		if err != nil {
			return nil, fmt.Errorf("resolvendo a senha de %q: %w", name, err)
		}
		v.Users[name] = User{PasswordHash: hash, Roles: u.Roles, SessionEpoch: u.SessionEpoch}
	}
	for _, m := range managed {
		// internal has no Caddy route: listing it would show the operator a
		// link that does not exist.
		if m.Exposure == compose.ExposureInternal {
			continue
		}
		v.Services = append(v.Services, Service{
			Name: m.Name, Title: m.Title, Icon: m.Icon, Description: m.Description,
			Auth: string(m.Auth), Roles: m.Roles, Reserved: m.Reserved,
		})
	}
	return v, nil
}

// Write installs the view atomically: the portal may read at any moment, and
// a half-written file would parse as a missing user or an empty catalog. The
// temp file is written into the same directory as the final path, so the
// rename that follows never crosses a filesystem boundary.
func Write(path string, v *View) error {
	// The view's directory is not guaranteed to exist before this runs - a
	// manual `homelab apply` during bootstrap, before systemd's
	// RuntimeDirectory has ever been created, is the first command an
	// operator runs. 0750 matches lockApply (internal/apply/apply.go) and
	// Materialize (internal/config/secrets.go): siblings another process has
	// to reach - the API socket, the Caddy dir - must not end up behind a
	// 0700 the operator never chose.
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("criando %s: %w", dir, err)
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("serializando a view: %w", err)
	}
	tmp := path + ".novo"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("escrevendo %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("instalando %s: %w", path, err)
	}
	return nil
}

// Load reads back a view written by Write. A missing file is always an
// error: an absent view must never be treated as an empty one, which would
// turn every login into a silent failure instead of a loud one.
func Load(path string) (*View, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lendo %s: %w", path, err)
	}
	var v View
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &v, nil
}
