// Package compose reads the resolved Compose configuration. It never parses
// Compose YAML itself: `docker compose config` is the canonical parser, so
// interpolation, extends, anchors and profiles are handled by the tool that
// defines them.
package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"

	"homelab/internal/paths"
)

type Service struct {
	Name     string
	Image    string
	Build    json.RawMessage
	Labels   map[string]string
	Networks []string
	Secrets  []string
}

type Config struct {
	Services map[string]Service
	Networks []string
	Secrets  []string
}

type rawService struct {
	Image    string            `json:"image"`
	Build    json.RawMessage   `json:"build"`
	Labels   map[string]string `json:"labels"`
	Networks map[string]any    `json:"networks"`
	Secrets  []struct {
		Source string `json:"source"`
	} `json:"secrets"`
}

type rawConfig struct {
	Services map[string]rawService `json:"services"`
	Networks map[string]any        `json:"networks"`
	Secrets  map[string]any        `json:"secrets"`
}

func Parse(b []byte) (*Config, error) {
	var raw rawConfig
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("interpretando a saida de `docker compose config`: %w", err)
	}
	c := &Config{
		Services: make(map[string]Service, len(raw.Services)),
		Networks: sortedKeys(raw.Networks),
		Secrets:  sortedKeys(raw.Secrets),
	}
	for name, rs := range raw.Services {
		secrets := make([]string, 0, len(rs.Secrets))
		for _, s := range rs.Secrets {
			secrets = append(secrets, s.Source)
		}
		slices.Sort(secrets)
		c.Services[name] = Service{
			Name:     name,
			Image:    rs.Image,
			Build:    rs.Build,
			Labels:   rs.Labels,
			Networks: sortedKeys(rs.Networks),
			Secrets:  secrets,
		}
	}
	return c, nil
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Resolve shells out to Compose. files are passed in order, so an overlay such
// as compose.dev.yml wins over compose.yml.
func Resolve(ctx context.Context, files []string) (*Config, error) {
	args := []string{"compose", "-p", paths.ComposeProject}
	for _, f := range files {
		args = append(args, "-f", f)
	}
	args = append(args, "config", "--format", "json")

	cmd := exec.CommandContext(ctx, "docker", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("docker compose config falhou: %w\n%s", err, stderr.String())
	}
	return Parse(stdout.Bytes())
}
