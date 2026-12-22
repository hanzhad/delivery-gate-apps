package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func writeFixture(t *testing.T, dir, name, content string) string {
	t.Helper()
	full := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
	return full
}

func TestLockfileParsingAcrossAllEcosystems(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)

	cases := []struct {
		name     string
		file     string
		content  string
		cmd      string
		tokens   []string
		wantPURL string
	}{
		{
			name: "package_lock_json",
			file: "package-lock.json",
			content: `{
  "name": "demo",
  "lockfileVersion": 3,
  "packages": {
    "": {"name": "demo", "version": "1.0.0"},
    "node_modules/left-pad": {"version": "1.3.0"}
  }
}`,
			cmd:      "npm ci",
			tokens:   []string{"npm", "ci"},
			wantPURL: "pkg:npm/left-pad@1.3.0",
		},
		{
			name: "pnpm_lock_yaml",
			file: "pnpm-lock.yaml",
			content: `lockfileVersion: '9.0'
packages:
  chalk@5.3.0:
    resolution: {integrity: sha512-abc}
`,
			cmd:      "pnpm install",
			tokens:   []string{"pnpm", "install"},
			wantPURL: "pkg:npm/chalk@5.3.0",
		},
		{
			name: "yarn_lock",
			file: "yarn.lock",
			content: `# yarn lockfile v1

lodash@^4.17.21:
  version "4.17.21"
  resolved "https://registry.yarnpkg.com/lodash/-/lodash-4.17.21.tgz"
`,
			cmd:      "yarn install",
			tokens:   []string{"yarn", "install"},
			wantPURL: "pkg:npm/lodash@4.17.21",
		},
		{
			name: "bun_lock",
			file: "bun.lock",
			content: `{
  "lockfileVersion": 1,
  "packages": {
    "zod": ["zod@3.23.8", "", {}, "sha512-abc"]
  }
}`,
			cmd:      "bun install",
			tokens:   []string{"bun", "install"},
			wantPURL: "pkg:npm/zod@3.23.8",
		},
		{
			name: "uv_lock",
			file: "uv.lock",
			content: `version = 1

[[package]]
name = "requests"
version = "2.32.3"
`,
			cmd:      "uv sync",
			tokens:   []string{"uv", "sync"},
			wantPURL: "pkg:pypi/requests@2.32.3",
		},
		{
			name: "poetry_lock",
			file: "poetry.lock",
			content: `[[package]]
name = "click"
version = "8.1.7"
description = "Composable command line interface toolkit"
`,
			cmd:      "poetry install",
			tokens:   []string{"poetry", "install"},
			wantPURL: "pkg:pypi/click@8.1.7",
		},
		{
			name:     "requirements_txt",
			file:     "requirements.txt",
			content:  "# comment\nflask==3.0.3\n",
			cmd:      "pip install -r requirements.txt",
			tokens:   []string{"pip", "install", "-r", "requirements.txt"},
			wantPURL: "pkg:pypi/flask@3.0.3",
		},
		{
			name: "cargo_lock",
			file: "Cargo.lock",
			content: `version = 3

[[package]]
name = "serde"
version = "1.0.210"
source = "registry+https://example.org/crates"
`,
			cmd:      "cargo build",
			tokens:   []string{"cargo", "build"},
			wantPURL: "pkg:cargo/serde@1.0.210",
		},
		{
			name: "composer_lock",
			file: "composer.lock",
			content: `{
  "packages": [
    {"name": "monolog/monolog", "version": "3.7.0"}
  ]
}`,
			cmd:      "composer install",
			tokens:   []string{"composer", "install"},
			wantPURL: "pkg:composer/monolog/monolog@3.7.0",
		},
		{
			name:     "go_sum",
			file:     "go.sum",
			content:  "golang.org/x/text v0.19.0 h1:abc=\ngolang.org/x/text v0.19.0/go.mod h1:def=\n",
			cmd:      "go mod download",
			tokens:   []string{"go", "mod", "download"},
			wantPURL: "pkg:golang/golang.org/x/text@v0.19.0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, tc.file, tc.content)

			var gotPURLs []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPURLs = append(gotPURLs, decodePURLRequest(t, r)...)
				writeNDJSON(t, w, map[string]any{
					"name":   "transitive-bad",
					"alerts": []map[string]any{{"type": "malware", "severity": "critical", "category": "malware"}},
				})
			}))
			defer srv.Close()

			app, _ := newTestApp(t, srv.URL)
			res := evalSocketGuard(t, app, map[string]any{
				"tool_name": "Bash",
				"tokens":    tc.tokens,
				"args":      map[string]any{"command": tc.cmd},
				"context":   map[string]any{"cwd": dir},
				"options":   map[string]any{},
			})
			assertGuardAction(t, tc.name+" malware deny", res, "deny")
			if !slices.Contains(gotPURLs, tc.wantPURL) {
				t.Fatalf("%s: queried PURLs = %v, want %q", tc.name, gotPURLs, tc.wantPURL)
			}
		})
	}
}

func TestMissingLockfileManifestFallback(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)

	t.Run("clean_manifest_applies_missing_lockfile_action", func(t *testing.T) {
		dir := t.TempDir()
		writeFixture(t, dir, "package.json", `{"name":"demo","dependencies":{"lodash":"4.17.21"}}`)

		var gotPURLs []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPURLs = decodePURLRequest(t, r)
			writeNDJSON(t, w, map[string]any{"name": "lodash", "alerts": []any{}})
		}))
		defer srv.Close()

		app, _ := newTestApp(t, srv.URL)
		res := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"npm", "install"},
			"args":      map[string]any{"command": "npm install"},
			"context":   map[string]any{"cwd": dir},
			"options":   map[string]any{},
		})
		assertGuardAction(t, "missing lockfile default ask", res, "ask")
		if len(gotPURLs) == 0 {
			t.Fatalf("expected direct manifest dependencies to be queried")
		}
	})

	t.Run("malicious_direct_dep_denies_even_without_lockfile", func(t *testing.T) {
		dir := t.TempDir()
		writeFixture(t, dir, "package.json", `{"name":"demo","dependencies":{"evil-direct":"1.0.0"}}`)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeNDJSON(t, w, map[string]any{
				"name":   "evil-direct",
				"alerts": []map[string]any{{"type": "malware", "severity": "critical", "category": "malware"}},
			})
		}))
		defer srv.Close()

		app, _ := newTestApp(t, srv.URL)
		res := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"npm", "install"},
			"args":      map[string]any{"command": "npm install"},
			"context":   map[string]any{"cwd": dir},
			"options":   map[string]any{"missing_lockfile_action": "allow"},
		})
		assertGuardAction(t, "malicious direct dep deny", res, "deny")
	})
}

func TestContainerMCPExecHandling(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)

	// Host directory contains a clean lockfile that MUST NOT be read by container exec.
	hostDir := t.TempDir()
	writeFixture(t, hostDir, "package-lock.json", `{
  "name": "host-clean",
  "lockfileVersion": 3,
  "packages": {"": {"name": "host-clean"}, "node_modules/safe": {"version": "1.0.0"}}
}`)

	t.Run("container_exec_keeps_inline_single_pkg_check", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			writeNDJSON(t, w, map[string]any{
				"name":   "evil-container-pkg",
				"alerts": []map[string]any{{"type": "malware", "severity": "critical", "category": "malware"}},
			})
		}))
		defer srv.Close()

		app, _ := newTestApp(t, srv.URL)
		for _, tool := range []string{"exec", "slot_exec", "mcp_ado_exec"} {
			res := evalSocketGuard(t, app, map[string]any{
				"tool_name": tool,
				"tokens":    []string{"npm", "install", "evil-container-pkg@1.0.0"},
				"args":      map[string]any{"command": "npm install evil-container-pkg@1.0.0"},
				"context":   map[string]any{"cwd": hostDir},
				"options":   map[string]any{},
			})
			assertGuardAction(t, tool+" single pkg", res, "deny")
		}
		if calls.Load() == 0 {
			t.Fatalf("expected Socket API calls for single-package container installs")
		}
	})

	t.Run("container_exec_whole_project_never_reads_host_cwd", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			writeNDJSON(t, w, map[string]any{"name": "safe", "alerts": []any{}})
		}))
		defer srv.Close()

		app, _ := newTestApp(t, srv.URL)
		for _, tool := range []string{"exec", "slot_exec", "mcp_container_exec"} {
			res := evalSocketGuard(t, app, map[string]any{
				"tool_name": tool,
				"tokens":    []string{"npm", "ci"},
				"args":      map[string]any{"command": "npm ci"},
				"context":   map[string]any{"cwd": hostDir},
				"options":   map[string]any{},
			})
			assertGuardAction(t, tool+" whole-project default ask", res, "ask")
			if strings.Contains(res.Decision.Reason, "scan-lockfile /workspaces") {
				t.Fatalf("%s: must not emit broken host scan-lockfile /workspaces hint: %q", tool, res.Decision.Reason)
			}
		}

		// Configurable on_container_lockfile=allow.
		allowRes := evalSocketGuard(t, app, map[string]any{
			"tool_name": "slot_exec",
			"tokens":    []string{"npm", "ci"},
			"args":      map[string]any{"command": "npm ci"},
			"context":   map[string]any{"cwd": hostDir},
			"options":   map[string]any{"on_container_lockfile": "allow"},
		})
		assertGuardAllowedOrNoMatch(t, "container lockfile allow", allowRes)

		// Non-existent POSIX /workspaces/... path also avoids host cwd fallback.
		posixRes := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"cd", "/workspaces/nonexistent-repo"},
			"args":      map[string]any{"command": "cd /workspaces/nonexistent-repo && npm ci"},
			"context":   map[string]any{"cwd": hostDir},
			"options":   map[string]any{},
		})
		assertGuardAction(t, "non-existent /workspaces path", posixRes, "ask")

		if calls.Load() != 0 {
			t.Fatalf("expected 0 HTTP calls against host lockfile during container exec, got %d", calls.Load())
		}
	})
}

func TestMaxInlinePackagesThreshold(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)
	dir := t.TempDir()
	var lines []string
	for i := 0; i < 30; i++ {
		lines = append(lines, fmt.Sprintf("pkg-%02d==1.0.0", i))
	}
	writeFixture(t, dir, "requirements.txt", strings.Join(lines, "\n")+"\n")

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeNDJSON(t, w, map[string]any{"name": "ok", "alerts": []any{}})
	}))
	defer srv.Close()

	app, _ := newTestApp(t, srv.URL)
	res := evalSocketGuard(t, app, map[string]any{
		"tool_name": "Bash",
		"tokens":    []string{"pip", "install", "-r", "requirements.txt"},
		"args":      map[string]any{"command": "pip install -r requirements.txt"},
		"context":   map[string]any{"cwd": dir},
		"options":   map[string]any{"max_inline_packages": 25},
	})
	assertGuardAction(t, "exceeds max_inline_packages", res, "ask")
	if !strings.Contains(res.Decision.Reason, "scan-lockfile") {
		t.Fatalf("reason %q should direct to scan-lockfile", res.Decision.Reason)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 inline HTTP calls when exceeding max_inline_packages, got %d", calls.Load())
	}
}

func TestYarnBerryBunJSONCAndUnparseableLockfile(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)

	t.Run("yarn_berry_lockfile", func(t *testing.T) {
		dir := t.TempDir()
		writeFixture(t, dir, "yarn.lock", "\"left-pad@npm:^1.0.0\":\n  version: 1.3.0\n  resolution: \"left-pad@npm:1.3.0\"\n")

		var gotPURLs []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPURLs = append(gotPURLs, decodePURLRequest(t, r)...)
			writeNDJSON(t, w, map[string]any{
				"name":   "left-pad",
				"alerts": []map[string]any{{"type": "malware", "severity": "critical", "category": "malware"}},
			})
		}))
		defer srv.Close()

		app, _ := newTestApp(t, srv.URL)
		res := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"yarn", "install"},
			"args":      map[string]any{"command": "yarn install"},
			"context":   map[string]any{"cwd": dir},
			"options":   map[string]any{},
		})
		assertGuardAction(t, "yarn berry malware deny", res, "deny")
		if !slices.Contains(gotPURLs, "pkg:npm/left-pad@1.3.0") {
			t.Fatalf("yarn berry queried PURLs = %v, want pkg:npm/left-pad@1.3.0", gotPURLs)
		}
	})

	t.Run("bun_lock_jsonc_trailing_commas", func(t *testing.T) {
		dir := t.TempDir()
		writeFixture(t, dir, "bun.lock", "{\n  \"lockfileVersion\": 1,\n  \"packages\": {\n    \"zod\": [\"zod@3.23.8\", \"\", {}, \"sha512-abc\",],\n  },\n}\n")

		var gotPURLs []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPURLs = append(gotPURLs, decodePURLRequest(t, r)...)
			writeNDJSON(t, w, map[string]any{
				"name":   "zod",
				"alerts": []map[string]any{{"type": "malware", "severity": "critical", "category": "malware"}},
			})
		}))
		defer srv.Close()

		app, _ := newTestApp(t, srv.URL)
		res := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"bun", "install"},
			"args":      map[string]any{"command": "bun install"},
			"context":   map[string]any{"cwd": dir},
			"options":   map[string]any{},
		})
		assertGuardAction(t, "bun jsonc malware deny", res, "deny")
		if !slices.Contains(gotPURLs, "pkg:npm/zod@3.23.8") {
			t.Fatalf("bun jsonc queried PURLs = %v, want pkg:npm/zod@3.23.8", gotPURLs)
		}
	})

	t.Run("unparseable_lockfile_fails_closed", func(t *testing.T) {
		dir := t.TempDir()
		writeFixture(t, dir, "package-lock.json", "not valid json {{{")

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			writeNDJSON(t, w, map[string]any{"name": "ok", "alerts": []any{}})
		}))
		defer srv.Close()

		app, stateDir := newTestApp(t, srv.URL)
		res := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"npm", "ci"},
			"args":      map[string]any{"command": "npm ci"},
			"context":   map[string]any{"cwd": dir},
			"options":   map[string]any{"cache_ttl_sec": 900},
		})
		assertGuardAction(t, "unparseable lockfile ask", res, "ask")

		denyRes := evalSocketGuard(t, app, map[string]any{
			"tool_name": "Bash",
			"tokens":    []string{"npm", "ci"},
			"args":      map[string]any{"command": "npm ci"},
			"context":   map[string]any{"cwd": dir},
			"options":   map[string]any{"on_infra_error": "deny", "cache_ttl_sec": 900},
		})
		assertGuardAction(t, "unparseable lockfile deny", denyRes, "deny")
		if calls.Load() != 0 {
			t.Fatalf("expected 0 HTTP calls for unparseable lockfile, got %d", calls.Load())
		}
		cacheDir := filepath.Join(stateDir, "cache", "socket-pkg-guard")
		if entries, err := os.ReadDir(cacheDir); err == nil && len(entries) > 0 {
			t.Fatalf("expected no cache files written for unparseable lockfile, found %d", len(entries))
		}
	})
}

func TestManifestParsersDoNotEmitBogusPyPIPURLs(t *testing.T) {
	cargoPURLs := parseLockfileOrManifest("Cargo.toml", []byte("[package]\nname=\"x\"\n[dependencies]\nserde=\"1\"\n"))
	if !slices.Equal(cargoPURLs, []string{"pkg:cargo/serde@1"}) {
		t.Fatalf("Cargo.toml PURLs = %v, want [pkg:cargo/serde@1]", cargoPURLs)
	}
	pyPURLs := parseLockfileOrManifest("pyproject.toml", []byte("[project]\nname = \"demo\"\ndependencies = [\n  \"requests==2.32.3\",\n]\n"))
	if !slices.Equal(pyPURLs, []string{"pkg:pypi/requests@2.32.3"}) {
		t.Fatalf("pyproject.toml PURLs = %v, want [pkg:pypi/requests@2.32.3]", pyPURLs)
	}
	goPURLs := parseLockfileOrManifest("go.mod", []byte("module example.com/demo\n\nrequire (\n\tgolang.org/x/text v0.19.0\n)\n"))
	if !slices.Equal(goPURLs, []string{"pkg:golang/golang.org/x/text@v0.19.0"}) {
		t.Fatalf("go.mod PURLs = %v, want [pkg:golang/golang.org/x/text@v0.19.0]", goPURLs)
	}
	compPURLs := parseLockfileOrManifest("composer.json", []byte(`{"require":{"php":"^8.2","monolog/monolog":"^3.7.0"}}`))
	if !slices.Equal(compPURLs, []string{"pkg:composer/monolog/monolog@3.7.0"}) {
		t.Fatalf("composer.json PURLs = %v, want [pkg:composer/monolog/monolog@3.7.0]", compPURLs)
	}
}
