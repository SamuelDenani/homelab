package manifest

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"homelab/internal/paths"
)

// An app may only use what is listed here. Anything else is refused, so a
// field Compose gains tomorrow is closed until someone looks at it.
var (
	topFields     = []string{"name", "services", "volumes", "networks", "secrets", "configs"}
	serviceFields = []string{
		"annotations", "attach", "build", "cap_add", "cap_drop", "command", "configs", "container_name", "cpus",
		"depends_on", "deploy", "devices", "dns_search", "entrypoint", "env_file", "environment", "expose", "extends",
		"extra_hosts", "gpus", "healthcheck", "hostname", "image", "init", "labels", "logging", "mem_limit",
		"mem_reservation", "memswap_limit", "network_mode", "networks", "pids_limit", "platform", "ports", "profiles",
		"pull_policy", "read_only", "restart", "secrets", "security_opt", "shm_size", "stdin_open",
		"stop_grace_period", "stop_signal", "tmpfs", "tty", "ulimits", "user", "volumes", "working_dir",
	}
	buildFields = []string{
		"context", "dockerfile", "dockerfile_inline", "args", "target", "labels", "additional_contexts", "secrets",
		"shm_size", "platforms",
	}
	volumeFields  = []string{"name", "labels", "external"}
	networkFields = []string{"name", "labels", "internal", "external", "driver", "ipam"}
	fileFields    = []string{"name", "labels", "external", "file", "environment", "content"}
)

// freeFields is where a listed variable may appear. Everywhere else its value,
// which nobody sees here, could change what the app reaches.
var freeFields = []string{
	"environment", "command", "entrypoint", "healthcheck", "image", "hostname", "labels", "mem_limit", "cpus",
}

const freeFieldsText = "so pode em environment, command, entrypoint, healthcheck, image, hostname, labels, mem_limit, cpus, build.args e no environment ou content de secrets e configs"

var (
	plainItem = regexp.MustCompile(`^[A-Za-z0-9_./@+-]+$`)
	// The alternatives are tried in order, so `$$` is taken as the escape it is.
	variableUse = regexp.MustCompile(`\$\$|\$\{?([A-Za-z_][A-Za-z0-9_]*)`)
)

// reservedVariable is a name that would change `docker compose` itself, or that
// belongs to the homelab, if the deploy passed it along.
func reservedVariable(name string) bool {
	if name == "PATH" || name == "HOME" {
		return true
	}
	for _, prefix := range []string{"LD_", "DOCKER_", "BUILDKIT_", "BUILDX_", "COMPOSE_", "BWS_", "HOMELAB_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// policy checks what the app reaches outside its own folder and containers. It
// reads the compose file twice: raw shows the variables, and model shows what
// actually goes live.
type policy struct {
	*report
	root   string // the repo, with every symlink resolved
	raw    map[string]any
	model  model
	listed map[string]string // variable to the list that has it
}

// model is `docker compose config` with every variable replaced.
type model struct {
	Name     string                  `json:"name"`
	Services map[string]modelService `json:"services"`
	Volumes  map[string]any          `json:"volumes"`
	Networks map[string]any          `json:"networks"`
	Secrets  map[string]any          `json:"secrets"`
	Configs  map[string]any          `json:"configs"`
}

type modelService struct {
	Build *struct {
		Context            string            `json:"context"`
		Dockerfile         string            `json:"dockerfile"`
		AdditionalContexts map[string]string `json:"additional_contexts"`
		Args               map[string]any    `json:"args"`
		Labels             map[string]any    `json:"labels"`
	} `json:"build"`
	CapAdd        []string `json:"cap_add"`
	ContainerName string   `json:"container_name"`
	Deploy        struct {
		Labels    map[string]any `json:"labels"`
		Resources struct {
			Reservations struct {
				Devices []deviceRequest `json:"devices"`
			} `json:"reservations"`
		} `json:"resources"`
	} `json:"deploy"`
	Devices []struct {
		Source string `json:"source"`
	} `json:"devices"`
	EnvFile []struct {
		Path string `json:"path"`
	} `json:"env_file"`
	GPUs    []deviceRequest `json:"gpus"`
	Image   string          `json:"image"`
	Labels  map[string]any  `json:"labels"`
	Logging struct {
		Driver string `json:"driver"`
	} `json:"logging"`
	NetworkMode string `json:"network_mode"`
	Ports       []struct {
		HostIP    string `json:"host_ip"`
		Published string `json:"published"`
		Target    int    `json:"target"`
		Protocol  string `json:"protocol"`
	} `json:"ports"`
	SecurityOpt []string `json:"security_opt"`
	Volumes     []struct {
		Type     string         `json:"type"`
		Source   string         `json:"source"`
		Target   string         `json:"target"`
		ReadOnly bool           `json:"read_only"`
		Bind     map[string]any `json:"bind"`
	} `json:"volumes"`
}

type deviceRequest struct {
	Driver       string   `json:"driver"`
	Capabilities []string `json:"capabilities"`
}

// refusals runs every rule and leaves what it found sorted by field. The fields
// and the variables are checked on the raw reading, so they are reported even
// when Compose refuses the rest.
func (r *report) refusals(ctx context.Context, file, root string, p *project, listed map[string]string, web *Web) {
	first := len(r.problems)
	defer func() {
		slices.SortFunc(r.problems[first:], Problem.compare)
		slices.SortFunc(r.needs, func(a, b Need) int { return a.compare(b.Problem) })
	}()

	raw, _ := p.Raw.(map[string]any)
	c := &policy{report: r, root: root, raw: raw, listed: listed}
	c.fields()
	misplaced := c.variables()
	c.bakedSecrets()
	c.catalogUses(filepath.Dir(file))

	// Compose opens a label_file while it reads the project, and would report
	// or merge in lines of a file from anywhere on the machine.
	for _, s := range mappings(raw["services"]) {
		if _, ok := s["label_file"]; ok {
			return
		}
	}

	out, err := runCompose(ctx, file, nil, c.values(p), "--no-env-resolution", "--format", "json")
	if err == nil {
		if jsonErr := json.Unmarshal(out, &c.model); jsonErr != nil {
			err = unexpected(jsonErr)
		}
	}
	if err != nil {
		// A variable in the wrong place got the value "1" there, and Compose
		// would be complaining about that.
		if !misplaced {
			r.add("compose", "%s", err)
		}
		return
	}

	for name, s := range c.model.Services {
		c.service(ctx, name, s)
	}
	c.webPort(web)
	c.volumes()
	c.networks()
	c.files("secrets", c.model.Secrets)
	c.files("configs", c.model.Configs)
}

// values is the environment of the second reading: "1" for each variable the
// deploy will pass, and nothing for the others, which then show the default
// that goes live. A required variable that is in no list is already a problem,
// and gets a value only so that Compose can go on and show the rest.
func (c *policy) values(p *project) []string {
	names := map[string]bool{hostIDVariable: true, webHostVariable: true}
	for name := range c.listed {
		names[name] = !reservedVariable(name)
	}
	for name, required := range p.Required {
		if required && !reservedVariable(name) && !slices.Contains(dockerEnv, name) {
			names[name] = true
		}
	}
	env := []string{catalogVariable + "=" + paths.CatalogDir()}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if names[name] {
			env = append(env, name+"=1")
		}
	}
	return env
}

func (c *policy) fields() {
	c.known("", c.raw, topFields)
	for name, s := range mappings(c.raw["services"]) {
		field := "services." + plain(name) + "."
		c.known(field, s, serviceFields)
		if build, ok := s["build"].(map[string]any); ok {
			c.known(field+"build.", build, buildFields)
		}
	}
	for kind, fields := range map[string][]string{
		"volumes": volumeFields, "networks": networkFields, "secrets": fileFields, "configs": fileFields,
	} {
		for name, resource := range mappings(c.raw[kind]) {
			c.known(kind+"."+plain(name)+".", resource, fields)
		}
	}
}

func (c *policy) known(prefix string, block map[string]any, fields []string) {
	for key := range block {
		if !slices.Contains(fields, key) && !strings.HasPrefix(key, "x-") {
			c.add(prefix+plain(key), "campo nao aceito")
		}
	}
}

// variables reports listed variables outside the free fields.
func (c *policy) variables() (misplaced bool) {
	check := func(field string, v any) {
		for name := range c.uses(v) {
			misplaced = true
			c.refuse(field, "usa %q, que vem do cadastro: %s", name, freeFieldsText)
		}
	}
	for key, top := range c.raw {
		switch key {
		case "services":
			for name, s := range mappings(top) {
				for field, v := range s {
					path := "services." + plain(name) + "." + plain(field)
					if build, ok := v.(map[string]any); ok && field == "build" {
						for sub, v := range build {
							if sub != "args" {
								check(path+"."+plain(sub), v)
							}
						}
					} else if !slices.Contains(freeFields, field) {
						check(path, v)
					}
				}
			}
		case "volumes", "networks", "secrets", "configs":
			for name, resource := range mappings(top) {
				for field, v := range resource {
					free := (key == "secrets" || key == "configs") && (field == "environment" || field == "content")
					if !free {
						check(key+"."+plain(name)+"."+plain(field), v)
					}
				}
			}
		default:
			check(plain(key), top)
		}
	}
	return misplaced
}

// bakedSecrets refuses a secret in build.args, whose values stay readable in
// the image for as long as it exists.
func (c *policy) bakedSecrets() {
	for service, s := range mappings(c.raw["services"]) {
		build, _ := s["build"].(map[string]any)
		for name := range c.uses(build["args"]) {
			if c.isSecret(name) {
				c.bakedSecret(service, name)
			}
		}
	}
}

func (c *policy) isSecret(name string) bool {
	list := c.listed[name]
	return list == "secrets" || list == "optional_secrets"
}

func (c *policy) bakedSecret(service, name string) {
	c.refuse("services."+plain(service)+".build.args",
		"usa %q, que e segredo e ficaria gravado na imagem: use build.secrets", name)
}

// catalogSource is how an app names the folder of the catalog. The folder of the
// repo is what it gets where there is none.
var catalogSource = regexp.MustCompile(`^\$\{` + catalogVariable + `:-(\./[A-Za-z0-9_./-]+)\}$`)

// catalogUses wants the variable of the catalog to be the whole source of a
// mount. The reading that follows has it always set, while an app that lost the
// permission goes up without it: in any other place, nobody would have seen what
// goes live then.
func (c *policy) catalogUses(dir string) {
	refuse := func(field string, v any) {
		eachText(v, func(text string) {
			for _, match := range variableUse.FindAllStringSubmatch(text, -1) {
				if match[1] == catalogVariable {
					c.refuse(field, "%s so pode ser a origem inteira de uma montagem, como ${%s:-./vazia}:/catalog:ro, com uma pasta do repo no lugar de ./vazia", catalogVariable, catalogVariable)
				}
			}
		})
	}
	for key, top := range c.raw {
		if key != "services" && !strings.HasPrefix(key, "x-") {
			refuse(plain(key), top)
		}
	}
	for name, s := range mappings(c.raw["services"]) {
		for field, v := range s {
			path := "services." + plain(name) + "." + plain(field)
			mounts, ok := v.([]any)
			if field != "volumes" || !ok {
				refuse(path, v)
				continue
			}
			for _, mount := range mounts {
				m, _ := mount.(map[string]any)
				source, _ := m["source"].(string)
				// Compose puts the folder of the file before the source of the
				// long form, as if it were a relative path.
				match := catalogSource.FindStringSubmatch(strings.TrimPrefix(source, dir+string(filepath.Separator)))
				if match == nil {
					refuse(path, mount)
					continue
				}
				c.inside(path, filepath.Join(dir, match[1]))
				for key, v := range m {
					if key != "source" {
						refuse(path, v)
					}
				}
			}
		}
	}
}

// argNames reads the names of build.args that have a value in the file.
func argNames(args any) map[string]bool {
	names := map[string]bool{}
	switch args := args.(type) {
	case map[string]any:
		for name := range args {
			names[name] = true
		}
	case []any:
		for _, item := range args {
			text, _ := item.(string)
			name, _, _ := strings.Cut(text, "=")
			names[name] = true
		}
	}
	return names
}

// uses returns the variables of the lists, and those of the homelab, that appear in any
// text inside v.
func (c *policy) uses(v any) map[string]bool {
	found := map[string]bool{}
	eachText(v, func(text string) {
		for _, match := range variableUse.FindAllStringSubmatch(text, -1) {
			if name := match[1]; c.listed[name] != "" || name == hostIDVariable || name == webHostVariable {
				found[name] = true
			}
		}
	})
	return found
}

func (c *policy) service(ctx context.Context, name string, s modelService) {
	field := func(f string) string { return "services." + plain(name) + "." + f }

	if s.Build != nil {
		c.build(field("build."), s.Build.Context, s.Build.Dockerfile, s.Build.AdditionalContexts)
		c.labels(field("build.labels"), s.Build.Labels)
		// `args: [NAME]` takes the value of NAME, and only shows up here.
		raw, _ := mappings(c.raw["services"])[name]["build"].(map[string]any)
		written := argNames(raw["args"])
		for arg := range s.Build.Args {
			if !written[arg] && c.isSecret(arg) {
				c.bakedSecret(name, arg)
			}
		}
	}
	for _, item := range s.CapAdd {
		if normalCap(item) == "ALL" {
			c.refuse(field("cap_add"), "ALL nunca e liberado")
			continue
		}
		c.need(func(a Allow) bool {
			return slices.ContainsFunc(a.CapAdd, func(x string) bool { return normalCap(x) == normalCap(item) })
		}, "cap_add: "+inList(normalCap(item)), field("cap_add"), "pede a permissao %s do kernel", plain(normalCap(item)))
	}
	if s.ContainerName != "" {
		c.fixedName(field("container_name"), s.ContainerName)
	}
	for _, d := range s.Deploy.Resources.Reservations.Devices {
		c.gpu(field("deploy.resources.reservations.devices"), d, true)
	}
	c.labels(field("deploy.labels"), s.Deploy.Labels)
	for _, d := range s.Devices {
		if !filepath.IsAbs(d.Source) {
			c.refuse(field("devices"), "%s nao e um caminho de dispositivo do host", plain(d.Source))
			continue
		}
		path := filepath.Clean(d.Source)
		c.need(func(a Allow) bool { return slices.ContainsFunc(a.Devices, samePath(path)) },
			"devices: "+inList(path), field("devices"), "usa o dispositivo %s do host", plain(path))
	}
	for _, f := range s.EnvFile {
		c.inside(field("env_file"), f.Path)
	}
	for _, d := range s.GPUs {
		c.gpu(field("gpus"), d, false)
	}
	c.image(ctx, name, field("image"), s.Image)
	c.labels(field("labels"), s.Labels)
	c.hiddenLabels(ctx, name, field("labels"))
	if !slices.Contains([]string{"", "json-file", "local", "none"}, s.Logging.Driver) {
		c.refuse(field("logging.driver"), "so pode ser json-file, local ou none")
	}
	if mode, isService := strings.CutPrefix(s.NetworkMode, "service:"); isService {
		if _, ok := c.model.Services[mode]; !ok {
			c.refuse(field("network_mode"), "o service %s nao existe no compose", plain(mode))
		}
	} else if !slices.Contains([]string{"", "none", "bridge"}, mode) {
		c.refuse(field("network_mode"), "so pode ser none, bridge ou service:<service do compose>")
	}
	for _, port := range s.Ports {
		number, err := strconv.Atoi(port.Published)
		switch {
		case err != nil || number < 1:
			c.refuse(field("ports"), "a porta %d do container precisa de uma porta fixa no host, porque a sorteada nunca e liberada", port.Target)
		case port.HostIP != "127.0.0.1" && port.HostIP != "::1":
			c.need(func(a Allow) bool { return slices.Contains(a.LANPorts, number) },
				fmt.Sprintf("lan_ports: [%d]", number), field("ports"), "a porta %d fica aberta na rede", number)
		}
	}
	for _, opt := range s.SecurityOpt {
		if opt != "no-new-privileges" && opt != "no-new-privileges:true" {
			c.refuse(field("security_opt"), "so pode ser no-new-privileges:true")
		}
	}
	for _, v := range s.Volumes {
		switch v.Type {
		case "volume", "tmpfs":
		case "bind":
			c.bind(field("volumes"), v.Source, v.ReadOnly, v.Bind)
		default:
			c.refuse(field("volumes"), "o tipo %s, em %s, nao e aceito", plain(v.Type), plain(v.Target))
		}
	}
}

// webPort wants the port of web on the loopback, where the gateway looks for it.
// A random one changes when the machine restarts, and nobody would notice that
// the address leads to another place.
func (c *policy) webPort(web *Web) {
	if web == nil || web.Port == 0 {
		return
	}
	s, ok := c.model.Services[web.Service]
	if !ok {
		return // which was already said
	}
	for _, port := range s.Ports {
		if number, err := strconv.Atoi(port.Published); err == nil && number > 0 && port.HostIP == "127.0.0.1" && port.Target == web.Port && port.Protocol == "tcp" {
			return
		}
	}
	c.add("web.port", "o service %q precisa publicar a porta %d em 127.0.0.1, com numero fixo, como 127.0.0.1:%d:%d", web.Service, web.Port, web.Port, web.Port)
}

func (c *policy) build(field, buildContext, dockerfile string, additional map[string]string) {
	// Compose turns every folder into an absolute path, so what is left is an
	// address that the build would download.
	if !filepath.IsAbs(buildContext) {
		c.refuse(field+"context", "precisa ser uma pasta do repo, e nao um endereco")
	} else {
		c.inside(field+"context", buildContext)
		if dockerfile != "" {
			if !filepath.IsAbs(dockerfile) {
				dockerfile = buildContext + string(filepath.Separator) + dockerfile
			}
			c.inside(field+"dockerfile", dockerfile)
		}
	}
	for name, path := range additional {
		switch {
		case strings.HasPrefix(path, "service:"):
		case strings.HasPrefix(path, "docker-image://"):
			if startsWithAny(strings.TrimPrefix(path, "docker-image://"), builtHere) {
				c.refuse(field+"additional_contexts", builtHereRefused)
			}
		case filepath.IsAbs(path):
			c.inside(field+"additional_contexts", path)
		default:
			c.refuse(field+"additional_contexts", "%s precisa ser uma pasta do repo, service: ou docker-image://", plain(name))
		}
	}
}

func (c *policy) bind(field, path string, readOnly bool, options map[string]any) {
	clean := filepath.Clean(path)
	for option := range options {
		// `recursive` can make what is mounted below it writable, and
		// `propagation` can send mounts back to the host.
		if option != "create_host_path" {
			c.refuse(field, "a opcao bind.%s, em %s, nao e aceita", plain(option), plain(clean))
		}
	}
	switch {
	case isCatalog(path) && !readOnly:
		c.refuse(field, "o catalogo dos apps so pode ser montado com :ro")
	case isCatalog(path):
		c.need(func(a Allow) bool { return a.Catalog }, "catalog: true", field, "le o catalogo dos apps")
	case holdsProtected(path):
		c.refuse(field, "%s da acesso a maquina inteira e nunca e liberado", plain(clean))
	case inRepo(c.root, path):
		if !readOnly {
			c.refuse(field, "%s fica dentro do repo, entao so com :ro", plain(clean))
		}
	case insideProtected(path):
		c.refuse(field, "%s da acesso a maquina inteira e nunca e liberado", plain(clean))
	case !readOnly:
		c.refuse(field, "%s fica fora do repo, entao so com :ro e com allow.host_paths", plain(clean))
	default:
		c.need(func(a Allow) bool { return slices.ContainsFunc(a.HostPaths, samePath(clean)) },
			"host_paths: "+inList(clean), field, "%s fica fora do repo", plain(clean))
	}
}

func samePath(clean string) func(string) bool {
	return func(allowed string) bool { return filepath.Clean(allowed) == clean }
}

func (c *policy) inside(field, path string) {
	if !inRepo(c.root, path) {
		c.refuse(field, "%s fica fora do repo", plain(filepath.Clean(path)))
	}
}

// gpu accepts a request for a video card. The cdi driver hands over any device
// the machine describes, whatever the capabilities say.
func (c *policy) gpu(field string, d deviceRequest, named bool) {
	isGPU := slices.Contains(d.Capabilities, "gpu") || (!named && len(d.Capabilities) == 0)
	if !isGPU || d.Driver == "cdi" {
		c.refuse(field, "so aceita gpu")
		return
	}
	c.need(func(a Allow) bool { return a.GPU }, "gpu: true", field, "usa a placa de video")
}

// builtHere starts the name of the images built on the machine: naming one
// would run, or replace, the code of another app. Docker reads the long forms
// as the same name.
var builtHere = []string{"homelab/", "docker.io/homelab/", "index.docker.io/homelab/"}

const builtHereRefused = "homelab/ e o nome das imagens construidas na maquina"

// systemLabels are read by the homelab and by Compose to tell containers apart.
var systemLabels = []string{"homelab.", "com.docker."}

func (c *policy) image(ctx context.Context, service, field, image string) {
	raw, _ := mappings(c.raw["services"])[service]["image"].(string)
	if startsWithAny(image, builtHere) || c.mayStartWith(ctx, raw, builtHere) {
		c.refuse(field, builtHereRefused)
	}
}

const labelsRefused = "nao pode ter nada que comece com homelab. ou com.docker."

func (c *policy) labels(field string, labels map[string]any) {
	for name := range labels {
		if startsWithAny(name, systemLabels) {
			c.refuse(field, labelsRefused)
		}
	}
}

// hiddenLabels covers the list form, the only one where a variable can write
// the name of a label.
func (c *policy) hiddenLabels(ctx context.Context, service, field string) {
	list, _ := mappings(c.raw["services"])[service]["labels"].([]any)
	for _, item := range list {
		if text, _ := item.(string); c.mayStartWith(ctx, text, systemLabels) {
			c.refuse(field, labelsRefused)
		}
	}
}

func startsWithAny(s string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(s, p) })
}

const maxVariablesInPrefix = 3

// mayStartWith reports whether some mix of set, empty and missing variables
// makes text start with one of the prefixes. The second reading only shows the
// mix where all are set, and `${A:+x}homelab/other` is harmless there.
func (c *policy) mayStartWith(ctx context.Context, text string, prefixes []string) bool {
	names := slices.Sorted(maps.Keys(c.uses(text)))
	literal, _, _ := strings.Cut(text, "$")
	if len(names) == 0 || !slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(p, literal) }) {
		return false
	}
	if len(names) > maxVariablesInPrefix {
		return true
	}
	doc, err := json.Marshal(map[string]string{"name": "text", "x-text": text})
	if err != nil {
		return true
	}
	mixes := [][]string{nil}
	for _, name := range names {
		var next [][]string
		for _, mix := range mixes {
			next = append(next, mix, append(slices.Clone(mix), name+"="), append(slices.Clone(mix), name+"=1"))
		}
		mixes = next
	}
	for _, mix := range mixes {
		out, err := runCompose(ctx, "-", doc, mix, "--format", "json")
		if err != nil {
			continue // a required variable is missing: this mix never goes live
		}
		var result struct {
			Text string `json:"x-text"`
		}
		if err := json.Unmarshal(out, &result); err != nil || startsWithAny(result.Text, prefixes) {
			return true
		}
	}
	return false
}

func (c *policy) volumes() {
	for name, volume := range c.resources("volumes", c.model.Volumes) {
		field := "volumes." + plain(name) + "."
		if c.external(field, volume) {
			continue
		}
		c.ownName(field+"name", volume)
		c.resourceLabels(field+"labels", volume)
	}
}

func (c *policy) networks() {
	for name, network := range c.resources("networks", c.model.Networks) {
		field := "networks." + plain(name) + "."
		if c.external(field, network) {
			continue
		}
		if network["name"] == "host" {
			c.refuse(field+"name", "a rede host nunca e liberada")
		} else {
			c.ownName(field+"name", network)
		}
		if driver, ok := network["driver"]; ok && driver != "" && driver != "bridge" {
			c.refuse(field+"driver", "so pode ser bridge")
		}
		if ipam, _ := network["ipam"].(map[string]any); len(ipam) > 0 {
			c.refuse(field+"ipam", "precisa ficar vazio")
		}
		c.resourceLabels(field+"labels", network)
	}
}

// files checks the top-level secrets and configs.
func (c *policy) files(kind string, model map[string]any) {
	for name, item := range c.resources(kind, model) {
		field := kind + "." + plain(name) + "."
		if c.external(field, item) {
			continue
		}
		if path, ok := item["file"].(string); ok {
			c.inside(field+"file", path)
		}
	}
}

func (c *policy) external(field string, resource map[string]any) bool {
	if v, ok := resource["external"]; !ok || v == false {
		return false
	}
	c.refuse(field+"external", "nada de fora do compose e aceito")
	return true
}

// ownName accepts the name Compose gives by itself, which no other app has.
func (c *policy) ownName(field string, resource map[string]any) {
	name, _ := resource["name"].(string)
	if !strings.HasPrefix(name, c.model.Name+"_") {
		c.fixedName(field, name)
	}
}

func (c *policy) fixedName(field, name string) {
	c.need(func(a Allow) bool { return slices.Contains(a.Names, name) },
		"names: "+inList(name), field, "%s e um nome fixo, que outro app tambem pode usar", plain(name))
}

func (c *policy) resourceLabels(field string, resource map[string]any) {
	switch labels := resource["labels"].(type) {
	case map[string]any:
		c.labels(field, labels)
	case []any: // only in the raw reading
		eachText(labels, func(text string) {
			if startsWithAny(text, systemLabels) {
				c.refuse(field, labelsRefused)
			}
		})
	}
}

// resources returns what the second reading has of a top-level block. Compose
// leaves out of it what no service uses, so those come from the raw one, where
// a name or a flag that depends on a variable fails its rule as it should.
func (c *policy) resources(kind string, model map[string]any) map[string]map[string]any {
	out := mappings(c.raw[kind])
	maps.Copy(out, mappings(model))
	return out
}

// mappings reads a block of named blocks. An empty one (`data:`) counts.
func mappings(v any) map[string]map[string]any {
	out := map[string]map[string]any{}
	block, _ := v.(map[string]any)
	for name, item := range block {
		out[name], _ = item.(map[string]any)
	}
	return out
}

func eachText(v any, visit func(string)) {
	switch v := v.(type) {
	case string:
		visit(v)
	case []any:
		for _, item := range v {
			eachText(item, visit)
		}
	case map[string]any:
		for _, item := range v {
			eachText(item, visit)
		}
	}
}

// RepeatedHosts reports every host that more than one app, or one app twice,
// asks for. The manifests come by their key in the app list.
func RepeatedHosts(apps map[string]*Manifest) []Problem {
	r := &report{}
	owner := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(apps)) {
		m := apps[key]
		if m == nil {
			continue
		}
		var claims [][2]string
		if m.Web != nil {
			claims = append(claims, [2]string{"web.host", m.Web.Host})
		}
		if m.Front != nil {
			claims = append(claims, [2]string{"front.host", m.Front.Host})
		}
		for _, claim := range claims {
			field, host := key+"."+claim[0], claim[1]
			if host == "" {
				continue // already a problem of the app itself
			}
			if first, taken := owner[host]; taken {
				r.add(field, "%q repetido, ja esta em %s", host, first)
				continue
			}
			owner[host] = field
		}
	}
	return r.problems
}
