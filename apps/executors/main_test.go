package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

func runFrames(t *testing.T, frames ...map[string]any) []map[string]any {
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
	a := newApp()
	if err := sdk.Serve(context.Background(), a, appMeta(), &in, &out, appServeOpts(a)...); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}
	var resps []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("unmarshal response %q: %v", line, err)
		}
		resps = append(resps, msg)
	}
	return resps
}

func TestStdioLifecycleAndReviewerEvaluate(t *testing.T) {
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "executors"}},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.health", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 3, "method": "reviewer.format_rollup_bypass_marker", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 4, "method": "reviewer.evaluate", "params": map[string]any{"pr": map[string]any{"body": "no block"}, "context": map[string]any{"docs_only": true}}},
		map[string]any{"api_version": 1, "id": 5, "method": "reviewer.evaluate", "params": map[string]any{"pr": map[string]any{"body": "<!-- EXECUTORS:START -->\n- dev\n<!-- EXECUTORS:END -->"}, "context": map[string]any{}}},
		map[string]any{"api_version": 1, "id": 6, "method": "shutdown", "params": map[string]any{}},
	)
	if len(resps) != 6 {
		t.Fatalf("expected 6 responses, got %d", len(resps))
	}
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("frame %d failed: %#v", i, r)
		}
	}
	initRes := resps[0]["result"].(map[string]any)
	if initRes["name"] != "executors" || initRes["version"] != "0.3.0" {
		t.Fatalf("unexpected init metadata: %#v", initRes)
	}
	provides, _ := initRes["provides"].([]any)
	if len(provides) != 2 || provides[0] != "hooks" || provides[1] != "reviewer" {
		t.Fatalf("expected provides=[hooks reviewer], got %#v", provides)
	}
	health := resps[1]["result"].(map[string]any)["executors"].(map[string]any)
	if health["registered"] != true || health["enabled"] != true {
		t.Fatalf("unexpected health: %#v", health)
	}
	markerRes := resps[2]["result"].(map[string]any)
	if val, exists := markerRes["marker"]; !exists || val != nil {
		t.Fatalf("expected marker=nil, got %#v", markerRes)
	}
	findingsRes := resps[3]["result"].(map[string]any)
	if findingsRes["status"] != "FINDINGS" || findingsRes["reason"] != "no EXECUTORS" {
		t.Fatalf("expected FINDINGS, got %#v", findingsRes)
	}
	cleanRes := resps[4]["result"].(map[string]any)
	if cleanRes["status"] != "CLEAN" || cleanRes["reason"] != "ok" {
		t.Fatalf("expected CLEAN, got %#v", cleanRes)
	}
}

func TestEvaluateMissingPRReturnsError(t *testing.T) {
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.evaluate", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	if ok, _ := resps[1]["ok"].(bool); ok {
		t.Fatalf("expected error on missing pr, got %#v", resps[1])
	}
}

func TestActionValidateEmptyAndUnknown(t *testing.T) {
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 2, "method": "action.describe", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 3, "method": "action.run", "params": map[string]any{"action": "unknown", "event": map[string]any{}}},
		map[string]any{
			"api_version": 1, "id": 4, "method": "action.run",
			"params": map[string]any{
				"action": "validate",
				"event": map[string]any{
					"pr":      map[string]any{"body": "<!-- EXECUTORS:START -->  \n<!-- EXECUTORS:END -->"},
					"options": map[string]any{"docs_only": true},
				},
			},
		},
		map[string]any{
			"api_version": 1, "id": 5, "method": "action.run",
			"params": map[string]any{
				"action": "validate",
				"event": map[string]any{
					"pr": map[string]any{"body": "<!-- EXECUTORS:START -->\n- agent\n<!-- EXECUTORS:END -->"},
				},
			},
		},
		map[string]any{"api_version": 1, "id": 6, "method": "shutdown", "params": map[string]any{}},
	)
	desc := resps[1]["result"].(map[string]any)["actions"].(map[string]any)["validate"].(map[string]any)
	if desc["read_only"] != true || desc["mutating"] != false {
		t.Fatalf("unexpected validate metadata: %#v", desc)
	}
	if ok, _ := resps[2]["ok"].(bool); ok {
		t.Fatalf("expected error on unknown action, got %#v", resps[2])
	}
	if resps[2]["error"].(map[string]any)["code"] != "UNKNOWN_ACTION" {
		t.Fatalf("expected UNKNOWN_ACTION, got %#v", resps[2]["error"])
	}
	empty := resps[3]["result"].(map[string]any)
	verdict := empty["verdict"].(map[string]any)
	if empty["decision"] != "tighten" || verdict["status"] != "FIX_CONTRACT" || int(verdict["exit_code"].(float64)) != 3 {
		t.Fatalf("expected FIX_CONTRACT tighten, got %#v", empty)
	}
	valid := resps[4]["result"].(map[string]any)
	if valid["decision"] != "continue" || valid["reason"] != "ok" || valid["verdict"] != nil {
		t.Fatalf("expected continue, got %#v", valid)
	}
}

func TestActionValidateFailsClosedWhenPRMissing(t *testing.T) {
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 2, "method": "action.run", "params": map[string]any{"action": "validate", "event": map[string]any{}}},
		map[string]any{"api_version": 1, "id": 3, "method": "action.run", "params": map[string]any{"action": "validate", "event": map[string]any{"pr": nil}}},
		map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	)
	for _, idx := range []int{1, 2} {
		res := resps[idx]["result"].(map[string]any)
		verdict := res["verdict"].(map[string]any)
		if res["decision"] != "tighten" || verdict["status"] != "FIX_CONTRACT" || int(verdict["exit_code"].(float64)) != 3 {
			t.Fatalf("frame %d expected FIX_CONTRACT tighten, got %#v", idx, res)
		}
	}
}

func TestRejectsCommentOnlyAndAcceptsAgentLine(t *testing.T) {
	commentBodies := []string{
		"<!-- EXECUTORS:START -->\n<!-- comment -->\n<!-- EXECUTORS:END -->",
		"<!-- EXECUTORS:START -->\n# comment\n   \n<!-- EXECUTORS:END -->",
	}
	for _, body := range commentBodies {
		resps := runFrames(t,
			map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
			map[string]any{"api_version": 1, "id": 2, "method": "reviewer.evaluate", "params": map[string]any{"pr": map[string]any{"body": body}, "context": map[string]any{}}},
			map[string]any{"api_version": 1, "id": 3, "method": "action.run", "params": map[string]any{"action": "validate", "event": map[string]any{"pr": map[string]any{"body": body}}}},
			map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
		)
		if resps[1]["result"].(map[string]any)["status"] != "FINDINGS" {
			t.Fatalf("expected FINDINGS for %q, got %#v", body, resps[1]["result"])
		}
		hookRes := resps[2]["result"].(map[string]any)
		if hookRes["decision"] != "tighten" || hookRes["verdict"].(map[string]any)["status"] != "FIX_CONTRACT" {
			t.Fatalf("expected FIX_CONTRACT for %q, got %#v", body, hookRes)
		}
	}

	okBody := "<!-- EXECUTORS:START -->\n<!-- hint -->\n- dev\n<!-- EXECUTORS:END -->"
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.evaluate", "params": map[string]any{"pr": map[string]any{"body": okBody}, "context": map[string]any{}}},
		map[string]any{"api_version": 1, "id": 3, "method": "action.run", "params": map[string]any{"action": "validate", "event": map[string]any{"pr": map[string]any{"body": okBody}}}},
		map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	)
	if resps[1]["result"].(map[string]any)["status"] != "CLEAN" {
		t.Fatalf("expected CLEAN, got %#v", resps[1]["result"])
	}
	if resps[2]["result"].(map[string]any)["decision"] != "continue" {
		t.Fatalf("expected continue, got %#v", resps[2]["result"])
	}
}

func TestManifestMigrationGateKeys(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	gateKeys := mf["migration"].(map[string]any)["gate_keys"].([]any)
	if len(gateKeys) != 1 || gateKeys[0] != "executors" {
		t.Fatalf("unexpected migration.gate_keys: %#v", gateKeys)
	}
}

func TestSDKAppContract(t *testing.T) {
	a := newApp()
	sdktest.RunContract(t, a, appMeta(), "app.json", appServeOpts(a)...)
}
