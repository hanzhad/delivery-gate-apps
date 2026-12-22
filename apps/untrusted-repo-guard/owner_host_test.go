package main

import (
	"strings"
	"testing"
)

func TestGuardBareTrustedOwnerBoundToDefaultHost(t *testing.T) {
	stateDir := t.TempDir()
	workDir := t.TempDir()
	initOpts := map[string]any{"trusted_owners": []string{"acme"}}

	allowed := []struct {
		name     string
		toolName string
		args     any
		tokens   []string
	}{
		{
			name:     "https github.com allowed",
			toolName: "Bash",
			args:     map[string]any{"command": "git clone https://github.com/acme/r"},
			tokens:   []string{"git", "clone", "https://github.com/acme/r"},
		},
		{
			name:     "scp github.com allowed",
			toolName: "Bash",
			args:     map[string]any{"command": "git clone git@github.com:acme/r"},
			tokens:   []string{"git", "clone", "git@github.com:acme/r"},
		},
		{
			name:     "gh repo clone default host allowed",
			toolName: "Bash",
			args:     map[string]any{"command": "gh repo clone acme/r"},
			tokens:   []string{"gh", "repo", "clone", "acme/r"},
		},
		{
			name:     "mcp project_clone slug allowed",
			toolName: "project_clone",
			args:     map[string]any{"repo": "acme/r"},
		},
	}
	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, stateDir, initOpts, tc.toolName, tc.args, tc.tokens, workDir, nil)
			if action, reason := decisionActionAndReason(t, res); action != "" && action != "allow" {
				t.Fatalf("expected allow, got action=%q reason=%q", action, reason)
			}
		})
	}

	denied := []struct {
		name     string
		toolName string
		args     any
		tokens   []string
	}{
		{
			name:     "https foreign host denied",
			toolName: "Bash",
			args:     map[string]any{"command": "git clone https://evil.example/acme/r"},
			tokens:   []string{"git", "clone", "https://evil.example/acme/r"},
		},
		{
			name:     "scp foreign host denied",
			toolName: "Bash",
			args:     map[string]any{"command": "git clone " + "git@" + "evil.example:acme/r"},
			tokens:   []string{"git", "clone", "git@" + "evil.example:acme/r"},
		},
		{
			name:     "gh hostname foreign host denied",
			toolName: "Bash",
			args:     map[string]any{"command": "gh --hostname evil.example repo clone acme/r"},
			tokens:   strings.Fields("gh --hostname evil.example repo clone acme/r"),
		},
		{
			name:     "git clone local relative path denied",
			toolName: "Bash",
			args:     map[string]any{"command": "git clone acme/r"},
			tokens:   []string{"git", "clone", "acme/r"},
		},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, stateDir, initOpts, tc.toolName, tc.args, tc.tokens, workDir, nil)
			if action, reason := decisionActionAndReason(t, res); action != "deny" {
				t.Fatalf("expected deny, got action=%q reason=%q", action, reason)
			}
		})
	}
}
