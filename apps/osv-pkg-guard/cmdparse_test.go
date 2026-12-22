package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

type recordedOSVQuery struct {
	Name      string
	Ecosystem string
	Version   string
}

func newRecordingOSVServer(t *testing.T) (*httptest.Server, *[]recordedOSVQuery, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var recorded []recordedOSVQuery

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Queries []struct {
				Package struct {
					Name      string `json:"name"`
					Ecosystem string `json:"ecosystem"`
				} `json:"package"`
				Version string `json:"version"`
			} `json:"queries"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		for _, q := range body.Queries {
			recorded = append(recorded, recordedOSVQuery{
				Name:      q.Package.Name,
				Ecosystem: q.Package.Ecosystem,
				Version:   q.Version,
			})
		}
		mu.Unlock()

		results := make([]map[string]any, len(body.Queries))
		for i := range results {
			results[i] = map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	t.Cleanup(srv.Close)
	return srv, &recorded, &mu
}

func TestCommandParsing_EcosystemsAndFlags(t *testing.T) {
	cases := []struct {
		name    string
		cmd     string
		tokens  []any
		wantEco string
		wantPkg string
		wantVer string
	}{
		{name: "npm_install_pinned", cmd: "npm install lodash@4.17.21", wantEco: "npm", wantPkg: "lodash", wantVer: "4.17.21"},
		{name: "npm_prefix_flag_and_dev", cmd: "npm --prefix web i -D @scope/pkg@2.1.0", wantEco: "npm", wantPkg: "@scope/pkg", wantVer: "2.1.0"},
		{name: "pnpm_add", cmd: "pnpm add zod", wantEco: "npm", wantPkg: "zod"},
		{name: "yarn_add", cmd: "yarn add react@18.2.0", wantEco: "npm", wantPkg: "react", wantVer: "18.2.0"},
		{name: "bun_add", cmd: "bun add hono", wantEco: "npm", wantPkg: "hono"},
		{name: "npx_single", cmd: "npx cowsay@1.5.0 hello", wantEco: "npm", wantPkg: "cowsay", wantVer: "1.5.0"},
		{name: "bunx_single", cmd: "bunx tsx", wantEco: "npm", wantPkg: "tsx"},
		{name: "pip_install_pinned", cmd: "pip install requests==2.31.0", wantEco: "PyPI", wantPkg: "requests", wantVer: "2.31.0"},
		{name: "pip3_install", cmd: "pip3 install numpy", wantEco: "PyPI", wantPkg: "numpy"},
		{name: "python_m_pip", cmd: "python -m pip install flask==3.0.0", wantEco: "PyPI", wantPkg: "flask", wantVer: "3.0.0"},
		{name: "python3_m_pip", cmd: "python3 -m pip install httpx", wantEco: "PyPI", wantPkg: "httpx"},
		{name: "py_m_pip", cmd: "py -m pip install pydantic", wantEco: "PyPI", wantPkg: "pydantic"},
		{name: "uv_add", cmd: "uv add fastapi", wantEco: "PyPI", wantPkg: "fastapi"},
		{name: "uv_pip_install", cmd: "uv pip install uvicorn", wantEco: "PyPI", wantPkg: "uvicorn"},
		{name: "uvx_single", cmd: "uvx ruff", wantEco: "PyPI", wantPkg: "ruff"},
		{name: "poetry_add", cmd: "poetry add click", wantEco: "PyPI", wantPkg: "click"},
		{name: "cargo_add", cmd: "cargo add serde@1.0.200", wantEco: "crates.io", wantPkg: "serde", wantVer: "1.0.200"},
		{name: "cargo_install", cmd: "cargo install ripgrep", wantEco: "crates.io", wantPkg: "ripgrep"},
		{name: "composer_require", cmd: "composer require monolog/monolog", wantEco: "Packagist", wantPkg: "monolog/monolog"},
		{name: "go_get", cmd: "go get github.com/pkg/errors@v0.9.1", wantEco: "Go", wantPkg: "github.com/pkg/errors", wantVer: "v0.9.1"},
		{name: "go_install", cmd: "go install golang.org/x/tools/gopls@latest", wantEco: "Go", wantPkg: "golang.org/x/tools/gopls"},
		{name: "chained_shell_segments", cmd: "cd web && npm install left-pad@1.3.0", tokens: []any{"cd", "web"}, wantEco: "npm", wantPkg: "left-pad", wantVer: "1.3.0"},
		{name: "tokens_fallback", cmd: "", tokens: []any{"pip3", "install", "boto3==1.34.0"}, wantEco: "PyPI", wantPkg: "boto3", wantVer: "1.34.0"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			osvSrv, recorded, mu := newRecordingOSVServer(t)
			ep, _, _ := newCleanTestServers(t)
			ep.OSVBaseURL = osvSrv.URL
			app := newOSVPkgGuardApp(ep)

			argsMap := map[string]any{}
			if tc.cmd != "" {
				argsMap["command"] = tc.cmd
			}
			resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
				"tool_name": "run_command",
				"tokens":    tc.tokens,
				"args":      argsMap,
				"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
				"options":   map[string]any{"cache_ttl_sec": 0},
			})
			action, reason := extractGuardDecision(t, resp)
			if action != "allow" {
				t.Fatalf("expected allow for clean pkg, got %q (%q)", action, reason)
			}

			mu.Lock()
			defer mu.Unlock()
			found := false
			for _, q := range *recorded {
				if q.Ecosystem == tc.wantEco && q.Name == tc.wantPkg && (tc.wantVer == "" || q.Version == tc.wantVer) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected OSV query {eco=%q name=%q ver=%q}, got %+v", tc.wantEco, tc.wantPkg, tc.wantVer, *recorded)
			}
		})
	}
}

func TestCommandParsing_NonInstallVerbsExitFastNoMatch(t *testing.T) {
	nonInstalls := []struct {
		name string
		cmd  string
	}{
		{name: "npm_test", cmd: "npm test"},
		{name: "npm_run_build", cmd: "npm run build"},
		{name: "pnpm_run_lint", cmd: "pnpm run lint"},
		{name: "yarn_test", cmd: "yarn test"},
		{name: "pip_list", cmd: "pip list"},
		{name: "poetry_run_pytest", cmd: "poetry run pytest"},
		{name: "uv_run_pytest", cmd: "uv run pytest"},
	}

	for _, tc := range nonInstalls {
		t.Run(tc.name, func(t *testing.T) {
			ep, osvCalls, regCalls := newCleanTestServers(t)
			app := newOSVPkgGuardApp(ep)

			resp := callAppRPC(t, app, 1, "guard.eval", map[string]any{
				"tool_name": "run_command",
				"tokens":    []any{},
				"args":      map[string]any{"command": tc.cmd},
				"context":   map[string]any{"cwd": t.TempDir(), "state_dir": t.TempDir()},
				"options":   map[string]any{},
			})
			action, _ := extractGuardDecision(t, resp)
			if action != "" {
				t.Fatalf("cmd=%q: expected no-match (empty decision), got %q", tc.cmd, action)
			}
			if osvCalls.Load() != 0 || regCalls.Load() != 0 {
				t.Fatalf("cmd=%q: expected 0 HTTP calls on non-install verb, got osv=%d reg=%d",
					tc.cmd, osvCalls.Load(), regCalls.Load())
			}
		})
	}
}
