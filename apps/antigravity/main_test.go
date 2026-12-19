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

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newAntigravityApp()
	})
}
