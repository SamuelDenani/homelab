// Package secrets reads the values of an app's secrets from Bitwarden Secrets
// Manager, through its `bws` CLI. It only ever reads, and what it reads stays
// in memory.
package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"homelab/internal/apps"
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
	out, err := b.list(ctx, project, token)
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

// list runs bws. The token goes in the environment, because the arguments of a
// process are there for any user of the machine to read.
func (b Bitwarden) list(ctx context.Context, project apps.SecretsProject, token string) ([]byte, error) {
	bws, err := b.find()
	if err != nil {
		return nil, err
	}
	limited, cancel := context.WithTimeout(ctx, b.Timeout)
	defer cancel()
	cmd := exec.CommandContext(limited, bws, "secret", "list", project.ID, "--output", "json", "--color", "no")
	cmd.Env = []string{"PATH=" + b.Path, "HOME=" + b.Home, "BWS_ACCESS_TOKEN=" + token}
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case limited.Err() != nil:
			return nil, fmt.Errorf("o bws nao respondeu em %s", b.Timeout)
		}
		reason := strings.Join(strings.Fields(strings.ReplaceAll(stderr.String(), token, "***")), " ")
		if reason == "" {
			reason = err.Error()
		}
		return nil, fmt.Errorf("o bws nao leu o projeto %s: %s", project.Name, reason)
	}
	return stdout.Bytes(), nil
}

func (b Bitwarden) find() (string, error) {
	for _, dir := range filepath.SplitList(b.Path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if file, err := exec.LookPath(filepath.Join(dir, "bws")); err == nil {
			return file, nil
		}
	}
	return "", errors.New("o bws nao esta instalado")
}
