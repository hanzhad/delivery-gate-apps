package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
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
	a := newApp()
	if err := sdk.Serve(context.Background(), a, appMeta(), &inBuf, &outBuf, appServeOpts(a)...); err != nil {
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

func TestInitializeHealthAndBypassMarker(t *testing.T) {
	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "diff-budget"}},
		{"api_version": 1, "id": 2, "method": "reviewer.health", "params": map[string]any{}},
		{"api_version": 1, "id": 3, "method": "reviewer.format_rollup_bypass_marker", "params": map[string]any{}},
		{"api_version": 1, "id": 4, "method": "action.describe", "params": map[string]any{}},
		{"api_version": 1, "id": 5, "method": "shutdown", "params": map[string]any{}},
	})
	if len(resps) != 5 {
		t.Fatalf("expected 5 responses, got %d", len(resps))
	}
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d not ok: %v", i, r)
		}
	}

	initRes := requireMap(t, resps[0]["result"], "init result")
	provides := requireSlice(t, initRes["provides"], "provides")
	if len(provides) != 2 || provides[0] != "hooks" || provides[1] != "reviewer" {
		t.Fatalf("unexpected provides: %v", provides)
	}
	caps := requireSlice(t, initRes["capabilities"], "capabilities")
	if len(caps) != 1 || caps[0] != "diff_check" {
		t.Fatalf("unexpected capabilities: %v", caps)
	}
	if prio, _ := initRes["priority"].(float64); prio != 10 {
		t.Fatalf("expected priority 10, got %v", initRes["priority"])
	}

	healthRes := requireMap(t, resps[1]["result"], "health result")
	dbHealth := requireMap(t, healthRes["diff_budget"], "diff_budget health")
	if enabled, _ := dbHealth["enabled"].(bool); !enabled {
		t.Fatalf("expected diff_budget.enabled=true, got %v", dbHealth)
	}

	markerRes := requireMap(t, resps[2]["result"], "marker result")
	if val, exists := markerRes["marker"]; !exists || val != nil {
		t.Fatalf("expected marker: nil, got %v", markerRes)
	}

	descRes := requireMap(t, resps[3]["result"], "describe result")
	actions := requireMap(t, descRes["actions"], "actions")
	checkAction := requireMap(t, actions["check"], "check action")
	if ro, _ := checkAction["read_only"].(bool); !ro {
		t.Fatalf("expected check.read_only=true, got %v", checkAction)
	}
}

func TestReviewerEvaluateCleanRefusedSizeAndRollup(t *testing.T) {
	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		{
			"api_version": 1, "id": 2, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr": map[string]any{
					"changed_files": []map[string]any{
						{"path": "src/app.py", "additions": 2, "deletions": 0, "added_bytes": 20},
						{"path": "tests/test_app.py", "additions": 4, "deletions": 0, "added_bytes": 40},
						{"path": "docs/guide.md", "additions": 2000, "deletions": 0, "added_bytes": 4096},
					},
				},
				"context": map[string]any{},
			},
		},
		{
			"api_version": 1, "id": 3, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr": map[string]any{
					"changed_files": []map[string]any{
						{"path": "src/big.py", "additions": 5, "deletions": 1, "added_bytes": 100},
						{"path": "src/small.py", "additions": 2, "deletions": 0, "added_bytes": 20},
					},
				},
				"context": map[string]any{"options": map[string]any{"max_prod_lines": 6}},
			},
		},
		{
			"api_version": 1, "id": 4, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr": map[string]any{
					"changed_files": []map[string]any{
						{"path": "src/big.py", "additions": 999, "added_bytes": 50000},
					},
				},
				"context": map[string]any{"is_rollup": true},
			},
		},
		{
			"api_version": 1, "id": 5, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr": map[string]any{
					"changed_files": []map[string]any{
						{"path": "src/big.py", "additions": 999, "added_bytes": 50000},
					},
				},
				"context": map[string]any{"is_rollup": true, "options": map[string]any{"skip_on_rollup": false}},
			},
		},
		{"api_version": 1, "id": 6, "method": "shutdown", "params": map[string]any{}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d not ok: %v", i, r)
		}
	}

	clean := requireMap(t, resps[1]["result"], "clean")
	if clean["status"] != "CLEAN" {
		t.Fatalf("expected CLEAN, got %v", clean["status"])
	}
	cleanProd := requireMap(t, requireMap(t, requireMap(t, clean["details"], "details")["buckets"], "buckets")["prod"], "prod")
	if cleanProd["lines"] != float64(2) || cleanProd["bytes"] != float64(20) {
		t.Fatalf("unexpected prod bucket: %v", cleanProd)
	}

	exceeded := requireMap(t, resps[2]["result"], "exceeded")
	if exceeded["status"] != "REFUSED_SIZE" {
		t.Fatalf("expected REFUSED_SIZE, got %v", exceeded["status"])
	}
	exDetails := requireMap(t, exceeded["details"], "exceeded details")
	if exDetails["exceeded_bucket"] != "prod" {
		t.Fatalf("expected exceeded_bucket=prod, got %v", exDetails["exceeded_bucket"])
	}
	exProd := requireMap(t, requireMap(t, exDetails["buckets"], "buckets")["prod"], "prod")
	if exProd["lines"] != float64(7) || exProd["bytes"] != float64(120) {
		t.Fatalf("unexpected exceeded prod bucket: %v", exProd)
	}
	topFiles := requireSlice(t, exDetails["top_files"], "top_files")
	if len(topFiles) == 0 || requireMap(t, topFiles[0], "top_files[0]")["path"] != "src/big.py" {
		t.Fatalf("expected top_files[0].path=src/big.py, got %v", topFiles)
	}

	rollup := requireMap(t, resps[3]["result"], "rollup")
	if rollup["status"] != "CLEAN" || rollup["reason"] != "rollup" {
		t.Fatalf("expected CLEAN/rollup, got %v", rollup)
	}

	rollupChecked := requireMap(t, resps[4]["result"], "rollupChecked")
	if rollupChecked["status"] != "REFUSED_SIZE" {
		t.Fatalf("expected REFUSED_SIZE when skip_on_rollup=false, got %v", rollupChecked)
	}
}

func TestCustomGlobsAndActionCheckUnifiedDiff(t *testing.T) {
	diff := "" +
		"diff --git a/qa/smoke.py b/qa/smoke.py\n" +
		"--- a/qa/smoke.py\n" +
		"+++ b/qa/smoke.py\n" +
		"@@ -1 +1,3 @@\n" +
		"+assert 1 == 1\n" +
		"+assert 2 == 2\n" +
		"diff --git a/src/gen/out.py b/src/gen/out.py\n" +
		"--- a/src/gen/out.py\n" +
		"+++ b/src/gen/out.py\n" +
		"@@ -1 +1,3 @@\n" +
		"+x = 1\n" +
		"+y = 2\n" +
		"diff --git a/src/core.py b/src/core.py\n" +
		"--- a/src/core.py\n" +
		"+++ b/src/core.py\n" +
		"@@ -1 +1,3 @@\n" +
		"+a = 1\n" +
		"+b = 2\n"

	parsed := parseUnifiedDiff(diff)
	if len(parsed) != 3 {
		t.Fatalf("expected 3 parsed files, got %d", len(parsed))
	}

	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"diff_text": diff,
				"event": map[string]any{
					"options": map[string]any{
						"max_prod_lines":  2,
						"test_globs":      []string{"qa/**"},
						"generated_globs": []string{"src/gen/**"},
					},
				},
			},
		},
		{
			"api_version": 1, "id": 3, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"diff_text": diff,
				"event":     map[string]any{"options": map[string]any{"max_prod_lines": 2}},
			},
		},
		{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d not ok: %v", i, r)
		}
	}

	okRun := requireMap(t, resps[1]["result"], "okRun")
	if ok, _ := okRun["ok"].(bool); !ok || okRun["status"] != "OK" || okRun["decision"] != "continue" {
		t.Fatalf("unexpected okRun: %v", okRun)
	}
	okBuckets := requireMap(t, okRun["buckets"], "okBuckets")
	for _, b := range []string{"prod", "test", "zero"} {
		bm := requireMap(t, okBuckets[b], b)
		if bm["lines"] != float64(2) {
			t.Fatalf("expected bucket %s lines=2, got %v", b, bm["lines"])
		}
	}

	failRun := requireMap(t, resps[2]["result"], "failRun")
	if ok, _ := failRun["ok"].(bool); ok {
		t.Fatalf("expected failRun.ok=false, got true")
	}
	if failRun["exit_code"] != float64(5) || failRun["status"] != "PR_TOO_LARGE" || failRun["decision"] != "tighten" {
		t.Fatalf("unexpected failRun: %v", failRun)
	}
	if failRun["exceeded_bucket"] != "prod" {
		t.Fatalf("expected exceeded_bucket=prod, got %v", failRun["exceeded_bucket"])
	}
	verdict := requireMap(t, failRun["verdict"], "verdict")
	if verdict["status"] != "PR_TOO_LARGE" || verdict["exit_code"] != float64(5) {
		t.Fatalf("unexpected verdict: %v", verdict)
	}
}

func TestValidationAndUnknownAction(t *testing.T) {
	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		{"api_version": 1, "id": 2, "method": "action.run", "params": map[string]any{"action": "nope", "event": map[string]any{}}},
		{"api_version": 1, "id": 3, "method": "reviewer.evaluate", "params": map[string]any{"pr": map[string]any{"changed_files": []any{}}, "context": map[string]any{"options": map[string]any{"max_prod_lines": -1}}}},
		{"api_version": 1, "id": 4, "method": "reviewer.evaluate", "params": map[string]any{"pr": map[string]any{"changed_files": []any{}}, "context": map[string]any{"options": map[string]any{"max_prod_lines": true}}}},
		{"api_version": 1, "id": 5, "method": "reviewer.evaluate", "params": map[string]any{"pr": map[string]any{"changed_files": []any{}}, "context": map[string]any{"options": map[string]any{"test_globs": "qa/**"}}}},
		{"api_version": 1, "id": 6, "method": "reviewer.evaluate", "params": map[string]any{"pr": map[string]any{"changed_files": []any{}}, "context": map[string]any{"options": map[string]any{"test_globs": []string{""}}}}},
		{"api_version": 1, "id": 7, "method": "reviewer.evaluate", "params": map[string]any{"context": map[string]any{}}},
		{"api_version": 1, "id": 8, "method": "shutdown", "params": map[string]any{}},
	})
	if len(resps) != 8 {
		t.Fatalf("expected 8 responses, got %d", len(resps))
	}

	unknownErr := requireMap(t, resps[1]["error"], "unknown action error")
	if unknownErr["code"] != "UNKNOWN_ACTION" {
		t.Fatalf("expected UNKNOWN_ACTION, got %v", unknownErr)
	}
	for _, idx := range []int{2, 3, 4, 5, 6} {
		if ok, _ := resps[idx]["ok"].(bool); ok {
			t.Fatalf("expected error for frame %d, got ok: %v", idx, resps[idx])
		}
	}
}

func TestActionCheckFallsBackToChangedFilesAndRollup(t *testing.T) {
	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "diff-budget"}},
		{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"diff_text": nil,
				"event": map[string]any{
					"pr":      map[string]any{"changed_files": []map[string]any{{"path": "src/big.py", "additions": 5, "deletions": 0, "added_bytes": 100}}},
					"options": map[string]any{"max_prod_lines": 3},
				},
			},
		},
		{
			"api_version": 1, "id": 3, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"diff_text": nil,
				"event": map[string]any{
					"pr":      map[string]any{"changed_files": []map[string]any{{"path": "src/ok.py", "additions": 2, "deletions": 0, "added_bytes": 20}}},
					"options": map[string]any{"max_prod_lines": 3},
				},
			},
		},
		{
			"api_version": 1, "id": 4, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"diff_text": nil,
				"event": map[string]any{
					"is_rollup": true,
					"pr":        map[string]any{"changed_files": []map[string]any{{"path": "src/big.py", "additions": 999, "added_bytes": 50000}}},
				},
			},
		},
		{
			"api_version": 1, "id": 5, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"diff_text": nil,
				"event": map[string]any{
					"is_rollup": true,
					"pr":        map[string]any{"changed_files": []map[string]any{{"path": "src/big.py", "additions": 999, "added_bytes": 50000}}},
					"options":   map[string]any{"skip_on_rollup": false},
				},
			},
		},
		{"api_version": 1, "id": 6, "method": "shutdown", "params": map[string]any{}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d not ok: %v", i, r)
		}
	}

	exceeded := requireMap(t, resps[1]["result"], "exceeded")
	if ok, _ := exceeded["ok"].(bool); ok || exceeded["status"] != "PR_TOO_LARGE" || exceeded["decision"] != "tighten" {
		t.Fatalf("unexpected exceeded: %v", exceeded)
	}
	exProd := requireMap(t, requireMap(t, exceeded["buckets"], "buckets")["prod"], "prod")
	if exProd["lines"] != float64(5) || exProd["bytes"] != float64(100) {
		t.Fatalf("unexpected prod bucket: %v", exProd)
	}

	okRes := requireMap(t, resps[2]["result"], "okRes")
	if ok, _ := okRes["ok"].(bool); !ok || okRes["status"] != "OK" || okRes["decision"] != "continue" {
		t.Fatalf("unexpected okRes: %v", okRes)
	}

	rollupSkip := requireMap(t, resps[3]["result"], "rollupSkip")
	if ok, _ := rollupSkip["ok"].(bool); !ok || rollupSkip["status"] != "OK" || rollupSkip["reason"] != "rollup" {
		t.Fatalf("unexpected rollupSkip: %v", rollupSkip)
	}

	rollupFail := requireMap(t, resps[4]["result"], "rollupFail")
	if ok, _ := rollupFail["ok"].(bool); ok || rollupFail["status"] != "PR_TOO_LARGE" || rollupFail["decision"] != "tighten" {
		t.Fatalf("unexpected rollupFail: %v", rollupFail)
	}
}

func TestDefaultByteLimitsAndBuckets(t *testing.T) {
	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		{
			"api_version": 1, "id": 2, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr": map[string]any{
					"changed_files": []map[string]any{
						{"path": "src/app.py", "additions": 200, "added_bytes": 40000},
						{"path": "tests/test_app.py", "additions": 400, "added_bytes": 100000},
						{"path": "go.sum", "additions": 5000, "added_bytes": 1000000},
					},
				},
				"context": map[string]any{},
			},
		},
		{
			"api_version": 1, "id": 3, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr":      map[string]any{"changed_files": []map[string]any{{"path": "src/app.py", "additions": 200, "added_bytes": 49153}}},
				"context": map[string]any{},
			},
		},
		{
			"api_version": 1, "id": 4, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr":      map[string]any{"changed_files": []map[string]any{{"path": "tests/test_app.py", "additions": 400, "added_bytes": 122881}}},
				"context": map[string]any{},
			},
		},
		{
			"api_version": 1, "id": 5, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr":      map[string]any{"changed_files": []map[string]any{{"path": "go.sum", "additions": 10, "added_bytes": 2097153}}},
				"context": map[string]any{},
			},
		},
		{"api_version": 1, "id": 6, "method": "shutdown", "params": map[string]any{}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d not ok: %v", i, r)
		}
	}

	if res := requireMap(t, resps[1]["result"], "clean"); res["status"] != "CLEAN" {
		t.Fatalf("expected CLEAN, got %v", res)
	}
	if res := requireMap(t, resps[2]["result"], "prod"); res["status"] != "REFUSED_SIZE" || requireMap(t, res["details"], "d")["exceeded_bucket"] != "prod" {
		t.Fatalf("expected prod REFUSED_SIZE, got %v", res)
	}
	if res := requireMap(t, resps[3]["result"], "test"); res["status"] != "REFUSED_SIZE" || requireMap(t, res["details"], "d")["exceeded_bucket"] != "test" {
		t.Fatalf("expected test REFUSED_SIZE, got %v", res)
	}
	if res := requireMap(t, resps[4]["result"], "zero"); res["status"] != "REFUSED_SIZE" || requireMap(t, res["details"], "d")["exceeded_bucket"] != "zero" {
		t.Fatalf("expected zero REFUSED_SIZE, got %v", res)
	}
}

func TestPatchFallbackBytesAndQuotedGitPaths(t *testing.T) {
	diff := "" +
		"diff --git \"a/src/caf\\303\\251.go\" \"b/src/caf\\303\\251.go\"\n" +
		"--- \"a/src/caf\\303\\251.go\"\n" +
		"+++ \"b/src/caf\\303\\251.go\"\n" +
		"@@ -0,0 +1,2 @@\n" +
		"+package cafe\n" +
		"+// ok\n"
	parsed := parseUnifiedDiff(diff)
	if len(parsed) != 1 {
		t.Fatalf("expected 1 file, got %d", len(parsed))
	}
	if parsed[0].Path != "src/café.go" {
		t.Fatalf("expected unquoted UTF-8 path src/café.go, got %q", parsed[0].Path)
	}
	if parsed[0].Additions != 2 || parsed[0].AddedBytes != len("package cafe")+len("// ok") {
		t.Fatalf("unexpected additions/bytes: %+v", parsed[0])
	}

	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		{
			"api_version": 1, "id": 2, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr": map[string]any{
					"changed_files": []map[string]any{
						{"path": "src/main.go", "additions": 2, "added_bytes": 0, "patch": "@@ -1,0 +1,2 @@\n+hello\n+world\n"},
					},
				},
				"context": map[string]any{},
			},
		},
		{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	})
	res := requireMap(t, resps[1]["result"], "patch fallback")
	prod := requireMap(t, requireMap(t, requireMap(t, res["details"], "d")["buckets"], "b")["prod"], "p")
	if prod["bytes"] != float64(10) {
		t.Fatalf("expected fallback added_bytes=10, got %v", prod["bytes"])
	}
}

func TestActionRunLocalGitDiffCheck(t *testing.T) {
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	repoDir := t.TempDir()
	runGit(repoDir, "init")
	runGit(repoDir, "config", "user.name", "Test User")
	runGit(repoDir, "config", "user.email", "test@example.com")

	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	runGit(repoDir, "add", "README.md")
	runGit(repoDir, "commit", "-m", "chore: initial commit")

	srcDir := filepath.Join(repoDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	committedContent := strings.Join([]string{
		"package src",
		"func a() int { return 1 }",
		"func b() int { return 2 }",
		"func c() int { return 3 }",
		"func d() int { return 4 }",
		"func e() int { return 5 }",
		"func f() int { return 6 }",
		"func g() int { return 7 }",
	}, "\n") + "\n"
	featureFile := filepath.Join(srcDir, "feature.go")
	if err := os.WriteFile(featureFile, []byte(committedContent), 0o644); err != nil {
		t.Fatalf("write feature.go: %v", err)
	}
	runGit(repoDir, "add", "src/feature.go")
	runGit(repoDir, "commit", "-m", "feat: add feature")

	// Add 8 uncommitted lines on top of HEAD.
	uncommittedContent := committedContent + strings.Join([]string{
		"func h() int { return 8 }",
		"func i() int { return 9 }",
		"func j() int { return 10 }",
		"func k() int { return 11 }",
		"func l() int { return 12 }",
		"func m() int { return 13 }",
		"func n() int { return 14 }",
		"func o() int { return 15 }",
	}, "\n") + "\n"
	if err := os.WriteFile(featureFile, []byte(uncommittedContent), 0o644); err != nil {
		t.Fatalf("update feature.go: %v", err)
	}

	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "diff-budget"}},
		{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action":  "check",
				"cwd":     repoDir,
				"options": map[string]any{"max_prod_lines": 5},
			},
		},
		{
			"api_version": 1, "id": 3, "method": "action.run",
			"params": map[string]any{
				"action":  "check",
				"cwd":     repoDir,
				"options": map[string]any{"max_prod_lines": 50},
			},
		},
		{
			"api_version": 1, "id": 4, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"cwd":       repoDir,
				"rev_range": "HEAD~1..HEAD",
				"options":   map[string]any{"max_prod_lines": 5},
			},
		},
		{"api_version": 1, "id": 5, "method": "shutdown", "params": map[string]any{}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("frame %d failed: %#v", i, r)
		}
	}

	over := requireMap(t, resps[1]["result"], "uncommitted over budget")
	if ok, _ := over["ok"].(bool); ok || over["status"] != "PR_TOO_LARGE" || over["decision"] != "tighten" || over["exceeded_bucket"] != "prod" {
		t.Fatalf("expected uncommitted diff to exceed prod budget, got %#v", over)
	}
	overProd := requireMap(t, requireMap(t, over["buckets"], "buckets")["prod"], "prod")
	if lines, _ := overProd["lines"].(float64); lines < 8 {
		t.Fatalf("expected >=8 prod lines from local git diff, got %#v", overProd)
	}

	within := requireMap(t, resps[2]["result"], "uncommitted within budget")
	if ok, _ := within["ok"].(bool); !ok || within["status"] != "OK" || within["decision"] != "continue" {
		t.Fatalf("expected uncommitted diff within budget to pass, got %#v", within)
	}
	withinProd := requireMap(t, requireMap(t, within["buckets"], "buckets")["prod"], "prod")
	if lines, _ := withinProd["lines"].(float64); lines < 8 {
		t.Fatalf("expected >=8 prod lines counted on passing local git diff, got %#v", withinProd)
	}

	revRange := requireMap(t, resps[3]["result"], "rev_range over budget")
	if ok, _ := revRange["ok"].(bool); ok || revRange["status"] != "PR_TOO_LARGE" || revRange["exceeded_bucket"] != "prod" {
		t.Fatalf("expected rev_range HEAD~1..HEAD to exceed prod budget, got %#v", revRange)
	}
	revProd := requireMap(t, requireMap(t, revRange["buckets"], "buckets")["prod"], "prod")
	if lines, _ := revProd["lines"].(float64); lines < 8 {
		t.Fatalf("expected >=8 prod lines from rev_range git diff, got %#v", revProd)
	}
}

func TestActionRunLocalGitDiffRejectsOptionLikeRevRange(t *testing.T) {
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	repoDir := t.TempDir()
	runGit(repoDir, "init")
	runGit(repoDir, "config", "user.name", "Test User")
	runGit(repoDir, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	runGit(repoDir, "add", "README.md")
	runGit(repoDir, "commit", "-m", "chore: initial commit")

	outFile := filepath.Join(t.TempDir(), "should-not-exist.txt")
	resps := runFrames(t, []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "diff-budget"}},
		{
			"api_version": 1, "id": 2, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"cwd":       repoDir,
				"rev_range": "--output=" + outFile,
			},
		},
		{
			"api_version": 1, "id": 3, "method": "action.run",
			"params": map[string]any{
				"action":    "check",
				"cwd":       repoDir,
				"rev_range": "--ext-diff",
			},
		},
		{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	})
	if ok, _ := resps[1]["ok"].(bool); ok {
		t.Fatalf("expected --output rev_range to fail, got %#v", resps[1])
	}
	if _, err := os.Stat(outFile); !os.IsNotExist(err) {
		t.Fatalf("expected %s not to be created, stat err=%v", outFile, err)
	}
	if ok, _ := resps[2]["ok"].(bool); ok {
		t.Fatalf("expected --ext-diff rev_range to fail, got %#v", resps[2])
	}
}

func TestSDKAppContract(t *testing.T) {
	a := newApp()
	sdktest.RunContract(t, a, appMeta(), "app.json", appServeOpts(a)...)
}
