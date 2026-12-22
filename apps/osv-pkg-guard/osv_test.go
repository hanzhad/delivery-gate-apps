package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOSV_MalwareImmediateDenyWithoutHydration(t *testing.T) {
	var vulnDetailCalls atomic.Int32
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/querybatch" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"vulns": []map[string]any{{"id": "MAL-2025-4242"}}},
				},
			})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/vulns/") {
			vulnDetailCalls.Add(1)
			http.NotFound(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(osvSrv.Close)

	ep, _, _ := newCleanTestServers(t)
	ep.OSVBaseURL = osvSrv.URL
	app := newOSVPkgGuardApp(ep)

	resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
		"tool_name": "run_command",
		"tokens":    []any{"npm", "install", "bad-pkg@1.0.0"},
		"args":      map[string]any{"command": "npm install bad-pkg@1.0.0"},
		"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
		"options":   map[string]any{},
	})
	action, reason := extractGuardDecision(t, resp)
	if action != "deny" {
		t.Fatalf("expected deny on MAL-* advisory, got %q (reason=%q)", action, reason)
	}
	if !strings.Contains(reason, "MAL-2025-4242") {
		t.Fatalf("expected reason to include MAL-2025-4242, got %q", reason)
	}
	if vulnDetailCalls.Load() != 0 {
		t.Fatalf("expected 0 /v1/vulns/ hydration calls for MAL-* immediate deny, got %d", vulnDetailCalls.Load())
	}
}

func TestOSV_CriticalCVEPolicy(t *testing.T) {
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/querybatch":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"vulns": []map[string]any{{"id": "GHSA-crit-9999"}}},
				},
			})
		case "/v1/vulns/GHSA-crit-9999":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "GHSA-crit-9999",
				"summary": "Remote code execution",
				"database_specific": map[string]any{
					"severity": "CRITICAL",
				},
				"severity": []map[string]any{
					{"type": "CVSS_V3", "score": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(osvSrv.Close)

	ep, _, _ := newCleanTestServers(t)
	ep.OSVBaseURL = osvSrv.URL
	app := newOSVPkgGuardApp(ep)

	t.Run("default_deny", func(t *testing.T) {
		resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"pip", "install", "vuln-pkg==1.0.0"},
			"args":      map[string]any{"command": "pip install vuln-pkg==1.0.0"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "deny" {
			t.Fatalf("expected default critical_cve_action=deny, got %q (%q)", action, reason)
		}
		if !strings.Contains(reason, "GHSA-crit-9999") {
			t.Fatalf("expected reason to mention GHSA-crit-9999, got %q", reason)
		}
	})

	t.Run("critical_cve_action_ask", func(t *testing.T) {
		resp := callAppRPC(t, app, 2, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"pip", "install", "vuln-pkg==1.0.0"},
			"args":      map[string]any{"command": "pip install vuln-pkg==1.0.0"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{"critical_cve_action": "ask"},
		})
		action, _ := extractGuardDecision(t, resp)
		if action != "ask" {
			t.Fatalf("expected ask when critical_cve_action=ask, got %q", action)
		}
	})

	t.Run("block_critical_cves_false", func(t *testing.T) {
		resp := callAppRPC(t, app, 3, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"pip", "install", "vuln-pkg==1.0.0"},
			"args":      map[string]any{"command": "pip install vuln-pkg==1.0.0"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{"block_critical_cves": false},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "allow" {
			t.Fatalf("expected allow when block_critical_cves=false, got %q (%q)", action, reason)
		}
	})
}

func TestOSV_ModerateCVEDoesNotDeny(t *testing.T) {
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/querybatch":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"vulns": []map[string]any{{"id": "GHSA-mod-1111"}}},
				},
			})
		case "/v1/vulns/GHSA-mod-1111":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "GHSA-mod-1111",
				"summary": "Minor issue",
				"database_specific": map[string]any{
					"severity": "MODERATE",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(osvSrv.Close)

	ep, _, _ := newCleanTestServers(t)
	ep.OSVBaseURL = osvSrv.URL
	app := newOSVPkgGuardApp(ep)

	resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
		"tool_name": "run_command",
		"tokens":    []any{"pip", "install", "ok-pkg==1.0.0"},
		"args":      map[string]any{"command": "pip install ok-pkg==1.0.0"},
		"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
		"options":   map[string]any{},
	})
	action, reason := extractGuardDecision(t, resp)
	if action != "allow" {
		t.Fatalf("expected allow for MODERATE CVE, got %q (%q)", action, reason)
	}
}

func TestOSV_UnpinnedResolvesLatestAndSkipsVersionlessCVE(t *testing.T) {
	t.Run("npm_unpinned_resolves_latest_version", func(t *testing.T) {
		var seenVersion string
		osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/v1/querybatch" {
				var body struct {
					Queries []struct{ Version string } `json:"queries"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				if len(body.Queries) > 0 {
					seenVersion = body.Queries[0].Version
				}
				if seenVersion == "" || seenVersion == "1.0.0" {
					_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{"vulns": []map[string]any{{"id": "GHSA-old-1000"}}}}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "GHSA-old-1000", "database_specific": map[string]any{"severity": "CRITICAL"}})
		}))
		t.Cleanup(osvSrv.Close)

		oldDate := time.Now().UTC().Add(-180 * 24 * time.Hour).Format(time.RFC3339)
		npmRegSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":      "safe-latest-pkg",
				"dist-tags": map[string]any{"latest": "2.0.0"},
				"time":      map[string]any{"created": oldDate, "2.0.0": oldDate},
				"versions":  map[string]any{"2.0.0": map[string]any{"version": "2.0.0"}},
			})
		}))
		t.Cleanup(npmRegSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.OSVBaseURL = osvSrv.URL
		ep.NPMRegistryURL = npmRegSrv.URL
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"npm", "install", "safe-latest-pkg"},
			"args":      map[string]any{"command": "npm install safe-latest-pkg"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "allow" {
			t.Fatalf("expected allow for unpinned npm install resolved to safe latest 2.0.0, got %q (%q)", action, reason)
		}
		if seenVersion != "2.0.0" {
			t.Fatalf("expected OSV query version=2.0.0, got %q", seenVersion)
		}
	})

	t.Run("versionless_cve_does_not_deny", func(t *testing.T) {
		osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/v1/querybatch" {
				_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{"vulns": []map[string]any{{"id": "GHSA-hist-9999"}}}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "GHSA-hist-9999", "database_specific": map[string]any{"severity": "CRITICAL"}})
		}))
		t.Cleanup(osvSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.OSVBaseURL = osvSrv.URL
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 2, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"go", "get", "example.com/safe/mod@latest"},
			"args":      map[string]any{"command": "go get example.com/safe/mod@latest"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "allow" {
			t.Fatalf("expected allow when unpinned Go pkg has only version-less historical CVE, got %q (%q)", action, reason)
		}
	})
}
