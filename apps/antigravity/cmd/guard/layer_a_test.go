package main

import (
	"path/filepath"
	"testing"
)

func TestLayerASecretsAndAllowedEnvTemplates(t *testing.T) {
	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "dgh")
	stateDir := filepath.Join(tmp, "state")

	for _, sec := range []string{
		".delivery-gate/.env",
		".delivery-gate/.gitignore",
		".delivery-gate/rules",
		".delivery-gate",
	} {
		res := evalLayerA("read_file", map[string]any{"TargetFile": sec}, tmp, homeDir, stateDir, false)
		if res["decision"] != "deny" {
			t.Fatalf("self-protection path %q: decision = %v, want deny", sec, res["decision"])
		}
	}

	for _, allowed := range []string{
		"~/.ssh/mediastick",
		"~/.ssh/id_ed25519",
		".env",
		".env.local",
		".env.production",
		"server.key",
		"cert.pem",
		".env.example",
		".env.sample",
		".env.template",
		".delivery-gate/config.json",
	} {
		for _, tool := range []string{"read_file", "write_file"} {
			res := evalLayerA(tool, map[string]any{"TargetFile": allowed}, tmp, homeDir, stateDir, false)
			if res["decision"] != "allow" {
				t.Fatalf("%s allowed path %q: decision = %v, want allow", tool, allowed, res["decision"])
			}
		}
	}
}

func TestLayerAPluginAndDGHomeProtectedWrites(t *testing.T) {
	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "dg-home")
	stateDir := filepath.Join(tmp, "dg-state")

	for _, target := range []string{
		"~/.gemini/config/plugins/delivery-gate/hooks.json",
		"$HOME/.gemini/config/plugins/delivery-gate/plugin.json",
		`%USERPROFILE%\.gemini\config\plugins\delivery-gate\hooks.json`,
	} {
		denyRes := evalLayerA("write_file", map[string]any{"TargetFile": target}, tmp, homeDir, stateDir, false)
		if denyRes["decision"] != "deny" {
			t.Fatalf("plugin write %q: decision = %v, want deny", target, denyRes["decision"])
		}
		readRes := evalLayerA("read_file", map[string]any{"TargetFile": target}, tmp, homeDir, stateDir, false)
		if readRes["decision"] != "allow" {
			t.Fatalf("plugin read %q: decision = %v, want allow", target, readRes["decision"])
		}
	}

	dghFile := filepath.Join(homeDir, "apps.lock.json")
	denyNoCfg := evalLayerA("write_file", map[string]any{"TargetFile": dghFile}, tmp, homeDir, stateDir, false)
	if denyNoCfg["decision"] != "deny" {
		t.Fatalf("dgh write without cfg: decision = %v, want deny", denyNoCfg["decision"])
	}
	delegateWithCfg := evalLayerA("write_file", map[string]any{"TargetFile": dghFile}, tmp, homeDir, stateDir, true)
	if delegateWithCfg["decision"] != "allow" {
		t.Fatalf("dgh write with cfg: decision = %v, want allow (delegate to Layer B)", delegateWithCfg["decision"])
	}

	flagDghRes := evalLayerA("run_command", map[string]any{
		"CommandLine": "cp src --target-directory=" + dghFile,
	}, tmp, homeDir, stateDir, false)
	if flagDghRes["decision"] != "deny" {
		t.Fatalf("dgh flag=value write without cfg: decision = %v, want deny", flagDghRes["decision"])
	}

	for _, inlineMut := range []string{
		`node -e "require('fs').writeFileSync('~/.gemini/config/plugins/delivery-gate/hooks.json','x')"`,
		`ruby -e "File.write('~/.gemini/config/plugins/delivery-gate/hooks.json','x')"`,
		`perl -e "unlink('$DELIVERY_GATE_HOME/apps.lock.json')"`,
		`perl -p -e "s/a/b/" ` + dghFile,
		`pwsh "del ~/.gemini/config/plugins/delivery-gate/hooks.json"`,
		`cmd /c"del ~/.gemini/config/plugins/delivery-gate/hooks.json"`,
	} {
		res := evalLayerA("run_command", map[string]any{"CommandLine": inlineMut}, tmp, homeDir, stateDir, false)
		if res["decision"] != "deny" {
			t.Fatalf("inline script %q: decision = %v, want deny", inlineMut, res["decision"])
		}
	}

	redirRes := evalLayerA("run_command", map[string]any{
		"CommandLine": "echo hi > ~/.gemini/config/plugins/delivery-gate/hooks.json",
	}, tmp, homeDir, stateDir, false)
	if redirRes["decision"] != "deny" {
		t.Fatalf("plugin redirect write: decision = %v, want deny", redirRes["decision"])
	}
}

func TestLayerAShellUnwrappingHostToolsAndTrustCLI(t *testing.T) {
	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "dgh")
	stateDir := filepath.Join(tmp, "state")

	for _, cmd := range []string{
		`delivery-gate app install demo`,
		`delivery-gate app source add https://example.com/index.json --name corp`,
		`delivery-gate preset update official/base`,
		`delivery-gate setup --source corp`,
		`delivery-gate upgrade`,
	} {
		res := evalLayerA("run_command", map[string]any{"CommandLine": cmd}, tmp, homeDir, stateDir, false)
		if res["decision"] != "force_ask" {
			t.Fatalf("cmd %q: decision = %v, want force_ask", cmd, res["decision"])
		}
	}

	pwDeny := evalLayerA("run_command", map[string]any{
		"CommandLine": `pwsh -ep Bypass -Command "del ~/.gemini/config/plugins/delivery-gate/hooks.json"`,
	}, tmp, homeDir, stateDir, false)
	if pwDeny["decision"] != "deny" {
		t.Fatalf("pwsh -ep Bypass protected write: decision = %v, want deny", pwDeny["decision"])
	}

	for _, safeCmd := range []string{
		"sudo apt update",
		"winget install foo",
		"choco install bar",
		`bash -c "sudo apt update"`,
		`env FOO=1 sh -c "winget install foo"`,
		`pwsh -Command "choco upgrade bar"`,
		`pwsh -ExecutionPolicy Bypass -Command "sudo apt update"`,
		`cmd /c sudo whoami`,
		"delivery-gate app list",
		"delivery-gate config get --resolved",
		"git status 2>&1",
	} {
		res := evalLayerA("run_command", map[string]any{"CommandLine": safeCmd}, tmp, homeDir, stateDir, false)
		if res["decision"] != "allow" {
			t.Fatalf("safe cmd %q: decision = %v, want allow", safeCmd, res["decision"])
		}
	}
}

func TestMergeDecisionRankingAndOverwritePreservation(t *testing.T) {
	allow := map[string]any{"decision": "allow"}
	rewrite := map[string]any{"decision": "rewrite", "overwrite": map[string]any{"CommandLine": "new cmd"}}
	ask := map[string]any{"decision": "ask", "reason": "confirm"}
	deny := map[string]any{"decision": "deny", "reason": "blocked"}

	m1 := mergeDecision(allow, rewrite)
	if m1["decision"] != "allow" || m1["overwrite"] == nil {
		t.Fatalf("merge(allow, rewrite) = %#v, want allow with overwrite", m1)
	}
	m2 := mergeDecision(m1, ask)
	if m2["decision"] != "force_ask" || m2["overwrite"] == nil {
		t.Fatalf("merge(rewrite, ask) = %#v, want force_ask preserving overwrite", m2)
	}
	m3 := mergeDecision(m2, deny)
	if m3["decision"] != "deny" {
		t.Fatalf("merge(force_ask, deny) = %#v, want deny", m3)
	}
}
