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
	app := newCursorApp()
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
	if mf["name"] != "cursor" {
		t.Fatalf("name = %v, want cursor", mf["name"])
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
	if len(pp) != 4 || pp[0] != ".cursor/rules/dg-*.mdc" || pp[1] != ".cursor/skills/dg-*/**" || pp[2] != "**/.cursor/rules/dg-*.mdc" || pp[3] != "**/.cursor/skills/dg-*/**" {
		t.Fatalf("protected_paths = %#v", pp)
	}
	execTools, _ := gd["exec_tools"].([]any)
	if len(execTools) != 1 || execTools[0] != "Shell" {
		t.Fatalf("exec_tools = %#v, want [Shell]", execTools)
	}
}

func TestHarnessInstallCheckDriftAndUninstallPreservesUserConfig(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "cursor-home")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	userMCP := `{"mcpServers":{"other":{"command":"other-mcp"}}}`
	userHooks := `{"version":1,"hooks":{"preToolUse":[{"command":"user-hook"}]}}`
	if err := os.WriteFile(filepath.Join(target, "mcp.json"), []byte(userMCP), 0o644); err != nil {
		t.Fatalf("write mcp.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(target, "hooks.json"), []byte(userHooks), 0o644); err != nil {
		t.Fatalf("write hooks.json: %v", err)
	}

	dgBin := "/opt/dg/bin/delivery-gate"
	resps := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "cursor"}},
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
	if ver := resps[0]["result"].(map[string]any)["version"]; ver != "0.3.0" {
		t.Fatalf("initialize version = %v, want 0.3.0", ver)
	}
	if ok, _ := resps[3]["result"].(map[string]any)["ok"].(bool); !ok {
		t.Fatalf("harness.check expected ok=true, got %#v", resps[3]["result"])
	}

	var mcp map[string]any
	mcpBytes, err := os.ReadFile(filepath.Join(target, "mcp.json"))
	if err != nil {
		t.Fatalf("read mcp.json: %v", err)
	}
	if err := json.Unmarshal(mcpBytes, &mcp); err != nil {
		t.Fatalf("unmarshal mcp.json: %v", err)
	}
	srvs := mcp["mcpServers"].(map[string]any)
	if _, hasOther := srvs["other"]; !hasOther {
		t.Fatalf("expected user mcp server 'other' preserved")
	}
	rwArgs := srvs["delivery-gate-rw"].(map[string]any)["args"].([]any)
	if len(rwArgs) != 3 || rwArgs[0] != "mcp" || rwArgs[1] != "--mode" || rwArgs[2] != "rw" {
		t.Fatalf("delivery-gate-rw args = %#v", rwArgs)
	}

	var hooksDoc map[string]any
	hooksBytes, err := os.ReadFile(filepath.Join(target, "hooks.json"))
	if err != nil {
		t.Fatalf("read hooks.json: %v", err)
	}
	if err := json.Unmarshal(hooksBytes, &hooksDoc); err != nil {
		t.Fatalf("unmarshal hooks.json: %v", err)
	}
	hooks := hooksDoc["hooks"].(map[string]any)
	if pre := hooks["preToolUse"].([]any); len(pre) != 2 {
		t.Fatalf("preToolUse len = %d, want 2 (idempotent)", len(pre))
	}
	if stop := hooks["stop"].([]any); len(stop) != 1 {
		t.Fatalf("stop len = %d, want 1", len(stop))
	}

	// Drift detection on mcp.json
	if err := os.WriteFile(filepath.Join(target, "mcp.json"), []byte(userMCP), 0o644); err != nil {
		t.Fatalf("tamper mcp.json: %v", err)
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
	if len(drifted) != 1 || drifted[0] != "mcp.json" {
		t.Fatalf("drifted = %#v, want [mcp.json]", drifted)
	}

	// Uninstall preserves user config and removes only delivery-gate entries
	var mcpAfter map[string]any
	mcpAfterBytes, err := os.ReadFile(filepath.Join(target, "mcp.json"))
	if err != nil {
		t.Fatalf("read mcp.json after uninstall: %v", err)
	}
	if err := json.Unmarshal(mcpAfterBytes, &mcpAfter); err != nil {
		t.Fatalf("unmarshal mcp.json after uninstall: %v", err)
	}
	srvsAfter := mcpAfter["mcpServers"].(map[string]any)
	if len(srvsAfter) != 1 || srvsAfter["other"] == nil {
		t.Fatalf("mcpServers after uninstall = %#v, want only 'other'", srvsAfter)
	}

	var hooksAfterDoc map[string]any
	hooksAfterBytes, err := os.ReadFile(filepath.Join(target, "hooks.json"))
	if err != nil {
		t.Fatalf("read hooks.json after uninstall: %v", err)
	}
	if err := json.Unmarshal(hooksAfterBytes, &hooksAfterDoc); err != nil {
		t.Fatalf("unmarshal hooks.json after uninstall: %v", err)
	}
	hooksAfter := hooksAfterDoc["hooks"].(map[string]any)
	if preAfter := hooksAfter["preToolUse"].([]any); len(preAfter) != 1 {
		t.Fatalf("preToolUse after uninstall len = %d, want 1", len(preAfter))
	}
	if _, hasStop := hooksAfter["stop"]; hasStop {
		t.Fatalf("expected stop removed from hooks after uninstall")
	}

	missingRes := driftResps[2]["result"].(map[string]any)
	if installed, _ := missingRes["installed"].(bool); installed {
		t.Fatalf("expected installed=false for missing dir")
	}
	if missing := missingRes["missing"].([]any); len(missing) != 2 {
		t.Fatalf("expected 2 missing files, got %#v", missing)
	}
}

func TestHarnessInstallQuotesSpacedBinaryPath(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "cursor-win")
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
	if ok, _ := resps[1]["result"].(map[string]any)["ok"].(bool); !ok {
		t.Fatalf("expected ok=true for spaced windows binary, got %#v", resps[1]["result"])
	}
	hooksBytes, err := os.ReadFile(filepath.Join(target, "hooks.json"))
	if err != nil {
		t.Fatalf("read hooks.json: %v", err)
	}
	var hooksDoc map[string]any
	if err := json.Unmarshal(hooksBytes, &hooksDoc); err != nil {
		t.Fatalf("unmarshal hooks.json: %v", err)
	}
	hooks := hooksDoc["hooks"].(map[string]any)
	preCmd := hooks["preToolUse"].([]any)[0].(map[string]any)["command"].(string)
	wantPre := `"` + winBin + `" guard check --stdin-json --json`
	if preCmd != wantPre {
		t.Fatalf("preToolUse command = %q, want %q", preCmd, wantPre)
	}
	stopCmd := hooks["stop"].([]any)[0].(map[string]any)["command"].(string)
	wantStop := `"` + winBin + `" guard stop --stdin-json --json`
	if stopCmd != wantStop {
		t.Fatalf("stop command = %q, want %q", stopCmd, wantStop)
	}
}

func TestHarnessSyncRulesMDCSkillsPruneAndSymlinkSafety(t *testing.T) {
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	rulesDir := filepath.Join(repo, ".cursor", "rules")
	skillsDir := filepath.Join(repo, ".cursor", "skills")
	unmanagedSkillDir := filepath.Join(skillsDir, "dg-unmanaged")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatalf("mkdir rules: %v", err)
	}
	if err := os.MkdirAll(unmanagedSkillDir, 0o755); err != nil {
		t.Fatalf("mkdir unmanaged skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rulesDir, "user.mdc"), []byte("# User rule\n"), 0o644); err != nil {
		t.Fatalf("write user.mdc: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rulesDir, "dg-custom.mdc"), []byte("# Unmanaged\n"), 0o644); err != nil {
		t.Fatalf("write dg-custom.mdc: %v", err)
	}
	if err := os.WriteFile(filepath.Join(unmanagedSkillDir, "SKILL.md"), []byte("# Unmanaged skill\n"), 0o644); err != nil {
		t.Fatalf("write unmanaged SKILL.md: %v", err)
	}

	resps := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": repo,
			"apps": []any{
				map[string]any{"app": "one", "agents_md": "# One\n\nRule one.", "skill_md": "---\nname: one\n---\n\nDo one."},
				map[string]any{"app": "two", "agents_md": "---\ndescription: two\n---\n\n# Two"},
			},
		}},
		{"api_version": 1, "id": 2, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": repo,
			"apps":         []any{map[string]any{"app": "custom", "agents_md": "# X"}},
		}},
		{"api_version": 1, "id": 3, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": repo,
			"apps":         []any{map[string]any{"app": "unmanaged", "skill_md": "# Overwrite"}},
		}},
		{"api_version": 1, "id": 4, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": repo,
			"apps":         []any{map[string]any{"app": "two", "agents_md": "# Two"}},
		}},
		{"api_version": 1, "id": 5, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": repo,
			"apps":         map[string]any{"two": map[string]any{"agents_md": "# Two"}, "nilapp": nil},
		}},
	})
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("initial sync_rules failed: %#v", resps[0])
	}
	if ok, _ := resps[1]["ok"].(bool); ok {
		t.Fatalf("expected refusal overwriting unmanaged .mdc rule")
	}
	if code := resps[1]["error"].(map[string]any)["code"]; code != "PERMISSION_DENIED" {
		t.Fatalf("unmanaged rule error code = %v, want PERMISSION_DENIED", code)
	}
	if ok, _ := resps[2]["ok"].(bool); ok {
		t.Fatalf("expected refusal overwriting unmanaged skill")
	}
	if code := resps[2]["error"].(map[string]any)["code"]; code != "PERMISSION_DENIED" {
		t.Fatalf("unmanaged skill error code = %v, want PERMISSION_DENIED", code)
	}
	if ok, _ := resps[3]["ok"].(bool); !ok {
		t.Fatalf("prune sync_rules failed: %#v", resps[3])
	}
	if ok, _ := resps[4]["ok"].(bool); !ok {
		t.Fatalf("map sync_rules with nil failed: %#v", resps[4])
	}

	pruneRes := resps[3]["result"].(map[string]any)
	removed := pruneRes["removed"].([]any)
	pruned := pruneRes["pruned"].([]any)
	skipped := pruneRes["skipped"].([]any)
	if len(removed) != 2 || len(pruned) != 2 {
		t.Fatalf("expected 2 removed/pruned files, got removed=%#v pruned=%#v", removed, pruned)
	}
	if len(skipped) != 2 {
		t.Fatalf("expected 2 skipped unmanaged files, got %#v", skipped)
	}
	if _, err := os.Stat(filepath.Join(rulesDir, "dg-one.mdc")); !os.IsNotExist(err) {
		t.Fatalf("expected dg-one.mdc removed")
	}
	if _, err := os.Stat(filepath.Join(skillsDir, "dg-one")); !os.IsNotExist(err) {
		t.Fatalf("expected dg-one skill dir removed")
	}
	twoMDC, err := os.ReadFile(filepath.Join(rulesDir, "dg-two.mdc"))
	if err != nil {
		t.Fatalf("read dg-two.mdc: %v", err)
	}
	if !strings.HasPrefix(string(twoMDC), "---\nalwaysApply: true\n---\n\n<!-- delivery-gate:managed app=two -->\n\n") {
		t.Fatalf("unexpected dg-two.mdc content: %q", string(twoMDC))
	}

	if runtime.GOOS != "windows" {
		sym := filepath.Join(rulesDir, "dg-link.mdc")
		if err := os.Symlink(filepath.Join(rulesDir, "user.mdc"), sym); err != nil {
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
		app := newCursorApp()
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
	rulesDir := filepath.Join(project, ".cursor", "rules")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatalf("mkdir rules: %v", err)
	}
	unmanagedPath := filepath.Join(rulesDir, "dg-preset-official--custom.mdc")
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
		".cursor/rules/dg-sample.mdc",
		".cursor/rules/dg-preset-official--strict-code-gates.mdc",
		".cursor/rules/dg-preset-team--base.mdc",
	}
	if !slices.Equal(resps[0].Result.Written, wantWritten1) {
		t.Fatalf("tick 1 written = %v, want %v", resps[0].Result.Written, wantWritten1)
	}
	if _, err := os.Stat(filepath.Join(rulesDir, "dg-preset-official--empty-guidance.mdc")); !os.IsNotExist(err) {
		t.Fatalf("expected empty preset guidance not to be written")
	}

	if !resps[1].OK || resps[1].Result == nil {
		t.Fatalf("tick 2 failed: %#v", resps[1])
	}
	if !slices.Equal(resps[1].Result.Removed, []string{".cursor/rules/dg-preset-team--base.mdc"}) {
		t.Fatalf("tick 2 removed = %v, want [.cursor/rules/dg-preset-team--base.mdc]", resps[1].Result.Removed)
	}
	if !slices.Equal(resps[1].Result.Skipped, []string{".cursor/rules/dg-preset-official--custom.mdc"}) {
		t.Fatalf("tick 2 skipped = %v, want [.cursor/rules/dg-preset-official--custom.mdc]", resps[1].Result.Skipped)
	}

	if !resps[2].OK || resps[2].Result == nil {
		t.Fatalf("tick 3 failed: %#v", resps[2])
	}
	if !slices.Equal(resps[2].Result.Removed, []string{".cursor/rules/dg-preset-official--strict-code-gates.mdc"}) {
		t.Fatalf("tick 3 removed = %v, want [.cursor/rules/dg-preset-official--strict-code-gates.mdc]", resps[2].Result.Removed)
	}
	if _, err := os.Stat(filepath.Join(rulesDir, "dg-sample.mdc")); err != nil {
		t.Fatalf("expected dg-sample.mdc to remain: %v", err)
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

	// Verify exact rendered .mdc format (alwaysApply: true injected).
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
	gotStrict, err := os.ReadFile(filepath.Join(rulesDir, "dg-preset-official--strict-code-gates.mdc"))
	if err != nil {
		t.Fatalf("read strict preset: %v", err)
	}
	wantStrict := "---\nalwaysApply: true\n---\n\n<!-- delivery-gate:managed preset=official/strict-code-gates -->\n\n# Strict Rules\n\nUse TDD.\n"
	if string(gotStrict) != wantStrict {
		t.Fatalf("strict preset content = %q, want %q", string(gotStrict), wantStrict)
	}
	gotBase, err := os.ReadFile(filepath.Join(rulesDir, "dg-preset-team--base.mdc"))
	if err != nil {
		t.Fatalf("read base preset: %v", err)
	}
	wantBase := "---\nalwaysApply: true\ndescription: base\n---\n\n<!-- delivery-gate:managed preset=team/base -->\n\n# Base Guidance\n"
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
		symPath := filepath.Join(rulesDir, "dg-preset-official--link.mdc")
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
		"**/.cursor/rules/dg-*.mdc",
		"**/.cursor/skills/dg-*/**",
	} {
		if !slices.Contains(protected, want) {
			t.Fatalf("guard.protected_paths = %v, missing %q", protected, want)
		}
	}
	pr, pw := io.Pipe()
	var out bytes.Buffer
	errCh := make(chan error, 1)
	go func() { errCh <- sdk.Serve(context.Background(), newCursorApp(), appMeta(), pr, &out) }()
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
		"rules/dg-fast-tests.mdc",
		"skills/dg-fast-tests/SKILL.md",
		"skills/dg-fast-tests/assets/diagram.svg",
		"skills/dg-fast-tests/references/fault-falsification.md",
		"skills/dg-fast-tests/templates/matrix.go",
		"rules/dg-preset-official--host-safety.mdc",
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
		"rules/dg-fast-tests.mdc",
		"rules/dg-preset-official--host-safety.mdc",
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
	sdktest.RunContract(t, newCursorApp(), appMeta(), "app.json")
}
