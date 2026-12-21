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
	app := newAntigravityApp()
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
		{"api_version": 1, "id": 3, "method": "harness.status", "params": map[string]any{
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
		{"api_version": 1, "id": 4, "method": "harness.status", "params": map[string]any{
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
		app := newAntigravityApp()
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
	wantCaps := []string{"global_rules_sync", "session_spawn", "session_transcript"}
	if len(caps) != len(wantCaps) {
		t.Fatalf("manifest capabilities = %#v, want %v", caps, wantCaps)
	}
	for i, want := range wantCaps {
		if caps[i] != want {
			t.Fatalf("manifest capabilities = %#v, want %v", caps, wantCaps)
		}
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
		"**/.gemini/config/plugins/delivery-gate/rules/dg-*.md",
		"**/.gemini/config/plugins/delivery-gate/skills/dg-*/**",
	} {
		if !slices.Contains(protected, want) {
			t.Fatalf("guard.protected_paths = %v, missing %q", protected, want)
		}
	}
	// Verify app.initialize advertises global_rules_sync over stdio.
	pr, pw := io.Pipe()
	var out bytes.Buffer
	errCh := make(chan error, 1)
	go func() { errCh <- sdk.Serve(context.Background(), newAntigravityApp(), appMeta(), pr, &out) }()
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
	if len(initCaps) != len(wantCaps) {
		t.Fatalf("initialize capabilities = %#v, want %v", initCaps, wantCaps)
	}
	for i, want := range wantCaps {
		if initCaps[i] != want {
			t.Fatalf("initialize capabilities = %#v, want %v", initCaps, wantCaps)
		}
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

	// Tick 1: global projection writes rules, skill, static files, and preset.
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

	// Tick 2: stale static files pruned inside active skill; unmanaged skipped.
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

	// Tick 3: disabled skill dir removed recursively; unmanaged dirs intact.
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

	// Exact boundary L (24 KiB agents_md + 512 KiB static file) must succeed.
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

	// Symlink inside skill static subdir rejected with PERMISSION_DENIED.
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

func TestHarnessUninstallPrunesManagedGlobalFilesPreservesUnmanaged(t *testing.T) {
	target := filepath.Join(t.TempDir(), "plugin")
	installResp := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "harness.install", "params": map[string]any{"target_dir": target}},
	})
	if ok, _ := installResp[0]["ok"].(bool); !ok {
		t.Fatalf("install failed: %#v", installResp[0])
	}
	resps := runSyncRulesPipe(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "harness.sync_rules", "params": map[string]any{
			"scope":      "global",
			"target_dir": target,
			"apps": []any{map[string]any{
				"app":       "fast-tests",
				"agents_md": "# Rule",
				"skill_md":  "# Skill",
				"files":     map[string]any{"references/guide.md": "# Guide\n"},
			}},
			"presets": []any{map[string]any{
				"provider": "official", "name": "host-safety", "agents_md": "# Safety",
			}},
		}},
	})
	if !resps[0].OK {
		t.Fatalf("global sync failed: %#v", resps[0])
	}
	unmanagedRule := filepath.Join(target, "rules", "dg-user.md")
	if err := os.WriteFile(unmanagedRule, []byte("# Keep user rule\n"), 0o644); err != nil {
		t.Fatalf("write unmanaged rule: %v", err)
	}
	unmanagedSkillDir := filepath.Join(target, "skills", "dg-user")
	if err := os.MkdirAll(unmanagedSkillDir, 0o755); err != nil {
		t.Fatalf("mkdir unmanaged skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(unmanagedSkillDir, "SKILL.md"), []byte("# Keep user skill\n"), 0o644); err != nil {
		t.Fatalf("write unmanaged skill: %v", err)
	}

	uninstResp := runRPC(t, []map[string]any{
		{"api_version": 1, "id": 2, "method": "harness.uninstall", "params": map[string]any{"target_dir": target}},
	})
	if ok, _ := uninstResp[0]["ok"].(bool); !ok {
		t.Fatalf("uninstall failed: %#v", uninstResp[0])
	}
	res, _ := uninstResp[0]["result"].(map[string]any)
	rawRemoved, _ := res["removed"].([]any)
	removed := make([]string, 0, len(rawRemoved))
	for _, v := range rawRemoved {
		if s, ok := v.(string); ok {
			removed = append(removed, s)
		}
	}
	for _, want := range []string{
		"rules/dg-fast-tests.md",
		"rules/dg-preset-official--host-safety.md",
		"skills/dg-fast-tests/SKILL.md",
	} {
		if !slices.Contains(removed, want) {
			t.Fatalf("uninstall removed = %v, missing %q", removed, want)
		}
	}
	for _, gone := range []string{
		filepath.Join(target, "rules", "dg-fast-tests.md"),
		filepath.Join(target, "rules", "dg-preset-official--host-safety.md"),
		filepath.Join(target, "skills", "dg-fast-tests"),
	} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", gone, err)
		}
	}
	if got, err := os.ReadFile(unmanagedRule); err != nil || string(got) != "# Keep user rule\n" {
		t.Fatalf("unmanaged rule altered: %q err=%v", string(got), err)
	}
	if got, err := os.ReadFile(filepath.Join(unmanagedSkillDir, "SKILL.md")); err != nil || string(got) != "# Keep user skill\n" {
		t.Fatalf("unmanaged skill altered: %q err=%v", string(got), err)
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunContract(t, newAntigravityApp(), appMeta(), "app.json")
}
