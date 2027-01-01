package follow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"homelab/internal/tool"
)

// GitHub gets what a round needs through the `gh` of the machine. It only ever
// writes the issues about an app that did not go up, in issues.go.
type GitHub struct {
	Path    string   // where to look for gh
	Env     []string // all that gh gets to see
	Timeout time.Duration
}

func FromEnvironment() GitHub {
	return GitHub{Path: os.Getenv("PATH"), Env: tool.GitHubEnv(), Timeout: 30 * time.Second}
}

func (g GitHub) api(ctx context.Context, args ...string) ([]byte, error) {
	return g.call(ctx, "GET", args...)
}

func (g GitHub) call(ctx context.Context, method string, args ...string) ([]byte, error) {
	out, err := tool.Run(ctx, g.Path, g.Timeout, g.Env, "gh", append([]string{"api", "--method", method}, args...)...)
	var failed *tool.Failed
	if errors.As(err, &failed) {
		return nil, fmt.Errorf("o GitHub nao respondeu: %s", g.hide(failed.Reason))
	}
	return out, err
}

// hide takes the token out of what gh says, in case it ever says it.
func (g GitHub) hide(text string) string {
	for _, kv := range g.Env {
		if name, value, _ := strings.Cut(kv, "="); strings.HasSuffix(name, "_TOKEN") && value != "" {
			text = strings.ReplaceAll(text, value, "***")
		}
	}
	return text
}

var errOdd = errors.New("o GitHub respondeu algo inesperado")

// items reads the list called field from each page of an answer that gh joined.
// An answer without it is an error, and not an empty list: what is not
// understood must never look like a green CI.
func items[T any](out []byte, field string) ([]T, error) {
	var list []T
	for all, read := json.NewDecoder(bytes.NewReader(out)), 0; ; read++ {
		var page map[string]json.RawMessage
		err := all.Decode(&page)
		if errors.Is(err, io.EOF) && read > 0 {
			return list, nil
		}
		var some []T
		if err != nil || json.Unmarshal(page[field], &some) != nil || some == nil {
			return nil, errOdd
		}
		list = append(list, some...)
	}
}

var commitID = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

// Main is the commit of the `main` of a repo.
func (g GitHub) Main(ctx context.Context, repo string) (string, error) {
	out, err := g.api(ctx, "repos/"+repo+"/git/ref/heads/main")
	if err != nil {
		return "", err
	}
	var ref struct{ Object struct{ SHA string } }
	if err := json.Unmarshal(out, &ref); err != nil || !commitID.MatchString(ref.Object.SHA) {
		return "", errOdd
	}
	return ref.Object.SHA, nil
}

// File is the content of a file at a commit.
func (g GitHub) File(ctx context.Context, repo, path, commit string) ([]byte, error) {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return g.api(ctx, "--header", "Accept: application/vnd.github.raw+json", "repos/"+repo+"/contents/"+strings.Join(parts, "/")+"?ref="+commit)
}

// CI is what the checks of a commit came to. Reason is empty when it may go up.
type CI struct{ Reason string }

func (c CI) Green() bool { return c.Reason == "" }

const actions = "github-actions"

// CI applies the rule: every run that the push started, in its last attempt,
// and every check and status from elsewhere ended well, and at least one of
// them is a success. The other checks of Actions stay out because they are
// from other events, like a pull request.
func (g GitHub) CI(ctx context.Context, repo, commit string) (CI, error) {
	type result struct {
		Name, Status, Conclusion string
		App                      struct{ Slug string }
	}
	out, err := g.api(ctx, "--paginate", "repos/"+repo+"/actions/runs?event=push&per_page=100&head_sha="+commit)
	if err != nil {
		return CI{}, err
	}
	all, err := items[result](out, "workflow_runs")
	if err != nil {
		return CI{}, err
	}

	if out, err = g.api(ctx, "--paginate", "repos/"+repo+"/commits/"+commit+"/check-runs?filter=latest&per_page=100"); err != nil {
		return CI{}, err
	}
	checks, err := items[result](out, "check_runs")
	if err != nil {
		return CI{}, err
	}
	for _, r := range checks {
		if r.App.Slug != actions {
			all = append(all, r)
		}
	}

	if out, err = g.api(ctx, "--paginate", "repos/"+repo+"/commits/"+commit+"/status?per_page=100"); err != nil {
		return CI{}, err
	}
	statuses, err := items[struct{ Context, State string }](out, "statuses")
	if err != nil {
		return CI{}, err
	}
	for _, s := range statuses {
		r := result{Name: s.Context, Status: "completed", Conclusion: s.State}
		if s.State == "pending" {
			r.Status = s.State
		}
		all = append(all, r)
	}

	var bad, running []string
	good := false
	for _, r := range all {
		switch {
		case r.Status != "completed":
			running = append(running, r.Name)
		case r.Conclusion == "success":
			good = true
		case r.Conclusion != "neutral" && r.Conclusion != "skipped":
			bad = append(bad, r.Name)
		}
	}
	switch {
	case len(bad) > 0:
		return CI{Reason: "o CI falhou: " + names(bad)}, nil
	case len(running) > 0:
		return CI{Reason: "o CI ainda roda: " + names(running)}, nil
	case len(all) == 0:
		return CI{Reason: "o commit nao tem nenhum check, entao nada diz que ele esta bom"}, nil
	case !good:
		return CI{Reason: "nenhum check do commit terminou com sucesso, so pulados ou neutros"}, nil
	}
	return CI{}, nil
}

func names(all []string) string {
	slices.Sort(all)
	return strings.Join(slices.Compact(all), ", ")
}
