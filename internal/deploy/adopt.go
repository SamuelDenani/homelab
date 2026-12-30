package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab/internal/hostconfig"
	"homelab/internal/manifest"
)

const (
	workingDirLabel  = "com.docker.compose.project.working_dir"
	configFilesLabel = "com.docker.compose.project.config_files"
	forgotten        = ".old" // what Forget adds to the name of the state
)

// Adopt writes down what runs by hand as the version that is up, so that the
// next deploy is an ordinary swap, with something to go back to. It never
// touches a container or a volume. Without yes it only compares.
//
// The danger is a volume: Docker makes an empty one for a name that is not
// there, and the app comes up as if it were new. So anything that would not be
// just like today is refused.
func (d *Deployer) Adopt(ctx context.Context, key, appsFile, commit string, yes bool) error {
	if commit != "" && !commitID.MatchString(commit) {
		return fmt.Errorf("%q nao e um commit", commit)
	}
	a, err := d.openListed(key, appsFile)
	if err != nil {
		return err
	}
	defer a.close()
	if a.known {
		return errors.New("o homelab ja cuida deste app")
	}
	today, err := a.containers(ctx)
	if err != nil {
		return err
	}
	from, err := a.whereItRuns(today)
	if err != nil {
		return err
	}
	if commit, err = a.commitOf(ctx, from, today, commit); err != nil {
		return err
	}
	a.say("comparando o que roda com o commit %s de %s", short(commit), a.listed.Repo)

	r, err := a.check(ctx, commit)
	if err != nil {
		return err
	}
	if err := a.fill(ctx, r, nil); err != nil {
		return err
	}
	model, err := a.inspect(ctx, r)
	if err != nil {
		return err
	}
	images, problems, err := a.imagesOf(ctx, today)
	if err != nil {
		return err
	}
	different, warnings, err := a.compare(ctx, r, from, today, images)
	if err != nil {
		return err
	}
	if problems = append(problems, different...); len(problems) > 0 {
		slices.SortStableFunc(problems, func(x, y manifest.Problem) int { return strings.Compare(x.Field, y.Field) })
		return refusal("nao da para adotar ainda, e nada mudou", slices.Compact(problems))
	}
	if r.Mounts, err = model.mounts(r.root); err != nil {
		return err
	}
	for name := range model.Services {
		r.Images[name] = a.imageName(name) + ":" + short(strings.TrimPrefix(images[name].id, "sha256:"))
	}
	if err := a.describe(ctx, r); err != nil {
		return err
	}
	for _, w := range warnings {
		a.say("aviso: %s", w)
	}
	if !yes {
		a.say("pode ser adotado: %d service(s), com os mesmos volumes, portas e valores. Nada mudou. Para adotar: homelab adopt %s --yes", len(model.Services), key)
		return nil
	}

	shared, err := lock(filepath.Join(a.stateDir(), ".hosts.lock"), true)
	if err != nil {
		return err
	}
	defer unlock(shared)
	if err := a.freeHosts(r.Hosts); err != nil {
		return err
	}
	if err := a.checkout(ctx, src, commit); err != nil {
		return err
	}
	for name, image := range r.Images {
		if _, err := a.docker(ctx, nil, "image", "tag", images[name].source, image); err != nil {
			a.dropImages(context.WithoutCancel(ctx), r.Images)
			return fmt.Errorf("a imagem do service %s nao ganhou um nome do homelab, e nada mudou: %w", name, err)
		}
	}
	r.DeployedAt = newest(today)
	a.state.Versions = []Version{r.Version}
	if err := a.save(); err != nil {
		return err
	}
	a.say("adotado na versao %s, sem tocar em nenhum container. O proximo homelab deploy %s e uma troca comum, que volta para ela se falhar", short(commit), key)
	a.say("para esquecer: homelab adopt %s --undo", key)
	return a.keepCommits(ctx)
}

// Forget makes the homelab leave the app to whoever ran it before. It touches
// no container, and needs neither GitHub nor Bitwarden, because it is the way
// out when they, or the service, are not there.
func (d *Deployer) Forget(key string) error {
	a, err := d.open(key)
	if err != nil {
		return err
	}
	defer a.close()
	if !a.known {
		a.say("o homelab nao cuidava deste app")
		return nil
	}
	if a.state.Swap != nil {
		return fmt.Errorf("o app ficou com uma troca pela metade, e esquecer agora perderia o caminho de volta. Resolva antes com: homelab deploy %s", key)
	}
	if err := os.Rename(a.stateFile(), a.stateFile()+forgotten); err != nil {
		return err
	}
	a.say("esquecido, sem tocar em nenhum container. O que se sabia dele ficou em %s", a.stateFile()+forgotten)
	return nil
}

var commitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// place is where the app runs from today.
type place struct {
	root string // of the clone
	here bool   // it is still there
}

// whereItRuns reads, in the containers, where Compose was run.
func (a *app) whereItRuns(today []container) (place, error) {
	if len(today) == 0 {
		return place{}, fmt.Errorf("nenhum container do projeto %s roda nesta maquina. Um app que roda com outro nome de projeto teria volumes novos, e vazios", a.key)
	}
	dir, files := today[0].Config.Labels[workingDirLabel], today[0].Config.Labels[configFilesLabel]
	for _, c := range today {
		if c.Config.Labels[workingDirLabel] != dir || c.Config.Labels[configFilesLabel] != files {
			return place{}, errors.New("os containers foram criados de pastas ou arquivos diferentes. Suba o app inteiro de novo do jeito de hoje antes")
		}
	}
	file, inside := strings.CutPrefix(files, dir+"/") // the folder may have a comma in its name
	switch {
	case strings.HasSuffix(files, ","+filepath.Join(a.dir, overrideFile)):
		return place{}, fmt.Errorf("foi o proprio homelab que subiu estes containers. Para ele cuidar do app de novo: mv %s %s", a.stateFile()+forgotten, a.stateFile())
	case inside && strings.Contains(file, ","), !inside && strings.Contains(files, ","):
		return place{}, errors.New("o app sobe com mais de um arquivo de compose, e o homelab usa um so. Junte os dois no compose do repo, e suba do jeito de hoje antes")
	case !inside || !filepath.IsAbs(dir) || strings.Contains(file, "/"):
		return place{}, errors.New("nao da para saber de que pasta o app foi subido")
	}
	root, ok := strings.CutSuffix(dir, strings.TrimSuffix("/"+filepath.FromSlash(a.listed.Path), "/."))
	if !ok {
		return place{}, fmt.Errorf("o app roda de %s, mas a lista de apps diz que o compose fica na pasta %s do repo", dir, a.listed.Path)
	}
	_, err := os.Stat(root)
	return place{root: root, here: err == nil}, nil
}

// commitOf says which commit runs: the one of the clone, or the one that was
// given, for when the clone cannot tell.
func (a *app) commitOf(ctx context.Context, from place, today []container, given string) (string, error) {
	const byHand = "Se voce sabe qual commit roda, diga com: --commit <sha>"
	if given == "" {
		if !from.here {
			return "", fmt.Errorf("a pasta de onde o app foi subido nao existe mais: %s. %s", from.root, byHand)
		}
		clone := []string{"-C", from.root, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}
		if top, err := runGit(ctx, append(clone, "rev-parse", "--show-toplevel")...); err != nil || !sameFolder(top, from.root) {
			return "", fmt.Errorf("%s nao e um clone do repo. %s", from.root, byHand)
		}
		changed, err := runGit(ctx, append(clone, "status", "--porcelain", "--untracked-files=no")...)
		if err != nil {
			return "", err
		}
		if changed != "" {
			return "", fmt.Errorf("ha arquivo do git mudado em %s, e o commit nao diria o que roda. Leve a mudanca para a main, ou desfaca, e suba do jeito de hoje antes", from.root)
		}
		// Newest first. The time is of when the clone went to that commit.
		log, err := runGit(ctx, append(clone, "log", "--walk-reflogs", "--date=unix", "--format=%H %gd", "HEAD")...)
		if err != nil || log == "" {
			return "", fmt.Errorf("nao da para saber desde quando %s esta neste commit. %s", from.root, byHand)
		}
		var since time.Time
		for _, line := range strings.Split(log, "\n") {
			id, when, _ := strings.Cut(line, " HEAD@{")
			seconds, err := strconv.ParseInt(strings.TrimSuffix(when, "}"), 10, 64)
			if given != "" && id != given || err != nil {
				break
			}
			given, since = id, time.Unix(seconds, 0)
		}
		if since.IsZero() || newest(today).Before(since) {
			return "", fmt.Errorf("%s foi para outro commit depois que os containers foram criados. Suba do jeito de hoje antes. %s", from.root, byHand)
		}
	}
	if _, err := a.fetch(ctx, a.listed.Repo); err != nil {
		return "", err
	}
	commit, err := a.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", given+"^{commit}")
	if err == nil {
		_, err = a.git(ctx, "merge-base", "--is-ancestor", commit, "refs/heads/main")
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("o commit %s nao esta na main de %s", short(given), a.listed.Repo)
	}
	return commit, nil
}

func sameFolder(x, y string) bool {
	a, err := os.Stat(x)
	b, err2 := os.Stat(y)
	return err == nil && err2 == nil && os.SameFile(a, b)
}

// newest is when the last of the containers was made.
func newest(all []container) time.Time {
	var last time.Time
	for _, c := range all {
		if c.Created.After(last) {
			last = c.Created
		}
	}
	return last
}

// running image of a service.
type usedImage struct {
	id     string // what tells its content
	source string // how to name it to Docker
	env    map[string]string
	labels map[string]string
}

// imagesOf finds the image that each service runs. With the containerd store,
// building again with the same content moves the name to an image with another
// ID, while the container stays as it is: Docker then does not know the ID that
// the container has. The image of its name serves, if it is the same one.
func (a *app) imagesOf(ctx context.Context, today []container) (map[string]usedImage, []manifest.Problem, error) {
	images := map[string]usedImage{}
	var problems []manifest.Problem
	for _, c := range today {
		field := "services." + c.service()
		used := usedImage{id: c.Image, source: c.Image}
		if here := c.ImageManifestDescriptor.Digest; here != "" {
			used.id = here
		}
		out, err := a.docker(ctx, nil, "image", "inspect", c.Image)
		if err != nil && strings.Contains(err.Error(), "No such image") {
			used.source = c.Config.Image
			p := c.ImageManifestDescriptor.Platform
			platform := strings.TrimSuffix(p.OS+"/"+p.Architecture+"/"+p.Variant, "/")
			var id string
			if p.OS != "" {
				id, err = a.docker(ctx, nil, "image", "inspect", "--platform", platform, "--format", "{{.Id}}", c.Config.Image)
			}
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			if err != nil || id != c.ImageManifestDescriptor.Digest {
				problems = append(problems, manifest.Problem{Field: field, Message: "a imagem que ele roda nao existe mais com nome nenhum, entao nao daria para voltar a ela. Recrie o app do jeito de hoje antes"})
				continue
			}
			out, err = a.docker(ctx, nil, "image", "inspect", c.Config.Image)
		}
		if err != nil {
			return nil, nil, err
		}
		var found []struct {
			Config struct {
				Env    []string
				Labels map[string]string
			}
		}
		if err := json.Unmarshal([]byte(out), &found); err != nil || len(found) != 1 {
			return nil, nil, errors.New("saida inesperada de `docker image inspect`")
		}
		used.env, used.labels = variables(found[0].Config.Env), found[0].Config.Labels
		if other, seen := images[c.service()]; seen && other.id != used.id {
			problems = append(problems, manifest.Problem{Field: field, Message: "os containers dele rodam imagens diferentes. Recrie o app do jeito de hoje antes"})
		}
		images[c.service()] = used
	}
	return images, problems, nil
}

func variables(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		out[name] = value
	}
	return out
}

type mountedFile struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// wanted is what Compose would create, with every value in its place.
type wanted struct {
	Services map[string]struct {
		Environment map[string]*string `json:"environment"`
		Labels      map[string]string  `json:"labels"`
		NetworkMode string             `json:"network_mode"`
		Networks    map[string]any     `json:"networks"`
		Ports       []struct {
			HostIP    string `json:"host_ip"`
			Target    int    `json:"target"`
			Published string `json:"published"`
			Protocol  string `json:"protocol"`
		} `json:"ports"`
		Volumes []struct {
			Type   string `json:"type"`
			Source string `json:"source"`
			Target string `json:"target"`
		} `json:"volumes"`
		Secrets []mountedFile `json:"secrets"`
		Configs []mountedFile `json:"configs"`
	} `json:"services"`
	Networks map[string]struct {
		Name string `json:"name"`
	} `json:"networks"`
}

// written is the environment as the compose file has it, in either of the two
// forms, with the names of the variables of the app and not their values.
type written map[string]string

func (w *written) UnmarshalJSON(b []byte) error {
	*w = written{}
	var list []string
	if json.Unmarshal(b, &list) == nil {
		for _, kv := range list {
			name, value, given := strings.Cut(kv, "=")
			if !given {
				value = "${" + name + "}"
			}
			(*w)[name] = value
		}
		return nil
	}
	var values map[string]any
	if err := json.Unmarshal(b, &values); err != nil {
		return err
	}
	for name, value := range values {
		if value == nil {
			value = "${" + name + "}"
		}
		(*w)[name] = fmt.Sprint(value)
	}
	return nil
}

// config reads the compose file the way Compose understands it.
func (a *app) config(ctx context.Context, r *release, into any, flags ...string) error {
	out, err := a.compose(ctx, r, r.root, "", append([]string{"config", "--format", "json"}, flags...)...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), into); err != nil {
		return errors.New("saida inesperada de `docker compose config`")
	}
	return nil
}

// compare says what would not be like today, and what would only look
// different. No value ever gets in, only names.
func (a *app) compare(ctx context.Context, r *release, from place, today []container, images map[string]usedImage) (problems []manifest.Problem, warnings []string, err error) {
	var want wanted
	if err := a.config(ctx, r, &want); err != nil {
		return nil, nil, err
	}
	var raw struct {
		Services map[string]struct {
			Environment written `json:"environment"`
		} `json:"services"`
	}
	if err := a.config(ctx, r, &raw, "--no-interpolate"); err != nil {
		return nil, nil, err
	}
	add := func(field, format string, args ...any) {
		problems = append(problems, manifest.Problem{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	warn := func(format string, args ...any) {
		if text := fmt.Sprintf(format, args...); !slices.Contains(warnings, text) {
			warnings = append(warnings, text)
		}
	}

	runs := map[string]bool{}
	for _, c := range today {
		name := c.service()
		field := "services." + name
		runs[name] = true
		s, ok := want.Services[name]
		if !ok {
			if slices.Contains(r.idle, name) {
				add(field, "roda hoje, e ficaria desligado, porque nenhum profile ligado o inclui. %s", a.howToSet("COMPOSE_PROFILES", r.manifest))
			} else {
				add(field, "roda hoje, mas nao esta no compose do commit. Tire o container, ou ponha o service no compose")
			}
			continue
		}
		if c.State.Status != "running" || c.health() == "unhealthy" || c.health() == "starting" {
			add(field, "nao esta de pe e saudavel hoje, e seria a versao para onde voltar")
		}

		// Volumes and folders.
		for _, m := range c.Mounts {
			switch m.Type {
			case "volume":
				var next string
				for _, v := range s.Volumes {
					if v.Type == "volume" && v.Target == m.Destination && v.Source != "" {
						next = r.volumes[v.Source]
					}
				}
				switch {
				case next == m.Name:
				case anonymous.MatchString(m.Name):
					add(field, "guarda dados em %s, num volume sem nome, que pode se perder numa troca. De um nome a ele no compose", m.Destination)
				case next == "":
					add(field, "o volume %s, que hoje fica em %s, nao seria usado ali. O compose do commit precisa montar o mesmo", m.Name, m.Destination)
				default:
					add(field, "%s passaria do volume %s para o %s, e os dados ficariam para tras", m.Destination, m.Name, next)
				}
			case "bind":
				why, err := a.compareFolder(ctx, r, from, m.Source, func(source string) bool {
					for _, v := range s.Volumes {
						if v.Type == "bind" && v.Target == m.Destination && (source == "" || v.Source == source) {
							return true
						}
					}
					for _, f := range s.Secrets {
						if source == "" && (m.Destination == path.Join("/run/secrets", orElse(f.Target, f.Source)) || m.Destination == f.Target) {
							return true
						}
					}
					return slices.ContainsFunc(s.Configs, func(f mountedFile) bool {
						return source == "" && m.Destination == orElse(f.Target, "/"+f.Source)
					})
				})
				if err != nil {
					return nil, nil, err
				}
				if why != "" {
					add(field, "%s", why)
				}
			}
		}

		// Variables.
		has, gets := variables(c.Config.Env), s.Environment
		for _, variable := range slices.Sorted(maps.Keys(has)) {
			now := has[variable]
			next, set := gets[variable]
			if inImage, ok := images[name].env[variable]; !set && ok && inImage == now {
				continue
			}
			switch {
			case now != "" && (next == nil || *next == ""):
				add(field+".environment."+variable, "tem valor hoje, e ficaria vazia. %s", a.whereFrom(raw.Services[name].Environment, variable, r.manifest))
			case next != nil && *next != now:
				warn("services.%s: a variavel %s muda de valor", name, variable)
			}
		}
		for _, variable := range slices.Sorted(maps.Keys(gets)) {
			if _, there := has[variable]; !there && gets[variable] != nil && *gets[variable] != "" {
				warn("services.%s: a variavel %s passa a ter valor", name, variable)
			}
		}

		// Ports.
		var now, next []string
		for port, bindings := range c.HostConfig.PortBindings {
			for _, b := range bindings {
				now = append(now, portText(b.HostIP, b.HostPort, port))
			}
		}
		for _, p := range s.Ports {
			if p.Published != "" {
				next = append(next, portText(p.HostIP, p.Published, strconv.Itoa(p.Target)+"/"+orElse(p.Protocol, "tcp")))
			}
		}
		slices.Sort(now)
		slices.Sort(next)
		if !slices.Equal(slices.Compact(now), slices.Compact(next)) {
			add(field+".ports", "hoje publica %s, e publicaria %s. O compose do commit precisa publicar o mesmo", listOr(now), listOr(next))
		}

		// What only looks different.
		networks := map[string]bool{}
		for n := range s.Networks {
			networks[want.Networks[n].Name] = true
		}
		here := map[string]bool{}
		for n := range c.NetworkSettings.Networks {
			here[n] = true
		}
		if s.NetworkMode == "" && !maps.Equal(networks, here) {
			warn("services.%s: muda de rede", name)
		}
		for _, label := range slices.Sorted(maps.Keys(c.Config.Labels)) {
			value := c.Config.Labels[label]
			if strings.HasPrefix(label, "com.docker.compose.") || images[name].labels[label] == value {
				continue
			}
			if s.Labels[label] != value {
				warn("services.%s: o label %s muda", name, label)
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(want.Services)) {
		if !runs[name] {
			add("services."+name, "esta no compose do commit, mas nao roda hoje. Suba o app inteiro do jeito de hoje antes")
		}
		for _, v := range want.Services[name].Volumes {
			if v.Type != "volume" || v.Source == "" {
				continue
			}
			volume := r.volumes[v.Source]
			there, err := a.existing(ctx, []string{volume})
			if err != nil {
				return nil, nil, err
			}
			if len(there) == 0 {
				add("services."+name, "o volume %s nao existe, e nasceria vazio. Confira o name dele, e o do projeto, no compose", volume)
			}
		}
	}
	return problems, warnings, nil
}

// anonymous is the name that Docker makes up for a volume without one.
var anonymous = regexp.MustCompile(`^[0-9a-f]{64}$`)

// compareFolder says why a folder, or file, of the machine that a container
// sees today would not be the same. The ones of the clone come from the worktree
// of the commit, so what is not in Git would be missing. mounts tells whether the
// version mounts something in the same place, from a source or from any.
func (a *app) compareFolder(ctx context.Context, r *release, from place, source string, mounts func(source string) bool) (string, error) {
	rel, inClone := inside(from.root, source)
	if !inClone {
		if !mounts(source) {
			return fmt.Sprintf("a pasta %s da maquina, que ele usa hoje, nao seria usada. O compose do commit precisa montar a mesma", source), nil
		}
		return "", nil
	}
	if !mounts("") {
		return fmt.Sprintf("usa hoje %s do clone, e nao usaria mais. O compose do commit precisa montar o mesmo", rel), nil
	}
	object := r.Commit + ":" + rel
	if rel == "." {
		object = r.Commit + ":"
	}
	if _, err := a.git(ctx, "cat-file", "-e", object); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return fmt.Sprintf("usa %s do clone, que nao esta no commit, e ficaria sem os dados de la. Passe para um volume", rel), nil
	}
	if !from.here {
		return fmt.Sprintf("usa %s do clone, que nao existe mais, e nao da para saber se havia dados la. Recrie o app do jeito de hoje antes", rel), nil
	}
	// Ignored files too: those are the ones that hold data.
	git := []string{"-C", from.root, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}
	extra, err := runGit(ctx, append(git, "ls-files", "--others", "--", rel)...)
	if err != nil {
		return "", err
	}
	changed, err := runGit(ctx, append(git, "diff", "--name-only", "HEAD", "--", rel)...)
	if err != nil {
		return "", err
	}
	if changed != "" {
		return fmt.Sprintf("usa %s do clone, com mudanca que nao esta em commit nenhum, e ela nao iria junto", rel), nil
	}
	if extra != "" {
		return fmt.Sprintf("usa %s do clone, que tem arquivo fora do Git, e ele nao iria junto. Passe os dados para um volume", rel), nil
	}
	return "", nil
}

var interpolated = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)

// whereFrom says how to give a variable of a container its value, by what the
// compose file has written for it.
func (a *app) whereFrom(environment written, variable string, m *manifest.Manifest) string {
	value, given := environment[variable]
	if !given {
		return "O compose do commit nao da valor a ela"
	}
	var ways []string
	for _, found := range interpolated.FindAllStringSubmatch(value, -1) {
		if way := a.howToSet(found[1], m); !slices.Contains(ways, way) {
			ways = append(ways, way)
		}
	}
	if len(ways) == 0 {
		return "O compose do commit a deixa vazia"
	}
	return strings.Join(ways, ". ")
}

func (a *app) howToSet(variable string, m *manifest.Manifest) string {
	switch {
	case slices.Contains(m.Config, variable), slices.Contains(m.OptionalConfig, variable):
		return fmt.Sprintf("Para dar valor: gh variable set %s --env %s --repo %s --body <valor>", variable, hostconfig.Environment, a.listed.Repo)
	case slices.Contains(m.Secrets, variable), slices.Contains(m.OptionalSecrets, variable):
		return fmt.Sprintf("Guarde no projeto %s do Bitwarden com o nome %s", a.listed.SecretsProject.Name, a.listed.SecretsProject.SecretName(a.key, variable))
	}
	return fmt.Sprintf("O valor vem de %s, que nao esta em nenhuma lista do cadastro do app", variable)
}

func portText(ip, published, target string) string {
	if ip == "" || ip == "::" {
		ip = "0.0.0.0"
	}
	return ip + ":" + published + "->" + target
}

func listOr(texts []string) string {
	if len(texts) == 0 {
		return "nenhuma porta"
	}
	return strings.Join(slices.Compact(texts), ", ")
}
