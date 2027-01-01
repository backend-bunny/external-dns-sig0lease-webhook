package main

import (
	"strings"
	"testing"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/keys"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{"version", []string{"--version"}, 0, name + " " + version + "\n", ""},
		{"help", []string{"--help"}, 0, "", "usage:"},
		{"unknown flag", []string{"--bogus"}, 2, "", "usage:"},
		{"unknown command", []string{"serve"}, 2, "", "usage:"},
		{"settings as arguments", []string{"SIG0LEASE_UPSTREAM=no-port"}, 2, "", `SIG0LEASE_UPSTREAM: "no-port": want host:port`},
		{"no configuration", nil, 2, "", "SIG0LEASE_UPSTREAM"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr strings.Builder
			code := run(t.Context(), tt.args, func(string) string { return "" }, &stdout, &stderr)
			if code != tt.code {
				t.Errorf("exit code %d, want %d", code, tt.code)
			}
			if stdout.String() != tt.stdout || !strings.Contains(stderr.String(), tt.stderr) {
				t.Errorf("stdout %q, stderr %q", stdout.String(), stderr.String())
			}
		})
	}
}

func TestEnvironmentWinsOverArguments(t *testing.T) {
	var stdout, stderr strings.Builder
	getenv := func(variable string) string {
		return map[string]string{"SIG0LEASE_UPSTREAM": "from-environment"}[variable]
	}
	run(t.Context(), []string{"SIG0LEASE_UPSTREAM=from-argument"}, getenv, &stdout, &stderr)
	if out := stderr.String(); !strings.Contains(out, "from-environment") || strings.Contains(out, "from-argument") {
		t.Errorf("stderr %q", out)
	}
}

func TestKeygen(t *testing.T) {
	var stdout, stderr strings.Builder
	if code := run(t.Context(), []string{"keygen"}, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code %d: %s", code, stderr.String())
	}
	if _, err := keys.ParseSeed(stdout.String()); err != nil {
		t.Error(err)
	}
}
