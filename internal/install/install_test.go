// Package install has the tests of install.sh that need no systemd and no
// root. scripts/check-install.sh has the rest, on a real machine.
package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	unit     = "/etc/systemd/system/homelabd.service"
	shortcut = "/usr/local/bin/homelab"
)

// fakes are what the script finds on a machine where all is well.
var fakes = map[string]string{
	"uname": "echo Linux",
	"id":    `case "$1" in -u) echo 1500 ;; *) echo someone ;; esac`,
	"ps":    "echo systemd",
	"systemctl": `case "$1" in
--version) echo 'systemd 255 (255.4-1)' ;;
show) echo inactive ;;
esac`,
	"docker": `case "$1" in
build)
	for arg; do case "$arg" in type=local,dest=*) dest=${arg#type=local,dest=} ;; esac; done
	cat >/dev/null
	printf '#!/bin/sh\nif [ "$1" = check ]; then echo lista; exit ${CHECK:-0}; fi\n' >"$dest/homelab"
	chmod +x "$dest/homelab"
	;;
esac`,
	"gh":   "exit 0",
	"bws":  "exit 0",
	"sudo": "exit 0",
}

// others are the commands the script may use as they are.
var others = []string{"awk", "bash", "cat", "chmod", "cmp", "cp", "cut", "date", "dirname", "env", "git", "grep", "head", "install", "ln", "mkdir", "mktemp", "mv", "readlink", "realpath", "rm", "sed", "sh", "sleep", "stat", "tail", "tar", "touch"}

type machine struct {
	*testing.T
	bin, home, root string
	args            []string
	env             []string
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	for _, file := range []string{unit, shortcut} {
		if _, err := os.Lstat(file); err == nil {
			t.Skip(file + " is on this machine")
		}
	}
	// Read here so that Go does not use the result of before a change in them.
	for _, file := range []string{"../../install.sh", "../../deploy/homelabd.service"} {
		if _, err := os.ReadFile(file); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	m := &machine{T: t, bin: filepath.Join(dir, "bin"), home: filepath.Join(dir, "home"), root: filepath.Join(dir, "root")}
	for _, d := range []string{m.bin, m.home, m.root} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range fakes {
		m.fake(name, script)
	}
	for _, name := range others {
		real, err := exec.LookPath("/usr/bin/" + name)
		if err == nil {
			err = os.Symlink(real, filepath.Join(m.bin, name))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// The checkout may belong to somebody else, and Git would refuse it.
	if err := os.WriteFile(filepath.Join(m.home, ".gitconfig"), []byte("[safe]\n\tdirectory = *\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.args = []string{"--root", m.root, "--credential", "/etc/some/token.cred", "--list", "someone/list", "--list-path", "apps.yml"}
	return m
}

// fake writes a command that keeps what it was called with.
func (m *machine) fake(name, script string) {
	m.Helper()
	content := "#!/bin/sh\necho \"$*\" >>'" + filepath.Join(filepath.Dir(m.bin), name+".calls") + "'\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(m.bin, name), []byte(content), 0o755); err != nil {
		m.Fatal(err)
	}
}

func (m *machine) calls(name string) []string {
	b, _ := os.ReadFile(filepath.Join(filepath.Dir(m.bin), name+".calls"))
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (m *machine) set(flag, value string) {
	i := slices.Index(m.args, flag)
	if i < 0 {
		m.Fatalf("no %s", flag)
	}
	m.args[i+1] = value
}

func (m *machine) run() (string, error) {
	cmd := exec.Command(filepath.Join(m.bin, "bash"), append([]string{"../../install.sh"}, m.args...)...)
	cmd.Env = append([]string{"PATH=" + m.bin, "HOME=" + m.home, "TMPDIR=" + m.TempDir()}, m.env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Only looking is allowed before the machine is known to be fit.
var looks = []string{"", "-n true", "-v", "test ", "systemd-creds decrypt "}

func TestRefusalsChangeNothing(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(*machine)
		want    string
	}{
		"no arguments":           {func(m *machine) { m.args = nil }, "uso:"},
		"without the credential": {func(m *machine) { m.args = append(m.args[:2:2], m.args[4:]...) }, "uso:"},
		"flag without a value":   {func(m *machine) { m.args = append(m.args, "--list") }, "uso:"},
		"odd flag":               {func(m *machine) { m.args = append(m.args, "--force") }, "uso:"},
		"remove and more":        {func(m *machine) { m.args = append(m.args, "--remove") }, "uso:"},
		"not Linux":              {func(m *machine) { m.fake("uname", "echo Darwin") }, "Linux"},
		"root":                   {func(m *machine) { m.fake("id", "echo 0") }, "sem sudo"},
		"no systemd":             {func(m *machine) { m.fake("ps", "echo init") }, "processo 1"},
		"old systemd":            {func(m *machine) { m.fake("systemctl", "echo 'systemd 249 (249.11)'") }, "250"},
		"odd systemd":            {func(m *machine) { m.fake("systemctl", "echo") }, "250"},
		"list of odd name":       {func(m *machine) { m.set("--list", "someone") }, "dono/repo"},
		"list outside the repo":  {func(m *machine) { m.set("--list-path", "a/../../apps.yml") }, "dentro do repo"},
		"relative root":          {func(m *machine) { m.set("--root", "homelab") }, "comeca com /"},
		"root of the machine":    {func(m *machine) { m.set("--root", "/a/..") }, "pasta propria"},
		"root with a quote":      {func(m *machine) { m.set("--root", m.root+`/a"b`) }, "nao aceita"},
		"root with a percent":    {func(m *machine) { m.set("--root", m.root+"/a%b") }, "nao aceita"},
		"root with a new line":   {func(m *machine) { m.set("--root", m.root+"/a\nExecStartPre=/x") }, "nao aceita"},
		"credential with a sign": {func(m *machine) { m.set("--credential", "/etc/$x.cred") }, "nao aceita"},
		"no docker":              {func(m *machine) { m.remove("docker") }, "falta o comando docker"},
		"no git":                 {func(m *machine) { m.remove("git") }, "falta o comando git"},
		"no gh":                  {func(m *machine) { m.remove("gh") }, "falta o comando gh"},
		"no bws":                 {func(m *machine) { m.remove("bws") }, "falta o comando bws"},
		"docker asks for root":   {func(m *machine) { m.fake("docker", "exit 1") }, "Docker nao respondeu"},
		"gh signed out":          {func(m *machine) { m.fake("gh", `[ "$*" != 'api user' ]`) }, "login"},
		"gh signed in by a variable": {func(m *machine) {
			m.env = []string{"GH_TOKEN=x"}
			m.fake("gh", `[ -n "$GH_TOKEN" ]`)
		}, "o servico nao enxerga"},
		"list out of reach":     {func(m *machine) { m.fake("gh", `[ "$*" != 'api repos/someone/list' ]`) }, "nao abre o repo someone/list"},
		"does not build":        {func(m *machine) { m.fake("docker", `[ "$1" != build ] || { echo the reason >&2; exit 1; }`) }, "the reason"},
		"no list in the repo":   {func(m *machine) { m.fake("gh", `case "$*" in *contents*) exit 1 ;; esac`) }, "nao achei apps.yml"},
		"list with an error":    {func(m *machine) { m.fake("docker", strings.Replace(fakes["docker"], "${CHECK:-0}", "1", 1)) }, "tem erro"},
		"no password":           {func(m *machine) { m.fake("sudo", "exit 1") }, "sem o sudo"},
		"no credential":         {func(m *machine) { m.fake("sudo", `[ "$1" != test ]`) }, "nao achei a credencial"},
		"credential of another": {func(m *machine) { m.fake("sudo", `[ "$1" != systemd-creds ]`) }, "nao decifrou"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			c.prepare(m)
			out, err := m.run()
			lines := strings.Split(strings.TrimSpace(out), "\n")
			if err == nil || !strings.Contains(out, c.want) || !strings.Contains(out, "ERRO: ") {
				t.Fatalf("err = %v, want %q in\n%s", err, c.want, out)
			}
			if name != "does not build" && !strings.HasPrefix(lines[len(lines)-1], "ERRO: ") && !strings.Contains(name, "new line") {
				t.Errorf("last line = %q", lines[len(lines)-1])
			}
			for _, call := range m.calls("sudo") {
				if !slices.ContainsFunc(looks, func(look string) bool {
					return call == look || strings.HasSuffix(look, " ") && strings.HasPrefix(call, look)
				}) {
					t.Errorf("sudo %s", call)
				}
			}
			if left, err := os.ReadDir(m.root); err != nil || len(left) > 0 {
				t.Errorf("the root folder has %v, %v", left, err)
			}
			for _, file := range []string{unit, shortcut} {
				if _, err := os.Lstat(file); err == nil {
					t.Errorf("%s was made", file)
				}
			}
		})
	}
}

func (m *machine) remove(name string) {
	m.Helper()
	if err := os.Remove(filepath.Join(m.bin, name)); err != nil {
		m.Fatal(err)
	}
}

func TestCredentialIsNeverShown(t *testing.T) {
	m := newMachine(t)
	m.fake("sudo", `[ "$1" != systemd-creds ] || { echo m4rk3d; echo m4rk3d >&2; exit 1; }`)
	if out, err := m.run(); err == nil || strings.Contains(out, "m4rk3d") {
		t.Errorf("err = %v\n%s", err, out)
	}
}

// The one that answers in the shell is the one that the service has to run,
// even when another tool comes from a folder that has an older copy of it.
func TestServiceGetsTheSameTools(t *testing.T) {
	m := newMachine(t)
	mine := filepath.Join(filepath.Dir(m.bin), "mine")
	if err := os.Mkdir(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(m.bin, "gh"), filepath.Join(mine, "gh")); err != nil {
		t.Fatal(err)
	}
	m.fake("gh", "exit 1")
	m.env = []string{"PATH=" + mine + ":" + m.bin}
	m.fake("sudo", "exit 1")
	if out, err := m.run(); err == nil || !strings.Contains(out, "sem o sudo") {
		t.Errorf("err = %v, want it to stop only at the password:\n%s", err, out)
	}
}
