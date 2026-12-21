package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

func runRPC(t *testing.T, frames []map[string]any) []map[string]any {
	t.Helper()
	var in bytes.Buffer
	for _, f := range frames {
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		in.Write(b)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	app := newClaudeCodeApp()
	if err := sdk.Serve(context.Background(), app, appMeta(), &in, &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	var resps []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("decode response %q: %v", line, err)
		}
		resps = append(resps, obj)
	}
	return resps
}

func TestManifestIsolationAndGuardMappings(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	if mf["name"] != "claude-code" {
		t.Fatalf("name = %v, want claude-code", mf["name"])
	}
	provides, _ := mf["provides"].([]any)
	if len(provides) != 1 || provides[0] != "harness" {
		t.Fatalf("provides = %#v, want [harness]", provides)
	}
	for _, forbidden := range []string{"extends", "dependencies", "requires_apps"} {
		if _, exists := mf[forbidden]; exists {
			t.Fatalf("forbidden key %q present in app.json", forbidden)
		}
	}
	gd, _ := mf["guard"].(map[string]any)
	pp, _ := gd["protected_paths"].([]any)
	if len(pp) != 4 || pp[0] != ".claude/rules/dg-*.md" || pp[1] != ".claude/skills/dg-*/**" || pp[2] != "**/.claude/rules/dg-*.md" || pp[3] != "**/.claude/skills/dg-*/**" {
		t.Fatalf("protected_paths = %#v", pp)
	}
	execTools, _ := gd["exec_tools"].([]any)
	if len(execTools) != 1 || execTools[0] != "Bash" {
		t.Fatalf("exec_tools = %#v, want [Bash]", execTools)
	}
}

func TestHarnessInstallCheckDriftAndUninstallPreservesUserSettings(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "claude-home")
	if err := os.MkdirAll(filepath.Join(target, "plugins", "delivery-gate", "hooks"), 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	legacyHooks := filepath.Join(target, "plugins", "delivery-gate", "hooks", "hooks.json")
	if err := os.WriteFile(legacyHooks, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write legacy hooks: %v", err)
	}
	userSettings := map[string]any{
		"theme": "dark",
		"hooks": map[string]any{
			"PreToolUse": []any{
				map[string]any{
					"matcher": "Bash",
					"hooks":   []any{map[string]any{"type": "command", "command": "echo user"}},
				},
			},
		},
	}
	userBytes, _ := json.Marshal(userSettings)
	if err := os.WriteFile(filepath.Join(target, "settings.json"), userBytes, 0o644); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}

	dgBin := "/opt/dg/bin/delivery-gate"
	resps := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "claude-code"}},
		{"api_version": 1, "id": 2, "method": "harness.install", "params": map[string]any{
			"target_dir": target, "delivery_gate_bin": dgBin, "os_name": "linux",
		}},
		{"api_version": 1, "id": 3, "method": "harness.install", "params": map[string]any{
			"target_dir": target, "delivery_gate_bin": dgBin, "os_name": "linux",
		}},
		{"api_version": 1, "id": 4, "method": "harness.status", "params": map[string]any{
			"target_dir": target, "delivery_gate_bin": dgBin, "os_name": "linux",
		}},
	})
	if len(resps) != 4 {
		t.Fatalf("got %d responses, want 4", len(resps))
	}
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d failed: %#v", i, r)
		}
	}
	initRes := resps[0]["result"].(map[string]any)
	if initRes["version"] != "0.3.0" {
		t.Fatalf("initialize version = %v, want 0.3.0", initRes["version"])
	}
	chkRes := resps[3]["result"].(map[string]any)
	if ok, _ := chkRes["ok"].(bool); !ok {
		t.Fatalf("harness.check expected ok=true, got %#v", chkRes)
	}
	if _, err := os.Stat(legacyHooks); !os.IsNotExist(err) {
		t.Fatalf("expected legacy hooks.json to be removed")
	}

	var st map[string]any
	stBytes, err := os.ReadFile(filepath.Join(target, "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	if err := json.Unmarshal(stBytes, &st); err != nil {
		t.Fatalf("unmarshal settings.json: %v", err)
	}
	if st["theme"] != "dark" {
		t.Fatalf("theme = %v, want dark", st["theme"])
	}
	hooks := st["hooks"].(map[string]any)
	if pre := hooks["PreToolUse"].([]any); len(pre) != 2 {
		t.Fatalf("PreToolUse len = %d, want 2 (idempotent)", len(pre))
	}
	if stop := hooks["Stop"].([]any); len(stop) != 1 {
		t.Fatalf("Stop len = %d, want 1", len(stop))
	}

	var mcp map[string]any
	mcpBytes, err := os.ReadFile(filepath.Join(target, "plugins", "delivery-gate", ".mcp.json"))
	if err != nil {
		t.Fatalf("read .mcp.json: %v", err)
	}
	if err := json.Unmarshal(mcpBytes, &mcp); err != nil {
		t.Fatalf("unmarshal .mcp.json: %v", err)
	}
	ro := mcp["mcpServers"].(map[string]any)["delivery-gate-ro"].(map[string]any)
	roArgs := ro["args"].([]any)
	if len(roArgs) != 3 || roArgs[0] != "mcp" || roArgs[1] != "--mode" || roArgs[2] != "ro" {
		t.Fatalf("delivery-gate-ro args = %#v", roArgs)
	}

	// Drift detection on .mcp.json
	if err := os.WriteFile(filepath.Join(target, "plugins", "delivery-gate", ".mcp.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("tamper .mcp.json: %v", err)
	}
	driftResps := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 5, "method": "harness.status", "params": map[string]any{
			"target_dir": target, "delivery_gate_bin": dgBin, "os_name": "linux",
		}},
		{"api_version": 1, "id": 6, "method": "harness.uninstall", "params": map[string]any{"target_dir": target}},
		{"api_version": 1, "id": 7, "method": "harness.status", "params": map[string]any{
			"target_dir": filepath.Join(tmp, "missing-dir"), "delivery_gate_bin": dgBin, "os_name": "linux",
		}},
		{"api_version": 1, "id": 8, "method": "shutdown", "params": map[string]any{}},
	})
	driftRes := driftResps[0]["result"].(map[string]any)
	if ok, _ := driftRes["ok"].(bool); ok {
		t.Fatalf("expected harness.check ok=false after drift")
	}
	drifted, _ := driftRes["drifted"].([]any)
	if len(drifted) != 1 || drifted[0] != "plugins/delivery-gate/.mcp.json" {
		t.Fatalf("drifted = %#v, want [plugins/delivery-gate/.mcp.json]", drifted)
	}

	if _, err := os.Stat(filepath.Join(target, "plugins", "delivery-gate")); !os.IsNotExist(err) {
		t.Fatalf("expected plugins/delivery-gate removed after uninstall")
	}
	stAfterBytes, err := os.ReadFile(filepath.Join(target, "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json after uninstall: %v", err)
	}
	var stAfter map[string]any
	if err := json.Unmarshal(stAfterBytes, &stAfter); err != nil {
		t.Fatalf("unmarshal settings.json after uninstall: %v", err)
	}
	if stAfter["theme"] != "dark" {
		t.Fatalf("theme after uninstall = %v, want dark", stAfter["theme"])
	}
	hooksAfter := stAfter["hooks"].(map[string]any)
	if preAfter := hooksAfter["PreToolUse"].([]any); len(preAfter) != 1 {
		t.Fatalf("PreToolUse after uninstall len = %d, want 1", len(preAfter))
	}
	if _, hasStop := hooksAfter["Stop"]; hasStop {
		t.Fatalf("expected Stop removed from hooks after uninstall")
	}

	missingRes := driftResps[2]["result"].(map[string]any)
	if installed, _ := missingRes["installed"].(bool); installed {
		t.Fatalf("expected installed=false for missing dir")
	}
	if missing := missingRes["missing"].([]any); len(missing) != 3 {
		t.Fatalf("expected 3 missing files, got %#v", missing)
	}
}

func TestHarnessInstallQuotesSpacedBinaryPath(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "claude-win")
	winBin := `C:\Program Files\delivery-gate\delivery-gate.exe`
	resps := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "harness.install", "params": map[string]any{
			"target_dir": target, "delivery_gate_bin": winBin, "os_name": "windows",
		}},
		{"api_version": 1, "id": 2, "method": "harness.status", "params": map[string]any{
			"target_dir": target, "delivery_gate_bin": winBin, "os_name": "windows",
		}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d failed: %#v", i, r)
		}
	}
	chk := resps[1]["result"].(map[string]any)
	if ok, _ := chk["ok"].(bool); !ok {
		t.Fatalf("expected ok=true for spaced windows binary, got %#v", chk)
	}
	stBytes, err := os.ReadFile(filepath.Join(target, "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	var st map[string]any
	if err := json.Unmarshal(stBytes, &st); err != nil {
		t.Fatalf("unmarshal settings.json: %v", err)
	}
	hooks := st["hooks"].(map[string]any)
	preEntry := hooks["PreToolUse"].([]any)[0].(map[string]any)
	preCmd := preEntry["hooks"].([]any)[0].(map[string]any)["command"].(string)
	wantPre := `"` + winBin + `" guard check --stdin-json --json`
	if preCmd != wantPre {
		t.Fatalf("PreToolUse command = %q, want %q", preCmd, wantPre)
	}
	stopEntry := hooks["Stop"].([]any)[0].(map[string]any)
	stopCmd := stopEntry["hooks"].([]any)[0].(map[string]any)["command"].(string)
	wantStop := `"` + winBin + `" guard stop --stdin-json --json`
	if stopCmd != wantStop {
		t.Fatalf("Stop command = %q, want %q", stopCmd, wantStop)
	}
}

func TestHarnessSyncRulesMarkersPruneAndSymlinkSafety(t *testing.T) {
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	rulesDir := filepath.Join(repo, ".claude", "rules")
	skillsDir := filepath.Join(repo, ".claude", "skills")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatalf("mkdir rules: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rulesDir, "user.md"), []byte("# User rule\n"), 0o644); err != nil {
		t.Fatalf("write user.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rulesDir, "dg-custom.md"), []byte("# Unmanaged\n"), 0o644); err != nil {
		t.Fatalf("write dg-custom.md: %v", err)
	}

	resps := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": repo,
			"apps": []any{
				map[string]any{"app": "one", "agents_md": "# One\n\nRule one.", "skill_md": "---\nname: one\n---\n\nDo one."},
				map[string]any{"app": "two", "agents_md": "# Two\n\nRule two."},
			},
		}},
		{"api_version": 1, "id": 2, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": repo,
			"apps":         []any{map[string]any{"app": "custom", "agents_md": "# X"}},
		}},
		{"api_version": 1, "id": 3, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": repo,
			"apps":         []any{map[string]any{"app": "two", "agents_md": "# Two"}},
		}},
		{"api_version": 1, "id": 4, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": repo,
			"apps":         map[string]any{"two": map[string]any{"agents_md": "# Two"}, "nilapp": nil},
		}},
		{"api_version": 1, "id": 5, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": repo,
			"apps":         []any{map[string]any{"app": "../bad", "agents_md": "# Bad"}},
		}},
	})
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("initial sync_rules failed: %#v", resps[0])
	}
	if ok, _ := resps[1]["ok"].(bool); ok {
		t.Fatalf("expected refusal overwriting unmanaged rule")
	}
	if code := resps[1]["error"].(map[string]any)["code"]; code != "PERMISSION_DENIED" {
		t.Fatalf("error code = %v, want PERMISSION_DENIED", code)
	}
	if ok, _ := resps[2]["ok"].(bool); !ok {
		t.Fatalf("prune sync_rules failed: %#v", resps[2])
	}
	if ok, _ := resps[3]["ok"].(bool); !ok {
		t.Fatalf("map sync_rules with nil failed: %#v", resps[3])
	}
	if ok, _ := resps[4]["ok"].(bool); ok {
		t.Fatalf("expected invalid app ident error")
	}
	if code := resps[4]["error"].(map[string]any)["code"]; code != "INVALID_PARAMS" {
		t.Fatalf("invalid ident error code = %v, want INVALID_PARAMS", code)
	}

	pruneRes := resps[2]["result"].(map[string]any)
	removed := pruneRes["removed"].([]any)
	pruned := pruneRes["pruned"].([]any)
	skipped := pruneRes["skipped"].([]any)
	if len(removed) != 2 || len(pruned) != 2 {
		t.Fatalf("expected 2 removed/pruned files, got removed=%#v pruned=%#v", removed, pruned)
	}
	if len(skipped) != 1 || skipped[0] != ".claude/rules/dg-custom.md" {
		t.Fatalf("skipped = %#v, want [.claude/rules/dg-custom.md]", skipped)
	}
	if _, err := os.Stat(filepath.Join(rulesDir, "dg-one.md")); !os.IsNotExist(err) {
		t.Fatalf("expected dg-one.md removed")
	}
	if _, err := os.Stat(filepath.Join(skillsDir, "dg-one")); !os.IsNotExist(err) {
		t.Fatalf("expected dg-one skill dir removed")
	}
	twoRule, err := os.ReadFile(filepath.Join(rulesDir, "dg-two.md"))
	if err != nil {
		t.Fatalf("read dg-two.md: %v", err)
	}
	if !strings.HasPrefix(string(twoRule), "<!-- delivery-gate:managed app=two -->\n\n") {
		t.Fatalf("unexpected dg-two.md header: %q", string(twoRule))
	}

	if runtime.GOOS != "windows" {
		sym := filepath.Join(rulesDir, "dg-link.md")
		if err := os.Symlink(filepath.Join(rulesDir, "user.md"), sym); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		symResps := runRPC(t, []map[string]any{
			{"api_version": 1, "id": 6, "method": "harness.sync_rules", "params": map[string]any{
				"project_root": repo,
				"apps":         []any{map[string]any{"app": "link", "agents_md": "# Link"}},
			}},
		})
		if ok, _ := symResps[0]["ok"].(bool); ok {
			t.Fatalf("expected symlink rule target rejection")
		}
		if code := symResps[0]["error"].(map[string]any)["code"]; code != "PERMISSION_DENIED" {
			t.Fatalf("symlink error code = %v, want PERMISSION_DENIED", code)
		}
	}
}

type syncRulesEnvelope struct {
	APIVersion int             `json:"api_version"`
	ID         int             `json:"id"`
	OK         bool            `json:"ok"`
	Result     *syncRulesReply `json:"result,omitempty"`
	Error      *syncRulesError `json:"error,omitempty"`
}

type syncRulesReply struct {
	OK          bool     `json:"ok"`
	Scope       string   `json:"scope,omitempty"`
	ProjectRoot string   `json:"project_root"`
	TargetDir   string   `json:"target_dir,omitempty"`
	Written     []string `json:"written"`
	Pruned      []string `json:"pruned"`
	Removed     []string `json:"removed"`
	Skipped     []string `json:"skipped"`
}

type syncRulesError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

func runSyncRulesPipe(t *testing.T, frames []map[string]any) []syncRulesEnvelope {
	t.Helper()
	pr, pw := io.Pipe()
	var out bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		app := newClaudeCodeApp()
		errCh <- sdk.Serve(context.Background(), app, appMeta(), pr, &out)
	}()
	for _, f := range frames {
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		if _, err := pw.Write(append(b, '\n')); err != nil {
			t.Fatalf("write pipe: %v", err)
		}
	}
	if err := pw.Close(); err != nil {
		t.Fatalf("close pipe: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	var resps []syncRulesEnvelope
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var env syncRulesEnvelope
		dec := json.NewDecoder(strings.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&env); err != nil {
			t.Fatalf("strict decode response %q: %v", line, err)
		}
		resps = append(resps, env)
	}
	return resps
}

func TestHarnessSyncRulesPresetProjectionPruningAndSecurity(t *testing.T) {
	project := t.TempDir()
	rulesDir := filepath.Join(project, ".claude", "rules")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatalf("mkdir rules: %v", err)
	}
	unmanagedPath := filepath.Join(rulesDir, "dg-preset-official--custom.md")
	unmanagedOriginal := "# User unmanaged preset rule\n"
	if err := os.WriteFile(unmanagedPath, []byte(unmanagedOriginal), 0o644); err != nil {
		t.Fatalf("write unmanaged preset rule: %v", err)
	}

	resps := runSyncRulesPipe(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": project,
			"apps": []any{
				map[string]any{"app": "sample", "agents_md": "# Sample\n\nApp body."},
			},
			"presets": []any{
				map[string]any{
					"preset":    "official/strict-code-gates",
					"provider":  "official",
					"name":      "strict-code-gates",
					"agents_md": "# Strict Rules\n\nUse TDD.",
				},
				map[string]any{
					"preset":    "team/base",
					"agents_md": "---\ndescription: base\n---\n\n# Base Guidance",
				},
				map[string]any{
					"provider":  "official",
					"name":      "empty-guidance",
					"agents_md": "   ",
				},
			},
		}},
		{"api_version": 1, "id": 2, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": project,
			"apps": []any{
				map[string]any{"app": "sample", "agents_md": "# Sample\n\nApp body."},
			},
			"presets": []any{
				map[string]any{
					"provider":  "official",
					"name":      "strict-code-gates",
					"agents_md": "# Strict Rules v2",
				},
			},
		}},
		{"api_version": 1, "id": 3, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": project,
			"apps": []any{
				map[string]any{"app": "sample", "agents_md": "# Sample\n\nApp body."},
			},
		}},
		{"api_version": 1, "id": 4, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": project,
			"presets": []any{
				map[string]any{
					"provider":  "official",
					"name":      "custom",
					"agents_md": "# Overwrite attempt",
				},
			},
		}},
	})
	if len(resps) != 4 {
		t.Fatalf("got %d responses, want 4", len(resps))
	}

	if !resps[0].OK || resps[0].Result == nil {
		t.Fatalf("tick 1 failed: %#v", resps[0])
	}
	wantWritten1 := []string{
		".claude/rules/dg-sample.md",
		".claude/rules/dg-preset-official--strict-code-gates.md",
		".claude/rules/dg-preset-team--base.md",
	}
	if !slices.Equal(resps[0].Result.Written, wantWritten1) {
		t.Fatalf("tick 1 written = %v, want %v", resps[0].Result.Written, wantWritten1)
	}
	if _, err := os.Stat(filepath.Join(rulesDir, "dg-preset-official--empty-guidance.md")); !os.IsNotExist(err) {
		t.Fatalf("expected empty preset guidance not to be written")
	}

	if !resps[1].OK || resps[1].Result == nil {
		t.Fatalf("tick 2 failed: %#v", resps[1])
	}
	if !slices.Equal(resps[1].Result.Removed, []string{".claude/rules/dg-preset-team--base.md"}) {
		t.Fatalf("tick 2 removed = %v, want [.claude/rules/dg-preset-team--base.md]", resps[1].Result.Removed)
	}
	if !slices.Equal(resps[1].Result.Skipped, []string{".claude/rules/dg-preset-official--custom.md"}) {
		t.Fatalf("tick 2 skipped = %v, want [.claude/rules/dg-preset-official--custom.md]", resps[1].Result.Skipped)
	}

	if !resps[2].OK || resps[2].Result == nil {
		t.Fatalf("tick 3 failed: %#v", resps[2])
	}
	if !slices.Equal(resps[2].Result.Removed, []string{".claude/rules/dg-preset-official--strict-code-gates.md"}) {
		t.Fatalf("tick 3 removed = %v, want [.claude/rules/dg-preset-official--strict-code-gates.md]", resps[2].Result.Removed)
	}
	if _, err := os.Stat(filepath.Join(rulesDir, "dg-sample.md")); err != nil {
		t.Fatalf("expected dg-sample.md to remain: %v", err)
	}

	if resps[3].OK || resps[3].Error == nil || resps[3].Error.Code != "PERMISSION_DENIED" {
		t.Fatalf("tick 4 = %#v, want PERMISSION_DENIED", resps[3])
	}
	gotUnmanaged, err := os.ReadFile(unmanagedPath)
	if err != nil {
		t.Fatalf("read unmanaged file: %v", err)
	}
	if string(gotUnmanaged) != unmanagedOriginal {
		t.Fatalf("unmanaged file mutated to %q, want %q", string(gotUnmanaged), unmanagedOriginal)
	}

	// Verify exact rendered markdown format (plain + frontmatter).
	renderResps := runSyncRulesPipe(t, []map[string]any{
		{"api_version": 1, "id": 10, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": project,
			"presets": []any{
				map[string]any{
					"preset":    "official/strict-code-gates",
					"provider":  "official",
					"name":      "strict-code-gates",
					"agents_md": "# Strict Rules\n\nUse TDD.",
				},
				map[string]any{
					"preset":    "team/base",
					"agents_md": "---\ndescription: base\n---\n\n# Base Guidance",
				},
			},
		}},
	})
	if !renderResps[0].OK {
		t.Fatalf("render sync failed: %#v", renderResps[0])
	}
	gotStrict, err := os.ReadFile(filepath.Join(rulesDir, "dg-preset-official--strict-code-gates.md"))
	if err != nil {
		t.Fatalf("read strict preset: %v", err)
	}
	wantStrict := "<!-- delivery-gate:managed preset=official/strict-code-gates -->\n\n# Strict Rules\n\nUse TDD.\n"
	if string(gotStrict) != wantStrict {
		t.Fatalf("strict preset content = %q, want %q", string(gotStrict), wantStrict)
	}
	gotBase, err := os.ReadFile(filepath.Join(rulesDir, "dg-preset-team--base.md"))
	if err != nil {
		t.Fatalf("read base preset: %v", err)
	}
	wantBase := "---\ndescription: base\n---\n\n<!-- delivery-gate:managed preset=team/base -->\n\n# Base Guidance\n"
	if string(gotBase) != wantBase {
		t.Fatalf("base preset content = %q, want %q", string(gotBase), wantBase)
	}

	badCases := []struct {
		id      string
		presets any
	}{
		{"non_list", "official/base"},
		{"non_object_item", []any{"official/base"}},
		{"missing_ident", []any{map[string]any{"agents_md": "# X"}}},
		{"traversal_provider", []any{map[string]any{"provider": "../evil", "name": "base", "agents_md": "# X"}}},
		{"traversal_name", []any{map[string]any{"provider": "official", "name": "../evil", "agents_md": "# X"}}},
		{"dot_name", []any{map[string]any{"provider": "official", "name": "..", "agents_md": "# X"}}},
		{"slash_in_name", []any{map[string]any{"provider": "official", "name": "a/b", "agents_md": "# X"}}},
		{"extra_slash_ref", []any{map[string]any{"preset": "a/b/c", "agents_md": "# X"}}},
		{"mismatched_ref", []any{map[string]any{"preset": "other/x", "provider": "official", "name": "base", "agents_md": "# X"}}},
	}
	for _, tc := range badCases {
		t.Run(tc.id, func(t *testing.T) {
			r := runSyncRulesPipe(t, []map[string]any{
				{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": map[string]any{
					"project_root": project,
					"presets":      tc.presets,
				}},
			})
			if r[0].OK || r[0].Error == nil || r[0].Error.Code != "INVALID_PARAMS" {
				t.Fatalf("%s: got %#v, want INVALID_PARAMS", tc.id, r[0])
			}
		})
	}

	if runtime.GOOS != "windows" {
		symPath := filepath.Join(rulesDir, "dg-preset-official--link.md")
		if err := os.Symlink(unmanagedPath, symPath); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		symResp := runSyncRulesPipe(t, []map[string]any{
			{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": map[string]any{
				"project_root": project,
				"presets": []any{
					map[string]any{"provider": "official", "name": "link", "agents_md": "# Link"},
				},
			}},
		})
		if symResp[0].OK || symResp[0].Error == nil || symResp[0].Error.Code != "PERMISSION_DENIED" {
			t.Fatalf("symlink target: got %#v, want PERMISSION_DENIED", symResp[0])
		}
	}
}

func TestManifestDeclaresGlobalCapabilitiesAndProtectedPaths(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	caps, _ := mf["capabilities"].([]any)
	if len(caps) != 1 || caps[0] != "global_rules_sync" {
		t.Fatalf("manifest capabilities = %#v, want [global_rules_sync]", caps)
	}
	gd, _ := mf["guard"].(map[string]any)
	rawProtected, _ := gd["protected_paths"].([]any)
	protected := make([]string, 0, len(rawProtected))
	for _, v := range rawProtected {
		if s, ok := v.(string); ok {
			protected = append(protected, s)
		}
	}
	for _, want := range []string{
		"**/.claude/rules/dg-*.md",
		"**/.claude/skills/dg-*/**",
	} {
		if !slices.Contains(protected, want) {
			t.Fatalf("guard.protected_paths = %v, missing %q", protected, want)
		}
	}
	pr, pw := io.Pipe()
	var out bytes.Buffer
	errCh := make(chan error, 1)
	go func() { errCh <- sdk.Serve(context.Background(), newClaudeCodeApp(), appMeta(), pr, &out) }()
	_, _ = pw.Write([]byte("{\"api_version\":1,\"id\":1,\"method\":\"initialize\",\"params\":{}}\n"))
	_ = pw.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeStdio initialize: %v", err)
	}
	var initEnv map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &initEnv); err != nil {
		t.Fatalf("unmarshal initialize: %v", err)
	}
	res, _ := initEnv["result"].(map[string]any)
	initCaps, _ := res["capabilities"].([]any)
	if len(initCaps) != 1 || initCaps[0] != "global_rules_sync" {
		t.Fatalf("initialize capabilities = %#v, want [global_rules_sync]", initCaps)
	}
}

func TestHarnessSyncRulesGlobalScopeStaticFilesAndPruning(t *testing.T) {
	globalDir := t.TempDir()
	unmanagedSkill := filepath.Join(globalDir, "skills", "dg-unmanaged")
	if err := os.MkdirAll(unmanagedSkill, 0o755); err != nil {
		t.Fatalf("mkdir unmanaged skill: %v", err)
	}
	unmanagedSkillBody := "# User unmanaged skill\n"
	if err := os.WriteFile(filepath.Join(unmanagedSkill, "SKILL.md"), []byte(unmanagedSkillBody), 0o644); err != nil {
		t.Fatalf("write unmanaged skill: %v", err)
	}
	orphanDir := filepath.Join(globalDir, "skills", "dg-orphan")
	if err := os.MkdirAll(orphanDir, 0o755); err != nil {
		t.Fatalf("mkdir orphan dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(orphanDir, "notes.txt"), []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write orphan note: %v", err)
	}

	resps := runSyncRulesPipe(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": map[string]any{
			"scope":      "global",
			"target_dir": globalDir,
			"apps": []any{
				map[string]any{
					"app":       "fast-tests",
					"agents_md": "# Fast Tests Rule",
					"skill_md":  "# Fast Tests Skill",
					"files": map[string]any{
						"references/fault-falsification.md": "# Faults\n",
						"templates/matrix.go":               "package matrix\n",
						"assets/diagram.svg":                "<svg/>\n",
					},
				},
			},
			"presets": []any{
				map[string]any{
					"provider":  "official",
					"name":      "host-safety",
					"agents_md": "# Host Safety",
				},
			},
		}},
		{"api_version": 1, "id": 2, "method": "harness.sync_rules", "params": map[string]any{
			"scope":      "global",
			"target_dir": globalDir,
			"apps": []any{
				map[string]any{
					"app":       "fast-tests",
					"agents_md": "# Fast Tests Rule",
					"skill_md":  "# Fast Tests Skill",
					"files": map[string]any{
						"references/new-guide.md": "# New Guide\n",
						"templates/matrix.go":     "package matrix\n",
					},
				},
			},
			"presets": []any{
				map[string]any{
					"provider":  "official",
					"name":      "host-safety",
					"agents_md": "# Host Safety",
				},
			},
		}},
		{"api_version": 1, "id": 3, "method": "harness.sync_rules", "params": map[string]any{
			"scope":      "global",
			"target_dir": globalDir,
			"apps":       []any{},
			"presets":    []any{},
		}},
	})
	if len(resps) != 3 {
		t.Fatalf("got %d responses, want 3", len(resps))
	}
	if !resps[0].OK || resps[0].Result == nil {
		t.Fatalf("tick 1 failed: %#v", resps[0])
	}
	if resps[0].Result.Scope != "global" || resps[0].Result.TargetDir != globalDir || resps[0].Result.ProjectRoot != "" {
		t.Fatalf("tick 1 scope/target/project = %q/%q/%q, want global/%q/\"\"", resps[0].Result.Scope, resps[0].Result.TargetDir, resps[0].Result.ProjectRoot, globalDir)
	}
	wantWritten1 := []string{
		"rules/dg-fast-tests.md",
		"skills/dg-fast-tests/SKILL.md",
		"skills/dg-fast-tests/assets/diagram.svg",
		"skills/dg-fast-tests/references/fault-falsification.md",
		"skills/dg-fast-tests/templates/matrix.go",
		"rules/dg-preset-official--host-safety.md",
	}
	if !slices.Equal(resps[0].Result.Written, wantWritten1) {
		t.Fatalf("tick 1 written = %v, want %v", resps[0].Result.Written, wantWritten1)
	}
	if !resps[1].OK || resps[1].Result == nil {
		t.Fatalf("tick 2 failed: %#v", resps[1])
	}
	wantRemoved2 := []string{
		"skills/dg-fast-tests/assets/diagram.svg",
		"skills/dg-fast-tests/references/fault-falsification.md",
	}
	if !slices.Equal(resps[1].Result.Removed, wantRemoved2) {
		t.Fatalf("tick 2 removed = %v, want %v", resps[1].Result.Removed, wantRemoved2)
	}
	if !slices.Equal(resps[1].Result.Skipped, []string{"skills/dg-orphan", "skills/dg-unmanaged/SKILL.md"}) {
		t.Fatalf("tick 2 skipped = %v, want [skills/dg-orphan skills/dg-unmanaged/SKILL.md]", resps[1].Result.Skipped)
	}
	if !resps[2].OK || resps[2].Result == nil {
		t.Fatalf("tick 3 failed: %#v", resps[2])
	}
	wantRemoved3 := []string{
		"rules/dg-fast-tests.md",
		"rules/dg-preset-official--host-safety.md",
		"skills/dg-fast-tests/SKILL.md",
	}
	if !slices.Equal(resps[2].Result.Removed, wantRemoved3) {
		t.Fatalf("tick 3 removed = %v, want %v", resps[2].Result.Removed, wantRemoved3)
	}
	if _, err := os.Stat(filepath.Join(globalDir, "skills", "dg-fast-tests")); !os.IsNotExist(err) {
		t.Fatalf("expected dg-fast-tests dir removed, err=%v", err)
	}
	if got, err := os.ReadFile(filepath.Join(unmanagedSkill, "SKILL.md")); err != nil || string(got) != unmanagedSkillBody {
		t.Fatalf("unmanaged skill altered: %q err=%v", string(got), err)
	}
	if got, err := os.ReadFile(filepath.Join(orphanDir, "notes.txt")); err != nil || string(got) != "keep me" {
		t.Fatalf("orphan dir altered: %q err=%v", string(got), err)
	}
}

func TestHarnessSyncRulesStaticFilesSecurityAndSizeCaps(t *testing.T) {
	globalDir := t.TempDir()
	badCases := []struct {
		id     string
		params map[string]any
	}{
		{"invalid_scope", map[string]any{"scope": "local", "target_dir": globalDir}},
		{"traversal_parent", map[string]any{
			"scope": "global", "target_dir": globalDir,
			"apps": []any{map[string]any{"app": "bad", "skill_md": "# S", "files": map[string]any{"../escape.md": "x"}}},
		}},
		{"traversal_nested", map[string]any{
			"scope": "global", "target_dir": globalDir,
			"apps": []any{map[string]any{"app": "bad", "skill_md": "# S", "files": map[string]any{"references/../escape.md": "x"}}},
		}},
		{"disallowed_root_dir", map[string]any{
			"scope": "global", "target_dir": globalDir,
			"apps": []any{map[string]any{"app": "bad", "skill_md": "# S", "files": map[string]any{"scripts/evil.sh": "x"}}},
		}},
		{"backslash_path", map[string]any{
			"scope": "global", "target_dir": globalDir,
			"apps": []any{map[string]any{"app": "bad", "skill_md": "# S", "files": map[string]any{"references\\a.md": "x"}}},
		}},
		{"files_without_skill_md", map[string]any{
			"scope": "global", "target_dir": globalDir,
			"apps": []any{map[string]any{"app": "bad", "files": map[string]any{"references/a.md": "x"}}},
		}},
		{"agents_md_over_24kib", map[string]any{
			"scope": "global", "target_dir": globalDir,
			"apps": []any{map[string]any{"app": "big", "agents_md": strings.Repeat("a", 24*1024+1)}},
		}},
		{"preset_agents_md_over_24kib", map[string]any{
			"scope": "global", "target_dir": globalDir,
			"presets": []any{map[string]any{"provider": "official", "name": "big", "agents_md": strings.Repeat("a", 24*1024+1)}},
		}},
		{"static_file_over_512kib", map[string]any{
			"scope": "global", "target_dir": globalDir,
			"apps": []any{map[string]any{"app": "big", "skill_md": "# S", "files": map[string]any{"references/huge.md": strings.Repeat("b", 512*1024+1)}}},
		}},
		{"app_files_total_over_2mib", map[string]any{
			"scope": "global", "target_dir": globalDir,
			"apps": []any{map[string]any{"app": "big", "skill_md": "# S", "files": map[string]any{
				"references/1.md": strings.Repeat("c", 512*1024),
				"references/2.md": strings.Repeat("c", 512*1024),
				"references/3.md": strings.Repeat("c", 512*1024),
				"references/4.md": strings.Repeat("c", 512*1024),
				"references/5.md": "x",
			}}},
		}},
	}
	for _, tc := range badCases {
		t.Run(tc.id, func(t *testing.T) {
			r := runSyncRulesPipe(t, []map[string]any{
				{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": tc.params},
			})
			if r[0].OK || r[0].Error == nil || r[0].Error.Code != "INVALID_PARAMS" {
				t.Fatalf("%s: got %#v, want INVALID_PARAMS", tc.id, r[0])
			}
		})
	}

	okResp := runSyncRulesPipe(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": map[string]any{
			"scope": "global", "target_dir": globalDir,
			"apps": []any{map[string]any{
				"app":       "exact-limit",
				"agents_md": strings.Repeat("a", 24*1024),
				"skill_md":  "# Exact",
				"files": map[string]any{
					"references/max.md": strings.Repeat("b", 512*1024),
				},
			}},
		}},
	})
	if !okResp[0].OK {
		t.Fatalf("exact limit failed: %#v", okResp[0])
	}

	if runtime.GOOS != "windows" {
		outside := filepath.Join(t.TempDir(), "outside.txt")
		_ = os.WriteFile(outside, []byte("secret"), 0o644)
		symRef := filepath.Join(globalDir, "skills", "dg-exact-limit", "references", "link.md")
		if err := os.Symlink(outside, symRef); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		symResp := runSyncRulesPipe(t, []map[string]any{
			{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": map[string]any{
				"scope": "global", "target_dir": globalDir,
				"apps": []any{map[string]any{
					"app":      "exact-limit",
					"skill_md": "# Exact",
					"files":    map[string]any{"references/link.md": "overwrite"},
				}},
			}},
		})
		if symResp[0].OK || symResp[0].Error == nil || symResp[0].Error.Code != "PERMISSION_DENIED" {
			t.Fatalf("symlink static file: got %#v, want PERMISSION_DENIED", symResp[0])
		}
		if got, _ := os.ReadFile(outside); string(got) != "secret" {
			t.Fatalf("symlink target mutated: %q", string(got))
		}
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunContract(t, newClaudeCodeApp(), appMeta(), "app.json")
}
