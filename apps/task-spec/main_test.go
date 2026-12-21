package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

const (
	validENSpec = "## Problem\n" +
		"Fix validation gap in widget parsing.\n\n" +
		"## Boundaries\n" +
		"Only modify widget parser module.\n\n" +
		"## Acceptance Criteria\n" +
		"- [ ] Empty input raises ValueError\n"

	parentEpicBody = "## Problem\n" +
		"Deliver end-to-end validation improvements.\n\n" +
		"## Boundaries\n" +
		"Do not change public CLI flags.\n\n" +
		"## Acceptance Criteria\n" +
		"- [ ] Parent epic checklist item\n"
)

type rpcCall struct {
	method string
	params map[string]any
}

func rpcStdio(t *testing.T, frames []map[string]any) []map[string]any {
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
	app := newApp()
	if err := sdk.Serve(context.Background(), app, appMeta(), &in, &out, appServeOpts(app)...); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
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

func callBatch(t *testing.T, calls []rpcCall, initOptions map[string]any) []map[string]any {
	t.Helper()
	initParams := map[string]any{"app": "task-spec"}
	if initOptions != nil {
		initParams["config"] = map[string]any{"options": initOptions}
	}
	frames := make([]map[string]any, 0, len(calls)+2)
	frames = append(frames, map[string]any{
		"api_version": 1,
		"id":          1,
		"method":      "initialize",
		"params":      initParams,
	})
	for i, c := range calls {
		frames = append(frames, map[string]any{
			"api_version": 1,
			"id":          i + 2,
			"method":      c.method,
			"params":      c.params,
		})
	}
	frames = append(frames, map[string]any{
		"api_version": 1,
		"id":          len(calls) + 2,
		"method":      "shutdown",
		"params":      map[string]any{},
	})

	resps := rpcStdio(t, frames)
	if len(resps) != len(frames) {
		t.Fatalf("expected %d responses, got %d: %#v", len(frames), len(resps), resps)
	}
	for _, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("RPC error response: %#v", r)
		}
	}
	results := make([]map[string]any, 0, len(calls))
	for _, r := range resps[1 : len(resps)-1] {
		res, _ := r["result"].(map[string]any)
		results = append(results, res)
	}
	return results
}

func evalPR(t *testing.T, body string, ctx, opts, initOpts map[string]any) map[string]any {
	t.Helper()
	mergedCtx := map[string]any{}
	for k, v := range ctx {
		mergedCtx[k] = v
	}
	if opts != nil {
		mergedCtx["options"] = opts
	}
	return callBatch(t, []rpcCall{
		{
			method: "reviewer.evaluate",
			params: map[string]any{
				"pr":      map[string]any{"body": body},
				"context": mergedCtx,
			},
		},
	}, initOpts)[0]
}

func guardEval(t *testing.T, toolName string, args any, tokens []string, ctx, opts, initOpts map[string]any) map[string]any {
	t.Helper()
	if tokens == nil {
		tokens = []string{}
	}
	mergedCtx := map[string]any{}
	for k, v := range ctx {
		mergedCtx[k] = v
	}
	params := map[string]any{
		"tool_name": toolName,
		"tokens":    tokens,
		"args":      args,
		"context":   mergedCtx,
	}
	if opts != nil {
		params["options"] = opts
	}
	return callBatch(t, []rpcCall{{method: "guard.eval", params: params}}, initOpts)[0]
}

func makeTicket(key, body, state string, parentBody *string) map[string]any {
	var parent any
	if parentBody != nil {
		parent = map[string]any{
			"key":   "EPIC-10",
			"title": "Epic",
			"body":  *parentBody,
			"state": "open",
		}
	}
	return map[string]any{
		"key":    key,
		"title":  "Task " + key,
		"body":   body,
		"state":  state,
		"parent": parent,
	}
}

func decisionAction(res map[string]any) string {
	dec, _ := res["decision"].(map[string]any)
	act, _ := dec["action"].(string)
	return act
}

func strPtr(s string) *string { return &s }

func TestInitializeShutdownHealthAndBypass(t *testing.T) {
	resps := rpcStdio(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "task-spec"}},
		{"api_version": 1, "id": 2, "method": "reviewer.health", "params": map[string]any{}},
		{"api_version": 1, "id": 3, "method": "reviewer.format_rollup_bypass_marker", "params": map[string]any{}},
		{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	})
	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, got %d", len(resps))
	}
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("frame %d failed: %#v", i, r)
		}
	}

	initRes, _ := resps[0]["result"].(map[string]any)
	if initRes["name"] != "task-spec" {
		t.Errorf("expected name task-spec, got %v", initRes["name"])
	}
	provides, _ := initRes["provides"].([]any)
	if len(provides) != 2 || provides[0] != "guard" || provides[1] != "reviewer" {
		t.Errorf("unexpected provides: %#v", provides)
	}
	if ctb, _ := initRes["counts_toward_breaker"].(bool); ctb {
		t.Errorf("expected counts_toward_breaker false, got true")
	}

	healthRes, _ := resps[1]["result"].(map[string]any)
	ts, _ := healthRes["task_spec"].(map[string]any)
	if reg, _ := ts["registered"].(bool); !reg {
		t.Errorf("expected task_spec.registered true, got %#v", healthRes)
	}
	if en, _ := ts["enabled"].(bool); !en {
		t.Errorf("expected task_spec.enabled true, got %#v", healthRes)
	}

	markerRes, _ := resps[2]["result"].(map[string]any)
	if val, exists := markerRes["marker"]; !exists || val != nil {
		t.Errorf("expected marker nil, got %#v", markerRes)
	}

	shutRes, _ := resps[3]["result"].(map[string]any)
	if okVal, _ := shutRes["ok"].(bool); !okVal {
		t.Errorf("expected ok true, got %#v", shutRes)
	}
}

func TestEvaluateMissingPRReturnsError(t *testing.T) {
	resps := rpcStdio(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "task-spec"}},
		{"api_version": 1, "id": 2, "method": "reviewer.evaluate", "params": map[string]any{"context": map[string]any{}}},
		{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	})
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, got %d", len(resps))
	}
	if ok, _ := resps[1]["ok"].(bool); ok {
		t.Fatalf("expected error for missing pr, got %#v", resps[1])
	}
}

func TestHeadingFormatsAndENRUSynonyms(t *testing.T) {
	cases := []struct {
		label string
		body  string
	}{
		{
			"markdown_en",
			"# Problem\nFix timeout.\n\n## Boundaries\nOnly retry logic.\n\n### Acceptance Criteria\n- [ ] ok\n",
		},
		{
			"bold_colon_en",
			"**Goal:**\nAdd cache.\n\n**Non-Goals**\nNo schema changes.\n\nAcceptance Criteria:\n* Cache hits return stored value\n",
		},
		{
			"colon_and_numbered_ru",
			"## Проблема\nОшибка при пустом списке.\n\nОграничения:\nМенять только модуль разбора.\n\n## Критерии приемки\n1. Пустой список возвращает ошибку\n",
		},
		{
			"bold_ru_yo",
			"**Назначение:**\nДобавить фильтр.\n\n**Ограничения:**\nБез правки API.\n\n**Критерии приёмки:**\n- [x] Фильтр покрыт тестами\n",
		},
		{
			"mixed_en_ru",
			"Problem Statement:\nPrevent duplicate writes.\n\nNon Goals:\nDo not alter exports.\n\n## Критерии приемки\n- Повторная запись отклоняется\n",
		},
	}

	calls := make([]rpcCall, 0, len(cases))
	for _, tc := range cases {
		calls = append(calls, rpcCall{
			method: "reviewer.evaluate",
			params: map[string]any{"pr": map[string]any{"body": tc.body}, "context": map[string]any{}},
		})
	}
	results := callBatch(t, calls, nil)
	for i, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			if results[i]["status"] != "CLEAN" {
				t.Errorf("expected CLEAN, got %#v", results[i])
			}
		})
	}
}

func TestIgnoresFencedBlocksAndRejectsPlaceholdersAndEmptyAC(t *testing.T) {
	invalidCases := []struct {
		label string
		body  string
	}{
		{
			"all_inside_fenced_code_block",
			"```markdown\n## Problem\nReal text\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- [ ] ok\n```\n",
		},
		{
			"ac_inside_fenced_code_block",
			"## Problem\nReal text\n\n## Boundaries\nReal scope\n\n```markdown\n## Acceptance Criteria\n- [ ] ok\n```\n",
		},
		{
			"placeholder_tbd_problem",
			"## Problem\nTBD\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- [ ] ok\n",
		},
		{
			"placeholder_todo_boundaries",
			"## Problem\nReal text\n\n## Boundaries\nTODO\n\n## Acceptance Criteria\n- [ ] ok\n",
		},
		{
			"placeholder_na_problem",
			"## Problem\nN/A\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- [ ] ok\n",
		},
		{
			"placeholder_ellipsis_boundaries",
			"## Problem\nReal text\n\n## Boundaries\n...\n\n## Acceptance Criteria\n- [ ] ok\n",
		},
		{
			"html_comment_only_problem",
			"## Problem\n<!-- fill later -->\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- [ ] ok\n",
		},
		{
			"ac_prose_without_list_item",
			"## Problem\nReal text\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\nEverything passes cleanly.\n",
		},
		{
			"ac_empty_checkbox_item",
			"## Problem\nReal text\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- [ ]   \n",
		},
		{
			"ac_placeholder_list_item",
			"## Problem\nReal text\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- TBD\n",
		},
		{
			"missing_boundaries",
			"## Problem\nReal text\n\n## Acceptance Criteria\n- [ ] ok\n",
		},
	}

	calls := make([]rpcCall, 0, len(invalidCases))
	for _, tc := range invalidCases {
		calls = append(calls, rpcCall{
			method: "reviewer.evaluate",
			params: map[string]any{
				"pr":      map[string]any{"body": tc.body, "head_sha": "abc1234"},
				"context": map[string]any{},
			},
		})
	}
	results := callBatch(t, calls, nil)
	for i, tc := range invalidCases {
		t.Run(tc.label, func(t *testing.T) {
			if results[i]["status"] != "FINDINGS" {
				t.Errorf("expected FINDINGS, got %#v", results[i])
			}
			commits, _ := results[i]["finding_commits"].([]any)
			if len(commits) != 1 || commits[0] != "abc1234" {
				t.Errorf("expected finding_commits [abc1234], got %#v", commits)
			}
		})
	}
}

func TestRequiredSectionsOverride(t *testing.T) {
	customOpts := map[string]any{"required_sections": []any{"goal", "rollout_plan"}}
	validCustom := "## Goal\nShip parser.\n\n## Rollout Plan\nRoll out behind flag.\n"

	for _, mode := range []string{"context_options", "init_options"} {
		t.Run(mode, func(t *testing.T) {
			var ctxOpts, initOpts map[string]any
			if mode == "context_options" {
				ctxOpts = customOpts
			} else {
				initOpts = customOpts
			}
			okRes := evalPR(t, validCustom, nil, ctxOpts, initOpts)
			if okRes["status"] != "CLEAN" {
				t.Errorf("expected CLEAN, got %#v", okRes)
			}
			badRes := evalPR(t, validENSpec, nil, ctxOpts, initOpts)
			if badRes["status"] != "FINDINGS" {
				t.Errorf("expected FINDINGS, got %#v", badRes)
			}
		})
	}
}

func TestEpicInheritance(t *testing.T) {
	subACOnly := "## Acceptance Criteria\n- [ ] Subtask check passes\n"
	subProbAndAC := "## Problem\nSubtask problem.\n\n## Acceptance Criteria\n- [ ] Subtask check passes\n"
	subMissingAC := "## Problem\nSubtask problem.\n\n## Boundaries\nSubtask scope.\n"

	for _, tc := range []struct {
		label string
		body  string
	}{
		{"ac_only", subACOnly},
		{"prob_and_ac", subProbAndAC},
	} {
		t.Run("inherit_true_"+tc.label, func(t *testing.T) {
			tkt := makeTicket("TASK-1", tc.body, "open", strPtr(parentEpicBody))
			ctx := map[string]any{
				"active_roles": map[string]any{"tracker": map[string]any{"enabled": true}},
				"tickets":      []any{tkt},
			}
			rev := evalPR(t, "", ctx, nil, nil)
			if rev["status"] != "CLEAN" {
				t.Errorf("expected CLEAN, got %#v", rev)
			}
			grd := guardEval(t, "slot_edit", map[string]any{"path": "src/a.go"}, nil, ctx, nil, nil)
			if decisionAction(grd) != "allow" {
				t.Errorf("expected allow, got %#v", grd)
			}
		})
	}

	// acceptance_criteria is never inherited from parent epic.
	noACTkt := makeTicket("TASK-2", subMissingAC, "open", strPtr(parentEpicBody))
	noACCtx := map[string]any{
		"active_roles": map[string]any{"tracker": map[string]any{"enabled": true}},
		"tickets":      []any{noACTkt},
	}
	if rev := evalPR(t, "", noACCtx, nil, nil); rev["status"] != "FINDINGS" {
		t.Errorf("expected FINDINGS when subtask lacks AC, got %#v", rev)
	}
	if grd := guardEval(t, "slot_edit", map[string]any{"path": "src/a.go"}, nil, noACCtx, nil, nil); decisionAction(grd) != "deny" {
		t.Errorf("expected deny when subtask lacks AC, got %#v", grd)
	}

	// inherit_from_epic=false blocks inheritance.
	noInheritOpts := map[string]any{"inherit_from_epic": false}
	subTkt := makeTicket("TASK-3", subACOnly, "open", strPtr(parentEpicBody))
	subCtx := map[string]any{
		"active_roles": map[string]any{"tracker": map[string]any{"enabled": true}},
		"tickets":      []any{subTkt},
	}
	if rev := evalPR(t, "", subCtx, noInheritOpts, nil); rev["status"] != "FINDINGS" {
		t.Errorf("expected FINDINGS with inherit_from_epic=false, got %#v", rev)
	}
	if grd := guardEval(t, "slot_edit", map[string]any{"path": "src/a.go"}, nil, subCtx, noInheritOpts, nil); decisionAction(grd) != "deny" {
		t.Errorf("expected deny with inherit_from_epic=false, got %#v", grd)
	}

	// inherit_from_epic=false passes when subtask has all sections itself.
	fullTkt := makeTicket("TASK-4", validENSpec, "open", strPtr(parentEpicBody))
	fullCtx := map[string]any{
		"active_roles": map[string]any{"tracker": map[string]any{"enabled": true}},
		"tickets":      []any{fullTkt},
	}
	if rev := evalPR(t, "", fullCtx, noInheritOpts, nil); rev["status"] != "CLEAN" {
		t.Errorf("expected CLEAN when subtask has all sections, got %#v", rev)
	}
}

func TestBoardlessGuardSubagentSwarmAndFileEdits(t *testing.T) {
	boardlessContexts := []struct {
		label string
		ctx   map[string]any
	}{
		{"absent_roles", map[string]any{}},
		{"tracker_disabled", map[string]any{
			"active_roles": map[string]any{"tracker": map[string]any{"enabled": false}},
			"tickets":      []any{},
		}},
	}

	for _, bc := range boardlessContexts {
		t.Run(bc.label, func(t *testing.T) {
			for _, key := range []string{"Prompt", "prompt"} {
				denySub := guardEval(t, "invoke_subagent", map[string]any{"TypeName": "self", "Role": "Worker", key: "Implement feature X"}, nil, bc.ctx, nil, nil)
				if decisionAction(denySub) != "deny" {
					t.Errorf("expected deny for %s, got %#v", key, denySub)
				}
				allowSub := guardEval(t, "invoke_subagent", map[string]any{"TypeName": "self", "Role": "Worker", key: validENSpec}, nil, bc.ctx, nil, nil)
				if decisionAction(allowSub) != "allow" {
					t.Errorf("expected allow for %s, got %#v", key, allowSub)
				}
			}

			denySwarm := guardEval(t, "swarm", map[string]any{"action": "add", "brief": "Fix parser bug"}, nil, bc.ctx, nil, nil)
			if decisionAction(denySwarm) != "deny" {
				t.Errorf("expected deny for swarm add, got %#v", denySwarm)
			}
			allowSwarm := guardEval(t, "swarm", map[string]any{"action": "add", "brief": validENSpec}, nil, bc.ctx, nil, nil)
			if decisionAction(allowSwarm) != "allow" {
				t.Errorf("expected allow for valid swarm add, got %#v", allowSwarm)
			}
			statusSwarm := guardEval(t, "swarm", map[string]any{"action": "status"}, nil, bc.ctx, nil, nil)
			if decisionAction(statusSwarm) != "allow" {
				t.Errorf("expected allow for swarm status, got %#v", statusSwarm)
			}

			for _, tool := range []string{"slot_edit", "slot_write", "write_file", "edit_file"} {
				editRes := guardEval(t, tool, map[string]any{"path": "src/a.go"}, nil, bc.ctx, nil, nil)
				if decisionAction(editRes) != "allow" {
					t.Errorf("expected allow for %s in boardless mode, got %#v", tool, editRes)
				}
			}
		})
	}

	offOpts := map[string]any{"enforce_boardless_subagents": false}
	if res := guardEval(t, "invoke_subagent", map[string]any{"Prompt": "short"}, nil, nil, offOpts, nil); decisionAction(res) != "allow" {
		t.Errorf("expected allow when enforce_boardless_subagents=false, got %#v", res)
	}
	if res := guardEval(t, "swarm", map[string]any{"action": "add", "brief": "short"}, nil, nil, offOpts, nil); decisionAction(res) != "allow" {
		t.Errorf("expected allow for swarm when enforce_boardless_subagents=false, got %#v", res)
	}
}

func TestBoardlessReviewerEvaluatePRBody(t *testing.T) {
	ctx := map[string]any{
		"active_roles": map[string]any{"tracker": map[string]any{"enabled": false}},
		"tickets":      []any{},
	}
	if bad := evalPR(t, "Just a summary without sections.", ctx, nil, nil); bad["status"] != "FINDINGS" {
		t.Errorf("expected FINDINGS, got %#v", bad)
	}
	if good := evalPR(t, validENSpec, ctx, nil, nil); good["status"] != "CLEAN" {
		t.Errorf("expected CLEAN, got %#v", good)
	}
	if off := evalPR(t, "", ctx, map[string]any{"require_pr_spec_when_boardless": false}, nil); off["status"] != "CLEAN" {
		t.Errorf("expected CLEAN when require_pr_spec_when_boardless=false, got %#v", off)
	}
}

func TestBoardGuardFileEditsBothArgShapesAndMCPUnwrap(t *testing.T) {
	openValid := makeTicket("TASK-10", validENSpec, "open", nil)
	closedValid := makeTicket("TASK-11", validENSpec, "closed", nil)
	openInvalid := makeTicket("TASK-12", "## Problem\nTBD\n", "open", nil)
	openEpicSub := makeTicket("TASK-13", "## Acceptance Criteria\n- [ ] ok\n", "open", strPtr(parentEpicBody))
	trackerOn := map[string]any{"tracker": map[string]any{"enabled": true}}

	scenarios := []struct {
		name     string
		ctx      map[string]any
		expected string
	}{
		{"tracker_enabled_empty_tickets", map[string]any{"active_roles": trackerOn, "tickets": []any{}}, "deny"},
		{"tracker_enabled_closed_ticket", map[string]any{"active_roles": trackerOn, "tickets": []any{closedValid}}, "deny"},
		{"tracker_enabled_invalid_ticket", map[string]any{"active_roles": trackerOn, "tickets": []any{openInvalid}}, "deny"},
		{"tracker_enabled_valid_ticket", map[string]any{"active_roles": trackerOn, "tickets": []any{openValid}}, "allow"},
		{"tracker_enabled_epic_inherit", map[string]any{"active_roles": trackerOn, "tickets": []any{openEpicSub}}, "allow"},
		{"non_empty_invalid_tickets_triggers_board", map[string]any{"active_roles": map[string]any{}, "tickets": []any{openInvalid}}, "deny"},
		{"non_empty_valid_tickets_triggers_board", map[string]any{"active_roles": map[string]any{}, "tickets": []any{openValid}}, "allow"},
	}

	editTools := []string{"slot_edit", "slot_write", "write_file", "edit_file"}
	var calls []rpcCall
	type metaEntry struct {
		scen     string
		tool     string
		shape    string
		expected string
	}
	var meta []metaEntry
	for _, sc := range scenarios {
		for _, tool := range editTools {
			for _, shape := range []struct {
				name   string
				args   any
				tokens []string
			}{
				{"args_dict", map[string]any{"path": "src/a.go"}, []string{}},
				{"args_nil", nil, []string{"src/a.go"}},
			} {
				calls = append(calls, rpcCall{
					method: "guard.eval",
					params: map[string]any{
						"tool_name": tool,
						"args":      shape.args,
						"tokens":    shape.tokens,
						"context":   sc.ctx,
					},
				})
				meta = append(meta, metaEntry{sc.name, tool, shape.name, sc.expected})
			}
		}
	}

	results := callBatch(t, calls, nil)
	for i, m := range meta {
		if got := decisionAction(results[i]); got != m.expected {
			t.Errorf("%s/%s/%s: expected %s, got %s (%#v)", m.scen, m.tool, m.shape, m.expected, got, results[i])
		}
	}

	// Non-mutating tools stay allowed in board mode even when tickets are empty.
	emptyBoardCtx := map[string]any{"active_roles": trackerOn, "tickets": []any{}}
	if ro := guardEval(t, "read_file", map[string]any{"path": "README.md"}, nil, emptyBoardCtx, nil, nil); decisionAction(ro) != "allow" {
		t.Errorf("expected allow for read_file, got %#v", ro)
	}

	// Unwrap call_mcp_tool with JSON string arguments and mcp_ prefixed tools.
	wrappedDeny := guardEval(t, "call_mcp_tool", map[string]any{
		"ToolName":  "agent-devcontainers-orchestrator_mcp__slot_edit",
		"Arguments": `{"path":"src/a.go"}`,
	}, nil, emptyBoardCtx, nil, nil)
	if decisionAction(wrappedDeny) != "deny" {
		t.Errorf("expected deny for wrapped call_mcp_tool slot_edit, got %#v", wrappedDeny)
	}

	prefixedDeny := guardEval(t, "mcp_ado_slot_write", map[string]any{
		"paths": []any{"src/b.go"},
	}, nil, emptyBoardCtx, nil, nil)
	if decisionAction(prefixedDeny) != "deny" {
		t.Errorf("expected deny for mcp_ado_slot_write, got %#v", prefixedDeny)
	}
}

func TestBoardReviewerEvaluateValidatesTicketsAndStates(t *testing.T) {
	openValid := makeTicket("TASK-20", validENSpec, "open", nil)
	openInvalid := makeTicket("TASK-21", "## Problem\nMissing rest\n", "open", nil)
	openEpicSub := makeTicket("TASK-22", "## Acceptance Criteria\n- [ ] ok\n", "open", strPtr(parentEpicBody))
	unknownValid := makeTicket("TASK-30", validENSpec, "unknown", nil)
	omittedValid := map[string]any{"key": "TASK-31", "title": "Task TASK-31", "body": validENSpec}
	closedValid := makeTicket("TASK-32", validENSpec, "closed", nil)
	trackerOn := map[string]any{"tracker": map[string]any{"enabled": true}}

	cases := []struct {
		label    string
		prBody   string
		ctx      map[string]any
		expected string
	}{
		{"tracker_on_empty_tickets", "", map[string]any{"active_roles": trackerOn, "tickets": []any{}}, "FINDINGS"},
		{"tracker_on_invalid_ticket", validENSpec, map[string]any{"active_roles": trackerOn, "tickets": []any{openInvalid}}, "FINDINGS"},
		{"tracker_on_valid_ticket", "", map[string]any{"active_roles": trackerOn, "tickets": []any{openValid}}, "CLEAN"},
		{"tracker_on_epic_inherit", "", map[string]any{"active_roles": trackerOn, "tickets": []any{openEpicSub}}, "CLEAN"},
		{"non_empty_invalid_tickets_board", validENSpec, map[string]any{"active_roles": map[string]any{}, "tickets": []any{openInvalid}}, "FINDINGS"},
		{"non_empty_valid_tickets_board", "", map[string]any{"active_roles": map[string]any{}, "tickets": []any{openValid}}, "CLEAN"},
		{"state_unknown", "", map[string]any{"active_roles": trackerOn, "tickets": []any{unknownValid}}, "CLEAN"},
		{"state_omitted", "", map[string]any{"active_roles": trackerOn, "tickets": []any{omittedValid}}, "CLEAN"},
		{"state_closed", "", map[string]any{"active_roles": trackerOn, "tickets": []any{closedValid}}, "FINDINGS"},
	}

	calls := make([]rpcCall, 0, len(cases))
	for _, tc := range cases {
		calls = append(calls, rpcCall{
			method: "reviewer.evaluate",
			params: map[string]any{"pr": map[string]any{"body": tc.prBody}, "context": tc.ctx},
		})
	}
	results := callBatch(t, calls, nil)
	for i, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			if results[i]["status"] != tc.expected {
				t.Errorf("expected %s, got %#v", tc.expected, results[i])
			}
		})
	}
}

func TestSDKAppContract(t *testing.T) {
	a := newApp()
	sdktest.RunContract(t, a, appMeta(), "app.json", appServeOpts(a)...)
}
