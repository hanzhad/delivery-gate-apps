package main

import (
	"context"
	"testing"
)

func TestUntrustedCloneEmitsSeam2Metadata(t *testing.T) {
	cases := []struct {
		name      string
		toolName  string
		args      map[string]any
		tokens    []string
		wantOwner string
	}{
		{
			name:      "git clone https",
			toolName:  "Bash",
			args:      map[string]any{"command": "git clone https://github.com/StrangerOrg/sample-repo"},
			tokens:    []string{"git", "clone", "https://github.com/StrangerOrg/sample-repo"},
			wantOwner: "github.com/strangerorg",
		},
		{
			name:      "gh repo clone slug",
			toolName:  "Bash",
			args:      map[string]any{"command": "gh repo clone stranger/sample-repo"},
			tokens:    []string{"gh", "repo", "clone", "stranger/sample-repo"},
			wantOwner: "github.com/stranger",
		},
		{
			name:      "project_clone mcp tool",
			toolName:  "project_clone",
			args:      map[string]any{"repo": "StrangerOrg/sample-repo"},
			wantOwner: "github.com/strangerorg",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := newApp()
			if err := app.Initialize(context.Background(), map[string]any{
				"config": map[string]any{"options": map[string]any{"trusted_owners": []string{"acme"}}},
				"env":    map[string]any{"state_dir": t.TempDir()},
			}); err != nil {
				t.Fatalf("Initialize: %v", err)
			}

			params := map[string]any{
				"tool_name": tc.toolName,
				"args":      tc.args,
				"context":   map[string]any{"cwd": t.TempDir()},
			}
			if len(tc.tokens) > 0 {
				params["tokens"] = tc.tokens
			}

			res, err := app.Eval(context.Background(), params)
			if err != nil {
				t.Fatalf("Eval: %v", err)
			}
			if res.Decision == nil || res.Decision.Action != "deny" {
				t.Fatalf("expected deny decision, got %#v", res.Decision)
			}
			if res.Metadata == nil {
				t.Fatalf("expected GuardResult.Metadata on untrusted clone verdict, got nil")
			}

			if got, ok := res.Metadata["supports_quarantine"].(bool); !ok || !got {
				t.Fatalf("supports_quarantine: got %#v, want true", res.Metadata["supports_quarantine"])
			}
			if got, ok := res.Metadata["quarantine_target"].(string); !ok || got != "clone" {
				t.Fatalf("quarantine_target: got %#v, want %q", res.Metadata["quarantine_target"], "clone")
			}
			if got, ok := res.Metadata["allow_override"].(bool); !ok || !got {
				t.Fatalf("allow_override: got %#v, want true", res.Metadata["allow_override"])
			}
			if got, ok := res.Metadata["allow_trust_persist"].(bool); !ok || !got {
				t.Fatalf("allow_trust_persist: got %#v, want true", res.Metadata["allow_trust_persist"])
			}

			ts, ok := res.Metadata["trust_suggestion"].(map[string]any)
			if !ok || ts == nil {
				t.Fatalf("trust_suggestion: got %#v, want map", res.Metadata["trust_suggestion"])
			}
			if got, _ := ts["config_key"].(string); got != "trusted_owners" {
				t.Fatalf("trust_suggestion.config_key: got %q, want %q", got, "trusted_owners")
			}
			if got, _ := ts["op"].(string); got != "append" {
				t.Fatalf("trust_suggestion.op: got %q, want %q", got, "append")
			}
			if got, _ := ts["value"].(string); got != tc.wantOwner {
				t.Fatalf("trust_suggestion.value: got %q, want %q", got, tc.wantOwner)
			}
			if got, _ := ts["display_label"].(string); got == "" {
				t.Fatalf("trust_suggestion.display_label: expected non-empty string")
			}
		})
	}
}

func TestUntrustedCloneWithoutValidOwnerOmitsTrustSuggestion(t *testing.T) {
	app := newApp()
	if err := app.Initialize(context.Background(), map[string]any{
		"config": map[string]any{"options": map[string]any{"trusted_owners": []string{"acme"}}},
		"env":    map[string]any{"state_dir": t.TempDir()},
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	res, err := app.Eval(context.Background(), map[string]any{
		"tool_name": "Bash",
		"args":      map[string]any{"command": "git clone /tmp/local-repo"},
		"tokens":    []string{"git", "clone", "/tmp/local-repo"},
		"context":   map[string]any{"cwd": t.TempDir()},
	})
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	if res.Decision == nil || res.Decision.Action != "deny" {
		t.Fatalf("expected deny decision, got %#v", res.Decision)
	}
	if res.Metadata == nil {
		t.Fatalf("expected GuardResult.Metadata on untrusted clone verdict, got nil")
	}
	if got, ok := res.Metadata["supports_quarantine"].(bool); !ok || !got {
		t.Fatalf("supports_quarantine: got %#v, want true", res.Metadata["supports_quarantine"])
	}
	if got, ok := res.Metadata["quarantine_target"].(string); !ok || got != "clone" {
		t.Fatalf("quarantine_target: got %#v, want %q", res.Metadata["quarantine_target"], "clone")
	}
	if got, ok := res.Metadata["allow_override"].(bool); !ok || !got {
		t.Fatalf("allow_override: got %#v, want true", res.Metadata["allow_override"])
	}
	if ts, exists := res.Metadata["trust_suggestion"]; exists && ts != nil {
		t.Fatalf("expected no trust_suggestion when owner cannot be parsed, got %#v", ts)
	}
}