package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hanzhad/delivery-gate/sdk"
)

func callAppRPC(t *testing.T, app *osvPkgGuardApp, id int, method string, params map[string]any) map[string]any {
	t.Helper()
	req, err := json.Marshal(map[string]any{
		"api_version": 1,
		"id":          id,
		"method":      method,
		"params":      params,
	})
	if err != nil {
		t.Fatalf("marshal(%s): %v", method, err)
	}
	var out bytes.Buffer
	if err := sdk.Serve(context.Background(), app, app.Meta, bytes.NewReader(append(req, '\n')), &out); err != nil {
		t.Fatalf("Serve(%s): %v", method, err)
	}
	raw := bytes.TrimSpace(out.Bytes())
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal(%s): %v (raw=%s)", method, err, string(raw))
	}
	return resp
}

func extractGuardDecision(t *testing.T, resp map[string]any) (string, string) {
	t.Helper()
	if resp["ok"] != true {
		t.Fatalf("expected ok=true, got %#v", resp)
	}
	res, _ := resp["result"].(map[string]any)
	dec, _ := res["decision"].(map[string]any)
	if dec == nil {
		return "", ""
	}
	action, _ := dec["action"].(string)
	reason, _ := dec["reason"].(string)
	return action, reason
}

func newCleanTestServers(t *testing.T) (apiEndpoints, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var osvCalls atomic.Int32
	var regCalls atomic.Int32

	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		osvCalls.Add(1)
		if r.URL.Path == "/v1/querybatch" {
			var body struct {
				Queries []map[string]any `json:"queries"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			results := make([]map[string]any, len(body.Queries))
			for i := range results {
				results[i] = map[string]any{}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(osvSrv.Close)

	oldDate := time.Now().UTC().Add(-180 * 24 * time.Hour).Format(time.RFC3339)
	npmRegSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		regCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":      strings.TrimPrefix(r.URL.Path, "/"),
			"dist-tags": map[string]any{"latest": "1.0.0"},
			"time":      map[string]any{"created": oldDate, "1.0.0": oldDate},
			"versions": map[string]any{
				"1.0.0": map[string]any{
					"version": "1.0.0",
					"scripts": map[string]any{"test": "node test.js"},
				},
			},
		})
	}))
	t.Cleanup(npmRegSrv.Close)

	npmDlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"downloads": 250000})
	}))
	t.Cleanup(npmDlSrv.Close)

	pypiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		regCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"info": map[string]any{"version": "1.0.0", "yanked": false},
			"releases": map[string]any{
				"1.0.0": []map[string]any{
					{"upload_time_iso_8601": oldDate, "yanked": false},
				},
			},
		})
	}))
	t.Cleanup(pypiSrv.Close)

	return apiEndpoints{
		OSVBaseURL:      osvSrv.URL,
		NPMRegistryURL:  npmRegSrv.URL,
		NPMDownloadsURL: npmDlSrv.URL,
		PyPIBaseURL:     pypiSrv.URL,
	}, &osvCalls, &regCalls
}

func TestContainerExec_SinglePackageRunsInlineAPI(t *testing.T) {
	var osvCalls atomic.Int32
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		osvCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"vulns": []map[string]any{{"id": "MAL-2025-9001"}}},
			},
		})
	}))
	t.Cleanup(osvSrv.Close)

	ep, _, _ := newCleanTestServers(t)
	ep.OSVBaseURL = osvSrv.URL
	app := newOSVPkgGuardApp(ep)

	for _, toolName := range []string{"exec", "slot_exec", "mcp_ado_exec"} {
		t.Run(toolName, func(t *testing.T) {
			resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
				"tool_name": toolName,
				"tokens":    []any{"npm", "install", "evil-pkg"},
				"args":      map[string]any{"command": "npm install evil-pkg"},
				"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
				"options":   map[string]any{},
			})
			action, reason := extractGuardDecision(t, resp)
			if action != "deny" {
				t.Fatalf("tool=%s: expected deny for MAL-* in container exec, got %q (reason=%q)", toolName, action, reason)
			}
			if !strings.Contains(reason, "MAL-2025-9001") {
				t.Fatalf("tool=%s: expected reason to mention MAL-2025-9001, got %q", toolName, reason)
			}
		})
	}
	if osvCalls.Load() < 3 {
		t.Fatalf("expected OSV API calls for all container exec single-pkg checks, got %d", osvCalls.Load())
	}
}

func TestContainerExec_WholeProjectNeverReadsHostCwd(t *testing.T) {
	// Put a real lockfile in host cwd to prove container exec never falls back to it.
	hostDir := t.TempDir()
	lockPath := filepath.Join(hostDir, "package-lock.json")
	if err := os.WriteFile(lockPath, []byte(`{"lockfileVersion":3,"packages":{"node_modules/evil":{"version":"1.0.0"}}}`), 0o600); err != nil {
		t.Fatalf("write lockfile: %v", err)
	}

	ep, osvCalls, _ := newCleanTestServers(t)
	app := newOSVPkgGuardApp(ep)

	t.Run("default_ask", func(t *testing.T) {
		resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
			"tool_name": "slot_exec",
			"tokens":    []any{"npm", "ci"},
			"args":      map[string]any{"command": "cd /workspaces/demo && npm ci"},
			"context":   map[string]any{"cwd": hostDir, "state_dir": t.TempDir()},
			"options":   map[string]any{},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "ask" {
			t.Fatalf("expected default on_container_lockfile=ask, got %q (reason=%q)", action, reason)
		}
		if strings.Contains(reason, "scan-lockfile /workspaces/") {
			t.Fatalf("must not emit unusable host scan-lockfile hint for container path, got %q", reason)
		}
		if osvCalls.Load() != 0 {
			t.Fatalf("expected 0 OSV calls when skipping host cwd fallback, got %d", osvCalls.Load())
		}
	})

	t.Run("allow_override", func(t *testing.T) {
		resp := callAppRPC(t, app, 2, "guard.eval", map[string]any{
			"tool_name": "mcp_ado_exec",
			"tokens":    []any{"npm", "install"},
			"args":      map[string]any{"command": "npm install"},
			"context":   map[string]any{"cwd": hostDir, "state_dir": t.TempDir()},
			"options":   map[string]any{"on_container_lockfile": "allow"},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "allow" {
			t.Fatalf("expected allow when on_container_lockfile=allow, got %q (reason=%q)", action, reason)
		}
	})

	t.Run("nonexistent_posix_workspaces_path", func(t *testing.T) {
		resp := callAppRPC(t, app, 3, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"cd", "/workspaces/nonexistent-slot-repo"},
			"args":      map[string]any{"command": "cd /workspaces/nonexistent-slot-repo && uv sync"},
			"context":   map[string]any{"cwd": hostDir, "state_dir": t.TempDir()},
			"options":   map[string]any{},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "ask" {
			t.Fatalf("expected ask for nonexistent /workspaces/ whole-project install, got %q (reason=%q)", action, reason)
		}
	})
}

func TestCache_CleanHitAvoidsRepeatAPICalls(t *testing.T) {
	ep, osvCalls, regCalls := newCleanTestServers(t)
	app := newOSVPkgGuardApp(ep)
	stateDir := t.TempDir()

	params := map[string]any{
		"tool_name": "run_command",
		"tokens":    []any{"npm", "install", "safe-pkg@1.0.0"},
		"args":      map[string]any{"command": "npm install safe-pkg@1.0.0"},
		"context":   map[string]any{"cwd": t.TempDir(), "state_dir": stateDir},
		"options":   map[string]any{"cache_ttl_sec": 900},
	}

	resp1 := callAppRPC(t, app, 1, "guard.eval", params)
	if action, reason := extractGuardDecision(t, resp1); action != "allow" {
		t.Fatalf("first call expected allow, got %q (%q)", action, reason)
	}
	if osvCalls.Load() == 0 {
		t.Fatalf("expected first call to query OSV API")
	}

	cacheDir := filepath.Join(stateDir, "cache", "osv-pkg-guard")
	entries, err := os.ReadDir(cacheDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected clean cache file under %s, err=%v count=%d", cacheDir, err, len(entries))
	}

	osvBefore := osvCalls.Load()
	regBefore := regCalls.Load()

	resp2 := callAppRPC(t, app, 2, "guard.eval", params)
	if action, reason := extractGuardDecision(t, resp2); action != "allow" {
		t.Fatalf("cached call expected allow, got %q (%q)", action, reason)
	}
	if osvCalls.Load() != osvBefore || regCalls.Load() != regBefore {
		t.Fatalf("expected cache hit with zero extra API calls; osv %d->%d, reg %d->%d",
			osvBefore, osvCalls.Load(), regBefore, regCalls.Load())
	}
}

func TestOfflineAndTimeout_FailClosedNeverAllow(t *testing.T) {
	t.Run("offline_ask_and_deny", func(t *testing.T) {
		closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		closedURL := closedSrv.URL
		closedSrv.Close()

		ep, _, _ := newCleanTestServers(t)
		ep.OSVBaseURL = closedURL
		app := newOSVPkgGuardApp(ep)
		stateDir := t.TempDir()

		respOffline := callAppRPC(t, app, 1, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"npm", "install", "lodash@4.17.21"},
			"args":      map[string]any{"command": "npm install lodash@4.17.21"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": stateDir},
			"options":   map[string]any{},
		})
		if okVal, _ := respOffline["ok"].(bool); okVal {
			t.Fatalf("expected RPC ok=false (BLOCKED_INFRA) on offline error, got %#v", respOffline)
		}
		if errObj, _ := respOffline["error"].(map[string]any); errObj == nil || errObj["code"] != sdk.ErrCodeBlockedInfra {
			t.Fatalf("expected error.code=%s on offline error, got %#v", sdk.ErrCodeBlockedInfra, respOffline)
		}

		// Errors must not be cached as clean.
		cacheDir := filepath.Join(stateDir, "cache", "osv-pkg-guard")
		if entries, err := os.ReadDir(cacheDir); err == nil && len(entries) > 0 {
			t.Fatalf("offline error must not populate clean cache, found %d entries", len(entries))
		}

		respDeny := callAppRPC(t, app, 2, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"npm", "install", "lodash@4.17.21"},
			"args":      map[string]any{"command": "npm install lodash@4.17.21"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": stateDir},
			"options":   map[string]any{"on_offline": "deny"},
		})
		if action, _ := extractGuardDecision(t, respDeny); action != "deny" {
			t.Fatalf("expected on_offline=deny, got %q", action)
		}
	})

	t.Run("timeout_ask_and_deny", func(t *testing.T) {
		slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(1500 * time.Millisecond):
			}
		}))
		t.Cleanup(slowSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.OSVBaseURL = slowSrv.URL
		app := newOSVPkgGuardApp(ep)

		respTimeout := callAppRPC(t, app, 1, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"npm", "install", "slow-pkg"},
			"args":      map[string]any{"command": "npm install slow-pkg"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{"inline_timeout_ms": 500},
		})
		if okVal, _ := respTimeout["ok"].(bool); okVal {
			t.Fatalf("expected RPC ok=false (BLOCKED_INFRA) on timeout, got %#v", respTimeout)
		}
		if errObj, _ := respTimeout["error"].(map[string]any); errObj == nil || errObj["code"] != sdk.ErrCodeBlockedInfra {
			t.Fatalf("expected error.code=%s on timeout, got %#v", sdk.ErrCodeBlockedInfra, respTimeout)
		}

		respDeny := callAppRPC(t, app, 2, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"npm", "install", "slow-pkg"},
			"args":      map[string]any{"command": "npm install slow-pkg"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{"inline_timeout_ms": 500, "on_timeout": "deny"},
		})
		if action, _ := extractGuardDecision(t, respDeny); action != "deny" {
			t.Fatalf("expected on_timeout=deny, got %q", action)
		}
	})
}

func TestActionRun_Check(t *testing.T) {
	t.Run("malware_returns_findings", func(t *testing.T) {
		osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"vulns": []map[string]any{{"id": "MAL-2025-1234"}}},
				},
			})
		}))
		t.Cleanup(osvSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.OSVBaseURL = osvSrv.URL
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 1, "action.run", map[string]any{
			"action": "check",
			"args":   []any{"npm:evil-pkg@1.0.0"},
			"event":  map[string]any{"state_dir": t.TempDir()},
		})
		if resp["ok"] != true {
			t.Fatalf("expected RPC ok=true, got %#v", resp)
		}
		res, _ := resp["result"].(map[string]any)
		if res["verdict"] != "FINDINGS" {
			t.Fatalf("expected verdict=FINDINGS on MAL-*, got %#v", res)
		}
		if res["ok"] != false {
			t.Fatalf("expected result.ok=false on FINDINGS, got %#v", res)
		}
	})

	t.Run("clean_returns_ok", func(t *testing.T) {
		ep, _, _ := newCleanTestServers(t)
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 2, "action.run", map[string]any{
			"action": "check",
			"args":   []any{"npm:safe-pkg@1.0.0"},
			"event":  map[string]any{"state_dir": t.TempDir()},
		})
		if resp["ok"] != true {
			t.Fatalf("expected RPC ok=true, got %#v", resp)
		}
		res, _ := resp["result"].(map[string]any)
		if res["verdict"] != "OK" || res["ok"] != true {
			t.Fatalf("expected verdict=OK ok=true on clean pkg, got %#v", res)
		}
	})

	t.Run("network_error_returns_blocked_infra", func(t *testing.T) {
		closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		closedURL := closedSrv.URL
		closedSrv.Close()

		ep, _, _ := newCleanTestServers(t)
		ep.OSVBaseURL = closedURL
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 3, "action.run", map[string]any{
			"action": "check",
			"args":   []any{"npm:safe-pkg@1.0.0"},
			"event":  map[string]any{"state_dir": t.TempDir()},
		})
		if okVal, _ := resp["ok"].(bool); okVal {
			t.Fatalf("expected RPC ok=false on network error, got %#v", resp)
		}
		errObj, _ := resp["error"].(map[string]any)
		if errObj == nil || errObj["code"] != sdk.ErrCodeBlockedInfra {
			t.Fatalf("expected error.code=%s, got %#v", sdk.ErrCodeBlockedInfra, resp)
		}
	})
}
