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

func evalOne(t *testing.T, pr map[string]any, ctx map[string]any) map[string]any {
	t.Helper()
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "check-run"}},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.evaluate", "params": map[string]any{"pr": pr, "context": ctx}},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	if ok, _ := resps[1]["ok"].(bool); !ok {
		t.Fatalf("evaluate failed: %#v", resps[1])
	}
	return resps[1]["result"].(map[string]any)
}

func TestInitializeHealthAndBypassMarker(t *testing.T) {
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "ci"}},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.health", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 3, "method": "reviewer.format_rollup_bypass_marker", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	)
	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, got %d", len(resps))
	}
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d not ok: %#v", i, r)
		}
	}
	initRes := resps[0]["result"].(map[string]any)
	if initRes["name"] != "check-run" || initRes["version"] != "0.3.0" {
		t.Fatalf("unexpected init name/version: %#v", initRes)
	}
	provides, _ := initRes["provides"].([]any)
	if len(provides) != 1 || provides[0] != "reviewer" {
		t.Fatalf("expected provides=[reviewer], got %#v", provides)
	}
	if int(initRes["priority"].(float64)) != 20 {
		t.Fatalf("expected priority=20, got %#v", initRes["priority"])
	}
	cr := resps[1]["result"].(map[string]any)["check_run"].(map[string]any)
	if cr["registered"] != true || cr["enabled"] != true {
		t.Fatalf("unexpected health: %#v", cr)
	}
	if resps[2]["result"].(map[string]any)["marker"] != nil {
		t.Fatalf("expected nil marker, got %#v", resps[2]["result"])
	}
}

func TestRequireCIBehavior(t *testing.T) {
	ctx := map[string]any{"options": map[string]any{"require_ci": true}}

	noChecks := evalOne(t, map[string]any{"checks": []any{}}, ctx)
	if noChecks["status"] != "FINDINGS" || noChecks["verdict_status"] != "FIX_CI" {
		t.Fatalf("noChecks: got %#v", noChecks)
	}

	skippedOnly := evalOne(t, map[string]any{
		"checks": []any{map[string]any{"name": "ci", "status": "completed", "conclusion": "skipped"}},
	}, ctx)
	if skippedOnly["status"] != "FINDINGS" {
		t.Fatalf("skippedOnly: got %#v", skippedOnly)
	}

	waiting := evalOne(t, map[string]any{
		"checks": []any{map[string]any{"name": "ci", "status": "in_progress", "conclusion": nil}},
	}, ctx)
	if waiting["status"] != "WAIT" || waiting["verdict_status"] != "WAIT_CI" {
		t.Fatalf("waiting: got %#v", waiting)
	}

	failed := evalOne(t, map[string]any{
		"checks": []any{map[string]any{"name": "ci", "status": "completed", "conclusion": "timed_out"}},
	}, ctx)
	if failed["status"] != "FINDINGS" || failed["verdict_status"] != "FIX_CI" {
		t.Fatalf("failed: got %#v", failed)
	}

	passing := evalOne(t, map[string]any{
		"checks": []any{
			map[string]any{"name": "ci", "status": "completed", "conclusion": "success"},
			map[string]any{"name": "opt", "status": "completed", "conclusion": "skipped"},
		},
	}, ctx)
	if passing["status"] != "CLEAN" {
		t.Fatalf("passing: got %#v", passing)
	}
}

func TestRequireLintAndLintCheckSteps(t *testing.T) {
	noMatch := evalOne(t,
		map[string]any{"checks": []any{map[string]any{"name": "build", "status": "completed", "conclusion": "success"}}},
		map[string]any{"options": map[string]any{"require_lint": true}},
	)
	if noMatch["status"] != "FINDINGS" || noMatch["verdict_status"] != "FIX_CI" {
		t.Fatalf("noMatch: got %#v", noMatch)
	}

	regexMatch := evalOne(t,
		map[string]any{"checks": []any{map[string]any{"name": "Python Linter", "status": "completed", "conclusion": "success"}}},
		map[string]any{"options": map[string]any{"require_lint": true}},
	)
	if regexMatch["status"] != "CLEAN" {
		t.Fatalf("regexMatch: got %#v", regexMatch)
	}

	stepFail := evalOne(t,
		map[string]any{"checks": []any{map[string]any{
			"name": "ci", "status": "completed", "conclusion": "success",
			"steps": []any{map[string]any{"name": "ruff", "status": "completed", "conclusion": "failure"}},
		}}},
		map[string]any{"options": map[string]any{"require_lint": true, "lint_check": "ruff"}},
	)
	if stepFail["status"] != "FINDINGS" || stepFail["verdict_status"] != "FIX_CI" {
		t.Fatalf("stepFail: got %#v", stepFail)
	}

	stepOK := evalOne(t,
		map[string]any{"checks": []any{map[string]any{
			"name": "ci", "status": "completed", "conclusion": "success",
			"steps": []any{map[string]any{"name": "ruff", "status": "completed", "conclusion": "success"}},
		}}},
		map[string]any{"options": map[string]any{"require_lint": true, "lint_check": "ruff"}},
	)
	if stepOK["status"] != "CLEAN" {
		t.Fatalf("stepOK: got %#v", stepOK)
	}
}

func TestNamesNameAndAllowCommitStatus(t *testing.T) {
	checks := []any{
		map[string]any{"name": "legacy-status", "status": "completed", "conclusion": "failure", "is_commit_status": true},
		map[string]any{"name": "unit", "status": "completed", "conclusion": "success"},
		map[string]any{
			"name": "e2e", "status": "completed", "conclusion": "success",
			"steps": []any{map[string]any{"name": "smoke", "conclusion": "failure"}},
		},
	}

	ignored := evalOne(t, map[string]any{"checks": checks}, map[string]any{"options": map[string]any{"require_ci": true, "allow_commit_status": false}})
	if ignored["status"] != "CLEAN" {
		t.Fatalf("ignored: got %#v", ignored)
	}

	included := evalOne(t, map[string]any{"checks": checks}, map[string]any{"options": map[string]any{"require_ci": true, "allow_commit_status": true}})
	if included["status"] != "FINDINGS" {
		t.Fatalf("included: got %#v", included)
	}

	namedOK := evalOne(t, map[string]any{"checks": checks}, map[string]any{"options": map[string]any{"names": []any{"unit"}, "name": "e2e"}})
	if namedOK["status"] != "CLEAN" {
		t.Fatalf("namedOK: got %#v", namedOK)
	}

	namedWait := evalOne(t, map[string]any{"checks": checks}, map[string]any{"options": map[string]any{"names": []any{"unit", "missing"}}})
	if namedWait["status"] != "WAIT" || namedWait["verdict_status"] != "WAIT_CI" || namedWait["reason"] != "wait:missing" {
		t.Fatalf("namedWait: got %#v", namedWait)
	}

	namedStepFail := evalOne(t, map[string]any{"checks": checks}, map[string]any{"options": map[string]any{"name": "smoke"}})
	if namedStepFail["status"] != "FINDINGS" || namedStepFail["reason"] != "failed:smoke" {
		t.Fatalf("namedStepFail: got %#v", namedStepFail)
	}
}

func TestHealthReturnsActiveConfigSummary(t *testing.T) {
	defResps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "ci"}},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.health", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	defSummary := defResps[1]["result"].(map[string]any)["check_run"].(map[string]any)
	if defSummary["require_ci"] != false || defSummary["require_lint"] != false || defSummary["allow_commit_status"] != false {
		t.Fatalf("unexpected default summary: %#v", defSummary)
	}
	if names, _ := defSummary["names"].([]any); len(names) != 0 {
		t.Fatalf("expected empty names, got %#v", defSummary["names"])
	}

	cfgResps := runFrames(t,
		map[string]any{
			"api_version": 1, "id": 1, "method": "initialize",
			"params": map[string]any{
				"app": "ci",
				"config": map[string]any{
					"options": map[string]any{
						"require_ci":          true,
						"require_lint":        true,
						"names":               []any{"unit", "e2e"},
						"allow_commit_status": true,
					},
				},
			},
		},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.health", "params": map[string]any{}},
		map[string]any{
			"api_version": 1, "id": 3, "method": "reviewer.health",
			"params": map[string]any{
				"options": map[string]any{
					"require_ci":          false,
					"require_lint":        true,
					"names":               []any{"ruff"},
					"allow_commit_status": false,
				},
			},
		},
		map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	)
	initSum := cfgResps[1]["result"].(map[string]any)["check_run"].(map[string]any)
	if initSum["require_ci"] != true || initSum["require_lint"] != true || initSum["allow_commit_status"] != true {
		t.Fatalf("unexpected init summary: %#v", initSum)
	}
	initNames := initSum["names"].([]any)
	if len(initNames) != 2 || initNames[0] != "unit" || initNames[1] != "e2e" {
		t.Fatalf("unexpected init names: %#v", initNames)
	}

	ovrSum := cfgResps[2]["result"].(map[string]any)["check_run"].(map[string]any)
	if ovrSum["require_ci"] != false || ovrSum["require_lint"] != true || ovrSum["allow_commit_status"] != false {
		t.Fatalf("unexpected override summary: %#v", ovrSum)
	}
	ovrNames := ovrSum["names"].([]any)
	if len(ovrNames) != 1 || ovrNames[0] != "ruff" {
		t.Fatalf("unexpected override names: %#v", ovrNames)
	}
}

func TestEmptyChecksWithoutExplicitOptionsAndMissingPR(t *testing.T) {
	emptyRes := evalOne(t, map[string]any{"checks": []any{}}, map[string]any{})
	if emptyRes["status"] != "WAIT" || emptyRes["reason"] != "wait:no checks" {
		t.Fatalf("emptyRes: got %#v", emptyRes)
	}

	filteredEmpty := evalOne(t,
		map[string]any{"checks": []any{map[string]any{"name": "legacy-status", "status": "completed", "conclusion": "success", "is_commit_status": true}}},
		map[string]any{"options": map[string]any{"allow_commit_status": false}},
	)
	if filteredEmpty["status"] != "WAIT" {
		t.Fatalf("filteredEmpty: got %#v", filteredEmpty)
	}

	passing := evalOne(t,
		map[string]any{"checks": []any{map[string]any{"name": "ci", "status": "completed", "conclusion": "success"}}},
		map[string]any{},
	)
	if passing["status"] != "CLEAN" {
		t.Fatalf("passing: got %#v", passing)
	}

	failedDefault := evalOne(t,
		map[string]any{"checks": []any{map[string]any{"name": "ci", "status": "completed", "conclusion": "failure"}}},
		map[string]any{},
	)
	if failedDefault["status"] != "FINDINGS" || failedDefault["reason"] != "failed:ci" {
		t.Fatalf("failedDefault: got %#v", failedDefault)
	}

	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "check-run"}},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.evaluate", "params": map[string]any{"context": map[string]any{}}},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	if ok, _ := resps[1]["ok"].(bool); ok {
		t.Fatalf("expected error on missing pr, got %#v", resps[1])
	}
}

func TestManifestMigrationAndVersion(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	if mf["name"] != "check-run" || mf["kind"] != "reviewer" || int(mf["priority"].(float64)) != 20 {
		t.Fatalf("unexpected manifest header: %#v", mf)
	}
	mig := mf["migration"].(map[string]any)
	if mig["legacy_role"] != "reviewer" {
		t.Fatalf("unexpected migration: %#v", mig)
	}
}

func TestSDKAppContract(t *testing.T) {
	a := newApp()
	sdktest.RunContract(t, a, appMeta(), "app.json", appServeOpts(a)...)
}

func TestExcludeNamesFiltering(t *testing.T) {
	t.Run("require_ci_excludes_failing_and_in_progress_case_insensitively", func(t *testing.T) {
		res := evalOne(t, map[string]any{
			"checks": []any{
				map[string]any{"name": "ci", "status": "completed", "conclusion": "success"},
				map[string]any{"name": "Auto Review", "status": "completed", "conclusion": "failure"},
				map[string]any{"name": "Code Review", "status": "in_progress", "conclusion": nil},
			},
		}, map[string]any{
			"options": map[string]any{
				"require_ci":    true,
				"exclude_names": []any{"auto review", "CODE REVIEW"},
			},
		})
		if res["status"] != "CLEAN" {
			t.Fatalf("expected CLEAN when failing/in_progress checks are excluded, got %#v", res)
		}
	})

	t.Run("require_ci_fails_when_all_checks_excluded", func(t *testing.T) {
		res := evalOne(t, map[string]any{
			"checks": []any{
				map[string]any{"name": "Auto Review", "status": "completed", "conclusion": "success"},
			},
		}, map[string]any{
			"options": map[string]any{
				"require_ci":    true,
				"exclude_names": []any{"auto review"},
			},
		})
		if res["status"] != "FINDINGS" || res["verdict_status"] != "FIX_CI" {
			t.Fatalf("expected FINDINGS/FIX_CI when only check is excluded, got %#v", res)
		}
	})

	t.Run("require_lint_excludes_matching_check_case_insensitively", func(t *testing.T) {
		res := evalOne(t, map[string]any{
			"checks": []any{
				map[string]any{"name": "Review Linter", "status": "completed", "conclusion": "failure"},
				map[string]any{"name": "golangci-lint", "status": "completed", "conclusion": "success"},
			},
		}, map[string]any{
			"options": map[string]any{
				"require_lint":  true,
				"exclude_names": []any{"review linter"},
			},
		})
		if res["status"] != "CLEAN" {
			t.Fatalf("expected CLEAN when failing lint-named check is excluded, got %#v", res)
		}
	})

	t.Run("default_all_checks_excludes_failing_and_queued_checks", func(t *testing.T) {
		res := evalOne(t, map[string]any{
			"checks": []any{
				map[string]any{"name": "unit", "status": "completed", "conclusion": "success"},
				map[string]any{"name": "Auto Review", "status": "completed", "conclusion": "failure"},
				map[string]any{"name": "AI Review", "status": "queued", "conclusion": nil},
			},
		}, map[string]any{
			"options": map[string]any{
				"exclude_names": []any{"auto review", "ai review"},
			},
		})
		if res["status"] != "CLEAN" {
			t.Fatalf("expected CLEAN in default all-checks mode, got %#v", res)
		}
	})

	t.Run("init_config_exclude_names_applied", func(t *testing.T) {
		resps := runFrames(t,
			map[string]any{
				"api_version": 1, "id": 1, "method": "initialize",
				"params": map[string]any{
					"app": "ci",
					"config": map[string]any{
						"options": map[string]any{
							"require_ci":    true,
							"exclude_names": []any{"auto-review"},
						},
					},
				},
			},
			map[string]any{
				"api_version": 1, "id": 2, "method": "reviewer.evaluate",
				"params": map[string]any{
					"pr": map[string]any{
						"checks": []any{
							map[string]any{"name": "ci", "status": "completed", "conclusion": "success"},
							map[string]any{"name": "Auto-Review", "status": "completed", "conclusion": "failure"},
						},
					},
					"context": map[string]any{},
				},
			},
			map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
		)
		res := resps[1]["result"].(map[string]any)
		if res["status"] != "CLEAN" {
			t.Fatalf("expected CLEAN using init exclude_names, got %#v", res)
		}
	})
}

