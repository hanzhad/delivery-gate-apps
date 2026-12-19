package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk/sdktest"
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
	if err := app.ServeStdio(&in, &out); err != nil {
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
	if len(pp) != 2 || pp[0] != ".claude/rules/dg-*.md" || pp[1] != ".claude/skills/dg-*/**" {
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
		{"api_version": 1, "id": 4, "method": "harness.check", "params": map[string]any{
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
		{"api_version": 1, "id": 5, "method": "harness.check", "params": map[string]any{
			"target_dir": target, "delivery_gate_bin": dgBin, "os_name": "linux",
		}},
		{"api_version": 1, "id": 6, "method": "harness.uninstall", "params": map[string]any{"target_dir": target}},
		{"api_version": 1, "id": 7, "method": "harness.check", "params": map[string]any{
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
		{"api_version": 1, "id": 2, "method": "harness.check", "params": map[string]any{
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

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newClaudeCodeApp()
	})
}
