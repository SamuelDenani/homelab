package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"homelab/internal/manifest"
)

const (
	projectLabel   = "com.docker.compose.project"
	serviceLabel   = "com.docker.compose.service"
	oneOffLabel    = "com.docker.compose.oneoff"
	filesHashLabel = "homelab.files-hash"
)

// docker runs one command with a closed environment. Its error is what Docker
// said, with every value of the app's variables hidden.
func (a *app) docker(ctx context.Context, env []string, args ...string) (string, error) {
	var stdout bytes.Buffer
	if err := a.stream(ctx, env, nil, &stdout, args...); err != nil {
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}

// stream is docker for what does not fit in memory.
func (a *app) stream(ctx context.Context, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.WaitDelay = killDelay
	// Compose is a process of its own under docker. Killing only docker would
	// leave it working on the containers while we go back.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Dir = a.dir // has no compose file for Compose to find by itself
	cmd.Env = append(manifest.DockerEnv(), env...)
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New(orElse(lastLines(a.hide(stderr.String()), 20), err.Error()))
	}
	return nil
}

// compose runs `docker compose` on the app's file in dir plus our override.
func (a *app) compose(ctx context.Context, r *release, dir, override string, args ...string) (string, error) {
	base := []string{"compose", "--env-file", os.DevNull, "-p", a.key, "-f", filepath.Join(dir, r.Compose)}
	if override != "" {
		base = append(base, "-f", override)
	}
	return a.docker(ctx, r.env, append(base, args...)...)
}

// hide replaces each value by ***, also when Docker quotes it or shows only one
// line of it.
func (a *app) hide(text string) string {
	for _, value := range a.hidden {
		text = strings.ReplaceAll(text, value, "***")
	}
	return text
}

// remember adds values to hide, the longest first so that one that contains
// another is hidden whole.
func (a *app) remember(values map[string]string) {
	for _, value := range values {
		quoted := strconv.Quote(value)
		forms := []string{value, quoted[1 : len(quoted)-1]}
		if lines := strings.Split(value, "\n"); len(lines) > 1 {
			for _, line := range lines {
				if line = strings.TrimSpace(line); len(line) > 3 {
					forms = append(forms, line)
				}
			}
		}
		for _, form := range forms {
			if form != "" && !slices.Contains(a.hidden, form) {
				a.hidden = append(a.hidden, form)
			}
		}
	}
	slices.SortFunc(a.hidden, func(x, y string) int { return len(y) - len(x) })
}

// lastLines drops Docker's warnings and keeps the end, where the cause is.
func lastLines(text string, n int) string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.Contains(line, "level=warning") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// model is what the deploy needs from `docker compose config`.
type model struct {
	Services map[string]service `json:"services"`
	Volumes  map[string]struct {
		Name string `json:"name"`
	} `json:"volumes"`
	Secrets map[string]fileItem `json:"secrets"`
	Configs map[string]fileItem `json:"configs"`
}

type service struct {
	Image   string          `json:"image"`
	Build   json.RawMessage `json:"build"`
	EnvFile []struct {
		Path string `json:"path"`
	} `json:"env_file"`
	Healthcheck struct {
		StartPeriod string `json:"start_period"`
	} `json:"healthcheck"`
	Secrets []itemUse `json:"secrets"`
	Configs []itemUse `json:"configs"`
	Volumes []struct {
		Type   string `json:"type"`
		Source string `json:"source"`
	} `json:"volumes"`
}

type fileItem struct {
	File string `json:"file"`
}

type itemUse struct {
	Source string `json:"source"`
}

// waitTimeout gives a slow starter the time it asked for.
func (m *model) waitTimeout() (time.Duration, error) {
	timeout := 120 * time.Second
	for name, s := range m.Services {
		if s.Healthcheck.StartPeriod == "" {
			continue
		}
		start, err := time.ParseDuration(s.Healthcheck.StartPeriod)
		if err != nil {
			return 0, fmt.Errorf("o start_period do service %s nao e uma duracao", name)
		}
		timeout = max(timeout, start+30*time.Second)
	}
	return timeout, nil
}

// mounts lists, by service, the paths of the repo that its containers read:
// folders and files it mounts, secrets, configs and env_file. Compose only
// notices a change in the last one.
func (m *model) mounts(root string) (map[string][]string, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for name, s := range m.Services {
		var sources []string
		for _, v := range s.Volumes {
			if v.Type == "bind" {
				sources = append(sources, v.Source)
			}
		}
		for _, use := range s.Secrets {
			sources = append(sources, m.Secrets[use.Source].File)
		}
		for _, use := range s.Configs {
			sources = append(sources, m.Configs[use.Source].File)
		}
		for _, f := range s.EnvFile {
			// A missing one is fine when it is optional, and Compose complains
			// by itself when it is not.
			if _, err := os.Stat(f.Path); err == nil {
				sources = append(sources, f.Path)
			}
		}
		for _, source := range sources {
			if source == "" {
				continue
			}
			path, err := filepath.EvalSymlinks(source)
			if err != nil {
				if rel, ok := inside(root, source); ok {
					// Docker would make an empty folder there.
					return nil, fmt.Errorf("services.%s: %s nao esta no commit", name, rel)
				}
				continue
			}
			if rel, ok := inside(real, path); ok && !slices.Contains(out[name], rel) {
				out[name] = append(out[name], rel)
			}
		}
		slices.Sort(out[name])
	}
	return out, nil
}

func inside(dir, path string) (string, bool) {
	rel, err := filepath.Rel(dir, path)
	return rel, err == nil && filepath.IsLocal(rel)
}

type container struct {
	ID           string `json:"Id"`
	Created      time.Time
	Image        string // the ID it had when the container was made
	RestartCount int
	State        struct {
		Status    string
		Running   bool
		ExitCode  int
		StartedAt string
		Health    *struct{ Status string }
	}
	Config struct {
		Image  string
		Env    []string
		Labels map[string]string
		// StopTimeout is `stop_grace_period`, nil when the app says none.
		StopTimeout *int
	}
	Mounts []struct {
		Type, Name, Source, Destination string
	}
	HostConfig struct {
		NetworkMode  string
		PortBindings map[string][]struct{ HostIP, HostPort string }
	}
	NetworkSettings struct{ Networks map[string]struct{} }
	// ImageManifestDescriptor is only there with the containerd image store.
	ImageManifestDescriptor struct {
		Digest   string
		Platform struct{ OS, Architecture, Variant string }
	}
}

func (c container) service() string { return c.Config.Labels[serviceLabel] }

func (c container) health() string {
	if c.State.Health == nil {
		return ""
	}
	return c.State.Health.Status
}

// containers lists what the app has, stopped ones included, by service.
func (a *app) containers(ctx context.Context) ([]container, error) {
	ids, err := a.docker(ctx, nil, "ps", "--all", "--quiet", "--no-trunc", "--filter", "label="+projectLabel+"="+a.key)
	if err != nil || ids == "" {
		return nil, err
	}
	out, err := a.docker(ctx, nil, append([]string{"container", "inspect"}, strings.Fields(ids)...)...)
	if err != nil {
		return nil, err
	}
	var all []container
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(c container) bool { return c.Config.Labels[oneOffLabel] == "True" })
	slices.SortFunc(all, func(x, y container) int { return strings.Compare(x.service()+x.ID, y.service()+y.ID) })
	return all, nil
}

// remove stops and removes the containers of some services.
func (a *app) remove(ctx context.Context, wanted func(service string) bool) error {
	all, err := a.containers(ctx)
	if err != nil {
		return err
	}
	for _, c := range all {
		if !wanted(c.service()) {
			continue
		}
		if _, err := a.docker(ctx, nil, "stop", c.ID); err != nil {
			return err
		}
		if _, err := a.docker(ctx, nil, "rm", "--force", c.ID); err != nil {
			return err
		}
	}
	return nil
}

// diagnose says which service of the version is to blame, or nothing when it is
// not one of them. A container of the other version may still be there.
//
// Log lines never get in: they are the app's, and may hold anything.
func (a *app) diagnose(ctx context.Context, r *release) string {
	all, err := a.containers(ctx)
	if err != nil {
		return ""
	}
	var reasons []string
	for _, c := range all {
		if c.Config.Image != r.Images[c.service()] {
			continue
		}
		reason := ""
		switch {
		case c.State.Status == "restarting" || (c.State.Running && c.RestartCount > 0 && c.health() != "healthy"):
			reason = fmt.Sprintf("o service %s cai e religa sem parar", c.service())
		case c.State.Status == "exited" || c.State.Status == "dead":
			reason = fmt.Sprintf("o service %s terminou com codigo %d", c.service(), c.State.ExitCode)
		case c.health() == "unhealthy":
			reason = fmt.Sprintf("o service %s nao ficou saudavel", c.service())
		case c.health() == "starting":
			reason = fmt.Sprintf("o service %s nao ficou saudavel a tempo", c.service())
		}
		if reason != "" && !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
		}
	}
	return strings.Join(reasons, "; ")
}

// settle watches the containers for a while. `--wait` is happy with a service
// that has no healthcheck the moment it starts, even if it dies right after.
func (a *app) settle(ctx context.Context) error {
	before, err := a.containers(ctx)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(a.Settle):
	}
	after, err := a.containers(ctx)
	if err != nil {
		return err
	}
	now := map[string]container{}
	for _, c := range after {
		now[c.ID] = c
	}
	for _, old := range before {
		c, there := now[old.ID]
		switch {
		case !there:
			return sickf("um container do service %s sumiu", old.service())
		case c.State.Status == "restarting" || c.RestartCount != old.RestartCount || (c.State.Running && c.State.StartedAt != old.State.StartedAt):
			return sickf("o service %s cai e religa sem parar", c.service())
		case !c.State.Running:
			return sickf("o service %s terminou com codigo %d", c.service(), c.State.ExitCode)
		case c.health() == "unhealthy":
			return sickf("o service %s nao ficou saudavel", c.service())
		}
	}
	return nil
}

func sickf(format string, args ...any) error { return unhealthy(fmt.Sprintf(format, args...)) }

// imageName has a slash between app and service: with a hyphen, the service
// b-c of the app a and the service c of the app a-b would be the same image.
func (a *app) imageName(service string) string { return "homelab/" + a.key + "/" + service }

// dropImages removes the tags of images built here that no stored version
// uses. The image itself only goes when that was its last tag.
func (a *app) dropImages(ctx context.Context, images map[string]string) {
	used := map[string]bool{}
	for _, v := range a.state.Versions {
		for _, image := range v.Images {
			used[image] = true
		}
	}
	for _, image := range slices.Compact(slices.Sorted(maps.Values(images))) {
		if used[image] || !strings.HasPrefix(image, "homelab/"+a.key+"/") {
			continue
		}
		if _, err := a.docker(ctx, nil, "image", "rm", image); err != nil && !strings.Contains(err.Error(), "No such image") {
			a.say("aviso: a imagem %s nao pode ser apagada agora", image)
		}
	}
}
