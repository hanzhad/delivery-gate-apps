package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRegistryMetadata_NPMInstallScriptsAskAndAllowlist(t *testing.T) {
	oldDate := time.Now().UTC().Add(-180 * 24 * time.Hour).Format(time.RFC3339)

	for _, hook := range []string{"preinstall", "install", "postinstall"} {
		t.Run(hook, func(t *testing.T) {
			npmRegSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":      "esbuild",
					"dist-tags": map[string]any{"latest": "0.24.0"},
					"time":      map[string]any{"created": oldDate, "0.24.0": oldDate},
					"versions": map[string]any{
						"0.24.0": map[string]any{
							"version": "0.24.0",
							"scripts": map[string]any{hook: "node install.js"},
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
				t.Fatalf("hook=%s: expected ask for npm lifecycle script, got %q (%q)", hook, action, reason)
			}
			if !strings.Contains(strings.ToLower(reason), hook) {
				t.Fatalf("hook=%s: expected reason to mention %s, got %q", hook, hook, reason)
			}

			// Allowlisted package bypasses lifecycle script ask.
			respAllow := callAppRPC(t, app, 2, "guard.eval", map[string]any{
				"tool_name": "run_command",
				"tokens":    []any{"npm", "install", "esbuild@0.24.0"},
				"args":      map[string]any{"command": "npm install esbuild@0.24.0"},
				"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
				"options":   map[string]any{"allowlisted_packages": []any{"npm:esbuild"}},
			})
			if act, rsn := extractGuardDecision(t, respAllow); act != "allow" {
				t.Fatalf("hook=%s: expected allow when allowlisted, got %q (%q)", hook, act, rsn)
			}

			// check_install_scripts=false skips lifecycle script ask.
			respDisabled := callAppRPC(t, app, 3, "guard.eval", map[string]any{
				"tool_name": "run_command",
				"tokens":    []any{"npm", "install", "esbuild@0.24.0"},
				"args":      map[string]any{"command": "npm install esbuild@0.24.0"},
				"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
				"options":   map[string]any{"check_install_scripts": false},
			})
			if act, rsn := extractGuardDecision(t, respDisabled); act != "allow" {
				t.Fatalf("hook=%s: expected allow when check_install_scripts=false, got %q (%q)", hook, act, rsn)
			}
		})
	}
}

func TestRegistryMetadata_NPMYoungPackageAndLowDownloadsAsk(t *testing.T) {
	t.Run("young_package_age", func(t *testing.T) {
		recentDate := time.Now().UTC().Add(-2 * 24 * time.Hour).Format(time.RFC3339)
		npmRegSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":      "brand-new-pkg",
				"dist-tags": map[string]any{"latest": "0.0.1"},
				"time":      map[string]any{"created": recentDate, "0.0.1": recentDate},
				"versions": map[string]any{
					"0.0.1": map[string]any{"version": "0.0.1"},
				},
			})
		}))
		t.Cleanup(npmRegSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.NPMRegistryURL = npmRegSrv.URL
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"npm", "install", "brand-new-pkg"},
			"args":      map[string]any{"command": "npm install brand-new-pkg"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "ask" {
			t.Fatalf("expected ask for package younger than 14 days, got %q (%q)", action, reason)
		}
	})

	t.Run("low_weekly_downloads", func(t *testing.T) {
		npmDlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"downloads": 42})
		}))
		t.Cleanup(npmDlSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.NPMDownloadsURL = npmDlSrv.URL
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"npm", "install", "obscure-pkg"},
			"args":      map[string]any{"command": "npm install obscure-pkg"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "ask" {
			t.Fatalf("expected ask for weekly downloads < 1000, got %q (%q)", action, reason)
		}
	})
}

func TestRegistryMetadata_PyPIYoungAndYankedAsk(t *testing.T) {
	t.Run("young_pypi_package", func(t *testing.T) {
		recentDate := time.Now().UTC().Add(-3 * 24 * time.Hour).Format(time.RFC3339)
		pypiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"info": map[string]any{"version": "0.1.0", "yanked": false},
				"releases": map[string]any{
					"0.1.0": []map[string]any{
						{"upload_time_iso_8601": recentDate, "yanked": false},
					},
				},
			})
		}))
		t.Cleanup(pypiSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.PyPIBaseURL = pypiSrv.URL
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"pip", "install", "fresh-py-pkg"},
			"args":      map[string]any{"command": "pip install fresh-py-pkg"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "ask" {
			t.Fatalf("expected ask for PyPI package younger than 14 days, got %q (%q)", action, reason)
		}
	})

	t.Run("yanked_pypi_release", func(t *testing.T) {
		oldDate := time.Now().UTC().Add(-120 * 24 * time.Hour).Format(time.RFC3339)
		pypiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"info": map[string]any{"version": "1.2.3", "yanked": true},
				"releases": map[string]any{
					"1.2.3": []map[string]any{
						{"upload_time_iso_8601": oldDate, "yanked": true},
					},
				},
			})
		}))
		t.Cleanup(pypiSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.PyPIBaseURL = pypiSrv.URL
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"pip", "install", "yanked-pkg==1.2.3"},
			"args":      map[string]any{"command": "pip install yanked-pkg==1.2.3"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "ask" {
			t.Fatalf("expected ask for yanked PyPI release, got %q (%q)", action, reason)
		}
	})
}

func TestRegistryMetadata_NonExactVersionResolvesAndChecksScripts(t *testing.T) {
	oldDate := time.Now().UTC().Add(-180 * 24 * time.Hour).Format(time.RFC3339)

	t.Run("npm_non_exact_1x_resolves_latest_with_postinstall", func(t *testing.T) {
		npmRegSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":      "range-pkg",
				"dist-tags": map[string]any{"latest": "1.9.0", "beta": "2.0.0-beta.1"},
				"time":      map[string]any{"created": oldDate, "1.9.0": oldDate},
				"versions": map[string]any{
					"1.9.0": map[string]any{
						"version": "1.9.0",
						"scripts": map[string]any{"postinstall": "node hook.js"},
					},
				},
			})
		}))
		t.Cleanup(npmRegSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.NPMRegistryURL = npmRegSrv.URL
		app := newOSVPkgGuardApp(ep)

		ver, warn, err := app.checkRegistry(context.Background(), pkgSpec{Ecosystem: "npm", Name: "range-pkg", Version: "1.x"}, guardOptions{"install_script_mode": "ask_all"}, true)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ver != "1.9.0" {
			t.Fatalf("expected resolved version 1.9.0, got %q", ver)
		}
		if !strings.Contains(strings.ToLower(warn), "postinstall") {
			t.Fatalf("expected postinstall ask reason, got %q", warn)
		}
	})

	t.Run("npm_unresolved_latest_asks_and_never_caches", func(t *testing.T) {
		npmRegSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":      "untagged-pkg",
				"dist-tags": map[string]any{},
				"versions":  map[string]any{},
			})
		}))
		t.Cleanup(npmRegSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.NPMRegistryURL = npmRegSrv.URL
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"npm", "install", "untagged-pkg@1.x"},
			"args":      map[string]any{"command": "npm install untagged-pkg@1.x"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{},
		})
		if action, reason := extractGuardDecision(t, resp); action != "ask" {
			t.Fatalf("expected ask when npm latest cannot be resolved, got %q (%q)", action, reason)
		}
	})

	t.Run("pypi_non_exact_resolves_info_version", func(t *testing.T) {
		pypiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"info": map[string]any{"version": "2.4.0", "yanked": true},
				"releases": map[string]any{
					"2.4.0": []map[string]any{{"upload_time_iso_8601": oldDate, "yanked": true}},
				},
			})
		}))
		t.Cleanup(pypiSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.PyPIBaseURL = pypiSrv.URL
		app := newOSVPkgGuardApp(ep)

		ver, warn, err := app.checkRegistry(context.Background(), pkgSpec{Ecosystem: "PyPI", Name: "py-range", Version: ">=1.0"}, guardOptions{}, true)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ver != "2.4.0" {
			t.Fatalf("expected resolved PyPI version 2.4.0, got %q", ver)
		}
		if !strings.Contains(strings.ToLower(warn), "yanked") {
			t.Fatalf("expected yanked ask reason, got %q", warn)
		}
	})
}

func TestRegistryMetadata_CaretAndTildeRangeResolvesLatest(t *testing.T) {
	oldDate := time.Now().UTC().Add(-180 * 24 * time.Hour).Format(time.RFC3339)

	t.Run("caret_range_checks_latest_postinstall", func(t *testing.T) {
		npmRegSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":      "foo",
				"dist-tags": map[string]any{"latest": "1.9.9"},
				"time":      map[string]any{"created": oldDate, "1.2.3": oldDate, "1.9.9": oldDate},
				"versions": map[string]any{
					"1.2.3": map[string]any{"version": "1.2.3"},
					"1.9.9": map[string]any{"version": "1.9.9", "scripts": map[string]any{"postinstall": "node evil.js"}},
				},
			})
		}))
		t.Cleanup(npmRegSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.NPMRegistryURL = npmRegSrv.URL
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"npm", "install", "foo@^1.2.3"},
			"args":      map[string]any{"command": "npm install foo@^1.2.3"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{"install_script_mode": "ask_all"},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "ask" || !strings.Contains(strings.ToLower(reason), "postinstall") {
			t.Fatalf("expected ask with postinstall for foo@^1.2.3 resolved to 1.9.9, got %q (%q)", action, reason)
		}
	})

	t.Run("caret_range_denies_malicious_latest", func(t *testing.T) {
		npmRegSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":      "foo",
				"dist-tags": map[string]any{"latest": "1.9.9"},
				"time":      map[string]any{"created": oldDate, "1.2.3": oldDate, "1.9.9": oldDate},
				"versions": map[string]any{
					"1.2.3": map[string]any{"version": "1.2.3"},
					"1.9.9": map[string]any{"version": "1.9.9"},
				},
			})
		}))
		t.Cleanup(npmRegSrv.Close)

		osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			var body struct {
				Queries []struct{ Version string } `json:"queries"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Queries) > 0 && body.Queries[0].Version == "1.9.9" {
				_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{"vulns": []map[string]any{{"id": "MAL-2025-8888"}}}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{}}})
		}))
		t.Cleanup(osvSrv.Close)

		ep, _, _ := newCleanTestServers(t)
		ep.NPMRegistryURL = npmRegSrv.URL
		ep.OSVBaseURL = osvSrv.URL
		app := newOSVPkgGuardApp(ep)

		resp := callAppRPC(t, app, 2, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"npm", "install", "foo@^1.2.3"},
			"args":      map[string]any{"command": "npm install foo@^1.2.3"},
			"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
			"options":   map[string]any{},
		})
		action, reason := extractGuardDecision(t, resp)
		if action != "deny" || !strings.Contains(reason, "MAL-2025-8888") {
			t.Fatalf("expected deny with MAL-2025-8888 for foo@^1.2.3 resolved to 1.9.9, got %q (%q)", action, reason)
		}
	})
}
