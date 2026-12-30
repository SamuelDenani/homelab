// Package bwstest stands in for Bitwarden's `bws` in tests. The test binary
// itself plays the part, so nothing here ever talks to the real one.
package bwstest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Main has to be the first thing a TestMain calls: it takes over when the test
// binary was started under the name bws.
func Main() {
	if filepath.Base(os.Args[0]) != "bws" {
		return
	}
	dir := filepath.Dir(os.Args[0])
	call, _ := json.Marshal(Call{Args: os.Args[1:], Env: os.Environ()})
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("call-%d.json", time.Now().UnixNano())), call, 0o600); err != nil {
		panic(err)
	}
	var answer Answer
	b, err := os.ReadFile(filepath.Join(dir, "answer.json"))
	if err == nil {
		err = json.Unmarshal(b, &answer)
	}
	if err != nil {
		panic(err)
	}
	time.Sleep(answer.Delay)
	fmt.Print(answer.Stdout)
	fmt.Fprint(os.Stderr, answer.Stderr)
	os.Exit(answer.Exit)
}

type Call struct{ Args, Env []string }

type Answer struct {
	Stdout, Stderr string
	Exit           int
	Delay          time.Duration
}

type Secret struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Note  string `json:"note"`
}

// Fake is one bws, in a folder of its own.
type Fake struct {
	t   *testing.T
	Dir string // goes in the PATH
}

func New(t *testing.T) *Fake {
	t.Helper()
	f := &Fake{t: t, Dir: t.TempDir()}
	self, err := os.Executable()
	if err == nil {
		err = os.Symlink(self, filepath.Join(f.Dir, "bws"))
	}
	if err != nil {
		t.Fatal(err)
	}
	f.Has()
	return f
}

// Has sets the secrets of the project.
func (f *Fake) Has(secrets ...Secret) {
	f.t.Helper()
	b, err := json.Marshal(append([]Secret{}, secrets...))
	if err != nil {
		f.t.Fatal(err)
	}
	f.Answers(Answer{Stdout: string(b)})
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
