package config

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

type Secrets map[string]string

// LoadSecrets refuses a file readable by anyone but its owner. On the Pi this
// is a real control; note that a bind mount from macOS would not enforce it,
// which is why secrets.yml lives inside the VM.
func LoadSecrets(path string) (Secrets, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("lendo %s: %w", path, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("%s deve ter modo 0600, esta %04o", path, perm)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lendo %s: %w", path, err)
	}
	s := Secrets{}
	if err := yaml.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// yaml.v3 decodes `key:` with no value into an empty string without
	// erroring. In a file whose sole purpose is holding secrets, an empty
	// password or token by omission is a security bug. This rejects both
	// `key:` and `key: ""` -- a map[string]string cannot tell them apart,
	// and an intentionally empty secret is not a real use case.
	for name, v := range s {
		if v == "" {
			return nil, fmt.Errorf("%s: o segredo %q esta vazio", path, name)
		}
	}
	return s, nil
}

func (s Secrets) Resolve(ref SecretRef) (string, error) {
	if !ref.IsSecret() {
		return ref.Literal, nil
	}
	v, ok := s[ref.Name]
	if !ok {
		return "", fmt.Errorf("segredo %q nao existe em secrets.yml", ref.Name)
	}
	return v, nil
}

// Materialize writes exactly the named secrets into dir with mode 0600 and
// removes anything else already there, so a secret dropped from compose.yml
// stops existing on disk. Only secrets the Compose file references are written;
// user password hashes never touch the filesystem.
func (s Secrets) Materialize(dir string, names []string) error {
	// RuntimeDirectory only exists once systemd has started homelabd, and
	// MkdirAll applies the same mode to every directory it has to create,
	// parent included. A manual `homelab apply` during bootstrap - before the
	// service was ever enabled - is the first command an operator runs, so
	// this call can be the one that creates /run/homelab itself.
	//
	// The parent is created 0750 on purpose, matching RuntimeDirectoryMode in
	// homelabd.service: siblings another process has to reach - portal.json,
	// the API socket - must not end up behind a 0700 the operator never
	// chose. Only the secrets directory itself, created next, stays 0700:
	// nothing but this process needs to read what's in it.
	if parent := filepath.Dir(dir); parent != "" && parent != "." {
		if err := os.MkdirAll(parent, 0o750); err != nil {
			return fmt.Errorf("criando %s: %w", parent, err)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("criando %s: %w", dir, err)
	}
	// Fail closed: confirm every requested name exists in s BEFORE writing
	// any file. The likeliest failure is a name compose.yml references that
	// is missing from secrets.yml -- a configuration error -- and in that
	// case the tmpfs directory must never end up half-updated: some secrets
	// written, others left at their old (possibly rotated or revoked) value
	// because the loop never reached them, and stale files never cleaned up
	// because the function returned before reaching that step.
	for _, n := range names {
		if _, ok := s[n]; !ok {
			return fmt.Errorf("compose.yml referencia o segredo %q, que nao existe em secrets.yml", n)
		}
	}

	wanted := make(map[string]bool, len(names))
	for _, n := range names {
		wanted[n] = true
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s[n]), 0o600); err != nil {
			return fmt.Errorf("materializando o segredo %q: %w", n, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("lendo %s: %w", dir, err)
	}
	for _, e := range entries {
		if !wanted[e.Name()] {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return fmt.Errorf("removendo segredo obsoleto %q: %w", e.Name(), err)
			}
		}
	}
	return nil
}
