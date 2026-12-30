package main

import (
	"net/url"
	"strings"
	"testing"
)

// These lock in the two logsURL fixes at the unit level,
// independent of any live docker/socket state, so the intent survives even
// without running the mutation checks by hand.

func TestLogsURLRepeatedFollowFlagStaysIdempotent(t *testing.T) {
	// The bug being guarded against: string concatenation turned
	// `--follow -f` into "...logs?follow?follow", and only the first "?"
	// starts a query string, so the server's r.URL.Query().Has("follow")
	// missed it entirely. Building through net/url must not reproduce that.
	got, err := logsURL("sample-app", []string{"--follow", "-f"})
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
	got, err := logsURL("sample-app", nil)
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
	_, err := logsURL("sample-app", []string{"--bogus"})
	if err == nil || !strings.Contains(err.Error(), "--bogus") {
		t.Errorf("logsURL com flag desconhecida = %v, quer erro citando a flag", err)
	}
}

// Nothing here answers forward_auth, so turning it off would serve every
// auth=session route with no login.
func TestApplierKeepsForwardAuthOn(t *testing.T) {
	if !newApplier(false).IncludeForwardAuth {
		t.Error("IncludeForwardAuth = false: auth=session routes would be open")
	}
}
