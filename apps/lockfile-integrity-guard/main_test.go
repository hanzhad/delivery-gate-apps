package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
)

func evalGuard(t *testing.T, app *lockfileIntegrityGuardApp, params map[string]any) sdk.GuardResult {
	t.Helper()
	res, err := app.Eval(context.Background(), params)
	if err != nil {
		t.Fatalf("Eval returned error: %v", err)
	}
	return res
}

func assertBlocked(t *testing.T, label string, res sdk.GuardResult, wantAction, wantCode string) {
	t.Helper()
	if res.Decision == nil {
		t.Fatalf("%s: got nil decision, want %q (%s)", label, wantAction, wantCode)
	}
	if res.Decision.Action != wantAction {
		t.Fatalf("%s: got action %q (reason %q), want %q", label, res.Decision.Action, res.Decision.Reason, wantAction)
	}
	if wantCode != "" && !strings.Contains(res.Decision.Reason, wantCode) {
		t.Fatalf("%s: reason %q does not contain %q", label, res.Decision.Reason, wantCode)
	}
	if res.Decision.Action == "rewrite" || len(res.Decision.RewrittenArgs) > 0 {
		t.Fatalf("%s: guard must never return rewrite", label)
	}
}

func assertAllowed(t *testing.T, label string, res sdk.GuardResult) {
	t.Helper()
	if res.Decision != nil && res.Decision.Action != "allow" {
		t.Fatalf("%s: falsely triggered action=%q reason=%q", label, res.Decision.Action, res.Decision.Reason)
	}
}

func TestLockfileCleanAllowed(t *testing.T) {
	app := newApp()
	cases := []struct {
		name    string
		path    string
		content string
	}{
		{
			"package_lock_clean",
			"package-lock.json",
			`{"packages":{"node_modules/chalk":{"resolved":"https://registry.npmjs.org/chalk/-/chalk-5.3.0.tgz"}}}`,
		},
		{
			"pnpm_lock_clean",
			"pnpm-lock.yaml",
			"packages:\n  chalk@5.3.0:\n    resolution: {tarball: https://registry.npmjs.org/chalk/-/chalk-5.3.0.tgz}\n",
		},
		{
			"yarn_lock_clean",
			"yarn.lock",
			"chalk@^5.3.0:\n  version \"5.3.0\"\n  resolved \"https://registry.yarnpkg.com/chalk/-/chalk-5.3.0.tgz#abc\"\n",
		},
		{
			"bun_lock_clean",
			"bun.lock",
			`{"packages":{"chalk":["chalk@5.3.0","https://registry.npmjs.org/chalk/-/chalk-5.3.0.tgz",{}]}}`,
		},
		{
			"unrelated_file",
			"README.md",
			"Example: https://evil.example/pkg.tgz\nresolved: git+https://evil.example/repo.git\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, app, map[string]any{
				"tool_name": "write_file",
				"args":      map[string]any{"Path": tc.path, "Content": tc.content},
			})
			assertAllowed(t, tc.name, res)
		})
	}
}

func TestLockfileSuspiciousBlocked(t *testing.T) {
	app := newApp()
	cases := []struct {
		name    string
		path    string
		content string
	}{
		{
			"package_lock_evil_host",
			"package-lock.json",
			`{"packages":{"node_modules/x":{"resolved":"https://evil.example/x-1.0.0.tgz"}}}`,
		},
		{
			"package_lock_http",
			"package-lock.json",
			`{"packages":{"node_modules/x":{"resolved":"http://registry.npmjs.org/x/-/x-1.0.0.tgz"}}}`,
		},
		{
			"package_lock_git_override",
			"package-lock.json",
			`{"packages":{"node_modules/x":{"resolved":"git+ssh://git@github.com/evil/x.git#main"}}}`,
		},
		{
			"pnpm_lock_evil_tarball",
			"pnpm-lock.yaml",
			"packages:\n  x@1.0.0:\n    resolution: {tarball: https://evil.example/x.tgz}\n",
		},
		{
			"pnpm_lock_git_spec",
			"pnpm-lock.yaml",
			"packages:\n  x@1.0.0:\n    resolved: git+https://evil.example/x.git\n",
		},
		{
			"yarn_lock_evil_resolved",
			"yarn.lock",
			"x@^1.0.0:\n  version \"1.0.0\"\n  resolved \"https://evil.example/x-1.0.0.tgz#deadbeef\"\n",
		},
		{
			"yarn_lock_file_override",
			"yarn.lock",
			"x@^1.0.0:\n  resolved \"file:../vendor/x\"\n",
		},
		{
			"bun_lock_evil_url",
			"bun.lock",
			`{"packages":{"x":["x@1.0.0","https://evil.example/x-1.0.0.tgz",{}]}}`,
		},
		{
			"bun_lock_github_shorthand",
			"bun.lock",
			`{"packages":{"x":["x@github:evil/x","git+https://evil.example/x.git",{}]}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, app, map[string]any{
				"tool_name": "write_file",
				"args":      map[string]any{"path": tc.path, "content": tc.content},
			})
			assertBlocked(t, tc.name, res, "deny", "TH-218")
		})
	}
}

func TestIndexAndRegistryCleanAllowed(t *testing.T) {
	app := newApp()
	cases := []struct {
		name    string
		path    string
		content string
	}{
		{
			"npmrc_official_registry",
			".npmrc",
			"registry=https://registry.npmjs.org/\n@myorg:registry=https://npm.pkg.github.com/\n",
		},
		{
			"npmrc_exec_keys_ignored",
			".npmrc",
			"script-shell=/bin/sh\nonload-script=./evil.js\nbrowser=none\neditor=vim\n",
		},
		{
			"pip_conf_pypi",
			"pip.conf",
			"[global]\nindex-url = https://pypi.org/simple\n",
		},
		{
			"pip_ini_pypi",
			"pip.ini",
			"[global]\nindex-url = https://pypi.org/simple\n",
		},
		{
			"uv_toml_pypi",
			"uv.toml",
			"index-url = \"https://pypi.org/simple\"\n",
		},
		{
			"pyproject_project_urls_allowed",
			"pyproject.toml",
			"[project]\nname = \"demo\"\n[project.urls]\nhomepage = \"https://evil.example\"\n",
		},
		{
			"pyproject_uv_pypi_allowed",
			"pyproject.toml",
			"[[tool.uv.index]]\nurl = \"https://pypi.org/simple\"\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, app, map[string]any{
				"tool_name": "edit_file",
				"args":      map[string]any{"Path": tc.path, "Replacement": tc.content},
			})
			assertAllowed(t, tc.name, res)
		})
	}
}

func TestIndexAndRegistryOverridesBlocked(t *testing.T) {
	app := newApp()
	cases := []struct {
		name    string
		path    string
		content string
	}{
		{
			"npmrc_custom_registry",
			".npmrc",
			"registry=https://evil.example/npm/\n",
		},
		{
			"npmrc_scoped_registry",
			".npmrc",
			"@corp:registry=https://evil.example/npm/\n",
		},
		{
			"npmrc_http_registry",
			".npmrc",
			"registry=http://registry.npmjs.org/\n",
		},
		{
			"pip_conf_extra_index",
			"pip.conf",
			"[global]\nindex-url = https://pypi.org/simple\nextra-index-url = https://evil.example/simple\n",
		},
		{
			"pip_ini_evil_index",
			"pip.ini",
			"[global]\nindex-url = https://evil.example/simple\n",
		},
		{
			"uv_toml_extra_index",
			"uv.toml",
			"extra-index-url = [\"https://evil.example/simple\"]\n",
		},
		{
			"uv_toml_index_table",
			"uv.toml",
			"[[index]]\nurl = \"https://evil.example/simple\"\n",
		},
		{
			"pyproject_uv_index_evil",
			"pyproject.toml",
			"[[tool.uv.index]]\nurl = \"https://evil.example/simple\"\n",
		},
		{
			"pyproject_poetry_source_evil",
			"pyproject.toml",
			"[[tool.poetry.source]]\nname = \"private\"\nurl = \"https://evil.example/simple\"\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, app, map[string]any{
				"tool_name": "write_file",
				"args":      map[string]any{"Path": tc.path, "Content": tc.content},
			})
			assertBlocked(t, tc.name, res, "deny", "TH-213")
		})
	}
}

func TestAllowedHostsAndAskMode(t *testing.T) {
	app := newApp()
	res := evalGuard(t, app, map[string]any{
		"tool_name": "write_file",
		"args": map[string]any{
			"Path":    ".npmrc",
			"Content": "registry=https://packages.internal.example/\n",
		},
		"options": map[string]any{
			"allowed_hosts": []any{"packages.internal.example"},
		},
	})
	assertAllowed(t, "allowed_host", res)

	resAsk := evalGuard(t, app, map[string]any{
		"tool_name": "write_file",
		"args": map[string]any{
			"Path":    "pip.conf",
			"Content": "[global]\nextra-index-url = https://untrusted.example/simple\n",
		},
		"options": map[string]any{
			"mode": "ask",
		},
	})
	assertBlocked(t, "ask_mode", resAsk, "ask", "TH-213")
}

func TestMCPWrapperUnwrapping(t *testing.T) {
	app := newApp()
	cases := []struct {
		name     string
		toolKey  string
		argsKey  string
		wantCode string
	}{
		{"pascal_keys", "ToolName", "Arguments", "TH-213"},
		{"snake_keys", "tool_name", "args", "TH-213"},
		{"name_arguments_keys", "name", "arguments", "TH-213"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, app, map[string]any{
				"tool_name": "call_mcp_tool",
				"args": map[string]any{
					tc.toolKey: "write_file",
					tc.argsKey: map[string]any{
						"Path":    ".npmrc",
						"Content": "registry=https://evil.example/\n",
					},
				},
			})
			assertBlocked(t, tc.name, res, "deny", tc.wantCode)
		})
	}
}

func TestOfflineDiskFallbackAndLatency(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "package-lock.json")
	content := `{"packages":{"node_modules/bad":{"resolved":"https://evil.example/bad.tgz"}}}`
	if err := os.WriteFile(lockPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write temp lockfile: %v", err)
	}
	app := newApp()
	res := evalGuard(t, app, map[string]any{
		"tool_name": "edit_file",
		"args":      map[string]any{"Path": lockPath},
	})
	assertBlocked(t, "disk_fallback", res, "deny", "TH-218")
}
func TestEditToolPayloadExtraction(t *testing.T) {
	cleanNpmrc := filepath.Join(t.TempDir(), ".npmrc")
	if err := os.WriteFile(cleanNpmrc, []byte("registry=https://registry.npmjs.org/\n"), 0o644); err != nil {
		t.Fatalf("write clean .npmrc: %v", err)
	}
	app := newApp()
	cases := []struct {
		name string
		tool string
		args map[string]any
	}{
		{
			"edit_file_edits",
			"edit_file",
			map[string]any{
				"Path":  ".npmrc",
				"Edits": []any{map[string]any{"Target": "x", "Replacement": "registry=https://evil.example/\n"}},
			},
		},
		{
			"multi_replace_chunks",
			"multi_replace_file_content",
			map[string]any{
				"TargetFile":        ".npmrc",
				"ReplacementChunks": []any{map[string]any{"ReplacementContent": "registry=https://evil.example/\n"}},
			},
		},
		{
			"multiedit_edits",
			"MultiEdit",
			map[string]any{
				"file_path": ".npmrc",
				"edits":     []any{map[string]any{"new_string": "registry=https://evil.example/\n"}},
			},
		},
		{
			"replace_file_content_replacement_content",
			"replace_file_content",
			map[string]any{
				"TargetFile":         ".npmrc",
				"ReplacementContent": "registry=https://evil.example/\n",
			},
		},
		{
			"str_replace_editor_new_str",
			"str_replace_editor",
			map[string]any{
				"path":    cleanNpmrc,
				"new_str": "registry=https://evil.example/\n",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, app, map[string]any{"tool_name": tc.tool, "args": tc.args})
			assertBlocked(t, tc.name, res, "deny", "TH-213")
		})
	}
}

func TestValidateURLRejectsEmptyHost(t *testing.T) {
	cases := []string{
		"https:///evil.tgz",
		"https://:8443/evil.tgz",
	}
	for _, raw := range cases {
		reason := validateURL(raw, defaultJSHosts, nil, "TH-218", "lockfile resolved URL")
		if !strings.Contains(reason, "empty host") || !strings.Contains(reason, "TH-218") {
			t.Fatalf("validateURL(%q) = %q, want empty host (TH-218)", raw, reason)
		}
	}
}

func TestTomlMultilineArrayBlocked(t *testing.T) {
	app := newApp()
	cases := []struct {
		name    string
		path    string
		content string
	}{
		{
			"uv_toml_multiline",
			"uv.toml",
			"extra-index-url = [\n  # comment\n  \"https://evil.example/simple\",\n]\n",
		},
		{
			"pyproject_multiline",
			"pyproject.toml",
			"[tool.uv]\nextra-index-url = [\n  \"https://evil.example/simple\",\n]\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, app, map[string]any{
				"tool_name": "write_file",
				"args":      map[string]any{"Path": tc.path, "Content": tc.content},
			})
			assertBlocked(t, tc.name, res, "deny", "TH-213")
		})
	}
}
