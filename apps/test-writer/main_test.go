package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

type cbRecord struct {
	Method string
	Params map[string]any
}

type hostHandler func(method string, params map[string]any) map[string]any

func runInteractive(
	t *testing.T,
	method string,
	params map[string]any,
	handler hostHandler,
	initParams map[string]any,
) (map[string]any, []cbRecord) {
	t.Helper()
	if initParams == nil {
		initParams = map[string]any{"app": "test-writer"}
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	app := newApp()
	done := make(chan error, 1)
	go func() {
		done <- sdk.Serve(context.Background(), app, appMeta(), inR, outW, appServeOpts(app)...)
		_ = outW.Close()
	}()

	writeFrame := func(frame map[string]any) {
		b, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}

	br := bufio.NewReader(outR)
	readFrame := func() map[string]any {
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		var msg map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(line), &msg); err != nil {
			t.Fatalf("unmarshal frame %q: %v", string(line), err)
		}
		return msg
	}

	writeFrame(map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": initParams})
	if ok, _ := readFrame()["ok"].(bool); !ok {
		t.Fatal("initialize failed")
	}

	writeFrame(map[string]any{"api_version": 1, "id": 2, "method": method, "params": params})

	var finalResp map[string]any
	var cbs []cbRecord
	for {
		msg := readFrame()
		if cbMethod, hasMethod := msg["method"].(string); hasMethod {
			cbParams, _ := msg["params"].(map[string]any)
			if cbParams == nil {
				cbParams = map[string]any{}
			}
			cbs = append(cbs, cbRecord{Method: cbMethod, Params: cbParams})
			reply := handler(cbMethod, cbParams)
			respFrame := map[string]any{"api_version": 1, "id": msg["id"]}
			for k, v := range reply {
				respFrame[k] = v
			}
			writeFrame(respFrame)
			continue
		}
		if idNum, ok := msg["id"].(float64); ok && int(idNum) == 2 {
			finalResp = msg
			break
		}
	}

	writeFrame(map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}})
	if ok, _ := readFrame()["ok"].(bool); !ok {
		t.Fatal("shutdown failed")
	}
	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("ServeStdio error: %v", err)
	}
	return finalResp, cbs
}

func makePatch(p string, added, removed []string) map[string]any {
	oldCnt, newCnt := len(removed), len(added)
	lines := []string{"@@ -1," + itoa(oldCnt) + " +1," + itoa(newCnt) + " @@"}
	for _, l := range removed {
		lines = append(lines, "-"+l)
	}
	addedBytes := 0
	for _, l := range added {
		lines = append(lines, "+"+l)
		addedBytes += len(l)
	}
	return map[string]any{
		"path": p, "additions": len(added), "deletions": len(removed),
		"added_bytes": addedBytes, "status": "modified", "previous_path": nil,
		"patch": strings.Join(lines, "\n"),
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestReviewerEvaluateValidFindingsAndBypasses(t *testing.T) {
	twSHA := strings.Repeat("a", 40)
	headSHA := strings.Repeat("b", 40)
	baseSHA := strings.Repeat("0", 40)
	commits := []any{
		map[string]any{"sha": twSHA, "message": "[test-writer] add spec", "parents": []any{baseSHA}},
		map[string]any{"sha": headSHA, "message": "feat: impl", "parents": []any{twSHA}},
	}
	pr := map[string]any{"repo": "acme/demo", "number": 12, "base_sha": baseSHA, "head_sha": headSHA, "commits": commits}

	resp, cbs := runInteractive(t, "reviewer.evaluate", map[string]any{
		"pr": pr,
		"context": map[string]any{
			"repo": "acme/demo", "head_sha": headSHA,
			"options": map[string]any{"test_globs": []any{"qa/**"}, "generated_globs": []any{"src/gen/**"}},
		},
	}, func(method string, params map[string]any) map[string]any {
		if method != "host.forge_compare" {
			t.Fatalf("unexpected callback %s", method)
		}
		if params["head_oid"] == twSHA {
			return map[string]any{"ok": true, "result": map[string]any{
				"files": []any{makePatch("qa/smoke.py", []string{"assert 1 == 1"}, nil), makePatch("src/gen/out.py", []string{"x = 1"}, nil)},
			}}
		}
		return map[string]any{"ok": true, "result": map[string]any{"files": []any{makePatch("src/app.py", []string{"y = 1"}, nil)}}}
	}, nil)
	if resp["result"].(map[string]any)["status"] != "CLEAN" || len(cbs) != 2 {
		t.Fatalf("expected CLEAN with 2 callbacks, got %#v cbs=%d", resp, len(cbs))
	}

	// Missing [test-writer] commit returns FINDINGS even with docs_only in context.
	noTW, noTWCbs := runInteractive(t, "reviewer.evaluate", map[string]any{
		"pr":      map[string]any{"repo": "acme/demo", "base_sha": baseSHA, "head_sha": headSHA, "commits": []any{map[string]any{"sha": headSHA, "message": "docs: x", "parents": []any{baseSHA}}}},
		"context": map[string]any{"head_sha": headSHA, "docs_only": true},
	}, func(string, map[string]any) map[string]any {
		return map[string]any{"ok": true, "result": map[string]any{}}
	}, nil)
	if noTW["result"].(map[string]any)["status"] != "FINDINGS" || len(noTWCbs) != 0 {
		t.Fatalf("expected FINDINGS with 0 callbacks, got %#v", noTW)
	}

	// is_rollup bypasses without host calls.
	rollup, rollupCbs := runInteractive(t, "reviewer.evaluate", map[string]any{
		"pr":      map[string]any{"repo": "acme/demo", "commits": []any{}},
		"context": map[string]any{"head_sha": headSHA, "is_rollup": true},
	}, nil, nil)
	if rollup["result"].(map[string]any)["status"] != "CLEAN" || len(rollupCbs) != 0 {
		t.Fatalf("expected rollup CLEAN, got %#v", rollup)
	}

	// Marker in base..T is rejected.
	markerLine := "pytest." + "sk" + "ip" + `("wip")`
	markerResp, _ := runInteractive(t, "reviewer.evaluate", map[string]any{
		"pr": pr, "context": map[string]any{"head_sha": headSHA},
	}, func(_ string, p map[string]any) map[string]any {
		if p["head_oid"] == twSHA {
			return map[string]any{"ok": true, "result": map[string]any{"files": []any{makePatch("tests/test_a.py", []string{markerLine, "assert True"}, nil)}}}
		}
		return map[string]any{"ok": true, "result": map[string]any{"files": []any{}}}
	}, nil)
	mRes := markerResp["result"].(map[string]any)
	if mRes["status"] != "FINDINGS" || !strings.Contains(mRes["reason"].(string), "skip marker") {
		t.Fatalf("expected marker finding, got %#v", mRes)
	}

	// Post-[test-writer] assertion decrease in T..head is rejected.
	tamperResp, _ := runInteractive(t, "reviewer.evaluate", map[string]any{
		"pr": pr, "context": map[string]any{"head_sha": headSHA},
	}, func(_ string, p map[string]any) map[string]any {
		if p["head_oid"] == twSHA {
			return map[string]any{"ok": true, "result": map[string]any{"files": []any{makePatch("tests/test_a.py", []string{"def test_ok():", "    assert 1 == 1"}, nil)}}}
		}
		return map[string]any{"ok": true, "result": map[string]any{"files": []any{makePatch("tests/test_a.py", []string{"    pass"}, []string{"    assert 1 == 1"})}}}
	}, nil)
	tRes := tamperResp["result"].(map[string]any)
	if tRes["status"] != "FINDINGS" || !strings.Contains(tRes["reason"].(string), "post-[test-writer]") {
		t.Fatalf("expected post-[test-writer] finding, got %#v", tRes)
	}
}

func TestCommentStrippingAndActionRun(t *testing.T) {
	st := ""
	if got := stripComments("/* a */ code /* b */ expect(x)", ".ts", &st); got != " code  expect(x)" || st != "" {
		t.Fatalf("unexpected ts strip: %q state=%q", got, st)
	}
	st = ""
	rsGot := stripComments("fn f<'a>() { assert_eq!(1, 1); } // trailing", ".rs", &st)
	if !strings.Contains(rsGot, "assert_eq!(1, 1)") || strings.Contains(rsGot, "trailing") {
		t.Fatalf("unexpected rust strip: %q", rsGot)
	}

	twSHA := strings.Repeat("a", 40)
	baseSHA := strings.Repeat("0", 40)
	wsResp, wsCbs := runInteractive(t, "action.run", map[string]any{
		"action": "verify",
		"event":  map[string]any{"project_root": "/repo", "workspace_id": "ws-1", "base_branch": "main"},
	}, func(method string, _ map[string]any) map[string]any {
		if method == "host.workspace_commit_log" {
			return map[string]any{"ok": true, "result": map[string]any{"commits": []any{map[string]any{"sha": twSHA, "message": "[test-writer] spec", "parents": []any{baseSHA}}}}}
		}
		return map[string]any{"ok": true, "result": map[string]any{"files": []any{makePatch("tests/test_spec.py", []string{"assert True"}, nil)}}}
	}, nil)
	if wsResp["result"].(map[string]any)["decision"] != "continue" || len(wsCbs) != 2 {
		t.Fatalf("expected continue with 2 callbacks, got %#v cbs=%d", wsResp, len(wsCbs))
	}

	missResp, _ := runInteractive(t, "action.run", map[string]any{
		"action": "verify",
		"event":  map[string]any{"repo": "acme/demo", "pr": map[string]any{"commits": []any{}}, "options": map[string]any{"require_commit": true}},
	}, nil, nil)
	verdict := missResp["result"].(map[string]any)["verdict"].(map[string]any)
	if verdict["status"] != "FIX_CONTRACT" || int(verdict["exit_code"].(float64)) != 3 {
		t.Fatalf("expected FIX_CONTRACT exit_code=3, got %#v", missResp)
	}
}

func TestGuardEvalV2ShortToolNamesAndManifest(t *testing.T) {
	ctx := map[string]any{"project_root": "/repo", "workspace_id": "ws-1", "branch": "feat/54-demo", "state_dir": t.TempDir()}
	emptyLog := func(method string, _ map[string]any) map[string]any {
		if method != "host.workspace_commit_log" {
			t.Fatalf("unexpected callback %s", method)
		}
		return map[string]any{"ok": true, "result": map[string]any{"commits": []any{}}}
	}
	confirmLog := func(_ string, _ map[string]any) map[string]any {
		return map[string]any{"ok": true, "result": map[string]any{"commits": []any{map[string]any{"sha": strings.Repeat("c", 40), "message": "[test-writer] spec"}}}}
	}

	for _, tool := range []string{"slot_edit", "slot_write", "slot_put", "edit", "write", "put", "mcp_filesystem_write_file"} {
		resp, _ := runInteractive(t, "guard.eval", map[string]any{
			"tool_name": tool, "args": map[string]any{"path": "repo/src/app.py"}, "context": ctx,
		}, emptyLog, nil)
		dec := resp["result"].(map[string]any)["decision"].(map[string]any)
		if dec["action"] != "deny" {
			t.Fatalf("expected deny for %s before commit, got %#v", tool, dec)
		}
	}

	mcpResp, _ := runInteractive(t, "guard.eval", map[string]any{
		"tool_name": "call_mcp_tool",
		"args":      map[string]any{"ToolName": "edit", "Arguments": map[string]any{"path": "src/app.py"}},
		"context":   ctx,
	}, emptyLog, nil)
	if mcpResp["result"].(map[string]any)["decision"].(map[string]any)["action"] != "deny" {
		t.Fatalf("expected deny for call_mcp_tool(edit) before commit, got %#v", mcpResp)
	}

	okResp, _ := runInteractive(t, "guard.eval", map[string]any{
		"tool_name": "write", "args": map[string]any{"path": "src/app.py"}, "context": ctx,
	}, confirmLog, nil)
	if okResp["result"].(map[string]any)["decision"].(map[string]any)["action"] != "allow" {
		t.Fatalf("expected allow after commit, got %#v", okResp)
	}

	nonProdResp, nonProdCbs := runInteractive(t, "guard.eval", map[string]any{
		"tool_name": "edit", "args": map[string]any{"path": ".github/workflows/ci.yml"}, "context": ctx,
	}, emptyLog, nil)
	if nonProdResp["result"].(map[string]any)["decision"].(map[string]any)["action"] != "allow" || len(nonProdCbs) != 0 {
		t.Fatalf("expected allow for .github workflow with 0 callbacks, got %#v", nonProdResp)
	}

	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	guard, _ := manifest["guard"].(map[string]any)
	if needsTickets, ok := guard["needs_tickets"].(bool); !ok || needsTickets {
		t.Fatalf("expected guard.needs_tickets=false, got %#v", guard["needs_tickets"])
	}
	toolsRaw, _ := guard["trigger_tools"].([]any)
	toolSet := map[string]bool{}
	for _, item := range toolsRaw {
		if s, ok := item.(string); ok {
			toolSet[s] = true
		}
	}
	for _, req := range []string{"slot_edit", "slot_write", "slot_put", "slot_exec", "edit", "write", "put", "exec"} {
		if !toolSet[req] {
			t.Fatalf("expected %q in guard.trigger_tools, got %#v", req, toolsRaw)
		}
	}
}

func TestSDKAppContract(t *testing.T) {
	a := newApp()
	sdktest.RunContract(t, a, appMeta(), "app.json", appServeOpts(a)...)
}

func makeChangedFile(p string, added, removed []string) ChangedFile {
	raw := makePatch(p, added, removed)
	return ChangedFile{
		Path:      p,
		Additions: len(added),
		Status:    "modified",
		Patch:     raw["patch"].(string),
	}
}

func TestValidateTestWriterAddedAssertions(t *testing.T) {
	twSHA := strings.Repeat("a", 40)
	baseSHA := strings.Repeat("0", 40)
	headSHA := strings.Repeat("b", 40)
	baseCommits := []CommitInfo{
		{SHA: twSHA, Message: "[test-writer] update tests", Parents: []string{baseSHA}},
		{SHA: headSHA, Message: "feat: implement", Parents: []string{twSHA}},
	}

	cases := []struct {
		name               string
		baseToT            []ChangedFile
		tToHead            []ChangedFile
		wantValid          bool
		wantAddedAsserts   int
		wantReasonExact    string
		wantReasonContains string
	}{
		{
			name: "deletes more assertions than it adds",
			baseToT: []ChangedFile{
				makeChangedFile(
					"tests/test_example.py",
					[]string{"assert new_1 == 1", "assert new_2 == 2"},
					[]string{"assert old_1 == 1", "assert old_2 == 2", "assert old_3 == 3", "assert old_4 == 4", "assert old_5 == 5"},
				),
			},
			wantValid:        true,
			wantAddedAsserts: 2,
		},
		{
			name: "removes assertions with zero added",
			baseToT: []ChangedFile{
				makeChangedFile(
					"tests/test_example.py",
					[]string{"pass"},
					[]string{"assert old_1 == 1", "assert old_2 == 2", "assert old_3 == 3"},
				),
			},
			wantValid:       false,
			wantReasonExact: "[test-writer] must add >= 1 non-commented assertion",
		},
		{
			name: "post-test-writer commit decreases assertions",
			baseToT: []ChangedFile{
				makeChangedFile(
					"tests/test_example.py",
					[]string{"def test_ok():", "    assert 1 == 1"},
					nil,
				),
			},
			tToHead: []ChangedFile{
				makeChangedFile(
					"tests/test_example.py",
					[]string{"    pass"},
					[]string{"    assert 1 == 1"},
				),
			},
			wantValid:          false,
			wantReasonContains: "post-[test-writer] decreased assertions",
		},
		{
			name: "context line assertion does not satisfy zero added assertions",
			baseToT: []ChangedFile{
				{
					Path:      "tests/test_example.py",
					Additions: 1,
					Status:    "modified",
					Patch: strings.Join([]string{
						"@@ -1,2 +1,2 @@",
						"     assert 1 == 1",
						"-    assert old_1 == 1",
						"+    pass",
					}, "\n"),
				},
			},
			wantValid:       false,
			wantReasonExact: "[test-writer] must add >= 1 non-commented assertion",
		},
		{
			name: "counts only added assertions when context line has assertion",
			baseToT: []ChangedFile{
				{
					Path:      "tests/test_example.py",
					Additions: 1,
					Status:    "modified",
					Patch: strings.Join([]string{
						"@@ -1,2 +1,2 @@",
						"     assert 1 == 1",
						"-    assert old_1 == 1",
						"+    assert new_1 == 1",
					}, "\n"),
				},
			},
			wantValid:        true,
			wantAddedAsserts: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := validateTestWriter(baseCommits, tc.baseToT, tc.tToHead, nil)
			if got.Valid != tc.wantValid {
				t.Fatalf("Valid = %v, want %v (reason=%q added=%d)", got.Valid, tc.wantValid, got.Reason, got.AddedAssertions)
			}
			if tc.wantValid && got.AddedAssertions != tc.wantAddedAsserts {
				t.Fatalf("AddedAssertions = %d, want %d", got.AddedAssertions, tc.wantAddedAsserts)
			}
			if tc.wantReasonExact != "" && got.Reason != tc.wantReasonExact {
				t.Fatalf("Reason = %q, want %q", got.Reason, tc.wantReasonExact)
			}
			if tc.wantReasonContains != "" && !strings.Contains(got.Reason, tc.wantReasonContains) {
				t.Fatalf("Reason = %q, want substring %q", got.Reason, tc.wantReasonContains)
			}
		})
	}
}
