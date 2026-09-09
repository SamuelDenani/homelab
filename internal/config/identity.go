// Package config parses and validates the two files homelabd owns:
// homelab.yml (identity) and secrets.yml. Nothing else in the system reads them.
package config

import (
	"bytes"
	"fmt"
	"net/netip"
	"os"

	"gopkg.in/yaml.v3"
)

// SecretRef is a YAML value that is either a literal string or a `!secret name`
// reference resolved against secrets.yml.
type SecretRef struct {
	Name    string // set when the value carried the !secret tag
	Literal string // set when the value was a plain string
}

func (s SecretRef) IsSecret() bool { return s.Name != "" }

func (s *SecretRef) UnmarshalYAML(node *yaml.Node) error {
	switch node.Tag {
	case "!secret":
		if node.Value == "" {
			return fmt.Errorf("!secret exige um nome")
		}
		s.Name = node.Value
	case "!!str":
		s.Literal = node.Value
	default:
		return fmt.Errorf("esperava string ou !secret, recebeu %s", node.Tag)
	}
	return nil
}

type Role struct {
	Superuser bool `yaml:"superuser"`
}

type User struct {
	Password     SecretRef `yaml:"password"`
	Roles        []string  `yaml:"roles"`
	SessionEpoch int       `yaml:"session_epoch"`
}

type Identity struct {
	Domain    string
	Registry  string
	LANCIDRs  []string
	AutoApply bool
	Roles     map[string]Role
	Users     map[string]User
}

type identityFile struct {
	Version int `yaml:"version"`
	Homelab struct {
		Domain    string   `yaml:"domain"`
		Registry  string   `yaml:"registry"`
		LANCIDRs  []string `yaml:"lan_cidrs"`
		AutoApply *bool    `yaml:"auto_apply"`
	} `yaml:"homelab"`
	Roles map[string]Role `yaml:"roles"`
	Users map[string]User `yaml:"users"`
}

// LoadIdentity reads and validates the identity file at path, returning the
// resolved domain, LAN ranges, roles and users.
func LoadIdentity(path string) (*Identity, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lendo %s: %w", path, err)
	}
	var f identityFile
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	id := &Identity{
		Domain:    f.Homelab.Domain,
		Registry:  f.Homelab.Registry,
		LANCIDRs:  f.Homelab.LANCIDRs,
		AutoApply: f.Homelab.AutoApply == nil || *f.Homelab.AutoApply,
		Roles:     f.Roles,
		Users:     f.Users,
	}
	if err := id.validate(path); err != nil {
		return nil, err
	}
	return id, nil
}

func (id *Identity) validate(path string) error {
	if id.Domain == "" {
		return fmt.Errorf("%s: homelab.domain e obrigatorio", path)
	}
	if len(id.LANCIDRs) == 0 {
		return fmt.Errorf("%s: homelab.lan_cidrs e obrigatorio", path)
	}
	for _, c := range id.LANCIDRs {
		if _, err := netip.ParsePrefix(c); err != nil {
			return fmt.Errorf("%s: homelab.lan_cidrs contem %q, que nao e um CIDR valido", path, c)
		}
	}
	if len(id.Users) == 0 {
		return fmt.Errorf("%s: e preciso ao menos um usuario", path)
	}
	for name, u := range id.Users {
		if !u.Password.IsSecret() {
			return fmt.Errorf("%s: users.%s.password deve ser uma referencia !secret, nunca texto puro", path, name)
		}
		if len(u.Roles) == 0 {
			return fmt.Errorf("%s: users.%s precisa de ao menos uma role", path, name)
		}
		for _, r := range u.Roles {
			if _, ok := id.Roles[r]; !ok {
				return fmt.Errorf("%s: users.%s referencia a role %q, que nao existe em roles", path, name, r)
			}
		}
	}
	return nil
}
