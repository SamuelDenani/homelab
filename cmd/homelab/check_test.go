package main

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckNeedsExactlyOneFolder(t *testing.T) {
	for _, args := range [][]string{{"check"}, {"check", "a", "b"}} {
		if err := dispatch(args); err == nil || !strings.Contains(err.Error(), "homelab check <pasta>") {
			t.Errorf("dispatch(%v) = %v", args, err)
		}
	}
}

func TestCheckOfFolderWithoutComposeIsNotReady(t *testing.T) {
	if err := dispatch([]string{"check", t.TempDir()}); !errors.Is(err, errNotReady) {
		t.Errorf("err = %v, want errNotReady", err)
	}
}

func TestUsageListsCheck(t *testing.T) {
	if !strings.Contains(usage(), "homelab check <pasta>") {
		t.Errorf("usage does not mention check:\n%s", usage())
	}
}
