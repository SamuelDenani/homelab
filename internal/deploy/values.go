package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"homelab/internal/apps"
)

// SecretSource reads secrets. A variable it does not have, or has empty, is
// left out of the result. hide gets anything else that no message may show.
type SecretSource interface {
	Fetch(ctx context.Context, key string, project apps.SecretsProject, variables []string, hide func(string)) (map[string]string, error)
}

// ConfigSource reads settings, on the same terms.
type ConfigSource interface {
	Fetch(ctx context.Context, repo string, variables []string) (map[string]string, error)
}

// NoConfig has none, so an app that needs any does not go up.
type NoConfig struct{}

func (NoConfig) Fetch(context.Context, string, []string) (map[string]string, error) { return nil, nil }

// fill sets the environment of the version going up and of the one to go back
// to. Either may be nil. They go together so that the secret manager, which
// limits how often it is asked, is asked once for both.
func (a *app) fill(ctx context.Context, up, back *release) error {
	var releases []*release
	for _, r := range []*release{up, back} {
		if r != nil {
			releases = append(releases, r)
		}
	}
	if err := a.fetchSecrets(ctx, releases); err != nil {
		return err
	}
	for _, r := range releases {
		config, err := a.fetchConfig(ctx, r)
		if err != nil {
			return err
		}
		r.setEnv(a.Hostname, a.secret, config)
	}

	if up != nil {
		if missing := a.missing(up); len(missing) > 0 {
			return errors.New(strings.Join(missing, "\n"))
		}
	}
	if back != nil {
		if missing := a.missing(back); len(missing) > 0 {
			return fmt.Errorf("nao daria para voltar para a versao %s, que e a atual: %s\nmantenha o nome antigo onde estava ate a versao nova subir", short(back.Commit), strings.Join(missing, "\n"))
		}
	}
	return nil
}

// fetchSecrets asks for the secrets that nobody asked for yet.
func (a *app) fetchSecrets(ctx context.Context, releases []*release) error {
	var names []string
	for _, r := range releases {
		for _, name := range slices.Concat(r.manifest.Secrets, r.manifest.OptionalSecrets) {
			if !a.asked[name] && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	project := a.listed.SecretsProject
	if project == nil {
		return errors.New("o app lista segredo, mas a lista de apps nao tem o secrets_project dele")
	}
	found, err := a.Secrets.Fetch(ctx, a.key, *project, names, func(s string) { a.remember(map[string]string{"": s}) })
	if err != nil {
		return err
	}
	a.remember(found)
	for _, name := range names {
		a.asked[name] = true
		if value, ok := found[name]; ok {
			a.secret[name] = value
		}
	}
	return nil
}

func (a *app) fetchConfig(ctx context.Context, r *release) (map[string]string, error) {
	names := slices.Concat(r.manifest.Config, r.manifest.OptionalConfig)
	if len(names) == 0 {
		return nil, nil
	}
	found, err := a.Config.Fetch(ctx, a.listed.Repo, names)
	a.remember(found)
	return found, err
}

// setEnv writes what the version's compose file sees, and nothing else: each
// name comes only from the source its list says.
func (r *release) setEnv(hostname string, secrets, config map[string]string) {
	host := sha256.Sum256([]byte(hostname))
	r.env = []string{
		"HOMELAB_HOST_ID=" + hex.EncodeToString(host[:])[:12],
		// The attestation Docker adds by default gives the same build another
		// id every time, and every container would be recreated.
		"BUILDX_NO_DEFAULT_ATTESTATIONS=1",
	}
	add := func(values map[string]string, lists ...[]string) {
		for _, name := range slices.Concat(lists...) {
			if value, ok := values[name]; ok {
				r.env = append(r.env, name+"="+value)
			}
		}
	}
	add(secrets, r.manifest.Secrets, r.manifest.OptionalSecrets)
	add(config, r.manifest.Config, r.manifest.OptionalConfig)
}

// has reports whether the variable got a value.
func (r *release) has(name string) bool {
	return slices.ContainsFunc(r.env, func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
}

// missing says, one line for each source, what the version cannot go without.
func (a *app) missing(r *release) []string {
	without := func(names []string) (out []string) {
		for _, name := range names {
			if !r.has(name) {
				out = append(out, name)
			}
		}
		return out
	}
	var lines []string
	if names := without(r.manifest.Secrets); len(names) > 0 {
		for i, name := range names {
			names[i] = a.listed.SecretsProject.SecretName(a.key, name)
		}
		lines = append(lines, fmt.Sprintf("faltam segredos, ou estao vazios, no projeto %s do Bitwarden: %s", a.listed.SecretsProject.Name, strings.Join(names, ", ")))
	}
	if names := without(r.manifest.Config); len(names) > 0 {
		lines = append(lines, "o app precisa de valores que o deploy ainda nao busca: "+strings.Join(names, ", "))
	}
	return lines
}
