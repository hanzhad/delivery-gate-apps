package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk/sdktest"
)

func makeRepoWithConfig(t *testing.T, cfgJSON string) string {
	t.Helper()
	repo := t.TempDir()
	dgDir := filepath.Join(repo, ".delivery-gate")
	if err := os.MkdirAll(dgDir, 0o755); err != nil {
		t.Fatalf("mkdir .delivery-gate: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dgDir, "config.json"), []byte(cfgJSON), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
	return repo
}

func TestEvaluateHookFailClosedOnInvalidInputs(t *testing.T) {
	if res := evaluateHook(nil, nil, ""); res["decision"] != "deny" {
		t.Fatalf("nil payload: got %#v, want deny", res)
	}
	for _, tc := range []any{
		"not-a-map",
		map[string]any{"name": ""},
		map[string]any{"name": "read_file", "args": "not-a-map"},
	} {
		res := evaluateHook(map[string]any{"toolCall": tc}, nil, "")
		if res["decision"] != "deny" {
			t.Fatalf("invalid toolCall %#v: got %#v, want deny", tc, res)
		}
	}
	badMCP := evaluateHook(map[string]any{
		"toolCall": map[string]any{
			"name": "call_mcp_tool",
			"args": map[string]any{"ToolName": "gate_merge", "Arguments": "{bad-json"},
		},
	}, nil, "")
	if badMCP["decision"] != "deny" {
		t.Fatalf("malformed call_mcp_tool: got %#v, want deny", badMCP)
	}
}

func TestSwarmAndSubagentWorkspaceInheritGate(t *testing.T) {
	gatedRepo := makeRepoWithConfig(t, `{"version": 3}`)
	ungatedRepo := makeRepoWithConfig(t, `{"version": 3, "pr_gate_required": false}`)
	allowRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		return map[string]any{"decision": "allow"}, nil
	}

	for _, ws := range []string{"share", "branch"} {
		res := evaluateHook(map[string]any{
			"conversationId": "c1",
			"cwd":            gatedRepo,
			"toolCall": map[string]any{
				"name": "swarm",
				"args": map[string]any{"action": "add", "name": "w1", "workspace": ws},
			},
		}, allowRunner, "/fake/dg")
		if res["decision"] != "deny" {
			t.Fatalf("gated swarm workspace=%q: got %#v, want deny", ws, res)
		}

		subRes := evaluateHook(map[string]any{
			"conversationId": "c1",
			"cwd":            gatedRepo,
			"toolCall": map[string]any{
				"name": "invoke_subagent",
				"args": map[string]any{"TypeName": "self", "Role": "W", "Prompt": "p", "Workspace": ws},
			},
		}, allowRunner, "/fake/dg")
		if subRes["decision"] != "deny" {
			t.Fatalf("gated invoke_subagent Workspace=%q: got %#v, want deny", ws, subRes)
		}

		okRes := evaluateHook(map[string]any{
			"conversationId": "c1",
			"cwd":            ungatedRepo,
			"toolCall": map[string]any{
				"name": "swarm",
				"args": map[string]any{"action": "add", "name": "w1", "workspace": ws},
			},
		}, allowRunner, "/fake/dg")
		if okRes["decision"] != "allow" {
			t.Fatalf("ungated swarm workspace=%q: got %#v, want allow", ws, okRes)
		}
	}
}

func TestLayerBPassesBothWorkerAndRootSessionIDsAndRewritesCommandLine(t *testing.T) {
	tmp := t.TempDir()
	brain := filepath.Join(tmp, "brain")
	coordID := "coord-root-1111"
	workerID := "worker-sub-2222"

	coordLog := filepath.Join(brain, coordID, ".system_generated", "logs", "transcript.jsonl")
	workerLog := filepath.Join(brain, workerID, ".system_generated", "logs", "transcript.jsonl")
	for _, p := range []string{coordLog, workerLog} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	if err := os.WriteFile(coordLog, []byte(`{"step_index":0,"source":"USER_EXPLICIT","content":"run swarm"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write coordLog: %v", err)
	}
	if err := os.WriteFile(workerLog, []byte(`{"step_index":0,"source":"SYSTEM","sender":"coord-root-1111","content":"do work"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write workerLog: %v", err)
	}

	repo := makeRepoWithConfig(t, `{"version": 3}`)
	var captured map[string]any
	fakeRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		captured = payload
		if subcmd == "check" {
			return map[string]any{
				"action":            "rewrite",
				"reason":            "inject slot identity",
				"rewritten_command": "slot-cli exec --slot s1 -- go test ./...",
			}, nil
		}
		return map[string]any{"decision": "allow"}, nil
	}

	res := evaluateHook(map[string]any{
		"conversationId": workerID,
		"transcriptPath": workerLog,
		"cwd":            repo,
		"toolCall": map[string]any{
			"name": "run_command",
			"args": map[string]any{"CommandLine": "go test ./..."},
		},
	}, fakeRunner, "/fake/delivery-gate")

	if captured == nil {
		t.Fatalf("expected Layer B runner to be invoked")
	}
	if captured["session_id"] != workerID {
		t.Fatalf("Layer B session_id = %v, want %q", captured["session_id"], workerID)
	}
	if captured["root_session_id"] != coordID {
		t.Fatalf("Layer B root_session_id = %v, want %q", captured["root_session_id"], coordID)
	}
	if captured["is_coordinator"] != false {
		t.Fatalf("Layer B is_coordinator = %v, want false", captured["is_coordinator"])
	}
	if res["decision"] != "allow" {
		t.Fatalf("rewrite decision = %v, want allow", res["decision"])
	}
	ow, ok := res["overwrite"].(map[string]any)
	if !ok {
		t.Fatalf("expected overwrite map in PreToolUse response, got %#v", res)
	}
	if ow["CommandLine"] != "slot-cli exec --slot s1 -- go test ./..." {
		t.Fatalf("overwrite.CommandLine = %v, want rewritten command", ow["CommandLine"])
	}

	var stopCaptured map[string]any
	stopRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		stopCaptured = payload
		return map[string]any{"decision": "allow"}, nil
	}
	stopRes := evaluateHook(map[string]any{
		"conversationId": workerID,
		"transcriptPath": workerLog,
		"cwd":            repo,
		"fullyIdle":      true,
	}, stopRunner, "/fake/delivery-gate")
	if stopRes["decision"] != "allow" {
		t.Fatalf("stop decision = %v, want allow", stopRes["decision"])
	}
	if stopCaptured["session_id"] != workerID || stopCaptured["root_session_id"] != coordID {
		t.Fatalf("stop payload IDs = (%v, %v), want (%q, %q)", stopCaptured["session_id"], stopCaptured["root_session_id"], workerID, coordID)
	}
}

func TestLayerBRewritesCallMCPToolArgumentsAndFailClosedBehavior(t *testing.T) {
	repo := makeRepoWithConfig(t, `{"version": 3}`)
	rewriteRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		return map[string]any{
			"decision":       "rewrite",
			"reason":         "bind session",
			"rewritten_args": map[string]any{"session": "s-root"},
		}, nil
	}

	res := evaluateHook(map[string]any{
		"conversationId": "s-root",
		"cwd":            repo,
		"toolCall": map[string]any{
			"name": "call_mcp_tool",
			"args": map[string]any{
				"ToolName":  "gate_merge",
				"Arguments": map[string]any{"pr": 58},
			},
		},
	}, rewriteRunner, "/fake/delivery-gate")

	if res["decision"] != "allow" {
		t.Fatalf("decision = %v, want allow", res["decision"])
	}
	raw, _ := json.Marshal(res)
	ow, _ := res["overwrite"].(map[string]any)
	inner, _ := ow["Arguments"].(map[string]any)
	if inner["session"] != "s-root" || inner["pr"] != 58 {
		t.Fatalf("unexpected call_mcp_tool overwrite: %s", string(raw))
	}

	errRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		return nil, errors.New("TAMPER_DETECTED: hash mismatch")
	}
	mutErr := evaluateHook(map[string]any{
		"conversationId": "s1",
		"cwd":            repo,
		"toolCall": map[string]any{
			"name": "write_file",
			"args": map[string]any{"TargetFile": filepath.Join(repo, "a.txt")},
		},
	}, errRunner, "/fake/delivery-gate")
	if mutErr["decision"] != "deny" || !strings.Contains(strVal(mutErr["reason"]), "delivery-gate app update") {
		t.Fatalf("mutating Layer B error = %#v, want deny with tamper recovery hint", mutErr)
	}

	roErr := evaluateHook(map[string]any{
		"conversationId": "s1",
		"cwd":            repo,
		"toolCall": map[string]any{
			"name": "read_file",
			"args": map[string]any{"TargetFile": filepath.Join(repo, "a.txt")},
		},
	}, errRunner, "/fake/delivery-gate")
	if roErr["decision"] != "allow" {
		t.Fatalf("read-only Layer B error = %#v, want allow", roErr)
	}

	stopErr := evaluateHook(map[string]any{
		"conversationId": "s1",
		"cwd":            repo,
		"fullyIdle":      true,
	}, errRunner, "/fake/delivery-gate")
	if stopErr["decision"] != "continue" {
		t.Fatalf("stop Layer B error = %#v, want continue", stopErr)
	}

	skipStop := evaluateHook(map[string]any{
		"conversationId": "s1",
		"cwd":            repo,
		"fullyIdle":      false,
	}, errRunner, "/fake/delivery-gate")
	if len(skipStop) != 0 {
		t.Fatalf("non-idle stop = %#v, want empty map", skipStop)
	}
}

func TestCallMCPToolNullStringArgumentsAndEmptySIDLineage(t *testing.T) {
	repo := makeRepoWithConfig(t, `{"version": 3}`)
	rewriteRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		return map[string]any{
			"action":         "rewrite",
			"rewritten_args": map[string]any{"session": "s1"},
		}, nil
	}
	res := evaluateHook(map[string]any{
		"conversationId": "s1",
		"cwd":            repo,
		"toolCall": map[string]any{
			"name": "call_mcp_tool",
			"args": map[string]any{"ToolName": "gate_merge", "Arguments": "null"},
		},
	}, rewriteRunner, "/fake/dg")
	if res["decision"] != "allow" {
		t.Fatalf("null-string Arguments rewrite decision = %#v, want allow", res)
	}
	ow, _ := res["overwrite"].(map[string]any)
	inner, _ := ow["Arguments"].(map[string]any)
	if inner["session"] != "s1" {
		t.Fatalf("overwrite.Arguments = %#v, want session=s1", inner)
	}

	tmp := t.TempDir()
	brain := filepath.Join(tmp, "brain")
	workerLog := filepath.Join(brain, "worker-1", ".system_generated", "logs", "transcript.jsonl")
	midLog := filepath.Join(brain, "mid-1", ".system_generated", "logs", "transcript.jsonl")
	for _, p := range []string{workerLog, midLog} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	if err := os.WriteFile(workerLog, []byte(`{"step_index":0,"source":"SYSTEM","sender":"mid-1","content":"step"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write workerLog: %v", err)
	}
	if err := os.WriteFile(midLog, []byte(`{"step_index":0,"source":"SYSTEM","content":"no sender"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write midLog: %v", err)
	}
	rootID, isCoord := resolveSessionLineage(workerLog, "", filepath.Join(tmp, "state"))
	if rootID != "mid-1" || isCoord {
		t.Fatalf("resolveSessionLineage(empty sid) = (%q, %v), want (\"mid-1\", false)", rootID, isCoord)
	}
}

func runGuardBridgeRaw(raw []byte, runner guardRunner, dgBin string) map[string]any {
	return runGuardStdin(raw, runner, dgBin)
}

func TestGuardBridgeGoldenManifestMappingAndBOM(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "app.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest struct {
		Guard struct {
			PayloadMapping struct {
				MCPWrapper struct {
					Tool string `json:"tool"`
				} `json:"mcp_wrapper"`
			} `json:"payload_mapping"`
			ResponseMapping map[string]map[string]string `json:"response_mapping"`
		} `json:"guard"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if got := manifest.Guard.ResponseMapping["check"]["ask"]; got != "force_ask" {
		t.Fatalf("manifest check.ask = %q, want force_ask", got)
	}
	if got := manifest.Guard.ResponseMapping["stop"]["deny"]; got != "continue" {
		t.Fatalf("manifest stop.deny = %q, want continue", got)
	}
	if got := manifest.Guard.PayloadMapping.MCPWrapper.Tool; got != "call_mcp_tool" {
		t.Fatalf("manifest mcp_wrapper.tool = %q, want call_mcp_tool", got)
	}

	repo := makeRepoWithConfig(t, `{"version": 3}`)
	askRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		return map[string]any{"decision": "ask", "reason": "confirm action"}, nil
	}
	bomPayload, err := json.Marshal(map[string]any{
		"conversationId": "s-bom",
		"cwd":            repo,
		"toolCall": map[string]any{
			"name": "run_command",
			"args": map[string]any{"CommandLine": "echo hi"},
		},
	})
	if err != nil {
		t.Fatalf("marshal bomPayload: %v", err)
	}
	bomInput := append([]byte{0xEF, 0xBB, 0xBF}, bomPayload...)
	askRes := runGuardBridgeRaw(bomInput, askRunner, "/fake/dg")
	if askRes["decision"] != "force_ask" {
		t.Fatalf("BOM check.ask decision = %#v, want force_ask", askRes)
	}

	badRes := runGuardBridgeRaw([]byte("{malformed"), askRunner, "/fake/dg")
	if badRes["decision"] != "deny" {
		t.Fatalf("malformed JSON decision = %#v, want deny", badRes)
	}

	errRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		return nil, errors.New("runner failed")
	}
	stopInput, _ := json.Marshal(map[string]any{
		"conversationId": "s-stop",
		"cwd":            repo,
		"fullyIdle":      true,
	})
	stopRes := runGuardBridgeRaw(stopInput, errRunner, "/fake/dg")
	if stopRes["decision"] != "continue" {
		t.Fatalf("stop error decision = %#v, want continue", stopRes)
	}
}

func TestGuardBridgeContract(t *testing.T) {
	sdktest.RunGuardBridgeContract(t, filepath.Join("..", "..", "app.json"), func(stdin []byte, runner sdktest.GuardRunner, dgBin string) map[string]any {
		return runGuardBridgeRaw(stdin, guardRunner(runner), dgBin)
	})
}

func TestLayerAGlobalGuardFastPathAndDelegation(t *testing.T) {
	cases := []struct {
		name         string
		cfgJSON      string
		createCfg    bool
		makeGitDir   bool
		toolName     string
		toolArgs     map[string]any
		runnerResp   map[string]any
		wantCalls    int
		wantDecision string
		wantReason   string
	}{
		{
			name:         "absent global config uses fast path",
			createCfg:    false,
			toolName:     "run_command",
			toolArgs:     map[string]any{"CommandLine": "echo hi"},
			wantCalls:    0,
			wantDecision: "allow",
		},
		{
			name:         "legacy global config without apps or presets uses fast path",
			createCfg:    true,
			cfgJSON:      `{"harnesses":["antigravity"]}`,
			toolName:     "run_command",
			toolArgs:     map[string]any{"CommandLine": "echo hi"},
			wantCalls:    0,
			wantDecision: "allow",
		},
		{
			name:         "empty global apps and presets uses fast path",
			createCfg:    true,
			cfgJSON:      `{"version":3,"apps":{},"presets":[]}`,
			toolName:     "run_command",
			toolArgs:     map[string]any{"CommandLine": "echo hi"},
			wantCalls:    0,
			wantDecision: "allow",
		},
		{
			name:         "global apps delegates and returns deny",
			createCfg:    true,
			cfgJSON:      `{"version":3,"apps":{"no-host-node":{}}}`,
			toolName:     "run_command",
			toolArgs:     map[string]any{"CommandLine": "node -v"},
			runnerResp:   map[string]any{"decision": "deny", "reason": "host node blocked"},
			wantCalls:    1,
			wantDecision: "deny",
			wantReason:   "host node blocked",
		},
		{
			name:         "global presets delegates and translates ask to force_ask",
			createCfg:    true,
			cfgJSON:      `{"version":3,"presets":[{"app":"official","name":"host-safety"}]}`,
			toolName:     "run_command",
			toolArgs:     map[string]any{"CommandLine": "echo ok"},
			runnerResp:   map[string]any{"decision": "ask", "reason": "confirm global rule"},
			wantCalls:    1,
			wantDecision: "force_ask",
			wantReason:   "confirm global rule",
		},
		{
			name:         "layer A force_ask preserves severity when global guard allows",
			createCfg:    true,
			cfgJSON:      `{"version":3,"apps":{"no-host-node":{}}}`,
			toolName:     "run_command",
			toolArgs:     map[string]any{"CommandLine": "delivery-gate app install demo"},
			runnerResp:   map[string]any{"decision": "allow"},
			wantCalls:    1,
			wantDecision: "force_ask",
			wantReason:   "confirm trust-mutating delivery-gate app install",
		},
		{
			name:         "layer A force_ask upgrades to deny when global guard denies",
			createCfg:    true,
			cfgJSON:      `{"version":3,"apps":{"no-host-node":{}}}`,
			toolName:     "run_command",
			toolArgs:     map[string]any{"CommandLine": "delivery-gate app install demo"},
			runnerResp:   map[string]any{"decision": "deny", "reason": "host node blocked"},
			wantCalls:    1,
			wantDecision: "deny",
			wantReason:   "host node blocked",
		},
		{
			name:         "layer A deny short-circuits before global delegation",
			createCfg:    true,
			cfgJSON:      `{"version":3,"apps":{"no-host-node":{}}}`,
			toolName:     "read_file",
			toolArgs:     map[string]any{"TargetFile": ".delivery-gate/.env"},
			runnerResp:   map[string]any{"decision": "allow"},
			wantCalls:    0,
			wantDecision: "deny",
			wantReason:   "secret (.delivery-gate/.env)",
		},
		{
			name:         "git repo without delivery-gate config sends empty project_root",
			createCfg:    true,
			makeGitDir:   true,
			cfgJSON:      `{"version":3,"apps":{"no-host-node":{}}}`,
			toolName:     "run_command",
			toolArgs:     map[string]any{"CommandLine": "node -v"},
			runnerResp:   map[string]any{"decision": "deny", "reason": "host node blocked"},
			wantCalls:    1,
			wantDecision: "deny",
			wantReason:   "host node blocked",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			homeDir := filepath.Join(t.TempDir(), "dg-home")
			stateDir := filepath.Join(homeDir, "state")
			if err := os.MkdirAll(homeDir, 0o755); err != nil {
				t.Fatalf("mkdir homeDir: %v", err)
			}
			if tc.createCfg {
				if err := os.WriteFile(filepath.Join(homeDir, "config.json"), []byte(tc.cfgJSON), 0o600); err != nil {
					t.Fatalf("write global config: %v", err)
				}
			}
			t.Setenv("DELIVERY_GATE_HOME", homeDir)
			t.Setenv("PR_GATE_STATE_DIR", stateDir)

			workDir := t.TempDir()
			if tc.makeGitDir {
				if err := os.MkdirAll(filepath.Join(workDir, ".git"), 0o755); err != nil {
					t.Fatalf("mkdir .git: %v", err)
				}
			}

			calls := 0
			var captured map[string]any
			runner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
				calls++
				captured = payload
				if subcmd != "check" {
					t.Fatalf("unexpected subcmd %q, want check", subcmd)
				}
				if tc.runnerResp != nil {
					return tc.runnerResp, nil
				}
				return map[string]any{"decision": "allow"}, nil
			}

			res := evaluateHook(map[string]any{
				"conversationId": "s-layer-a",
				"cwd":            workDir,
				"toolCall": map[string]any{
					"name": tc.toolName,
					"args": tc.toolArgs,
				},
			}, runner, "/fake/delivery-gate")

			if calls != tc.wantCalls {
				t.Fatalf("runner calls = %d, want %d (res=%#v)", calls, tc.wantCalls, res)
			}
			if res["decision"] != tc.wantDecision {
				t.Fatalf("decision = %#v, want %q (res=%#v)", res["decision"], tc.wantDecision, res)
			}
			if tc.wantReason != "" && !strings.Contains(strVal(res["reason"]), tc.wantReason) {
				t.Fatalf("reason = %q, want substring %q", strVal(res["reason"]), tc.wantReason)
			}
			if tc.wantCalls > 0 {
				if captured["project_root"] != "" {
					t.Fatalf("Layer A project_root = %#v, want empty string", captured["project_root"])
				}
				if captured["home_dir"] != homeDir {
					t.Fatalf("Layer A home_dir = %#v, want %q", captured["home_dir"], homeDir)
				}
			}
		})
	}
}

func TestLayerAGlobalGuardFailClosedDirtyWorld(t *testing.T) {
	dirtyCases := []struct {
		name  string
		setup func(t *testing.T, base string) string
	}{
		{
			name: "symlinked global config.json",
			setup: func(t *testing.T, base string) string {
				homeDir := filepath.Join(base, "home")
				if err := os.MkdirAll(homeDir, 0o755); err != nil {
					t.Fatalf("mkdir home: %v", err)
				}
				target := filepath.Join(base, "target.json")
				if err := os.WriteFile(target, []byte(`{"harnesses":["antigravity"]}`), 0o600); err != nil {
					t.Fatalf("write target: %v", err)
				}
				if err := os.Symlink(target, filepath.Join(homeDir, "config.json")); err != nil {
					t.Fatalf("symlink config.json: %v", err)
				}
				return homeDir
			},
		},
		{
			name: "symlinked DELIVERY_GATE_HOME directory",
			setup: func(t *testing.T, base string) string {
				realHome := filepath.Join(base, "real-home")
				if err := os.MkdirAll(realHome, 0o755); err != nil {
					t.Fatalf("mkdir real-home: %v", err)
				}
				linkHome := filepath.Join(base, "link-home")
				if err := os.Symlink(realHome, linkHome); err != nil {
					t.Fatalf("symlink home: %v", err)
				}
				return linkHome
			},
		},
		{
			name: "corrupt JSON global config.json",
			setup: func(t *testing.T, base string) string {
				homeDir := filepath.Join(base, "home")
				if err := os.MkdirAll(homeDir, 0o755); err != nil {
					t.Fatalf("mkdir home: %v", err)
				}
				if err := os.WriteFile(filepath.Join(homeDir, "config.json"), []byte(`{corrupt`), 0o600); err != nil {
					t.Fatalf("write corrupt config: %v", err)
				}
				return homeDir
			},
		},
		{
			name: "directory at global config.json path",
			setup: func(t *testing.T, base string) string {
				homeDir := filepath.Join(base, "home")
				if err := os.MkdirAll(filepath.Join(homeDir, "config.json"), 0o755); err != nil {
					t.Fatalf("mkdir config.json dir: %v", err)
				}
				return homeDir
			},
		},
		{
			name: "invalid apps type in global config.json",
			setup: func(t *testing.T, base string) string {
				homeDir := filepath.Join(base, "home")
				if err := os.MkdirAll(homeDir, 0o755); err != nil {
					t.Fatalf("mkdir home: %v", err)
				}
				if err := os.WriteFile(filepath.Join(homeDir, "config.json"), []byte(`{"version":3,"apps":"bad"}`), 0o600); err != nil {
					t.Fatalf("write invalid apps: %v", err)
				}
				return homeDir
			},
		},
		{
			name: "invalid presets type in global config.json",
			setup: func(t *testing.T, base string) string {
				homeDir := filepath.Join(base, "home")
				if err := os.MkdirAll(homeDir, 0o755); err != nil {
					t.Fatalf("mkdir home: %v", err)
				}
				if err := os.WriteFile(filepath.Join(homeDir, "config.json"), []byte(`{"version":3,"presets":"bad"}`), 0o600); err != nil {
					t.Fatalf("write invalid presets: %v", err)
				}
				return homeDir
			},
		},
	}

	tools := []struct {
		name string
		args map[string]any
	}{
		{name: "run_command", args: map[string]any{"CommandLine": "echo hi"}},
		{name: "read_file", args: map[string]any{"TargetFile": "notes.txt"}},
	}

	for _, dc := range dirtyCases {
		for _, tool := range tools {
			t.Run(dc.name+"/"+tool.name, func(t *testing.T) {
				base := t.TempDir()
				homeDir := dc.setup(t, base)
				t.Setenv("DELIVERY_GATE_HOME", homeDir)
				t.Setenv("PR_GATE_STATE_DIR", filepath.Join(base, "state"))
				t.Setenv("DELIVERY_GATE_BIN", "")
				t.Setenv("PATH", t.TempDir())

				workDir := t.TempDir()
				res := evaluateHook(map[string]any{
					"conversationId": "s-dirty",
					"cwd":            workDir,
					"toolCall": map[string]any{
						"name": tool.name,
						"args": tool.args,
					},
				}, nil, "")

				if res["decision"] != "deny" {
					t.Fatalf("%s (%s): decision = %#v, want deny", dc.name, tool.name, res)
				}
			})
		}
	}

	t.Run("valid global config with missing delivery-gate binary denies mutating tool", func(t *testing.T) {
		homeDir := filepath.Join(t.TempDir(), "home")
		if err := os.MkdirAll(homeDir, 0o755); err != nil {
			t.Fatalf("mkdir home: %v", err)
		}
		if err := os.WriteFile(filepath.Join(homeDir, "config.json"), []byte(`{"version":3,"apps":{"no-host-node":{}}}`), 0o600); err != nil {
			t.Fatalf("write global config: %v", err)
		}
		t.Setenv("DELIVERY_GATE_HOME", homeDir)
		t.Setenv("PR_GATE_STATE_DIR", filepath.Join(homeDir, "state"))
		t.Setenv("DELIVERY_GATE_BIN", "")
		t.Setenv("PATH", t.TempDir())

		res := evaluateHook(map[string]any{
			"conversationId": "s-missing-bin",
			"cwd":            t.TempDir(),
			"toolCall": map[string]any{
				"name": "run_command",
				"args": map[string]any{"CommandLine": "node -v"},
			},
		}, nil, "")
		if res["decision"] != "deny" || !strings.Contains(strVal(res["reason"]), "BLOCKED_INFRA") {
			t.Fatalf("missing binary with global config = %#v, want deny with BLOCKED_INFRA", res)
		}
	})
}

func TestTargetRootExternalExplicitPathReturnsEmpty(t *testing.T) {
	gatedRepo := makeRepoWithConfig(t, `{"version": 3}`)
	externalFile := filepath.Join(t.TempDir(), "brain", "plan.md")

	if got := targetRoot(map[string]any{"Path": externalFile}, gatedRepo); got != "" {
		t.Fatalf("targetRoot(Path=%q, cwd=%q) = %q, want empty string", externalFile, gatedRepo, got)
	}
	if got := targetRoot(map[string]any{"TargetFile": externalFile}, gatedRepo); got != "" {
		t.Fatalf("targetRoot(TargetFile=%q, cwd=%q) = %q, want empty string", externalFile, gatedRepo, got)
	}
	if got := targetRoot(map[string]any{"Path": "src/app.go"}, gatedRepo); got != gatedRepo {
		t.Fatalf("targetRoot(relative Path, cwd=%q) = %q, want %q", gatedRepo, got, gatedRepo)
	}
	inRepoFile := filepath.Join(gatedRepo, "src", "app.go")
	if got := targetRoot(map[string]any{"Path": inRepoFile}, gatedRepo); got != gatedRepo {
		t.Fatalf("targetRoot(in-repo Path=%q, cwd=%q) = %q, want %q", inRepoFile, gatedRepo, got, gatedRepo)
	}
	if got := targetRoot(map[string]any{"CommandLine": "git status"}, gatedRepo); got != gatedRepo {
		t.Fatalf("targetRoot(no explicit paths, cwd=%q) = %q, want %q", gatedRepo, got, gatedRepo)
	}
}

func TestHandlePreToolExternalExplicitPathSkipsLayerBAndPreservesInRepoDelegation(t *testing.T) {
	gatedRepo := makeRepoWithConfig(t, `{"version": 3}`)
	externalFile := filepath.Join(t.TempDir(), "brain", "plan.md")
	inRepoFile := filepath.Join(gatedRepo, "src", "app.go")

	cases := []struct {
		name            string
		toolName        string
		toolArgs        map[string]any
		wantCalls       int
		wantProjectRoot string
	}{
		{
			name:      "external write_file allows without invoking Layer B",
			toolName:  "write_file",
			toolArgs:  map[string]any{"Path": externalFile},
			wantCalls: 0,
		},
		{
			name:            "relative write_file inside gated repo invokes Layer B with repo project_root",
			toolName:        "write_file",
			toolArgs:        map[string]any{"Path": "src/app.go"},
			wantCalls:       1,
			wantProjectRoot: gatedRepo,
		},
		{
			name:            "absolute write_file inside gated repo invokes Layer B with repo project_root",
			toolName:        "write_file",
			toolArgs:        map[string]any{"Path": inRepoFile},
			wantCalls:       1,
			wantProjectRoot: gatedRepo,
		},
		{
			name:            "run_command without explicit paths falls back to cwd repo and invokes Layer B",
			toolName:        "run_command",
			toolArgs:        map[string]any{"CommandLine": "git status"},
			wantCalls:       1,
			wantProjectRoot: gatedRepo,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			homeDir := filepath.Join(t.TempDir(), "dg-home")
			if err := os.MkdirAll(homeDir, 0o755); err != nil {
				t.Fatalf("mkdir homeDir: %v", err)
			}
			t.Setenv("DELIVERY_GATE_HOME", homeDir)
			t.Setenv("PR_GATE_STATE_DIR", filepath.Join(homeDir, "state"))

			calls := 0
			var captured map[string]any
			runner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
				calls++
				captured = payload
				if subcmd != "check" {
					t.Fatalf("unexpected subcmd %q, want check", subcmd)
				}
				return map[string]any{"decision": "allow"}, nil
			}

			res := evaluateHook(map[string]any{
				"conversationId": "s-ext-path",
				"cwd":            gatedRepo,
				"toolCall": map[string]any{
					"name": tc.toolName,
					"args": tc.toolArgs,
				},
			}, runner, "/fake/delivery-gate")

			if res["decision"] != "allow" {
				t.Fatalf("decision = %#v, want allow (res=%#v)", res["decision"], res)
			}
			if calls != tc.wantCalls {
				t.Fatalf("Layer B calls = %d, want %d (captured=%#v)", calls, tc.wantCalls, captured)
			}
			if tc.wantCalls > 0 && captured["project_root"] != tc.wantProjectRoot {
				t.Fatalf("Layer B project_root = %#v, want %q", captured["project_root"], tc.wantProjectRoot)
			}
		})
	}
}


