package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	app := newAntigravityApp()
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

func TestHarnessInstallCheckDriftUninstallAndLegacyPrune(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "plugin")
	dgBin := filepath.Join(tmp, "delivery-gate")
	guardBin := filepath.Join(tmp, "guard bin")
	if err := os.WriteFile(dgBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write dgBin: %v", err)
	}
	if err := os.WriteFile(guardBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write guardBin: %v", err)
	}

	legacyDir := filepath.Join(target, "core")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "old.txt"), []byte("old"), 0o644); err != nil {
		t.Fatalf("write legacy file: %v", err)
	}

	resps := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "antigravity"}},
		{"api_version": 1, "id": 2, "method": "harness.install", "params": map[string]any{
			"target_dir": target, "delivery_gate_bin": dgBin, "guard_bin": guardBin, "os_name": "linux",
		}},
		{"api_version": 1, "id": 3, "method": "harness.check", "params": map[string]any{
			"target_dir": target, "delivery_gate_bin": dgBin, "guard_bin": guardBin, "os_name": "linux",
		}},
	})
	if len(resps) != 3 {
		t.Fatalf("got %d responses, want 3", len(resps))
	}
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d failed: %#v", i, r)
		}
	}

	instRes := resps[1]["result"].(map[string]any)
	pruned, _ := instRes["pruned"].([]any)
	if len(pruned) == 0 || pruned[0] != "core/" {
		t.Fatalf("expected legacy core/ pruned, got %#v", pruned)
	}
	chkRes := resps[2]["result"].(map[string]any)
	if ok, _ := chkRes["ok"].(bool); !ok {
		t.Fatalf("harness.check expected ok=true, got %#v", chkRes)
	}

	if err := os.WriteFile(filepath.Join(target, "hooks.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("tamper hooks.json: %v", err)
	}
	driftResps := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 4, "method": "harness.check", "params": map[string]any{
			"target_dir": target, "delivery_gate_bin": dgBin, "guard_bin": guardBin, "os_name": "linux",
		}},
		{"api_version": 1, "id": 5, "method": "harness.uninstall", "params": map[string]any{"target_dir": target}},
		{"api_version": 1, "id": 6, "method": "shutdown", "params": map[string]any{}},
	})
	driftRes := driftResps[0]["result"].(map[string]any)
	if ok, _ := driftRes["ok"].(bool); ok {
		t.Fatalf("expected harness.check ok=false after drift")
	}
	drifted, _ := driftRes["drifted"].([]any)
	if len(drifted) != 1 || drifted[0] != "hooks.json" {
		t.Fatalf("drifted = %#v, want [hooks.json]", drifted)
	}
	if _, err := os.Stat(filepath.Join(target, "hooks.json")); !os.IsNotExist(err) {
		t.Fatalf("expected hooks.json removed after uninstall")
	}
}

func TestHarnessSyncRulesManagedAndUnmanagedProtection(t *testing.T) {
	project := t.TempDir()
	unmanagedRule := filepath.Join(project, ".agents", "rules", "dg-custom.md")
	if err := os.MkdirAll(filepath.Dir(unmanagedRule), 0o755); err != nil {
		t.Fatalf("mkdir rules: %v", err)
	}
	if err := os.WriteFile(unmanagedRule, []byte("# User custom rule\n"), 0o644); err != nil {
		t.Fatalf("write unmanaged rule: %v", err)
	}

	resps := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": project,
			"apps": []any{
				map[string]any{
					"app":       "sample",
					"agents_md": "# Sample Rules\n\nFollow rules.",
					"skill_md":  "---\nname: sample\n---\n\n# Sample Skill",
				},
			},
		}},
		{"api_version": 1, "id": 2, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": project,
			"apps":         []any{},
		}},
		{"api_version": 1, "id": 3, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": project,
			"apps": []any{
				map[string]any{"app": "custom", "agents_md": "overwrite attempt"},
			},
		}},
	})

	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("initial sync_rules failed: %#v", resps[0])
	}
	if ok, _ := resps[1]["ok"].(bool); !ok {
		t.Fatalf("prune sync_rules failed: %#v", resps[1])
	}
	pruneRes := resps[1]["result"].(map[string]any)
	removed, _ := pruneRes["removed"].([]any)
	skipped, _ := pruneRes["skipped"].([]any)
	if len(removed) != 2 {
		t.Fatalf("expected 2 managed files pruned, got %#v", removed)
	}
	if len(skipped) != 1 || skipped[0] != ".agents/rules/dg-custom.md" {
		t.Fatalf("expected unmanaged rule skipped, got %#v", skipped)
	}

	if ok, _ := resps[2]["ok"].(bool); ok {
		t.Fatalf("expected refusal when overwriting unmanaged file")
	}
	errObj := resps[2]["error"].(map[string]any)
	if errObj["code"] != "PERMISSION_DENIED" {
		t.Fatalf("error code = %v, want PERMISSION_DENIED", errObj["code"])
	}
}

func TestHarnessRejectsSymlinkTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		return
	}
	tmp := t.TempDir()
	realDir := filepath.Join(tmp, "real")
	linkDir := filepath.Join(tmp, "link")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("mkdir real: %v", err)
	}
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	resps := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "harness.install", "params": map[string]any{
			"target_dir": linkDir, "delivery_gate_bin": "/bin/true", "guard_bin": "/bin/true",
		}},
	})
	if ok, _ := resps[0]["ok"].(bool); ok {
		t.Fatalf("expected symlink target rejection")
	}
	errObj := resps[0]["error"].(map[string]any)
	if errObj["code"] != "PERMISSION_DENIED" {
		t.Fatalf("error code = %v, want PERMISSION_DENIED", errObj["code"])
	}
}

func TestSlotDeliverySkillDocumentsSwarmAndForbidsTeamwork(t *testing.T) {
	skillPath := filepath.Join("bundle", "skills", "slot-delivery", "SKILL.md")
	data, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatalf("read %s: %v", skillPath, err)
	}
	text := string(data)
	if !strings.Contains(text, "/swarm") || !strings.Contains(text, `workspace: "inherit"`) {
		t.Fatalf("expected %s to document /swarm (workspace: \"inherit\") workflow", skillPath)
	}
	if !strings.Contains(text, "/teamwork") {
		t.Fatalf("expected %s to explicitly forbid /teamwork", skillPath)
	}
}

func TestRenderConfigsQuotesWindowsSpacesWithoutEscapingAndSyncRulesSkipsNil(t *testing.T) {
	winGuard := `C:\Program Files\delivery-gate\guard.exe`
	rendered, err := renderConfigs("bundle", `C:\Program Files\delivery-gate\delivery-gate.exe`, winGuard)
	if err != nil {
		t.Fatalf("renderConfigs failed: %v", err)
	}
	var hooksDoc map[string]any
	if err := json.Unmarshal(rendered["hooks.json"], &hooksDoc); err != nil {
		t.Fatalf("unmarshal hooks.json: %v", err)
	}
	stopHooks := hooksDoc["pr-gate-guard"].(map[string]any)["Stop"].([]any)
	gotCmd := stopHooks[0].(map[string]any)["command"].(string)
	wantCmd := `"` + winGuard + `"`
	if gotCmd != wantCmd {
		t.Fatalf("hooks.json command = %q, want %q", gotCmd, wantCmd)
	}

	project := t.TempDir()
	resps := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": map[string]any{
			"project_root": project,
			"apps":         map[string]any{"sample": nil},
		}},
	})
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("sync_rules failed: %#v", resps[0])
	}
	if _, err := os.Stat(filepath.Join(project, ".agents", "rules", "dg-sample.md")); !os.IsNotExist(err) {
		t.Fatalf("expected nil app entry to skip creating dg-sample.md")
	}
}

func TestManifestDeclaresExecTools(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	gd, _ := mf["guard"].(map[string]any)
	execTools, _ := gd["exec_tools"].([]any)
	if len(execTools) != 1 || execTools[0] != "run_command" {
		t.Fatalf("exec_tools = %#v, want [run_command]", execTools)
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
	ProjectRoot string   `json:"project_root"`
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
		app := newAntigravityApp()
		errCh <- app.ServeStdio(pr, &out)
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
	rulesDir := filepath.Join(project, ".agents", "rules")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatalf("mkdir rules: %v", err)
	}
	unmanagedPath := filepath.Join(rulesDir, "dg-preset-official--custom.md")
	unmanagedOriginal := "# User unmanaged preset rule\n"
	if err := os.WriteFile(unmanagedPath, []byte(unmanagedOriginal), 0o644); err != nil {
		t.Fatalf("write unmanaged preset rule: %v", err)
	}

	// Multi-tick:
	// 1. Write 1 app + 2 presets (one plain, one with frontmatter via preset ref) + 1 empty preset.
	// 2. Drop one preset and update the other; verify stale preset pruned and unmanaged skipped.
	// 3. Omit presets completely (backward-compat); verify remaining managed preset pruned, app kept.
	// 4. Refuse overwriting unmanaged preset rule and verify bytes unchanged (atomicity).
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
					"agents_md": "   \n\t",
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

	// Tick 1 assertions with independent literal oracles.
	if !resps[0].OK || resps[0].Result == nil {
		t.Fatalf("tick 1 failed: %#v", resps[0])
	}
	wantWritten1 := []string{
		".agents/rules/dg-sample.md",
		".agents/rules/dg-preset-official--strict-code-gates.md",
		".agents/rules/dg-preset-team--base.md",
	}
	if !slices.Equal(resps[0].Result.Written, wantWritten1) {
		t.Fatalf("tick 1 written = %v, want %v", resps[0].Result.Written, wantWritten1)
	}
	if _, err := os.Stat(filepath.Join(rulesDir, "dg-preset-official--empty-guidance.md")); !os.IsNotExist(err) {
		t.Fatalf("expected empty preset guidance not to be written")
	}

	// Verify tick 2 pruned team/base and kept strict-code-gates + skipped unmanaged.
	if !resps[1].OK || resps[1].Result == nil {
		t.Fatalf("tick 2 failed: %#v", resps[1])
	}
	if !slices.Equal(resps[1].Result.Removed, []string{".agents/rules/dg-preset-team--base.md"}) {
		t.Fatalf("tick 2 removed = %v, want [.agents/rules/dg-preset-team--base.md]", resps[1].Result.Removed)
	}
	if !slices.Equal(resps[1].Result.Skipped, []string{".agents/rules/dg-preset-official--custom.md"}) {
		t.Fatalf("tick 2 skipped = %v, want [.agents/rules/dg-preset-official--custom.md]", resps[1].Result.Skipped)
	}

	// Tick 3 omitted presets: strict-code-gates must be pruned, sample app kept.
	if !resps[2].OK || resps[2].Result == nil {
		t.Fatalf("tick 3 failed: %#v", resps[2])
	}
	if !slices.Equal(resps[2].Result.Removed, []string{".agents/rules/dg-preset-official--strict-code-gates.md"}) {
		t.Fatalf("tick 3 removed = %v, want [.agents/rules/dg-preset-official--strict-code-gates.md]", resps[2].Result.Removed)
	}
	if _, err := os.Stat(filepath.Join(rulesDir, "dg-sample.md")); err != nil {
		t.Fatalf("expected dg-sample.md to remain: %v", err)
	}

	// Tick 4 unmanaged refusal + failure atomicity.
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

	// Re-sync once to verify exact rendered file contents (plain + frontmatter).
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
	wantStrict := "---\ntrigger: always_on\n---\n\n<!-- delivery-gate:managed preset=official/strict-code-gates -->\n\n# Strict Rules\n\nUse TDD.\n"
	if string(gotStrict) != wantStrict {
		t.Fatalf("strict preset content = %q, want %q", string(gotStrict), wantStrict)
	}
	gotBase, err := os.ReadFile(filepath.Join(rulesDir, "dg-preset-team--base.md"))
	if err != nil {
		t.Fatalf("read base preset: %v", err)
	}
	wantBase := "---\ntrigger: always_on\ndescription: base\n---\n\n<!-- delivery-gate:managed preset=team/base -->\n\n# Base Guidance\n"
	if string(gotBase) != wantBase {
		t.Fatalf("base preset content = %q, want %q", string(gotBase), wantBase)
	}

	// Hostile preset identifier / schema matrix.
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

	// Symlink preset target rejection.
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

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newAntigravityApp()
	})
}
