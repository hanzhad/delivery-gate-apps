package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

const testSocketKey = "skt_test_secret_value_do_not_leak_987654"

type purlRequest struct {
	Components []struct {
		PURL string `json:"purl"`
	} `json:"components"`
}

func newTestApp(t *testing.T, baseURL string) (*socketPkgGuardApp, string) {
	t.Helper()
	stateDir := t.TempDir()
	t.Setenv("PR_GATE_STATE_DIR", stateDir)
	app := newAppWithBaseURL(baseURL)
	if err := app.Initialize(context.Background(), map[string]any{
		"env": map[string]any{"state_dir": stateDir},
	}); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}
	return app, stateDir
}

func evalSocketGuard(t *testing.T, app *socketPkgGuardApp, params map[string]any) sdk.GuardResult {
	t.Helper()
	var g sdk.Guard = app
	res, err := g.Eval(context.Background(), params)
	if err != nil {
		t.Fatalf("Eval(%#v) returned unexpected error: %v", params, err)
	}
	return res
}

func assertGuardAction(t *testing.T, label string, res sdk.GuardResult, want string) {
	t.Helper()
	if res.Decision == nil {
		t.Fatalf("%s: got nil decision, want action %q", label, want)
	}
	if res.Decision.Action != want {
		t.Fatalf("%s: got action %q (reason=%q), want %q", label, res.Decision.Action, res.Decision.Reason, want)
	}
	if strings.TrimSpace(res.Decision.Reason) == "" {
		t.Fatalf("%s: expected non-empty reason for action %q", label, want)
	}
	if strings.Contains(res.Decision.Reason, testSocketKey) {
		t.Fatalf("%s: decision reason leaked SOCKET_API_KEY", label)
	}
}

func assertGuardAllowedOrNoMatch(t *testing.T, label string, res sdk.GuardResult) {
	t.Helper()
	if res.Decision != nil && res.Decision.Action != "allow" {
		t.Fatalf("%s: got action %q (reason=%q), want allow or no-match", label, res.Decision.Action, res.Decision.Reason)
	}
}

func decodePURLRequest(t *testing.T, r *http.Request) []string {
	t.Helper()
	var body purlRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Fatalf("decode PURL request: %v", err)
	}
	out := make([]string, 0, len(body.Components))
	for _, c := range body.Components {
		out = append(out, c.PURL)
	}
	return out
}

func writeNDJSON(t *testing.T, w http.ResponseWriter, records ...map[string]any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	for _, rec := range records {
		if err := enc.Encode(rec); err != nil {
			t.Fatalf("encode NDJSON record: %v", err)
		}
	}
}

func TestSDKAppContract(t *testing.T) {
	app := newApp()
	sdktest.RunContract(t, app, appMeta(), "app.json", serveOptions(app)...)
}

func TestManifestSchemaAndTriggers(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var manifest struct {
		Schema       int      `json:"schema"`
		Name         string   `json:"name"`
		APIVersion   int      `json:"api_version"`
		Kind         string   `json:"kind"`
		Provides     []string `json:"provides"`
		Scopes       []string `json:"scopes"`
		EnvAllowlist []string `json:"env_allowlist"`
		EnvPrefixes  []string `json:"env_prefixes"`
		Guard        struct {
			TriggerCommands []string `json:"trigger_commands"`
		} `json:"guard"`
		OptionWeakening map[string]string `json:"option_weakening"`
		Agent           struct {
			OptionsSchema struct {
				AdditionalProperties *bool                     `json:"additionalProperties"`
				Properties           map[string]map[string]any `json:"properties"`
			} `json:"options_schema"`
		} `json:"agent"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse app.json: %v", err)
	}
	if manifest.Schema != 1 || manifest.Name != "socket-pkg-guard" || manifest.APIVersion != 1 || manifest.Kind != "guard" {
		t.Fatalf("unexpected manifest identity: %+v", manifest)
	}
	if !slices.Equal(manifest.Provides, []string{"guard"}) {
		t.Fatalf("provides = %v, want [guard]", manifest.Provides)
	}
	for _, scope := range []string{"global", "project"} {
		if !slices.Contains(manifest.Scopes, scope) {
			t.Fatalf("scopes = %v, missing %q", manifest.Scopes, scope)
		}
	}
	if !slices.Equal(manifest.EnvAllowlist, []string{"SOCKET_API_KEY"}) {
		t.Fatalf("env_allowlist = %v, want [SOCKET_API_KEY]", manifest.EnvAllowlist)
	}
	if len(manifest.EnvPrefixes) != 0 {
		t.Fatalf("env_prefixes = %v, want empty", manifest.EnvPrefixes)
	}

	wantTriggers := []string{
		"npm", "pnpm", "yarn", "bun", "npx", "bunx",
		"pip", "pip3", "uv", "uvx", "poetry", "composer",
		"cargo add", "cargo build", "cargo install",
		"go get", "go mod", "go install",
		"python -m", "python3 -m", "py -m",
	}
	for _, cmd := range wantTriggers {
		if !slices.Contains(manifest.Guard.TriggerCommands, cmd) {
			t.Errorf("guard.trigger_commands missing %q", cmd)
		}
	}

	props := manifest.Agent.OptionsSchema.Properties
	if _, hasURL := props["api_base_url"]; hasURL {
		t.Fatalf("options_schema must not declare api_base_url")
	}
	if manifest.Agent.OptionsSchema.AdditionalProperties == nil || *manifest.Agent.OptionsSchema.AdditionalProperties {
		t.Fatalf("options_schema.additionalProperties must be false")
	}
	if got := props["inline_timeout_ms"]["default"]; got != float64(1800) {
		t.Fatalf("inline_timeout_ms default = %v, want 1800", got)
	}
	if got := props["on_container_lockfile"]["default"]; got != "ask" {
		t.Fatalf("on_container_lockfile default = %v, want ask", got)
	}
	for _, key := range []string{"deny_alert_types", "ask_alert_types", "on_missing_key", "on_infra_error", "missing_lockfile_action", "on_container_lockfile"} {
		if manifest.OptionWeakening[key] == "" {
			t.Errorf("option_weakening missing %q", key)
		}
	}
}

func TestMissingSocketAPIKey(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", "")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	app, _ := newTestApp(t, srv.URL)

	res := evalSocketGuard(t, app, map[string]any{
		"tool_name": "Bash",
		"tokens":    []string{"npm", "install", "lodash@4.17.21"},
		"args":      map[string]any{"command": "npm install lodash@4.17.21"},
		"options":   map[string]any{},
	})
	assertGuardAction(t, "missing key default", res, "ask")
	if !strings.Contains(res.Decision.Reason, "SOCKET_API_KEY") {
		t.Fatalf("reason %q should mention SOCKET_API_KEY", res.Decision.Reason)
	}

	denyRes := evalSocketGuard(t, app, map[string]any{
		"tool_name": "Bash",
		"tokens":    []string{"npm", "install", "lodash@4.17.21"},
		"args":      map[string]any{"command": "npm install lodash@4.17.21"},
		"options":   map[string]any{"on_missing_key": "deny"},
	})
	assertGuardAction(t, "missing key deny", denyRes, "deny")

	noMatch := evalSocketGuard(t, app, map[string]any{
		"tool_name": "Bash",
		"tokens":    []string{"npm", "test"},
		"args":      map[string]any{"command": "npm test"},
		"options":   map[string]any{},
	})
	assertGuardAllowedOrNoMatch(t, "non-install without key", noMatch)

	if calls.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls without API key, got %d", calls.Load())
	}
}

func TestInfraErrorsAndTimeout(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)

	statuses := []struct {
		name string
		code int
	}{
		{name: "unauthorized_401", code: http.StatusUnauthorized},
		{name: "forbidden_403", code: http.StatusForbidden},
		{name: "rate_limited_429", code: http.StatusTooManyRequests},
		{name: "server_error_500", code: http.StatusInternalServerError},
	}

	for _, tc := range statuses {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(`{"error":{"message":"upstream failure"}}`))
			}))
			defer srv.Close()

			app, _ := newTestApp(t, srv.URL)
			askRes := evalSocketGuard(t, app, map[string]any{
				"tool_name": "Bash",
				"tokens":    []string{"npm", "install", "axios@1.7.0"},
				"args":      map[string]any{"command": "npm install axios@1.7.0"},
				"options":   map[string]any{},
			})
			assertGuardAction(t, tc.name+" default ask", askRes, "ask")

			denyRes := evalSocketGuard(t, app, map[string]any{
				"tool_name": "Bash",
				"tokens":    []string{"npm", "install", "axios@1.7.0"},
				"args":      map[string]any{"command": "npm install axios@1.7.0"},
				"options":   map[string]any{"on_infra_error": "deny"},
			})
			assertGuardAction(t, tc.name+" deny", denyRes, "deny")
		})
	}

	t.Run("inline_timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(2 * time.Second):
				w.WriteHeader(http.StatusOK)
			case <-r.Context().Done():
			}
		}))
		defer srv.Close()

		app, _ := newTestApp(t, srv.URL)
		start := time.Now()
		res := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"npm", "install", "slow-pkg@1.0.0"},
			"args":      map[string]any{"command": "npm install slow-pkg@1.0.0"},
			"options":   map[string]any{"inline_timeout_ms": 500},
		})
		if elapsed := time.Since(start); elapsed > 1800*time.Millisecond {
			t.Fatalf("inline timeout took %v, expected <= 1.8s", elapsed)
		}
		assertGuardAction(t, "timeout ask", res, "ask")
		if !strings.Contains(res.Decision.Reason, "scan-lockfile") {
			t.Fatalf("timeout reason %q should include scan-lockfile hint", res.Decision.Reason)
		}
	})
}

func TestSinglePackageEcosystemsAndChainedCommands(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)

	cases := []struct {
		name     string
		tool     string
		argKey   string
		cmd      string
		tokens   []string
		wantPURL string
	}{
		{
			name:     "npm_pinned",
			tool:     "Bash",
			argKey:   "command",
			cmd:      "npm install lodash@4.17.21",
			tokens:   []string{"npm", "install", "lodash@4.17.21"},
			wantPURL: "pkg:npm/lodash@4.17.21",
		},
		{
			name:     "pnpm_scoped",
			tool:     "run_command",
			argKey:   "CommandLine",
			cmd:      "pnpm add -D @types/node@22.0.0",
			tokens:   []string{"pnpm", "add", "-D", "@types/node@22.0.0"},
			wantPURL: "pkg:npm/%40types/node@22.0.0",
		},
		{
			name:     "yarn_add",
			tool:     "Bash",
			argKey:   "command",
			cmd:      "yarn add express@4.19.2",
			tokens:   []string{"yarn", "add", "express@4.19.2"},
			wantPURL: "pkg:npm/express@4.19.2",
		},
		{
			name:     "bun_add",
			tool:     "Bash",
			argKey:   "command",
			cmd:      "bun add zod@3.23.8",
			tokens:   []string{"bun", "add", "zod@3.23.8"},
			wantPURL: "pkg:npm/zod@3.23.8",
		},
		{
			name:     "npx_exec",
			tool:     "Bash",
			argKey:   "command",
			cmd:      "npx -y cowsay@1.6.0 hi",
			tokens:   []string{"npx", "-y", "cowsay@1.6.0", "hi"},
			wantPURL: "pkg:npm/cowsay@1.6.0",
		},
		{
			name:     "pip_install",
			tool:     "Bash",
			argKey:   "command",
			cmd:      "pip install requests==2.32.3",
			tokens:   []string{"pip", "install", "requests==2.32.3"},
			wantPURL: "pkg:pypi/requests@2.32.3",
		},
		{
			name:     "python_m_pip",
			tool:     "run_command",
			argKey:   "CommandLine",
			cmd:      "python3 -m pip install flask==3.0.3",
			tokens:   []string{"python3", "-m", "pip", "install", "flask==3.0.3"},
			wantPURL: "pkg:pypi/flask@3.0.3",
		},
		{
			name:     "uv_add",
			tool:     "Bash",
			argKey:   "command",
			cmd:      "uv add httpx==0.27.2",
			tokens:   []string{"uv", "add", "httpx==0.27.2"},
			wantPURL: "pkg:pypi/httpx@0.27.2",
		},
		{
			name:     "poetry_add",
			tool:     "Bash",
			argKey:   "command",
			cmd:      "poetry add click==8.1.7",
			tokens:   []string{"poetry", "add", "click==8.1.7"},
			wantPURL: "pkg:pypi/click@8.1.7",
		},
		{
			name:     "cargo_add",
			tool:     "Bash",
			argKey:   "command",
			cmd:      "cargo add serde@1.0.210",
			tokens:   []string{"cargo", "add", "serde@1.0.210"},
			wantPURL: "pkg:cargo/serde@1.0.210",
		},
		{
			name:     "composer_require",
			tool:     "Bash",
			argKey:   "command",
			cmd:      "composer require monolog/monolog:3.7.0",
			tokens:   []string{"composer", "require", "monolog/monolog:3.7.0"},
			wantPURL: "pkg:composer/monolog/monolog@3.7.0",
		},
		{
			name:     "go_get",
			tool:     "Bash",
			argKey:   "command",
			cmd:      "go get golang.org/x/text@v0.19.0",
			tokens:   []string{"go", "get", "golang.org/x/text@v0.19.0"},
			wantPURL: "pkg:golang/golang.org/x/text@v0.19.0",
		},
		{
			name:     "chained_shell_segment",
			tool:     "run_command",
			argKey:   "CommandLine",
			cmd:      "cd web && npm install chalk@5.3.0",
			tokens:   []string{"cd", "web"},
			wantPURL: "pkg:npm/chalk@5.3.0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotAuth string
			var gotPath string
			var gotPURLs []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth = r.Header.Get("Authorization")
				gotPath = r.URL.Path
				gotPURLs = decodePURLRequest(t, r)
				writeNDJSON(t, w, map[string]any{"name": "ok", "alerts": []any{}})
			}))
			defer srv.Close()

			app, _ := newTestApp(t, srv.URL)
			res := evalSocketGuard(t, app, map[string]any{
				"tool_name": tc.tool,
				"tokens":    tc.tokens,
				"args":      map[string]any{tc.argKey: tc.cmd},
				"options":   map[string]any{},
			})
			assertGuardAllowedOrNoMatch(t, tc.name, res)
			if gotPath != "/v0/purl" {
				t.Fatalf("request path = %q, want /v0/purl", gotPath)
			}
			if gotAuth != "Bearer "+testSocketKey {
				t.Fatalf("Authorization header = %q, want Bearer <key>", gotAuth)
			}
			altPURL := strings.ReplaceAll(tc.wantPURL, "%40", "@")
			if !slices.Contains(gotPURLs, tc.wantPURL) && !slices.Contains(gotPURLs, altPURL) {
				t.Fatalf("requested PURLs = %v, want %q (or %q)", gotPURLs, tc.wantPURL, altPURL)
			}
		})
	}
}

func TestAlertVerdictsAndAllowlist(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)

	t.Run("malware_category_denies", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeNDJSON(t, w, map[string]any{
				"type":    "npm",
				"name":    "evil-pkg",
				"version": "1.0.0",
				"alerts": []map[string]any{
					{"type": "customMalwareAlert", "severity": "critical", "category": "malware"},
				},
			})
		}))
		defer srv.Close()

		app, _ := newTestApp(t, srv.URL)
		res := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"npm", "install", "evil-pkg@1.0.0"},
			"args":      map[string]any{"command": "npm install evil-pkg@1.0.0"},
			"options":   map[string]any{},
		})
		assertGuardAction(t, "malware category", res, "deny")
	})

	t.Run("deny_alert_type_denies_over_ask", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeNDJSON(t, w, map[string]any{
				"type":    "npm",
				"name":    "mixed-pkg",
				"version": "2.0.0",
				"alerts": []map[string]any{
					{"type": "installScripts", "severity": "middle", "category": "supplyChainRisk"},
					{"type": "knownMalware", "severity": "critical", "category": "supplyChainRisk"},
				},
			})
		}))
		defer srv.Close()

		app, _ := newTestApp(t, srv.URL)
		res := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"npm", "install", "mixed-pkg@2.0.0"},
			"args":      map[string]any{"command": "npm install mixed-pkg@2.0.0"},
			"options":   map[string]any{},
		})
		assertGuardAction(t, "deny over ask", res, "deny")
	})

	t.Run("ask_alert_type_asks", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeNDJSON(t, w, map[string]any{
				"type":    "npm",
				"name":    "script-pkg",
				"version": "1.2.3",
				"alerts": []map[string]any{
					{"type": "installScripts", "severity": "middle", "category": "supplyChainRisk"},
				},
			})
		}))
		defer srv.Close()

		app, _ := newTestApp(t, srv.URL)
		res := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"npm", "install", "script-pkg@1.2.3"},
			"args":      map[string]any{"command": "npm install script-pkg@1.2.3"},
			"options":   map[string]any{},
		})
		assertGuardAction(t, "ask alert", res, "ask")
	})

	t.Run("allowlisted_purl_allows", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeNDJSON(t, w, map[string]any{
				"type":    "npm",
				"name":    "esbuild",
				"version": "0.24.0",
				"alerts": []map[string]any{
					{"type": "installScripts", "severity": "middle", "category": "supplyChainRisk"},
				},
			})
		}))
		defer srv.Close()

		app, _ := newTestApp(t, srv.URL)
		res := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"npm", "install", "esbuild@0.24.0"},
			"args":      map[string]any{"command": "npm install esbuild@0.24.0"},
			"options":   map[string]any{"allowlisted_purls": []any{"pkg:npm/esbuild@0.24.0"}},
		})
		assertGuardAllowedOrNoMatch(t, "allowlisted purl", res)
	})
}

func TestCacheHitAndNoSecretLeakInCache(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeNDJSON(t, w, map[string]any{
			"type":    "npm",
			"name":    "cached-pkg",
			"version": "1.0.0",
			"alerts":  []any{},
		})
	}))
	defer srv.Close()

	app, stateDir := newTestApp(t, srv.URL)

	params := map[string]any{
		"tool_name": "Bash",
		"tokens":    []string{"npm", "install", "cached-pkg@1.0.0"},
		"args":      map[string]any{"command": "npm install cached-pkg@1.0.0"},
		"options":   map[string]any{"cache_ttl_sec": 900},
	}

	res1 := evalSocketGuard(t, app, params)
	assertGuardAllowedOrNoMatch(t, "first clean call", res1)
	if calls.Load() != 1 {
		t.Fatalf("expected 1 HTTP call on cache miss, got %d", calls.Load())
	}

	res2 := evalSocketGuard(t, app, params)
	assertGuardAllowedOrNoMatch(t, "second cached call", res2)
	if calls.Load() != 1 {
		t.Fatalf("expected cache hit with 1 total HTTP call, got %d", calls.Load())
	}

	cacheDir := filepath.Join(stateDir, "cache", "socket-pkg-guard")
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("expected cache dir %s: %v", cacheDir, err)
	}
	if len(entries) == 0 {
		t.Fatalf("expected at least one cache file in %s", cacheDir)
	}
	for _, entry := range entries {
		data, readErr := os.ReadFile(filepath.Join(cacheDir, entry.Name()))
		if readErr != nil {
			t.Fatalf("read cache file %s: %v", entry.Name(), readErr)
		}
		if strings.Contains(string(data), testSocketKey) {
			t.Fatalf("cache file %s leaked SOCKET_API_KEY", entry.Name())
		}
	}
}

func TestStdioServeGuardEvalRoundTrip(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeNDJSON(t, w, map[string]any{
			"type":    "npm",
			"name":    "bad-stdio-pkg",
			"version": "0.0.1",
			"alerts": []map[string]any{
				{"type": "malware", "severity": "critical", "category": "malware"},
			},
		})
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	t.Setenv("PR_GATE_STATE_DIR", stateDir)
	app := newAppWithBaseURL(srv.URL)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- sdk.Serve(context.Background(), app, appMeta(), inR, outW, serveOptions(app)...)
		_ = outW.Close()
	}()

	reader := bufio.NewReader(outR)
	writeFrame := func(frame map[string]any) {
		t.Helper()
		b, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}
	readFrame := func() map[string]any {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		var resp map[string]any
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatalf("unmarshal frame: %v", err)
		}
		return resp
	}

	writeFrame(map[string]any{
		"api_version": 1,
		"id":          1,
		"method":      "initialize",
		"params":      map[string]any{"env": map[string]any{"state_dir": stateDir}},
	})
	if initResp := readFrame(); initResp["ok"] != true {
		t.Fatalf("initialize failed: %#v", initResp)
	}

	writeFrame(map[string]any{
		"api_version": 1,
		"id":          2,
		"method":      "guard.eval",
		"params": map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"npm", "install", "bad-stdio-pkg@0.0.1"},
			"args":      map[string]any{"command": "npm install bad-stdio-pkg@0.0.1"},
			"options":   map[string]any{},
		},
	})
	evalResp := readFrame()
	if evalResp["ok"] != true {
		t.Fatalf("guard.eval failed: %#v", evalResp)
	}
	resMap, _ := evalResp["result"].(map[string]any)
	decMap, _ := resMap["decision"].(map[string]any)
	if decMap["action"] != "deny" {
		t.Fatalf("guard.eval decision = %#v, want deny", decMap)
	}

	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("sdk.Serve exited with error: %v", err)
	}
}

func TestMalformedOrTruncatedNDJSONFailsClosed(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)

	cases := []struct {
		name string
		body string
		cmd  string
		toks []string
	}{
		{name: "invalid_json_line", body: "not json\n", cmd: "npm install bad-json-pkg", toks: []string{"npm", "install", "bad-json-pkg"}},
		{name: "truncated_empty_object_for_two_purls", body: "{}\n", cmd: "npm install pkg-one pkg-two", toks: []string{"npm", "install", "pkg-one", "pkg-two"}},
		{name: "empty_body", body: "", cmd: "npm install empty-body-pkg", toks: []string{"npm", "install", "empty-body-pkg"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			app, stateDir := newTestApp(t, srv.URL)
			res := evalSocketGuard(t, app, map[string]any{
				"tool_name": "Bash",
				"tokens":    tc.toks,
				"args":      map[string]any{"command": tc.cmd},
				"options":   map[string]any{"cache_ttl_sec": 900},
			})
			assertGuardAction(t, tc.name+" default ask", res, "ask")

			denyRes := evalSocketGuard(t, app, map[string]any{
				"tool_name": "Bash",
				"tokens":    tc.toks,
				"args":      map[string]any{"command": tc.cmd},
				"options":   map[string]any{"on_infra_error": "deny", "cache_ttl_sec": 900},
			})
			assertGuardAction(t, tc.name+" deny", denyRes, "deny")

			cacheDir := filepath.Join(stateDir, "cache", "socket-pkg-guard")
			if entries, err := os.ReadDir(cacheDir); err == nil && len(entries) > 0 {
				t.Fatalf("%s: expected no clean cache entries, found %d", tc.name, len(entries))
			}
		})
	}
}

func TestNpmFlagValuesAndYarnWorkspaceParsing(t *testing.T) {
	cases := []struct {
		name     string
		cmd      string
		wantPURL string
	}{
		{name: "npm_registry_before_verb", cmd: "npm --registry https://r.example.com install evil", wantPURL: "pkg:npm/evil"},
		{name: "npm_registry_after_verb", cmd: "npm install --registry https://r.example.com evil", wantPURL: "pkg:npm/evil"},
		{name: "pnpm_filter_before_verb", cmd: "pnpm --filter app add evil", wantPURL: "pkg:npm/evil"},
		{name: "yarn_workspace_add", cmd: "yarn workspace app add evil", wantPURL: "pkg:npm/evil"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			intents := parseCommandIntents(tc.cmd, nil, "/p")
			if len(intents) != 1 {
				t.Fatalf("parseCommandIntents(%q) returned %d intents, want 1", tc.cmd, len(intents))
			}
			if !slices.Equal(intents[0].PURLs, []string{tc.wantPURL}) {
				t.Fatalf("parseCommandIntents(%q) PURLs = %v, want [%s]", tc.cmd, intents[0].PURLs, tc.wantPURL)
			}
		})
	}
}
