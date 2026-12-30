// Package secrets reads the values of an app's secrets from Bitwarden Secrets
// Manager, through its `bws` CLI. It only ever reads, and what it reads stays
// in memory.
package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"homelab/internal/apps"
	"homelab/internal/tool"
)

// tokenFile is the name systemd gives the access token in the folder of the
// service's credentials.
const tokenFile = "bws-access-token"

type Bitwarden struct {
	Credentials string // the folder that systemd fills in, only for the service
	Path        string // where to look for bws
	Home        string
	Timeout     time.Duration
}

func FromEnvironment() Bitwarden {
	return Bitwarden{
		Credentials: os.Getenv("CREDENTIALS_DIRECTORY"),
		Path:        os.Getenv("PATH"),
		Home:        os.Getenv("HOME"),
		Timeout:     30 * time.Second,
	}
}

// Fetch returns the value of each variable that the project has for the app.
// One that is not there, or is empty, is left out. hide gets the token before
// it goes anywhere.
func (b Bitwarden) Fetch(ctx context.Context, key string, project apps.SecretsProject, variables []string, hide func(string)) (map[string]string, error) {
	token, err := b.token()
	if err != nil {
		return nil, err
	}
	hide(token)
	id := project.ID
	if id == "" {
		if id, err = b.find(ctx, project, token); err != nil {
			return nil, err
		}
	}
	out, err := b.run(ctx, project, token, "secret", "list", id)
	if err != nil {
		return nil, err
	}

	// A pointer tells `null` from an empty list. The cause of an error stays
	// out of the message, because it may quote what was read.
	var all *[]struct{ Key, Value string }
	if err := json.Unmarshal(out, &all); err != nil || all == nil {
		return nil, fmt.Errorf("a resposta do bws para o projeto %s nao e uma lista de segredos", project.Name)
	}
	wanted := map[string]string{}
	for _, variable := range variables {
		wanted[project.SecretName(key, variable)] = variable
	}
	values, seen, repeated := map[string]string{}, map[string]bool{}, []string{}
	for _, secret := range *all {
		variable, ours := wanted[secret.Key]
		if !ours {
			continue
		}
		if seen[secret.Key] && !slices.Contains(repeated, secret.Key) {
			repeated = append(repeated, secret.Key)
		}
		seen[secret.Key] = true
		if secret.Value != "" {
			values[variable] = secret.Value
		}
	}
	if len(repeated) > 0 {
		slices.Sort(repeated)
		return nil, fmt.Errorf("segredo repetido no projeto %s do Bitwarden, e nao da para saber qual vale: %s", project.Name, strings.Join(repeated, ", "))
	}
	return values, nil
}

// Ready says why the access token cannot be read, or nil. It opens the file: the
// variable alone may name a folder that is not there.
func (b Bitwarden) Ready() error {
	_, err := b.token()
	return err
}

func (b Bitwarden) token() (string, error) {
	const how = "um app com segredo sobe pelo servico, que e quem recebe o token do Bitwarden"
	if b.Credentials == "" {
		return "", errors.New(how)
	}
	content, err := os.ReadFile(filepath.Join(b.Credentials, tokenFile))
	token := strings.TrimSpace(string(content))
	if err != nil || token == "" {
		return "", fmt.Errorf("o servico nao tem a credencial %s: %s", tokenFile, how)
	}
	return token, nil
}

// find looks for the ID of a project by its name, which has to be of one alone.
func (b Bitwarden) find(ctx context.Context, project apps.SecretsProject, token string) (string, error) {
	out, err := b.run(ctx, project, token, "project", "list")
	if err != nil {
		return "", err
	}
	var all *[]struct{ ID, Name string }
	if err := json.Unmarshal(out, &all); err != nil || all == nil {
		return "", errors.New("a resposta do bws nao e uma lista de projetos")
	}
	var ids []string
	for _, p := range *all {
		if p.Name == project.Title {
			ids = append(ids, p.ID)
		}
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("nenhum projeto do Bitwarden que o token ve se chama %q", project.Title)
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("%d projetos do Bitwarden se chamam %q, e nao da para saber qual vale. Troque o name pelo id na lista de apps", len(ids), project.Title)
}

// run runs bws. The token goes in the environment, because the arguments of a
// process are there for any user of the machine to read.
func (b Bitwarden) run(ctx context.Context, project apps.SecretsProject, token string, args ...string) ([]byte, error) {
	env := []string{"PATH=" + b.Path, "HOME=" + b.Home, "BWS_ACCESS_TOKEN=" + token}
	out, err := tool.Run(ctx, b.Path, b.Timeout, env, "bws", append(args, "--output", "json", "--color", "no")...)
	var failed *tool.Failed
	if errors.As(err, &failed) {
		return nil, fmt.Errorf("o bws nao leu o projeto %s: %s", project.Name, strings.ReplaceAll(failed.Reason, token, "***"))
	}
	return out, err
}
