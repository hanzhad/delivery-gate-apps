package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk/sdktest"
)

func runFrames(t *testing.T, frames []map[string]any) []map[string]any {
	t.Helper()
	var inBuf bytes.Buffer
	for _, f := range frames {
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		inBuf.Write(b)
		inBuf.WriteByte('\n')
	}
	var outBuf bytes.Buffer
	if err := newApp().ServeStdio(&inBuf, &outBuf); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	var resps []map[string]any
	for _, ln := range strings.Split(outBuf.String(), "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("unmarshal response %q: %v", ln, err)
		}
		resps = append(resps, m)
	}
	return resps
}

func requireMap(t *testing.T, v any, label string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s: expected map, got %T (%v)", label, v, v)
	}
	return m
}

func requireSlice(t *testing.T, v any, label string) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("%s: expected slice, got %T (%v)", label, v, v)
	}
	return s
}

func TestDiffTextFindingsAndTighten(t *testing.T) {
	diff := "" +
		"diff --git a/src/a.py b/src/a.py\n" +
		"--- a/src/a.py\n" +
		"+++ b/src/a.py\n" +
		"@@ -1 +1,3 @@\n" +
		"+breakpoint()\n" +
		"+assert True\n" +
		"diff --git a/src/b.py b/src/b.py\n" +
		"--- a/src/b.py\n" +
		"+++ b/src/b.py\n" +
		"@@ -1 +1,2 @@\n" +
		"+x = 1\n"

	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		{"api_version": 1, "id": 2, "method": "action.describe", "params": map[string]any{}},
		{
			"api_version": 1, "id": 3, "method": "action.run",
			"params": map[string]any{
				"action":    "run",
				"event":     map[string]any{"options": map[string]any{"require_clean": true, "max_files": 1}},
				"diff_text": diff,
			},
		},
		{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d not ok: %v", i, r)
		}
	}

	desc := requireMap(t, resps[1]["result"], "describe")
	runAction := requireMap(t, requireMap(t, desc["actions"], "actions")["run"], "run action")
	if ro, _ := runAction["read_only"].(bool); !ro {
		t.Fatalf("expected run.read_only=true, got %v", runAction)
	}

	runRes := requireMap(t, resps[2]["result"], "runRes")
	if runRes["decision"] != "tighten" {
		t.Fatalf("expected decision=tighten, got %v", runRes)
	}
	verdict := requireMap(t, runRes["verdict"], "verdict")
	findings := requireSlice(t, requireMap(t, verdict["details"], "details")["self_review_findings"], "findings")
	if len(findings) != 3 {
		t.Fatalf("expected 3 findings, got %v", findings)
	}
	if !strings.Contains(findings[0].(string), "max_files=1") {
		t.Fatalf("expected max_files=1 finding, got %v", findings[0])
	}
	if !strings.Contains(findings[1].(string), "debug leftover") {
		t.Fatalf("expected debug leftover finding, got %v", findings[1])
	}
	if !strings.Contains(findings[2].(string), "empty assertion") {
		t.Fatalf("expected empty assertion finding, got %v", findings[2])
	}
}

func TestGitDiffFallbackWhenDiffTextIsNull(t *testing.T) {
	tmp := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", tmp}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	appJS := filepath.Join(tmp, "app.js")
	if err := os.WriteFile(appJS, []byte("const x = 1;\n"), 0o644); err != nil {
		t.Fatalf("write app.js: %v", err)
	}
	runGit("add", "app.js")
	runGit("commit", "-m", "init")
	if err := os.WriteFile(appJS, []byte("console.log('hi');\n"), 0o644); err != nil {
		t.Fatalf("update app.js: %v", err)
	}

	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"config": map[string]any{"project_root": tmp}}},
		{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action":    "run",
				"event":     map[string]any{"base_branch": "main", "options": map[string]any{"require_clean": false}},
				"diff_text": nil,
			},
		},
		{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	})
	if ok, _ := resps[1]["ok"].(bool); !ok {
		t.Fatalf("expected ok response, got %v", resps[1])
	}
	res := requireMap(t, resps[1]["result"], "result")
	if res["decision"] != "continue" {
		t.Fatalf("expected continue, got %v", res)
	}
	if reason, _ := res["reason"].(string); !strings.Contains(reason, "debug leftover") {
		t.Fatalf("expected debug leftover in reason, got %q", reason)
	}
}

func TestVersionDefaultRequireCleanAndOptionMerging(t *testing.T) {
	diff := "" +
		"diff --git a/src/a.py b/src/a.py\n" +
		"--- a/src/a.py\n+++ b/src/a.py\n@@ -1 +1,2 @@\n+breakpoint()\n" +
		"diff --git a/src/b.py b/src/b.py\n" +
		"--- a/src/b.py\n+++ b/src/b.py\n@@ -1 +1,2 @@\n+x = 1\n"

	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"config": map[string]any{"options": map[string]any{"max_files": 1}}}},
		{"api_version": 1, "id": 2, "method": "action.run", "params": map[string]any{"action": "run", "event": map[string]any{}, "diff_text": diff}},
		{"api_version": 1, "id": 3, "method": "action.run", "params": map[string]any{"action": "run", "event": map[string]any{"options": map[string]any{"require_clean": false}}, "diff_text": diff}},
		{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d not ok: %v", i, r)
		}
	}
	initRes := requireMap(t, resps[0]["result"], "init")
	if initRes["version"] != "0.3.0" {
		t.Fatalf("expected version 0.3.0, got %v", initRes["version"])
	}

	tightened := requireMap(t, resps[1]["result"], "tightened")
	if tightened["decision"] != "tighten" {
		t.Fatalf("expected tighten, got %v", tightened)
	}
	verdict := requireMap(t, tightened["verdict"], "verdict")
	if verdict["status"] != "FIX_FINDINGS" || verdict["exit_code"] != float64(3) {
		t.Fatalf("unexpected verdict: %v", verdict)
	}
	tFindings := requireSlice(t, requireMap(t, verdict["details"], "details")["self_review_findings"], "findings")
	if len(tFindings) != 2 {
		t.Fatalf("expected 2 findings, got %v", tFindings)
	}

	continued := requireMap(t, resps[2]["result"], "continued")
	if continued["decision"] != "continue" {
		t.Fatalf("expected continue, got %v", continued)
	}
	cFindings := requireSlice(t, continued["findings"], "findings")
	if len(cFindings) != 2 {
		t.Fatalf("expected 2 findings, got %v", cFindings)
	}
}

func TestPRChangedFilesFallbackAndIgnoresComments(t *testing.T) {
	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"config": map[string]any{"project_root": "/nonexistent/repo"}}},
		{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action":    "run",
				"diff_text": nil,
				"event": map[string]any{
					"pr": map[string]any{
						"changed_files": []map[string]any{
							{"path": "src/app.js", "patch": "@@ -1 +1,2 @@\n+console.log('hi')\n"},
						},
					},
				},
			},
		},
		{
			"api_version": 1, "id": 3, "method": "action.run",
			"params": map[string]any{
				"action": "run",
				"diff_text": "" +
					"diff --git a/src/c.py b/src/c.py\n" +
					"--- a/src/c.py\n+++ b/src/c.py\n@@ -1 +1,4 @@\n" +
					"+# console.log('ignored')\n" +
					"+# breakpoint()\n" +
					"+// debugger;\n" +
					"diff --git a/src/d.js b/src/d.js\n" +
					"--- a/src/d.js\n+++ b/src/d.js\n@@ -1 +1,2 @@\n" +
					"+/* console.debug('ignored') */\n",
				"event": map[string]any{},
			},
		},
		{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d not ok: %v", i, r)
		}
	}

	r1 := requireMap(t, resps[1]["result"], "r1")
	if r1["decision"] != "tighten" || requireMap(t, r1["verdict"], "v")["status"] != "FIX_FINDINGS" {
		t.Fatalf("expected tighten FIX_FINDINGS, got %v", r1)
	}
	r2 := requireMap(t, resps[2]["result"], "r2")
	if r2["decision"] != "continue" || len(requireSlice(t, r2["findings"], "f")) != 0 {
		t.Fatalf("expected continue with 0 findings, got %v", r2)
	}
}

func TestTokenScanIgnoresStringsAndCatchesRealCode(t *testing.T) {
	cleanDiff := "" +
		"diff --git a/src/strings.py b/src/strings.py\n" +
		"--- a/src/strings.py\n+++ b/src/strings.py\n@@ -1 +1,7 @@\n" +
		"+msg = 'breakpoint()'\n" +
		"+js_msg = \"console.log('hi')\"\n" +
		"+pdb_msg = \"pdb.set_trace()\"\n" +
		"+assert_msg = \"assert True\"\n" +
		"+\\\"\\\"\\\"Docstring mentioning breakpoint() and assert True.\\\"\\\"\\\"\n" +
		"diff --git a/src/strings.js b/src/strings.js\n" +
		"--- a/src/strings.js\n+++ b/src/strings.js\n@@ -1 +1,4 @@\n" +
		"+const a = \"console.log(1)\";\n" +
		"+const b = 'debugger;';\n" +
		"+const c = `console.debug('x')`;\n"
	cleanDiff = strings.ReplaceAll(cleanDiff, `\"\"\"`, `"""`)

	dirtyHunk := "" +
		"diff --git a/src/partial.py b/src/partial.py\n" +
		"--- a/src/partial.py\n+++ b/src/partial.py\n@@ -10 +10,3 @@\n" +
		"+    if cond:\n" +
		"+        breakpoint()\n" +
		"+        self.assertTrue(True)\n"

	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		{"api_version": 1, "id": 2, "method": "action.run", "params": map[string]any{"action": "run", "event": map[string]any{}, "diff_text": cleanDiff}},
		{"api_version": 1, "id": 3, "method": "action.run", "params": map[string]any{"action": "run", "event": map[string]any{}, "diff_text": dirtyHunk}},
		{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d not ok: %v", i, r)
		}
	}

	r1 := requireMap(t, resps[1]["result"], "clean")
	if r1["decision"] != "continue" || len(requireSlice(t, r1["findings"], "f")) != 0 {
		t.Fatalf("expected clean continue, got %v", r1)
	}
	r2 := requireMap(t, resps[2]["result"], "dirty")
	if r2["decision"] != "tighten" {
		t.Fatalf("expected tighten, got %v", r2)
	}
	findings := requireSlice(t, requireMap(t, requireMap(t, r2["verdict"], "v")["details"], "d")["self_review_findings"], "findings")
	if len(findings) != 2 {
		t.Fatalf("expected 2 findings, got %v", findings)
	}
	if !strings.Contains(findings[0].(string), "debug leftover") || !strings.Contains(findings[1].(string), "empty assertion") {
		t.Fatalf("unexpected findings: %v", findings)
	}
}

func TestIgnorePathsDisabledRulesAndValidation(t *testing.T) {
	diff := "" +
		"diff --git a/tests/fixtures.py b/tests/fixtures.py\n" +
		"--- a/tests/fixtures.py\n+++ b/tests/fixtures.py\n@@ -1 +1,2 @@\n" +
		"+breakpoint()\n" +
		"diff --git a/src/mod.py b/src/mod.py\n" +
		"--- a/src/mod.py\n+++ b/src/mod.py\n@@ -1 +1,3 @@\n" +
		"+breakpoint()\n" +
		"+assert True\n"

	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action":    "run",
				"event":     map[string]any{"options": map[string]any{"ignore_paths": []string{"tests/**"}, "disabled_rules": []string{"debug_leftover"}}},
				"diff_text": diff,
			},
		},
		{
			"api_version": 1, "id": 3, "method": "action.run",
			"params": map[string]any{
				"action":    "run",
				"event":     map[string]any{"options": map[string]any{"max_files": 1, "ignore_paths": []string{"tests/**", "src/**"}, "disabled_rules": []string{"max_files"}}},
				"diff_text": diff,
			},
		},
		{"api_version": 1, "id": 4, "method": "action.run", "params": map[string]any{"action": "nope", "event": map[string]any{}}},
		{"api_version": 1, "id": 5, "method": "action.run", "params": map[string]any{"action": "run", "event": map[string]any{"options": map[string]any{"disabled_rules": []string{"bogus"}}}, "diff_text": ""}},
		{"api_version": 1, "id": 6, "method": "action.run", "params": map[string]any{"action": "run", "event": map[string]any{"options": map[string]any{"ignore_paths": "tests/**"}}, "diff_text": ""}},
		{"api_version": 1, "id": 7, "method": "shutdown", "params": map[string]any{}},
	})

	r1 := requireMap(t, resps[1]["result"], "r1")
	if r1["decision"] != "tighten" {
		t.Fatalf("expected tighten, got %v", r1)
	}
	f1 := requireSlice(t, requireMap(t, requireMap(t, r1["verdict"], "v")["details"], "d")["self_review_findings"], "f1")
	if len(f1) != 1 || f1[0] != "src/mod.py: empty assertion" {
		t.Fatalf("unexpected f1: %v", f1)
	}

	r2 := requireMap(t, resps[2]["result"], "r2")
	if r2["decision"] != "continue" || len(requireSlice(t, r2["findings"], "f2")) != 0 {
		t.Fatalf("expected continue with 0 findings, got %v", r2)
	}

	if ok, _ := resps[3]["ok"].(bool); ok || requireMap(t, resps[3]["error"], "err")["code"] != "UNKNOWN_ACTION" {
		t.Fatalf("expected UNKNOWN_ACTION, got %v", resps[3])
	}
	if ok, _ := resps[4]["ok"].(bool); ok {
		t.Fatalf("expected error for unknown disabled_rules, got %v", resps[4])
	}
	if ok, _ := resps[5]["ok"].(bool); ok {
		t.Fatalf("expected error for non-list ignore_paths, got %v", resps[5])
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newApp()
	})
}
