package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/linear/linearcore"
	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

func sendFrames(t *testing.T, client *linearcore.Client, frames []map[string]any) []map[string]any {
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
	app := newApp(client)
	if err := sdk.Serve(context.Background(), app, app.meta, &in, &out); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}
	var resps []map[string]any
	for _, line := range strings.Split(out.String(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("unmarshal response %q: %v", line, err)
		}
		resps = append(resps, m)
	}
	return resps
}

func decAction(res map[string]any) string {
	dec, _ := res["decision"].(map[string]any)
	act, _ := dec["action"].(string)
	return act
}

func TestInitializeExtractValidateAndPlanOverStdio(t *testing.T) {
	callCount := 0
	client := &linearcore.Client{
		Transport: func(query string, vars map[string]any) (map[string]any, error) {
			callCount++
			if strings.Contains(query, "issue(id:") {
				if vars["id"] == "ENG-12" {
					return map[string]any{"data": map[string]any{"issue": map[string]any{
						"id": "u1", "identifier": "ENG-12", "title": "Open", "description": "Desc",
						"state": map[string]any{"name": "In Progress", "type": "started"},
					}}}, nil
				}
				return map[string]any{"data": map[string]any{"issue": map[string]any{
					"id": "u2", "identifier": "ENG-99", "title": "Closed",
					"state": map[string]any{"name": "Done", "type": "completed"},
				}}}, nil
			}
			if strings.Contains(query, "issues(filter:") {
				return map[string]any{"data": map[string]any{"issues": map[string]any{"nodes": []any{}}}}, nil
			}
			if strings.Contains(query, "teams{nodes") {
				return map[string]any{"data": map[string]any{"teams": map[string]any{"nodes": []any{map[string]any{"id": "t-eng", "key": "ENG"}}}}}, nil
			}
			if strings.Contains(query, "issueCreate") {
				inp := linearcore.AsMap(vars["i"])
				if strings.Contains(linearcore.StrVal(inp["title"]), "Plan") {
					return map[string]any{"data": map[string]any{"issueCreate": map[string]any{"issue": map[string]any{"id": "p-1", "identifier": "ENG-10"}}}}, nil
				}
				return map[string]any{"data": map[string]any{"issueCreate": map[string]any{"issue": map[string]any{"id": "c-" + linearcore.StrVal(callCount), "identifier": "ENG-" + linearcore.StrVal(callCount)}}}}, nil
			}
			return map[string]any{"data": map[string]any{}}, nil
		},
	}

	resps := sendFrames(t, client, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{
			"app": "linear", "config": map[string]any{"options": map[string]any{"teams": []any{"ENG"}, "default_team": "ENG"}},
		}},
		{"api_version": 1, "id": 2, "method": "tracker.extract_refs", "params": map[string]any{"text": "Refs ENG-12 and OPS-5"}},
		{"api_version": 1, "id": 3, "method": "tracker.validate_open", "params": map[string]any{"ref": map[string]any{"tracker_kind": "linear", "key": "ENG-12", "raw": "ENG-12"}}},
		{"api_version": 1, "id": 4, "method": "tracker.validate_open", "params": map[string]any{"ref": map[string]any{"tracker_kind": "linear", "key": "ENG-99", "raw": "ENG-99"}}},
		{"api_version": 1, "id": 5, "method": "tracker.ensure_plan_tickets", "params": map[string]any{
			"staging_branch": "feat/v2",
			"plan": []any{
				map[string]any{"task_id": "t1", "title": "First", "depends_on": []any{}},
				map[string]any{"task_id": "t2", "title": "Second", "depends_on": []any{"t1"}},
				map[string]any{"task_id": "t3", "title": "Third", "depends_on": []any{}},
				map[string]any{"task_id": "t4", "title": "Fourth", "depends_on": []any{}},
			},
		}},
		{"api_version": 1, "id": 6, "method": "shutdown", "params": map[string]any{}},
	})

	if len(resps) != 6 {
		t.Fatalf("expected 6 responses, got %d", len(resps))
	}
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("frame %d failed: %#v", i, r)
		}
	}
	initRes := linearcore.AsMap(resps[0]["result"])
	if initRes["version"] != "0.3.0" || initRes["name"] != "linear" {
		t.Errorf("unexpected init meta: %#v", initRes)
	}
	provides, _ := initRes["provides"].([]any)
	if len(provides) != 2 || provides[0] != "guard" || provides[1] != "tracker" {
		t.Errorf("unexpected provides: %#v", provides)
	}
	caps, _ := initRes["capabilities"].([]any)
	if len(caps) != 1 || caps[0] != "plan_sync" {
		t.Errorf("unexpected capabilities: %#v", caps)
	}

	refs, _ := linearcore.AsMap(resps[1]["result"])["refs"].([]any)
	if len(refs) != 1 || linearcore.AsMap(refs[0])["key"] != "ENG-12" {
		t.Errorf("unexpected refs: %#v", refs)
	}
	if valid, _ := linearcore.AsMap(resps[2]["result"])["valid"].(bool); !valid {
		t.Errorf("expected ENG-12 valid: %#v", resps[2])
	}
	if valid, _ := linearcore.AsMap(resps[3]["result"])["valid"].(bool); valid {
		t.Errorf("expected ENG-99 invalid: %#v", resps[3])
	}
	planRes := linearcore.AsMap(resps[4]["result"])
	if planRes["mode"] != "sub_issues" || planRes["parent_id"] != "ENG-10" || len(linearcore.AsMap(planRes["slice_tickets"])) != 4 {
		t.Errorf("unexpected plan result: %#v", planRes)
	}
}

func TestHealthValidateAndGetTicketsParity(t *testing.T) {
	var failHTTP bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failHTTP {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"viewer":{"id":"v1"},"organization":{"id":"org1"},"teams":{"nodes":[{"id":"t1","key":"ENG"}]}}}`))
	}))
	defer srv.Close()

	t.Setenv("LINEAR_API_KEY", "")
	cHTTP := &linearcore.Client{Endpoint: srv.URL}
	resps := sendFrames(t, cHTTP, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{
			"app": "linear", "config": map[string]any{"options": map[string]any{"teams": []any{"ENG"}}},
			"env": map[string]any{"LINEAR_API_KEY": "lin_test"},
		}},
		{"api_version": 1, "id": 2, "method": "tracker.health", "params": map[string]any{}},
		{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	})
	h := linearcore.AsMap(resps[1]["result"])
	if ok, _ := h["ok"].(bool); !ok || h["status"] != "OK" || h["viewer_id"] != "v1" || h["organization_id"] != "org1" {
		t.Fatalf("unexpected health OK: %#v", h)
	}

	failHTTP = true
	respsFail := sendFrames(t, cHTTP, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{
			"app": "linear", "env": map[string]any{"LINEAR_API_KEY": "lin_test"},
		}},
		{"api_version": 1, "id": 2, "method": "tracker.health", "params": map[string]any{}},
		{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	})
	hf := linearcore.AsMap(respsFail[1]["result"])
	if ok, _ := hf["ok"].(bool); ok || hf["status"] != "BLOCKED_INFRA" {
		t.Fatalf("expected BLOCKED_INFRA health, got %#v", hf)
	}

	// get_tickets: open with parent, closed, missing, and infra error.
	cMock := &linearcore.Client{
		Transport: func(_ string, vars map[string]any) (map[string]any, error) {
			switch vars["id"] {
			case "ENG-42":
				return map[string]any{"data": map[string]any{"issue": map[string]any{
					"id": "u42", "identifier": "ENG-42", "title": "Add guard", "description": "Body",
					"state": map[string]any{"name": "In Progress", "type": "started"},
					"parent": map[string]any{
						"identifier": "ENG-10", "title": "Epic", "description": "Epic body",
						"state": map[string]any{"name": "Backlog", "type": "backlog"},
					},
				}}}, nil
			case "ENG-44":
				return map[string]any{"data": map[string]any{"issue": map[string]any{
					"id": "u44", "identifier": "ENG-44", "title": "Done", "description": "",
					"state": map[string]any{"name": "Done", "type": "completed"}, "parent": nil,
				}}}, nil
			case "ENG-500":
				return nil, &linearcore.InfraError{Msg: "upstream down"}
			default:
				return map[string]any{"data": map[string]any{"issue": nil}}, nil
			}
		},
	}

	gtResps := sendFrames(t, cMock, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{
			"app": "linear", "config": map[string]any{"options": map[string]any{"teams": []any{"ENG"}}},
		}},
		{"api_version": 1, "id": 2, "method": "tracker.get_tickets", "params": map[string]any{
			"refs": []any{map[string]any{"key": "ENG-42"}},
		}},
		{"api_version": 1, "id": 3, "method": "tracker.get_tickets", "params": map[string]any{
			"refs": []any{map[string]any{"key": "ENG-44"}},
		}},
		{"api_version": 1, "id": 4, "method": "tracker.get_tickets", "params": map[string]any{
			"refs": []any{map[string]any{"key": "ENG-404"}},
		}},
		{"api_version": 1, "id": 5, "method": "tracker.get_tickets", "params": map[string]any{
			"refs": []any{map[string]any{"key": "ENG-500"}},
		}},
		{"api_version": 1, "id": 6, "method": "tracker.ensure_plan_tickets", "params": map[string]any{
			"staging_branch": "feat/empty", "plan": []any{},
		}},
		{"api_version": 1, "id": 7, "method": "shutdown", "params": map[string]any{}},
	})
	if r2 := linearcore.AsMap(gtResps[1]["result"]); r2["status"] != "VALID" || len(r2["tickets"].([]any)) != 1 {
		t.Errorf("expected VALID open ticket, got %#v", r2)
	}
	if r3 := linearcore.AsMap(gtResps[2]["result"]); r3["status"] != "INVALID" {
		t.Errorf("expected INVALID for closed ticket, got %#v", r3)
	}
	if r4 := linearcore.AsMap(gtResps[3]["result"]); r4["status"] != "INVALID" || len(func() []any { s, _ := r4["tickets"].([]any); return s }()) != 0 {
		t.Errorf("expected INVALID empty for missing ticket, got %#v", r4)
	}
	if r5 := linearcore.AsMap(gtResps[4]["result"]); r5["status"] != "BLOCKED_INFRA" {
		t.Errorf("expected BLOCKED_INFRA, got %#v", r5)
	}
	if ok, _ := gtResps[5]["ok"].(bool); ok {
		t.Errorf("expected error for empty plan, got %#v", gtResps[5])
	}
}

func TestGuardEvalSaveIssueContextTicketsAndCache(t *testing.T) {
	sd := filepath.Join(t.TempDir(), "state")
	var gqlCalls []string
	var mode string
	client := &linearcore.Client{
		Transport: func(_ string, vars map[string]any) (map[string]any, error) {
			gqlCalls = append(gqlCalls, linearcore.StrVal(vars["id"]))
			switch mode {
			case "open":
				return map[string]any{"data": map[string]any{"issue": map[string]any{
					"id": "u42", "identifier": "ENG-42", "title": "Open", "description": "",
					"state": map[string]any{"name": "In Progress", "type": "started"},
				}}}, nil
			case "closed":
				return map[string]any{"data": map[string]any{"issue": map[string]any{
					"id": "u77", "identifier": "ENG-77", "title": "Done", "description": "",
					"state": map[string]any{"name": "Done", "type": "completed"},
				}}}, nil
			default:
				return nil, errors.New("network failure")
			}
		},
	}

	initFrame := map[string]any{
		"api_version": 1, "id": 1, "method": "initialize",
		"params": map[string]any{
			"app":    "linear",
			"config": map[string]any{"options": map[string]any{"teams": []any{"ENG"}}},
			"env":    map[string]any{"state_dir": sd},
		},
	}

	// save_issue, disabled tracker role, and context tickets avoid GraphQL calls.
	mode = "err"
	resps := sendFrames(t, client, []map[string]any{
		initFrame,
		{"api_version": 1, "id": 2, "method": "guard.eval", "params": map[string]any{
			"tool_name": "mcp_linear_save_issue", "args": map[string]any{"title": "New"},
			"context": map[string]any{"workspace_id": "ws-1", "branch": "feat/no-ref"},
		}},
		{"api_version": 1, "id": 3, "method": "guard.eval", "params": map[string]any{
			"tool_name": "slot_edit", "args": map[string]any{"path": "a.go"},
			"context": map[string]any{"active_roles": map[string]any{"tracker": map[string]any{"enabled": false}}, "branch": "feat/no-ref"},
		}},
		{"api_version": 1, "id": 4, "method": "guard.eval", "params": map[string]any{
			"tool_name": "slot_edit", "args": map[string]any{"path": "a.go"},
			"context": map[string]any{"tickets": []any{map[string]any{"key": "ENG-42", "state": "open"}}},
		}},
		{"api_version": 1, "id": 5, "method": "guard.eval", "params": map[string]any{
			"tool_name": "slot_edit", "args": map[string]any{"path": "a.go"},
			"context": map[string]any{"tickets": []any{map[string]any{"key": "ENG-42", "state": "closed"}}},
		}},
		{"api_version": 1, "id": 6, "method": "guard.eval", "params": map[string]any{
			"tool_name": "slot_edit", "args": nil, "tokens": []any{"a.go"},
			"context": map[string]any{"workspace_id": "ws-1", "branch": "feat/no-ref", "task_id": ""},
		}},
		{"api_version": 1, "id": 7, "method": "shutdown", "params": map[string]any{}},
	})
	if decAction(linearcore.AsMap(resps[1]["result"])) != "allow" {
		t.Errorf("save_issue should allow: %#v", resps[1])
	}
	if decAction(linearcore.AsMap(resps[2]["result"])) != "allow" {
		t.Errorf("disabled tracker should allow: %#v", resps[2])
	}
	if decAction(linearcore.AsMap(resps[3]["result"])) != "allow" {
		t.Errorf("open ticket in context should allow: %#v", resps[3])
	}
	if decAction(linearcore.AsMap(resps[4]["result"])) != "deny" {
		t.Errorf("closed ticket in context should deny: %#v", resps[4])
	}
	if decAction(linearcore.AsMap(resps[5]["result"])) != "deny" {
		t.Errorf("missing ref with nil args and positional token should deny: %#v", resps[5])
	}
	if len(gqlCalls) != 0 {
		t.Fatalf("expected 0 GQL calls, got %v", gqlCalls)
	}

	// Open issue populates state_dir cache; subsequent fresh app hits cache deterministically.
	mode = "open"
	ctxOpen := map[string]any{"workspace_id": "ws-1", "branch": "feat/eng-42-guard", "task_id": ""}
	first := sendFrames(t, client, []map[string]any{
		initFrame,
		{"api_version": 1, "id": 2, "method": "guard.eval", "params": map[string]any{
			"tool_name": "slot_edit", "args": map[string]any{"path": "a.go"}, "context": ctxOpen,
		}},
		{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	})
	if decAction(linearcore.AsMap(first[1]["result"])) != "allow" || len(gqlCalls) != 1 {
		t.Fatalf("expected allow with 1 GQL call, got %#v calls=%v", first[1], gqlCalls)
	}

	cp := linearcore.GuardCachePath(sd, "ws-1", "feat/eng-42-guard")
	if !linearcore.ReadGuardCache(sd, cp, "ws-1", "feat/eng-42-guard") {
		t.Errorf("expected persisted open-issue cache at %s", cp)
	}
	cached := sendFrames(t, client, []map[string]any{
		initFrame,
		{"api_version": 1, "id": 2, "method": "guard.eval", "params": map[string]any{
			"tool_name": "write_file", "args": map[string]any{"path": "b.go"}, "context": ctxOpen,
		}},
		{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	})
	if decAction(linearcore.AsMap(cached[1]["result"])) != "allow" || len(gqlCalls) != 1 {
		t.Fatalf("expected cached allow with still 1 GQL call, got %#v calls=%v", cached[1], gqlCalls)
	}

	// Closed issue denies and is never cached.
	mode = "closed"
	ctxClosed := map[string]any{"workspace_id": "ws-closed", "branch": "main", "task_id": "ENG-77"}
	for i := 0; i < 2; i++ {
		r := sendFrames(t, client, []map[string]any{
			initFrame,
			{"api_version": 1, "id": 2, "method": "guard.eval", "params": map[string]any{
				"tool_name": "slot_write", "args": map[string]any{"path": "x.go"}, "context": ctxClosed,
			}},
			{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		if decAction(linearcore.AsMap(r[1]["result"])) != "deny" {
			t.Errorf("run %d: expected deny for closed issue, got %#v", i, r[1])
		}
	}
	if len(gqlCalls) != 3 {
		t.Errorf("expected 3 total GQL calls (closed not cached), got %d", len(gqlCalls))
	}
}

func TestSDKAppContract(t *testing.T) {
	app := newApp(nil)
	sdktest.RunContract(t, app, app.meta, "app.json")
}
