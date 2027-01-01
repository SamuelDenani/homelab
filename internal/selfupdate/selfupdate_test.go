package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"homelab/internal/api"
)

func commit(c string) string { return strings.Repeat(c, 40) }

// machine plays systemd and the binaries: each start runs what the link names.
type machine struct {
	*testing.T
	dir       string
	good      []string // the commits that work; any other has a word for what it does
	pid       int
	running   string
	signals   []string
	stopped   bool // the service is off
	built     []string
	busy      error
	quiet     bool
	illegible string   // a commit that cannot read the list of this machine
	loud      []string // what was done while the apps were not held
}

func newMachine(t *testing.T) (*machine, *Updater, *bytes.Buffer) {
	t.Helper()
	m := &machine{T: t, dir: filepath.Join(t.TempDir(), "bin"), good: []string{commit("a"), commit("b"), commit("c"), commit("d"), commit("e")}, pid: 100}
	if err := os.Mkdir(m.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	out := &bytes.Buffer{}
	u := &Updater{Dir: m.dir, Source: m, Service: m, Out: out, Answer: 150 * time.Millisecond, Steady: 10 * time.Millisecond, Poll: time.Millisecond, Reads: m.reads,
		Quiet: func() (func(), error) {
			if m.busy != nil {
				return nil, m.busy
			}
			m.quiet = true
			return func() { m.quiet = false }, nil
		}}
	if err := m.Build(context.Background(), commit("a"), filepath.Join(m.dir, prefix+commit("a"))); err != nil {
		t.Fatal(err)
	}
	if err := u.point(current, commit("a")); err != nil {
		t.Fatal(err)
	}
	m.running, m.built = commit("a"), nil
	return m, u, out
}

func (m *machine) Pick(_ context.Context, asked string) (string, error) {
	if asked == "" {
		return commit("b"), nil
	}
	if len(asked) != 40 {
		return "", errors.New("not of the main")
	}
	return asked, nil
}

func (m *machine) Build(_ context.Context, c, file string) error {
	if c == commit("9") {
		return errors.New("does not compile")
	}
	m.built = append(m.built, c)
	return os.WriteFile(file, []byte(c), 0o755)
}

func (m *machine) start() {
	m.pid++
	link, err := os.Readlink(filepath.Join(m.dir, current))
	if err != nil {
		m.Fatal(err)
	}
	m.running = strings.TrimPrefix(link, prefix)
}

func (m *machine) reads(_ context.Context, binary string) error {
	if m.illegible != "" && binary == filepath.Join(m.dir, prefix+m.illegible) {
		return errors.New("apps.demo.allow.new: campo desconhecido")
	}
	return nil
}

const (
	hangs = "1111111111111111111111111111111111111111" // answers nothing, and ignores SIGTERM
	dies  = "2222222222222222222222222222222222222222" // answers once in each try
	liar  = "3333333333333333333333333333333333333333" // says it is another commit
)

func (m *machine) PID(context.Context) (int, error) {
	if m.stopped {
		return 0, errors.New("nao esta rodando")
	}
	if m.running == dies || !slices.Contains(append(m.good, hangs, liar), m.running) {
		m.start()
	}
	return m.pid, nil
}

func (m *machine) Version(context.Context) (api.Version, error) {
	switch {
	case slices.Contains(m.good, m.running), m.running == dies:
		return api.Version{Commit: m.running}, nil
	case m.running == liar:
		return api.Version{Commit: commit("7")}, nil
	}
	return api.Version{}, errors.New("no answer")
}

func (m *machine) Signal(pid int, signal syscall.Signal) error {
	if pid != m.pid {
		return syscall.ESRCH
	}
	if !m.quiet {
		m.loud = append(m.loud, signal.String())
	}
	m.signals = append(m.signals, signal.String())
	if m.running != hangs || signal == syscall.SIGKILL {
		m.start()
	}
	return nil
}

func (m *machine) is(what, running, before string) {
	m.Helper()
	u := &Updater{Dir: m.dir}
	if m.running != running || u.link(current) != running || u.link(previous) != before {
		m.Errorf("%s: runs %.7s, the link is %.7s and the previous is %.7s; want %.7s and %.7s", what, m.running, u.link(current), u.link(previous), running, before)
	}
	if len(m.loud) > 0 || m.quiet {
		m.Errorf("%s: stopped the service without holding the apps (%v), or held them after it (%v)", what, m.loud, m.quiet)
	}
}

func fails(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("no error")
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("no %q in %q", part, err)
		}
	}
}

func TestUpdateAndBack(t *testing.T) {
	m, u, out := newMachine(t)
	ctx := context.Background()
	fails(t, u.Previous(ctx), "nao ha homelab anterior")
	if err := u.Update(ctx, ""); err != nil {
		t.Fatal(err)
	}
	m.is("after the update", commit("b"), commit("a"))
	if err := u.Update(ctx, ""); err != nil || !strings.Contains(out.String(), "ja esta em") {
		t.Errorf("again: %v\n%s", err, out)
	}
	if err := u.Previous(ctx); err != nil {
		t.Fatal(err)
	}
	m.is("after going back", commit("a"), commit("b"))
	if err := u.Update(ctx, commit("b")); err != nil {
		t.Fatal(err)
	}
	m.is("forward again", commit("b"), commit("a"))
	if len(m.built) != 1 || len(m.signals) != 3 || slices.Contains(m.signals, "killed") {
		t.Errorf("built %v, signals %v", m.built, m.signals)
	}
}

func TestHomelabThatDoesNotWorkGoesBack(t *testing.T) {
	for name, broken := range map[string]string{"breaks": commit("4"), "hangs": hangs, "dies after answering": dies, "says another commit": liar} {
		t.Run(name, func(t *testing.T) {
			m, u, _ := newMachine(t)
			if err := u.Update(context.Background(), ""); err != nil {
				t.Fatal(err)
			}
			fails(t, u.Update(context.Background(), broken), broken[:12]+" falhou", "nao respondeu em", "Voltou para "+commit("b")[:12], "journalctl")
			m.is("after it", commit("b"), commit("a"))
		})
	}
}

func TestWhatRefusesAnUpdateChangesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(*machine)
		asked   string
		want    string
	}{
		"not in the main": {func(*machine) {}, "abc", "not of the main"},
		"does not build":  {func(*machine) {}, commit("9"), "nada mudou"},
		"an app is busy":  {func(m *machine) { m.busy = errors.New("app demo") }, "", "app demo"},
		"service is off":  {func(m *machine) { m.stopped = true }, "", "nao esta rodando"},
	} {
		t.Run(name, func(t *testing.T) {
			m, u, _ := newMachine(t)
			c.prepare(m)
			fails(t, u.Update(context.Background(), c.asked), c.want)
			m.is("after it", commit("a"), "")
			if len(m.signals) > 0 {
				t.Errorf("signals: %v", m.signals)
			}
		})
	}
	t.Run("not installed", func(t *testing.T) {
		m, u, _ := newMachine(t)
		if err := os.Remove(filepath.Join(m.dir, current)); err != nil {
			t.Fatal(err)
		}
		fails(t, u.Update(context.Background(), ""), "install.sh")
	})
	t.Run("another one is running", func(t *testing.T) {
		_, u, _ := newMachine(t)
		if err := u.alone(context.Background(), func() error {
			fails(t, u.Update(context.Background(), ""), "outro self-update")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestStoppedInTheMiddleGoesBack(t *testing.T) {
	m, u, _ := newMachine(t)
	u.Answer = time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	fails(t, u.Update(ctx, commit("4")), "interrompido", "Voltou para")
	m.is("after it", commit("a"), "")
}

func TestKeepsTheLastThree(t *testing.T) {
	m, u, _ := newMachine(t)
	for _, c := range []string{"b", "c", "d", "e"} {
		if err := u.Update(context.Background(), commit(c)); err != nil {
			t.Fatal(err)
		}
	}
	files, err := filepath.Glob(filepath.Join(m.dir, prefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, strings.TrimPrefix(filepath.Base(f), prefix)[:1])
	}
	if strings.Join(got, "") != "cde" {
		t.Errorf("kept %v", got)
	}
}

func TestThePreviousOneIsNeverThrownAway(t *testing.T) {
	m, u, _ := newMachine(t)
	for _, c := range []string{commit("4"), commit("5"), commit("6")} { // built after it, and none works
		fails(t, u.Update(context.Background(), c), "Voltou para")
	}
	if err := u.Update(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if err := u.Previous(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.is("after going back", commit("a"), commit("b"))
}

// Going back to a homelab that cannot read the list would leave every command
// refusing to work.
func TestHomelabThatCannotReadTheList(t *testing.T) {
	m, u, out := newMachine(t)
	ctx := context.Background()
	if err := u.Update(ctx, commit("b")); err != nil {
		t.Fatal(err)
	}
	m.is("before", commit("b"), commit("a"))
	signals := len(m.signals)
	m.illegible = commit("a")
	fails(t, u.Previous(ctx), "aaaaaaaaaaaa nao serve para esta maquina agora, e nada mudou", "allow.new")
	m.illegible = commit("c")
	fails(t, u.Update(ctx, commit("c")), "nada mudou", "allow.new")
	m.is("after", commit("b"), commit("a"))
	if len(m.signals) != signals || strings.Contains(out.String(), "trocando bbbb") {
		t.Errorf("the service was touched: %v\n%s", m.signals, out)
	}
}
