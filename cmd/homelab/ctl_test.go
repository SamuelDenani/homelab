package main

import (
	"net/url"
	"strings"
	"testing"
)

// These lock in the two logsURL/parseImageFlags fixes at the unit level,
// independent of any live docker/socket state, so the intent survives even
// without running the mutation checks by hand.

func TestLogsURLRepeatedFollowFlagStaysIdempotent(t *testing.T) {
	// The bug being guarded against: string concatenation turned
	// `--follow -f` into "...logs?follow?follow", and only the first "?"
	// starts a query string, so the server's r.URL.Query().Has("follow")
	// missed it entirely. Building through net/url must not reproduce that.
	got, err := logsURL("zot", []string{"--follow", "-f"})
	if err != nil {
		t.Fatalf("logsURL: %v", err)
	}
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("logsURL produziu uma URL invalida %q: %v", got, err)
	}
	if !parsed.Query().Has("follow") {
		t.Errorf("logsURL(--follow, -f) = %q, o servidor nao reconheceria follow", got)
	}
	if strings.Contains(got, "?follow?follow") {
		t.Errorf("logsURL(--follow, -f) = %q, regrediu para concatenacao de string", got)
	}
}

func TestLogsURLWithoutFlagsHasNoFollowKey(t *testing.T) {
	got, err := logsURL("zot", nil)
	if err != nil {
		t.Fatalf("logsURL: %v", err)
	}
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("logsURL produziu uma URL invalida %q: %v", got, err)
	}
	if parsed.Query().Has("follow") {
		t.Errorf("logsURL sem flags nao deveria pedir follow: %q", got)
	}
}

func TestLogsURLRejectsUnknownFlag(t *testing.T) {
	_, err := logsURL("zot", []string{"--bogus"})
	if err == nil || !strings.Contains(err.Error(), "--bogus") {
		t.Errorf("logsURL com flag desconhecida = %v, quer erro citando a flag", err)
	}
}

func TestParseImageFlagsAcceptsEitherOrder(t *testing.T) {
	ref, sum, err := parseImageFlags([]string{"--sha256", "abc123", "--as", "registry.denanis.lan/app:1.0.0"})
	if err != nil {
		t.Fatalf("parseImageFlags: %v", err)
	}
	if ref != "registry.denanis.lan/app:1.0.0" || sum != "abc123" {
		t.Errorf("parseImageFlags fora de ordem = ref:%q sum:%q", ref, sum)
	}

	ref, sum, err = parseImageFlags([]string{"--as", "registry.denanis.lan/app:1.0.0", "--sha256", "abc123"})
	if err != nil {
		t.Fatalf("parseImageFlags: %v", err)
	}
	if ref != "registry.denanis.lan/app:1.0.0" || sum != "abc123" {
		t.Errorf("parseImageFlags na ordem = ref:%q sum:%q", ref, sum)
	}
}

func TestParseImageFlagsRejectsUnknownToken(t *testing.T) {
	_, _, err := parseImageFlags([]string{"--as", "ref", "--extra"})
	if err == nil || !strings.Contains(err.Error(), "--extra") {
		t.Errorf("parseImageFlags com token desconhecido = %v, quer erro citando o token", err)
	}
}

func TestParseImageFlagsMissingValueErrorsInsteadOfPanicking(t *testing.T) {
	// The original loop was bounded to len(args)-1 specifically to avoid
	// indexing past the end for a trailing flag with no value. This proves
	// the replacement guards the same case explicitly instead of relying on
	// that bound.
	if _, _, err := parseImageFlags([]string{"--as"}); err == nil {
		t.Error("--as sem valor deveria ser erro, nao silencio")
	}
	if _, _, err := parseImageFlags([]string{"--sha256"}); err == nil {
		t.Error("--sha256 sem valor deveria ser erro, nao silencio")
	}
}
