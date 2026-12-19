package main

import (
	"bytes"
	"encoding/json"
	"os"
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

func TestInitializeAndActionDescribe(t *testing.T) {
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "downstream-remind"}},
		map[string]any{"api_version": 1, "id": 2, "method": "action.describe", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, got %d", len(resps))
	}
	initRes := resps[0]["result"].(map[string]any)
	if initRes["name"] != "downstream-remind" {
		t.Fatalf("expected name downstream-remind, got %#v", initRes["name"])
	}
	provides, _ := initRes["provides"].([]any)
	if len(provides) != 1 || provides[0] != "hooks" {
		t.Fatalf("expected provides=[hooks], got %#v", provides)
	}
	descActions := resps[1]["result"].(map[string]any)["actions"].(map[string]any)
	remindMeta := descActions["remind"].(map[string]any)
	if remindMeta["read_only"] != true || remindMeta["mutating"] != false {
		t.Fatalf("unexpected remind metadata: %#v", remindMeta)
	}
}

func TestActionRunMatchesFilesAndDiffText(t *testing.T) {
	// 1. Match from event.changed_files (strings and objects).
	resps := runFrames(t,
		map[string]any{
			"api_version": 1, "id": 1, "method": "initialize",
			"params": map[string]any{
				"app": "downstream-remind",
				"config": map[string]any{
					"options": map[string]any{
						"when_any_files_match": []any{"api/**", "*.schema.json"},
						"message":              "Update dependent consumers.",
					},
				},
			},
		},
		map[string]any{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action": "remind",
				"event": map[string]any{
					"changed_files": []any{
						"README.md",
						"api/v1/spec.json",
						map[string]any{"path": "schemas/v1.schema.json"},
					},
				},
			},
		},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	res := resps[1]["result"].(map[string]any)
	if res["decision"] != "continue" || res["reason"] != "reminder" || res["verdict"] != nil {
		t.Fatalf("expected advisory continue reminder, got %#v", res)
	}
	if res["reminder"] != "Update dependent consumers." {
		t.Fatalf("unexpected reminder: %#v", res["reminder"])
	}
	matched, _ := res["matched_files"].([]any)
	if len(matched) != 2 || matched[0] != "api/v1/spec.json" || matched[1] != "schemas/v1.schema.json" {
		t.Fatalf("unexpected matched_files: %#v", matched)
	}

	// 2. Match from unified diff_text.
	diff := "--- a/internal/proto.go\n+++ b/internal/proto.go\n@@ -1 +1 @@\n+const V = 2\n"
	diffResps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "downstream-remind"}},
		map[string]any{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action":    "remind",
				"diff_text": diff,
				"options": map[string]any{
					"when_any_files_match": []any{"internal/**"},
					"message":              "Sync protocol dependents.",
				},
			},
		},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	dRes := diffResps[1]["result"].(map[string]any)
	if dRes["decision"] != "continue" || dRes["reason"] != "reminder" || dRes["reminder"] != "Sync protocol dependents." {
		t.Fatalf("expected diff_text reminder, got %#v", dRes)
	}
}

func TestActionRunNoMatchSkippedAndUnknownAction(t *testing.T) {
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "downstream-remind"}},
		map[string]any{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action": "remind",
				"event":  map[string]any{"changed_files": []any{"docs/notes.md"}},
				"options": map[string]any{
					"when_any_files_match": []any{"api/**"},
					"message":              "Check dependents.",
				},
			},
		},
		map[string]any{
			"api_version": 1, "id": 3, "method": "action.run",
			"params": map[string]any{"action": "remind", "event": map[string]any{"changed_files": []any{"api/x.go"}}},
		},
		map[string]any{
			"api_version": 1, "id": 4, "method": "action.run",
			"params": map[string]any{"action": "bogus"},
		},
		map[string]any{"api_version": 1, "id": 5, "method": "shutdown", "params": map[string]any{}},
	)
	noMatch := resps[1]["result"].(map[string]any)
	if noMatch["decision"] != "continue" || noMatch["reason"] != "no_match" || noMatch["reminder"] != "" {
		t.Fatalf("expected no_match continue, got %#v", noMatch)
	}
	skipped := resps[2]["result"].(map[string]any)
	if skipped["decision"] != "continue" || skipped["reason"] != "skipped" {
		t.Fatalf("expected skipped continue, got %#v", skipped)
	}
	if ok, _ := resps[3]["ok"].(bool); ok {
		t.Fatalf("expected error on unknown action, got %#v", resps[3])
	}
	errObj := resps[3]["error"].(map[string]any)
	if errObj["code"] != "UNKNOWN_ACTION" {
		t.Fatalf("expected UNKNOWN_ACTION, got %#v", errObj)
	}
}

func TestManifestSchema(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	if mf["name"] != "downstream-remind" || mf["kind"] != "hooks" || int(mf["api_version"].(float64)) != 1 {
		t.Fatalf("unexpected manifest header: %#v", mf)
	}
	props := mf["agent"].(map[string]any)["options_schema"].(map[string]any)["properties"].(map[string]any)
	if _, ok := props["when_any_files_match"]; !ok {
		t.Fatal("missing when_any_files_match in options_schema")
	}
	if _, ok := props["message"]; !ok {
		t.Fatal("missing message in options_schema")
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newApp()
	})
}
