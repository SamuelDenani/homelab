package main

import (
	"strings"
	"testing"
)

func TestPIDOfTheService(t *testing.T) {
	for out, want := range map[string]int{
		"MainPID=42\nActiveState=active\n":    42,
		"MainPID=0\nActiveState=activating\n": 0,
	} {
		if got, err := parsePID(out); err != nil || got != want {
			t.Errorf("parsePID(%q) = %d, %v", out, got, err)
		}
	}
	for _, out := range []string{"MainPID=0\nActiveState=inactive\n", "MainPID=0\nActiveState=failed\n", "", "ActiveState=active\n"} {
		if got, err := parsePID(out); err == nil {
			t.Errorf("parsePID(%q) = %d, want an error", out, got)
		}
	}
}

func TestSelfUpdateRefusesOddArguments(t *testing.T) {
	for _, args := range [][]string{{""}, {"--off"}, {"abcdef1", "--previous"}, {"--previous", "--previous"}} {
		if err := runSelfUpdate(args); err == nil || !strings.Contains(err.Error(), "uso:") {
			t.Errorf("self-update %q: %v", args, err)
		}
	}
}
