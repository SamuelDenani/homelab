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
	"homelab/internal/hostconfig"
)

// SecretSource reads secrets. A variable it does not have, or has empty, is
// left out of the result. hide gets anything else that no message may show.
type SecretSource interface {
	Fetch(ctx context.Context, key string, project apps.SecretsProject, variables []string, hide func(string)) (map[string]string, error)
}

// ConfigSource reads settings. A variable it does not have is left out.
type ConfigSource interface {
	Fetch(ctx context.Context, repo string, variables []string) (map[string]string, error)
}

// fill sets the environment of the version going up and of the one to go back
// to. Either may be nil. They go together so that the secret manager, which
// limits how often it is asked, is asked once for both. A version that was up
// before keeps the settings it had.
func (a *app) fill(ctx context.Context, up, back *release) error {
	var releases []*release
	for _, r := range []*release{up, back} {
		if r != nil {
			releases = append(releases, r)
		}
	}
	var missing []string
	if up != nil && !up.stored {
		var err error
		if missing, err = a.fetchConfig(ctx, up); err != nil {
			return err
		}
	}
	if err := a.fetchSecrets(ctx, releases); err != nil {
		return err
	}
	for _, r := range releases {
		webHost := ""
		if a.gateway != nil && r.manifest.Web != nil {
			webHost = r.manifest.Web.Host + "." + a.domain
		}
		catalog := ""
		if a.listed.Allow.Catalog {
			catalog = a.catalogDir()
		}
		r.setEnv(a.Hostname, webHost, catalog, a.secret)
	}

	if up != nil {
		if missing = append(a.missingSecrets(up), missing...); len(missing) > 0 {
			return final(errors.New(strings.Join(missing, "\n")))
		}
	}
	if back != nil {
		if missing := a.missingSecrets(back); len(missing) > 0 {
			return final(fmt.Errorf("nao daria para voltar para a versao %s, que e a atual: %s\nmantenha o nome antigo no Bitwarden ate a versao nova subir", short(back.Commit), strings.Join(missing, "\n")))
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
		return final(errors.New("o app lista segredo, mas a lista de apps nao tem o secrets_project dele"))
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

// fetchConfig sets the settings of a new version, and says, line by line, how
// to give it the ones it cannot go without.
func (a *app) fetchConfig(ctx context.Context, r *release) (missing []string, err error) {
	required, optional := r.manifest.Config, r.manifest.OptionalConfig
	if len(required)+len(optional) == 0 {
		return nil, nil
	}
	repo := a.listed.Repo
	found, err := a.Config.Fetch(ctx, repo, slices.Concat(required, optional))
	if errors.Is(err, hostconfig.ErrNoEnvironment) {
		none := fmt.Sprintf("o environment %s nao existe em %s, ou o login do gh nao o ve", hostconfig.Environment, repo)
		current := a.state.current()
		switch {
		case len(required) > 0:
			missing = append(missing, none+". Para criar:", fmt.Sprintf("  gh api --method PUT repos/%s/environments/%s", repo, hostconfig.Environment))
		case current != nil && len(current.Config) > 0:
			return nil, final(fmt.Errorf("%s. A versao que esta no ar subiu com configuracao de la, entao nada mudou", none))
		default:
			a.say("aviso: %s", none)
		}
	} else if err != nil {
		return nil, err
	}

	r.Config = map[string]string{}
	var commands []string
	for _, name := range required {
		value, ok := found[name]
		switch {
		case !ok:
			commands = append(commands, fmt.Sprintf("  gh variable set %s --env %s --repo %s --body <valor>", name, hostconfig.Environment, repo))
		case value == hostconfig.Off:
			r.Config[name] = ""
		default:
			r.Config[name] = value
		}
	}
	for _, name := range optional {
		if value, ok := found[name]; ok && value == hostconfig.Off {
			r.off = append(r.off, name)
		} else if ok {
			r.Config[name] = value
		}
	}
	if len(commands) > 0 {
		missing = append(append(missing, "falta configuracao no GitHub:"), commands...)
	}
	return missing, nil
}

// setEnv writes what the version's compose file sees, and nothing else: each
// name comes only from the source its list says. webHost is empty for an app
// without an address, and catalog for one that may not read it: these do not get
// the variable at all.
func (r *release) setEnv(hostname, webHost, catalog string, secrets map[string]string) {
	host := sha256.Sum256([]byte(hostname))
	r.env = []string{
		"HOMELAB_HOST_ID=" + hex.EncodeToString(host[:])[:12],
		// The attestation Docker adds by default gives the same build another
		// id every time, and every container would be recreated.
		"BUILDX_NO_DEFAULT_ATTESTATIONS=1",
	}
	if webHost != "" {
		r.env = append(r.env, "HOMELAB_WEB_HOST="+webHost)
	}
	if catalog != "" {
		r.env = append(r.env, "HOMELAB_CATALOG="+catalog)
	}
	add := func(values map[string]string, lists ...[]string) {
		for _, name := range slices.Concat(lists...) {
			if value, ok := values[name]; ok {
				r.env = append(r.env, name+"="+value)
			}
		}
	}
	add(secrets, r.manifest.Secrets, r.manifest.OptionalSecrets)
	add(r.Config, r.manifest.Config, r.manifest.OptionalConfig)
}

// has reports whether the variable got a value.
func (r *release) has(name string) bool {
	return slices.ContainsFunc(r.env, func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
}

// missingSecrets says which ones the version cannot go without, by the name
// they have in Bitwarden.
func (a *app) missingSecrets(r *release) []string {
	var names []string
	for _, name := range r.manifest.Secrets {
		if !r.has(name) {
			names = append(names, a.listed.SecretsProject.SecretName(a.key, name))
		}
	}
	if len(names) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("faltam segredos, ou estao vazios, no projeto %s do Bitwarden: %s", a.listed.SecretsProject.Name, strings.Join(names, ", "))}
}
