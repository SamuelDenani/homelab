package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

var errNoComposeFile = errors.New("a pasta nao tem compose.yaml nem compose.yml")

// project is what the two `docker compose config` calls say about the app.
type project struct {
	Block    any  // the x-homelab block, as decoded from JSON
	HasBlock bool // distinguishes a missing block from an empty one
	Services map[string]service
	Volumes  map[string]any
	// Used holds every variable the compose file uses; true means at least one
	// use has no default.
	Used map[string]bool
	// Required holds those that stop Compose when they are missing.
	Required map[string]bool
	Raw      any // the whole file, variables not replaced
}

type service struct {
	Healthcheck *struct {
		Test    any `json:"test"`
		Disable any `json:"disable"`
	} `json:"healthcheck"`
	Environment any `json:"environment"`
	Build       *struct {
		Args any `json:"args"`
	} `json:"build"`
}

// envSource is a top-level secret or config that may read a variable.
type envSource struct {
	Environment string `json:"environment"`
}

func readCompose(ctx context.Context, file string) (*project, error) {
	config, err := runCompose(ctx, file, nil, nil, "--no-interpolate", "--no-env-resolution", "--format", "json")
	if err != nil {
		return nil, err
	}
	vars, err := composeVariables(ctx, file, nil)
	if err != nil {
		return nil, err
	}

	var raw struct {
		Services map[string]service   `json:"services"`
		Volumes  map[string]any       `json:"volumes"`
		Secrets  map[string]envSource `json:"secrets"`
		Configs  map[string]envSource `json:"configs"`
	}
	var blocks map[string]json.RawMessage
	var model any
	if err := errors.Join(
		json.Unmarshal(config, &raw),
		json.Unmarshal(config, &blocks),
		json.Unmarshal(config, &model),
	); err != nil {
		return nil, unexpected(err)
	}

	p := &project{Services: raw.Services, Volumes: raw.Volumes, Used: map[string]bool{}, Required: map[string]bool{}, Raw: model}
	if b, ok := blocks["x-homelab"]; ok {
		p.HasBlock = true
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&p.Block); err != nil {
			return nil, unexpected(err)
		}
	}

	for name, v := range vars {
		p.Used[name] = v.withoutDefault()
		p.Required[name] = v.Required
	}
	if err := p.findHiddenUses(ctx, model); err != nil {
		return nil, err
	}
	// `--variables` only sees `$` references. These also read a variable, with
	// no default: `environment: [NAME]`, and `environment: NAME` in a top-level
	// secret or config.
	for _, s := range raw.Services {
		names := passThrough(s.Environment)
		if s.Build != nil {
			names = append(names, passThrough(s.Build.Args)...)
		}
		for _, n := range names {
			p.Used[n] = true
		}
	}
	for _, sources := range []map[string]envSource{raw.Secrets, raw.Configs} {
		for _, s := range sources {
			if s.Environment != "" {
				p.Used[s.Environment] = true
			}
		}
	}
	return p, nil
}

func unexpected(err error) error {
	return fmt.Errorf("saida inesperada de `docker compose config`: %w", err)
}

type variable struct {
	DefaultValue string
	Required     bool
}

func (v variable) withoutDefault() bool { return v.DefaultValue == "" || v.Required }

func composeVariables(ctx context.Context, file string, stdin []byte) (map[string]variable, error) {
	out, err := runCompose(ctx, file, stdin, nil, "--variables", "--format", "json")
	if err != nil {
		return nil, err
	}
	var vars map[string]variable
	if err := json.Unmarshal(out, &vars); err != nil {
		return nil, unexpected(err)
	}
	return vars, nil
}

// findHiddenUses marks variables that have a default in one place and none in
// another. Compose gives one answer per variable, and older releases pick it at
// random among the uses, so each text that mentions a variable reported as
// defaulted is handed back to Compose on its own.
func (p *project) findHiddenUses(ctx context.Context, model any) error {
	var texts []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			for name, noDefault := range p.Used {
				if !noDefault && (strings.Contains(v, "$"+name) || strings.Contains(v, "${"+name)) {
					texts = append(texts, v)
					return
				}
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(model)
	slices.Sort(texts)

	for _, text := range slices.Compact(texts) {
		doc, err := json.Marshal(map[string]string{"name": "text", "x-text": text})
		if err != nil {
			return err
		}
		vars, err := composeVariables(ctx, "-", doc)
		if err != nil {
			return err
		}
		for name, v := range vars {
			if _, known := p.Used[name]; known && v.withoutDefault() {
				p.Used[name] = true
			}
			p.Required[name] = p.Required[name] || v.Required
		}
	}
	return nil
}

// passThrough returns the names declared without a value, in either the list or
// the map form.
func passThrough(v any) []string {
	var names []string
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && !strings.Contains(s, "=") {
				names = append(names, s)
			}
		}
	case map[string]any:
		for name, value := range v {
			if value == nil {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return names
}

// dockerEnv is all the caller's environment that Compose gets to see: enough to
// find the docker CLI and its plugins. No COMPOSE_* variable can change the
// result, and no value can end up in an error message.
var dockerEnv = []string{
	"PATH", "HOME", "DOCKER_CONFIG",
	"USERPROFILE", "APPDATA", "LOCALAPPDATA", "ProgramData", "ProgramFiles", "SystemRoot", "TEMP", "TMP",
}

// DockerEnv returns those variables with the values they have here.
func DockerEnv() []string {
	env := []string{}
	for _, name := range dockerEnv {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// runCompose runs `docker compose config` on file, or on stdin when file is "-".
// env is what the compose file sees besides dockerEnv, as NAME=value.
func runCompose(ctx context.Context, file string, stdin []byte, env []string, config ...string) ([]byte, error) {
	args := append([]string{
		"compose",
		"--env-file", os.DevNull, // keeps the app's .env out
		"--profile", "*",
		"-f", file,
		"config",
	}, config...)

	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(DockerEnv(), env...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if msg := oneLine(stderr.String()); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, fmt.Errorf("docker compose config falhou: %w", err)
	}
	return stdout.Bytes(), nil
}

// oneLine folds Docker's message into a single line, leaving its warnings out.
func oneLine(s string) string {
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.Contains(l, "level=warning") {
			continue
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, " ")
}
