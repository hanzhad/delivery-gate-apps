package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGuardEvalV2ShortToolsCacheAndIssueCreate(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	openJSON, _ := json.Marshal(map[string]any{"number": 42, "state": "open", "title": "Open task", "body": ""})
	closedJSON, _ := json.Marshal(map[string]any{"number": 43, "state": "closed", "title": "Closed task", "body": ""})
	calls := 0
	runner := func(cmd []string, _ string) (execResult, error) {
		calls++
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "repos/acme/demo/issues/42") {
			return execResult{ExitCode: 0, Stdout: string(openJSON)}, nil
		}
		if strings.Contains(joined, "repos/acme/demo/issues/43") {
			return execResult{ExitCode: 0, Stdout: string(closedJSON)}, nil
		}
		return execResult{ExitCode: 1, Stderr: "gh: Not Found (HTTP 404)"}, nil
	}
	app := initTestApp(t, runner, "acme/demo", []string{"acme/demo"})

	// gh issue create allowed via exec v2 tool and sh -c wrapper.
	for _, tc := range []map[string]any{
		{"tool_name": "exec", "args": map[string]any{"command": "gh issue create --title test"}},
		{"tool_name": "slot_exec", "args": map[string]any{"command": `sh -c "gh -R acme/demo issue create --title test"`}},
	} {
		res, err := app.guardEval(tc)
		if err != nil {
			t.Fatalf("guardEval(create): %v", err)
		}
		if d := res.(map[string]any)["decision"].(map[string]any); d["action"] != "allow" {
			t.Errorf("gh issue create (%v) = %v, want allow", tc["tool_name"], d)
		}
	}

	// Non-mutating read tool allowed.
	resRead, _ := app.guardEval(map[string]any{"tool_name": "read", "args": map[string]any{"path": "main.go"}})
	if d := resRead.(map[string]any)["decision"].(map[string]any); d["action"] != "allow" {
		t.Errorf("read tool = %v, want allow", d)
	}

	// MCP v2 short tool "edit" without issue ref is denied.
	resNoRef, _ := app.guardEval(map[string]any{
		"tool_name": "edit",
		"args":      map[string]any{"path": "main.go"},
		"context":   map[string]any{"state_dir": stateDir, "workspace_id": "ws-1", "branch": "feat/no-ref"},
	})
	if d := resNoRef.(map[string]any)["decision"].(map[string]any); d["action"] != "deny" {
		t.Errorf("v2 edit without ref = %v, want deny", d)
	}

	// MCP v2 short tool "write" with open issue verifies via gh once, then "put" and "call_mcp_tool(mcp_ado_edit)" hit cache.
	ctxMap := map[string]any{"state_dir": stateDir, "workspace_id": "ws-1", "branch": "feat/issue-42-go"}
	resWrite, _ := app.guardEval(map[string]any{
		"tool_name": "write", "args": map[string]any{"path": "main.go"}, "context": ctxMap,
	})
	if d := resWrite.(map[string]any)["decision"].(map[string]any); d["action"] != "allow" {
		t.Fatalf("v2 write with open issue = %v, want allow", d)
	}
	resPut, _ := app.guardEval(map[string]any{
		"tool_name": "put", "args": map[string]any{"path": "main.go"}, "context": ctxMap,
	})
	if d := resPut.(map[string]any)["decision"].(map[string]any); d["action"] != "allow" || calls != 1 {
		t.Errorf("v2 put cached = (%v, calls=%d), want allow with calls=1", d, calls)
	}
	resWrapped, _ := app.guardEval(map[string]any{
		"tool_name": "call_mcp_tool",
		"args":      map[string]any{"ToolName": "mcp_ado_edit", "Arguments": map[string]any{"path": "main.go"}},
		"context":   ctxMap,
	})
	if d := resWrapped.(map[string]any)["decision"].(map[string]any); d["action"] != "allow" || calls != 1 {
		t.Errorf("wrapped mcp_ado_edit cached = (%v, calls=%d), want allow with calls=1", d, calls)
	}

	// Closed issue denied.
	resClosed, _ := app.guardEval(map[string]any{
		"tool_name": "slot_edit", "args": map[string]any{"path": "main.go"},
		"context": map[string]any{"state_dir": stateDir, "workspace_id": "ws-2", "branch": "feat/issue-43"},
	})
	if d := resClosed.(map[string]any)["decision"].(map[string]any); d["action"] != "deny" {
		t.Errorf("closed issue = %v, want deny", d)
	}

	// Context tickets short-circuit: open allows, closed denies.
	resOpenCtx, _ := app.guardEval(map[string]any{
		"tool_name": "edit", "args": map[string]any{"path": "a.go"},
		"context": map[string]any{"tickets": []any{map[string]any{"key": "acme/demo#42", "state": "open"}}},
	})
	if d := resOpenCtx.(map[string]any)["decision"].(map[string]any); d["action"] != "allow" {
		t.Errorf("open ticket in context = %v, want allow", d)
	}
	resClosedCtx, _ := app.guardEval(map[string]any{
		"tool_name": "edit", "args": map[string]any{"path": "a.go"},
		"context": map[string]any{"tickets": []any{map[string]any{"key": "acme/demo#43", "state": "closed"}}},
	})
	if d := resClosedCtx.(map[string]any)["decision"].(map[string]any); d["action"] != "deny" {
		t.Errorf("closed ticket in context = %v, want deny", d)
	}

	// Disabled tracker role allows edit.
	resDis, _ := app.guardEval(map[string]any{
		"tool_name": "edit", "args": map[string]any{"path": "main.go"},
		"context": map[string]any{"active_roles": map[string]any{"tracker": map[string]any{"enabled": false}}},
	})
	if d := resDis.(map[string]any)["decision"].(map[string]any); d["action"] != "allow" {
		t.Errorf("disabled tracker = %v, want allow", d)
	}
}

func TestAppJSONIncludesMCPV2TriggerTools(t *testing.T) {
	b, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(b, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	guard, _ := mf["guard"].(map[string]any)
	rawTools, _ := guard["trigger_tools"].([]any)
	tools := make([]string, 0, len(rawTools))
	for _, it := range rawTools {
		if s, ok := it.(string); ok {
			tools = append(tools, s)
		}
	}
	for _, want := range []string{"write", "edit", "put", "exec", "slot_write", "slot_edit", "slot_put"} {
		if !slices.Contains(tools, want) {
			t.Errorf("app.json guard.trigger_tools missing %q: %v", want, tools)
		}
	}
}
