package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOSVPkgGuardNonMalwareAskEmitsSeam2Metadata(t *testing.T) {
	oldDate := time.Now().UTC().Add(-180 * 24 * time.Hour).Format(time.RFC3339)

	npmRegSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":      "esbuild",
			"dist-tags": map[string]any{"latest": "0.24.0"},
			"time":      map[string]any{"created": oldDate, "0.24.0": oldDate},
			"versions": map[string]any{
				"0.24.0": map[string]any{
					"version": "0.24.0",
					"scripts": map[string]any{"postinstall": "node install.js"},
				},
			},
		})
	}))
	t.Cleanup(npmRegSrv.Close)

	ep, _, _ := newCleanTestServers(t)
	ep.NPMRegistryURL = npmRegSrv.URL
	app := newOSVPkgGuardApp(ep)

	resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
		"tool_name": "run_command",
		"tokens":    []any{"npm", "install", "esbuild@0.24.0"},
		"args":      map[string]any{"command": "npm install esbuild@0.24.0"},
		"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
		"options":   map[string]any{"install_script_mode": "ask_all"},
	})
	action, reason := extractGuardDecision(t, resp)
	if action != "ask" {
		t.Fatalf("expected ask for npm lifecycle script, got %q (%q)", action, reason)
	}

	res, _ := resp["result"].(map[string]any)
	meta, ok := res["metadata"].(map[string]any)
	if !ok || meta == nil {
		t.Fatalf("expected GuardResult.Metadata on non-malware ask verdict, got %#v", res["metadata"])
	}
	if got, ok := meta["allow_override"].(bool); !ok || !got {
		t.Fatalf("allow_override: got %#v, want true", meta["allow_override"])
	}
	if got, ok := meta["allow_trust_persist"].(bool); !ok || !got {
		t.Fatalf("allow_trust_persist: got %#v, want true", meta["allow_trust_persist"])
	}

	ts, ok := meta["trust_suggestion"].(map[string]any)
	if !ok || ts == nil {
		t.Fatalf("trust_suggestion: got %#v, want map", meta["trust_suggestion"])
	}
	if got, _ := ts["config_key"].(string); got != "allowlisted_packages" {
		t.Fatalf("trust_suggestion.config_key: got %q, want %q", got, "allowlisted_packages")
	}
	if got, _ := ts["op"].(string); got != "append" {
		t.Fatalf("trust_suggestion.op: got %q, want %q", got, "append")
	}
	if got, _ := ts["value"].(string); got != "npm:esbuild" {
		t.Fatalf("trust_suggestion.value: got %q, want %q", got, "npm:esbuild")
	}
	if got, _ := ts["display_label"].(string); got == "" {
		t.Fatalf("trust_suggestion.display_label: expected non-empty string")
	}
}

func TestOSVPkgGuardMalwareAdvisoryDeniesTrustPersist(t *testing.T) {
	oldDate := time.Now().UTC().Add(-180 * 24 * time.Hour).Format(time.RFC3339)

	npmRegSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":      "evil-pkg",
			"dist-tags": map[string]any{"latest": "1.0.0"},
			"time":      map[string]any{"created": oldDate, "1.0.0": oldDate},
			"versions": map[string]any{
				"1.0.0": map[string]any{"version": "1.0.0"},
			},
		})
	}))
	t.Cleanup(npmRegSrv.Close)

	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"vulns": []map[string]any{{"id": "MAL-2026-0001"}}},
			},
		})
	}))
	t.Cleanup(osvSrv.Close)

	ep, _, _ := newCleanTestServers(t)
	ep.NPMRegistryURL = npmRegSrv.URL
	ep.OSVBaseURL = osvSrv.URL
	app := newOSVPkgGuardApp(ep)

	resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
		"tool_name": "run_command",
		"tokens":    []any{"npm", "install", "evil-pkg@1.0.0"},
		"args":      map[string]any{"command": "npm install evil-pkg@1.0.0"},
		"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
	})
	action, reason := extractGuardDecision(t, resp)
	if action != "deny" {
		t.Fatalf("expected deny for MAL-* advisory, got %q (%q)", action, reason)
	}

	res, _ := resp["result"].(map[string]any)
	meta, ok := res["metadata"].(map[string]any)
	if !ok || meta == nil {
		t.Fatalf("expected GuardResult.Metadata on MAL-* verdict, got %#v", res["metadata"])
	}
	if got, ok := meta["allow_trust_persist"].(bool); !ok || got {
		t.Fatalf("allow_trust_persist on MAL-*: got %#v, want false", meta["allow_trust_persist"])
	}
	if ts, exists := meta["trust_suggestion"]; exists && ts != nil {
		t.Fatalf("expected no trust_suggestion on MAL-* advisory, got %#v", ts)
	}
}