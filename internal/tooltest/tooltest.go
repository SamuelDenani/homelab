// Package tooltest stands in for `bws` and `gh` in tests. The test binary
// itself plays the part, so nothing here ever talks to the real services.
package tooltest

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Main has to be the first thing a TestMain calls: it takes over when the test
// binary was started under the name of one of the tools.
func Main() {
	name := filepath.Base(os.Args[0])
	if name != "bws" && name != "gh" {
		return
	}
	self, err := exec.LookPath(os.Args[0]) // a shell passes the name alone
	if err != nil {
		panic(err)
	}
	dir := filepath.Dir(self)
	call, _ := json.Marshal(Call{Args: os.Args[1:], Env: os.Environ()})
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("call-%d.json", time.Now().UnixNano())), call, 0o600); err != nil {
		panic(err)
	}
	if name == "gh" && slices.Equal(os.Args[1:], []string{"auth", "git-credential", "get"}) {
		fmt.Printf("username=%s\npassword=%s\n", User, Password)
		os.Exit(0)
	}
	var answer Answer
	b, err := os.ReadFile(filepath.Join(dir, "answer.json"))
	if err == nil {
		err = json.Unmarshal(b, &answer)
	}
	if err != nil {
		panic(err)
	}
	if a, ok := answer.Commands[strings.Join(os.Args[1:min(3, len(os.Args))], " ")]; ok {
		answer = a
	}
	if answer.Routes != nil {
		answer = route(answer.Routes)
	}
	time.Sleep(answer.Delay)
	if len(answer.Pages) > 1 && !slices.Contains(os.Args, "--paginate") {
		answer.Pages = answer.Pages[:1]
	}
	fmt.Print(answer.Stdout, strings.Join(answer.Pages, ""))
	fmt.Fprint(os.Stderr, answer.Stderr)
	os.Exit(answer.Exit)
}

// route picks the answer for the address that `gh api` was asked for.
func route(routes map[string]Answer) Answer {
	for _, arg := range os.Args[1:] {
		if path, _, _ := strings.Cut(arg, "?"); strings.HasPrefix(path, "repos/") {
			if answer, ok := routes[arg]; ok {
				return answer
			}
			if answer, ok := routes[path]; ok {
				return answer
			}
		}
	}
	return Answer{Stdout: `{"message":"Not Found","status":"404"}`, Stderr: "gh: Not Found (HTTP 404)\n", Exit: 1}
}

// User and Password are what `gh auth git-credential` gives to git.
const User, Password = "someone", "password-of-the-fake"

type Call struct{ Args, Env []string }

type Answer struct {
	Stdout, Stderr string
	Pages          []string // after Stdout; only the first without --paginate
	Exit           int
	Delay          time.Duration
	// Routes, for gh, has an answer for each address, with its query or
	// without it. What is not in it is not found.
	Routes map[string]Answer
	// Commands has another answer for some of the first two words, like
	// "project list".
	Commands map[string]Answer
}

type Secret struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Note  string `json:"note"`
}

// Fake is one tool, in a folder of its own.
type Fake struct {
	t   *testing.T
	Dir string // goes in the PATH
}

// New makes a fake of the tool, bws or gh, that has nothing yet.
func New(t *testing.T, name string) *Fake {
	t.Helper()
	f := &Fake{t: t, Dir: t.TempDir()}
	self, err := os.Executable()
	if err == nil {
		err = os.Symlink(self, filepath.Join(f.Dir, name))
	}
	if err != nil {
		t.Fatal(err)
	}
	if name == "bws" {
		f.HasSecrets()
	} else {
		f.HasVariables(nil)
	}
	return f
}

// HasSecrets sets what the project has, for bws.
func (f *Fake) HasSecrets(secrets ...Secret) {
	f.t.Helper()
	b, err := json.Marshal(append([]Secret{}, secrets...))
	if err != nil {
		f.t.Fatal(err)
	}
	f.Answers(Answer{Stdout: string(b)})
}

// HasVariables sets what the environment has, for gh. Like GitHub, it keeps
// the names in capitals and gives at most 30 in a page.
func (f *Fake) HasVariables(variables map[string]string) {
	f.t.Helper()
	var lines []string
	for name, value := range variables {
		b, err := json.Marshal(map[string]string{"name": strings.ToUpper(name), "value": value})
		if err != nil {
			f.t.Fatal(err)
		}
		lines = append(lines, string(b)+"\n")
	}
	slices.Sort(lines)
	var pages []string
	for page := range slices.Chunk(lines, 30) {
		pages = append(pages, strings.Join(page, ""))
	}
	f.Answers(Answer{Pages: pages})
}

// NoEnvironment makes gh answer that the environment does not exist.
func (f *Fake) NoEnvironment() {
	f.t.Helper()
	f.Answers(Answer{Stdout: `{"message":"Not Found","status":"404"}`, Stderr: "gh: Not Found (HTTP 404)\n", Exit: 1})
}

func (f *Fake) Answers(a Answer) {
	f.t.Helper()
	b, err := json.Marshal(a)
	if err == nil {
		err = os.WriteFile(filepath.Join(f.Dir, "answer.json"), b, 0o600)
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

// Calls lists the times it ran, oldest first.
func (f *Fake) Calls() []Call {
	f.t.Helper()
	files, err := filepath.Glob(filepath.Join(f.Dir, "call-*.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	var calls []Call
	for _, file := range files {
		var c Call
		b, err := os.ReadFile(file)
		if err == nil {
			err = json.Unmarshal(b, &c)
		}
		if err != nil {
			f.t.Fatal(err)
		}
		calls = append(calls, c)
	}
	return calls
}
