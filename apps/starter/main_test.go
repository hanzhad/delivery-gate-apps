package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk/sdktest"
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
	if err := newApp().ServeStdio(&in, &out); err != nil {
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

func TestStdioLifecycleAndEcho(t *testing.T) {
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "starter"}},
		map[string]any{"api_version": 1, "id": 2, "method": "action.describe", "params": map[string]any{}},
		map[string]any{
			"api_version": 1, "id": 3, "method": "action.run",
			"params": map[string]any{
				"action":    "echo",
				"event":     map[string]any{"stage": "gate_evaluate", "when": "before", "repo": "acme/demo"},
				"diff_text": nil,
			},
		},
		map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	)
	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, got %d", len(resps))
	}
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("frame %d failed: %#v", i, r)
		}
	}
	initRes := resps[0]["result"].(map[string]any)
	if initRes["name"] != "starter" || initRes["version"] != "0.3.0" {
		t.Fatalf("unexpected init metadata: %#v", initRes)
	}
	provides, _ := initRes["provides"].([]any)
	if len(provides) != 1 || provides[0] != "hooks" {
		t.Fatalf("expected provides=[hooks], got %#v", provides)
	}
	actions := resps[1]["result"].(map[string]any)["actions"].(map[string]any)
	if _, ok := actions["echo"]; !ok {
		t.Fatalf("missing echo action: %#v", actions)
	}
	if _, ok := actions["check"]; !ok {
		t.Fatalf("missing check action: %#v", actions)
	}
	echoRes := resps[2]["result"].(map[string]any)
	if echoRes["decision"] != "continue" || echoRes["verdict"] != nil {
		t.Fatalf("unexpected echo response: %#v", echoRes)
	}
	echoObj := echoRes["echo"].(map[string]any)
	if echoObj["repo"] != "acme/demo" || echoObj["stage"] != "gate_evaluate" || echoObj["when"] != "before" {
		t.Fatalf("unexpected echo payload: %#v", echoObj)
	}
}

func TestCheckDetectsForbiddenSubstringAndTightens(t *testing.T) {
	diff := "--- a/app.py\n+++ b/app.py\n@@ -1 +1,2 @@\n+x = 'DO_NOT_COMMIT'\n"
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		map[string]any{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action": "check",
				"event": map[string]any{
					"stage": "gate_evaluate",
					"when":  "before",
					"options": map[string]any{
						"forbidden_substrings": []any{"DO_NOT_COMMIT"},
						"require_clean":        true,
					},
				},
				"diff_text": diff,
			},
		},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	res := resps[1]["result"].(map[string]any)
	verdict := res["verdict"].(map[string]any)
	if res["decision"] != "tighten" || verdict["status"] != "FIX_FINDINGS" || int(verdict["exit_code"].(float64)) != 3 {
		t.Fatalf("expected FIX_FINDINGS tighten, got %#v", res)
	}
}

func TestMergesDefaultEventAndParamsOptions(t *testing.T) {
	resps := runFrames(t,
		map[string]any{
			"api_version": 1, "id": 1, "method": "initialize",
			"params": map[string]any{
				"config": map[string]any{
					"options": map[string]any{
						"forbidden_substrings": []any{"SECRET_A"},
						"require_clean":        true,
					},
				},
			},
		},
		map[string]any{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action":  "echo",
				"event":   map[string]any{"stage": "gate_evaluate", "when": "before", "options": map[string]any{"extra": "ev"}},
				"options": map[string]any{"require_clean": false},
			},
		},
		map[string]any{
			"api_version": 1, "id": 3, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"event":     map[string]any{"options": map[string]any{"forbidden_substrings": []any{"SECRET_B"}}},
				"options":   map[string]any{"forbidden_substrings": []any{"SECRET_C"}},
				"diff_text": "+x = 'SECRET_C'\n",
			},
		},
		map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	)
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("frame %d failed: %#v", i, r)
		}
	}
	wantOpts := map[string]any{
		"forbidden_substrings": []any{"SECRET_A"},
		"extra":                "ev",
		"require_clean":        false,
	}
	gotOpts := resps[1]["result"].(map[string]any)["echo"].(map[string]any)["options"]
	if !reflect.DeepEqual(gotOpts, wantOpts) {
		t.Fatalf("merged options mismatch:\ngot:  %#v\nwant: %#v", gotOpts, wantOpts)
	}
	checkRes := resps[2]["result"].(map[string]any)
	if checkRes["decision"] != "tighten" || checkRes["verdict"].(map[string]any)["status"] != "FIX_FINDINGS" {
		t.Fatalf("expected tighten FIX_FINDINGS, got %#v", checkRes)
	}
}

func TestCheckFallsBackToPRChangedFilesAndAdvisoryMode(t *testing.T) {
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		map[string]any{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"diff_text": nil,
				"event": map[string]any{
					"pr": map[string]any{
						"changed_files": []any{
							map[string]any{"path": "src/app.py", "patch": "@@ -1 +1,2 @@\n+x = 'DO_NOT_COMMIT'\n"},
						},
					},
					"options": map[string]any{"forbidden_substrings": []any{"DO_NOT_COMMIT"}, "require_clean": true},
				},
			},
		},
		map[string]any{
			"api_version": 1, "id": 3, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"diff_text": "+x = 'WARN_TOKEN'\n",
				"options":   map[string]any{"forbidden_substrings": []any{"WARN_TOKEN"}, "require_clean": false},
			},
		},
		map[string]any{
			"api_version": 1, "id": 4, "method": "action.run",
			"params": map[string]any{"action": "bogus", "event": map[string]any{}},
		},
		map[string]any{"api_version": 1, "id": 5, "method": "shutdown", "params": map[string]any{}},
	)
	tight := resps[1]["result"].(map[string]any)
	if tight["decision"] != "tighten" || tight["verdict"].(map[string]any)["status"] != "FIX_FINDINGS" {
		t.Fatalf("expected tighten from changed_files patch, got %#v", tight)
	}
	advisory := resps[2]["result"].(map[string]any)
	if advisory["decision"] != "continue" || advisory["verdict"] != nil {
		t.Fatalf("expected advisory continue, got %#v", advisory)
	}
	findings, _ := advisory["findings"].([]any)
	if len(findings) != 1 {
		t.Fatalf("expected 1 advisory finding, got %#v", advisory["findings"])
	}
	if ok, _ := resps[3]["ok"].(bool); ok {
		t.Fatalf("expected error on unknown action, got %#v", resps[3])
	}
	if resps[3]["error"].(map[string]any)["code"] != "UNKNOWN_ACTION" {
		t.Fatalf("expected UNKNOWN_ACTION, got %#v", resps[3]["error"])
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newApp()
	})
}
