package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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
	cleaned := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	if len(cleaned) == 0 {
		return denyRes("empty stdin")
	}
	var payload map[string]any
	if err := json.Unmarshal(cleaned, &payload); err != nil {
		return denyRes(fmt.Sprintf("guard failed closed: %v", err))
	}
	return evaluateHook(payload, runner, dgBin)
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
