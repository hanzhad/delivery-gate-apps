package main

import (
	"bytes"
	"encoding/json"
	"os"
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

func evalOnce(t *testing.T, params map[string]any) map[string]any {
	t.Helper()
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "pr-policy"}},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.evaluate", "params": params},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	if ok, _ := resps[1]["ok"].(bool); !ok {
		t.Fatalf("evaluate failed: %#v", resps[1])
	}
	return resps[1]["result"].(map[string]any)
}

func TestInitializeHealthAndMetadata(t *testing.T) {
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "pr-policy", "config": map[string]any{"default_branch": "main"}}},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.health", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 3, "method": "reviewer.format_rollup_bypass_marker", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 4, "method": "action.describe", "params": map[string]any{}},
		map[string]any{"api_version": 1, "id": 5, "method": "shutdown", "params": map[string]any{}},
	)
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("frame %d failed: %#v", i, r)
		}
	}
	initRes := resps[0]["result"].(map[string]any)
	if initRes["name"] != "pr-policy" || initRes["version"] != "0.3.0" {
		t.Fatalf("unexpected init metadata: %#v", initRes)
	}
	if !reflect.DeepEqual(initRes["provides"], []any{"reviewer", "hooks"}) {
		t.Fatalf("unexpected provides: %#v", initRes["provides"])
	}
	if int(initRes["priority"].(float64)) != 950 || initRes["run_last"] != true || initRes["evaluates_on_findings"] != true {
		t.Fatalf("unexpected reviewer scheduling flags: %#v", initRes)
	}
	health := resps[1]["result"].(map[string]any)["pr_policy"].(map[string]any)
	if health["registered"] != true || health["enabled"] != true || health["merge_policy"] != "auto" || int(health["max_review_rejections"].(float64)) != 3 || int(health["protected_path_globs"].(float64)) != 0 {
		t.Fatalf("unexpected default health summary: %#v", health)
	}
	marker := resps[2]["result"].(map[string]any)
	if val, ok := marker["marker"]; !ok || val != nil {
		t.Fatalf("expected marker=nil, got %#v", marker)
	}
	actMeta := resps[3]["result"].(map[string]any)["actions"].(map[string]any)["validate_staging_branch"].(map[string]any)
	if actMeta["read_only"] != true || actMeta["mutating"] != false {
		t.Fatalf("unexpected validate_staging_branch metadata: %#v", actMeta)
	}
}

func TestCircuitBreakerAndNullDisable(t *testing.T) {
	shaA := strings.Repeat("a", 40)
	shaB := strings.Repeat("b", 40)
	shaC := strings.Repeat("c", 40)
	shaD := strings.Repeat("d", 40)

	tripped := evalOnce(t, map[string]any{
		"pr": map[string]any{"base_ref": "main", "body": "", "labels": []any{}, "changed_files": []any{}},
		"context": map[string]any{
			"finding_commits": []any{shaA, shaB, shaC, shaA},
			"options":         map[string]any{"max_review_rejections": 2},
		},
	})
	if tripped["status"] != "CIRCUIT_BREAKER" {
		t.Fatalf("expected CIRCUIT_BREAKER, got %#v", tripped)
	}
	details := tripped["details"].(map[string]any)
	if int(details["finding_rounds"].(float64)) != 3 {
		t.Fatalf("expected finding_rounds=3, got %#v", details)
	}

	disabled := evalOnce(t, map[string]any{
		"pr": map[string]any{"base_ref": "main", "body": "", "labels": []any{}, "changed_files": []any{}},
		"context": map[string]any{
			"finding_commits": []any{shaA, shaB, shaC, shaD},
			"options":         map[string]any{"max_review_rejections": nil},
		},
	})
	if disabled["status"] != "CLEAN" {
		t.Fatalf("expected CLEAN when max_review_rejections=null, got %#v", disabled)
	}
}

func TestNeedsOwnerProtectedPathsAndRequireOwnerLabels(t *testing.T) {
	pathHit := evalOnce(t, map[string]any{
		"pr":      map[string]any{"base_ref": "main", "body": "", "labels": []any{}, "changed_files": []any{map[string]any{"path": ".github/workflows/ci.yml"}}},
		"context": map[string]any{"options": map[string]any{"protected_path_globs": []any{".github/workflows/**"}}},
	})
	if pathHit["status"] != "NEEDS_OWNER" || !reflect.DeepEqual(pathHit["owner_causes"], []any{"protected_paths"}) || pathHit["receipt_eligible"] != true {
		t.Fatalf("unexpected protected_paths result: %#v", pathHit)
	}

	labelHit := evalOnce(t, map[string]any{
		"pr":      map[string]any{"base_ref": "main", "body": "", "labels": []any{"Needs-Owner"}, "changed_files": []any{map[string]any{"path": "src/a.py"}}},
		"context": map[string]any{"options": map[string]any{"require_owner_labels": []any{"needs-owner"}}},
	})
	if labelHit["status"] != "NEEDS_OWNER" || !reflect.DeepEqual(labelHit["owner_causes"], []any{"no_review_label"}) || labelHit["receipt_eligible"] != false {
		t.Fatalf("unexpected require_owner_labels result: %#v", labelHit)
	}

	both := evalOnce(t, map[string]any{
		"pr":      map[string]any{"base_ref": "main", "body": "", "labels": []any{"Hold"}, "changed_files": []any{map[string]any{"path": "infra/main.tf"}}},
		"context": map[string]any{"options": map[string]any{"protected_path_globs": []any{"infra/**"}, "require_owner_labels": []any{"hold"}}},
	})
	if !reflect.DeepEqual(both["owner_causes"], []any{"protected_paths", "no_review_label"}) || both["receipt_eligible"] != false {
		t.Fatalf("unexpected combined NEEDS_OWNER result: %#v", both)
	}
}

func TestRequireVerifiedCommitsPolicy(t *testing.T) {
	verifiedSHA := "1111111111111111111111111111111111111111"
	unsignedSHA := "2222222222222222222222222222222222222222"
	missingSHA := "3333333333333333333333333333333333333333"

	allVerified := evalOnce(t, map[string]any{
		"pr": map[string]any{
			"base_ref":      "main",
			"body":          "",
			"labels":        []any{},
			"changed_files": []any{},
			"commits": []any{
				map[string]any{"sha": verifiedSHA, "message": "signed", "verified": true, "verification_reason": "valid"},
			},
		},
		"context": map[string]any{"options": map[string]any{"require_verified_commits": true}},
	})
	if allVerified["status"] != "CLEAN" {
		t.Fatalf("expected CLEAN when all commits verified, got %#v", allVerified)
	}

	unverifiedRes := evalOnce(t, map[string]any{
		"pr": map[string]any{
			"base_ref":      "main",
			"body":          "",
			"labels":        []any{},
			"changed_files": []any{},
			"commits": []any{
				map[string]any{"sha": verifiedSHA, "message": "signed", "verified": true, "verification_reason": "valid"},
				map[string]any{"sha": unsignedSHA, "message": "unsigned", "verified": false, "verification_reason": "unsigned"},
			},
		},
		"context": map[string]any{"options": map[string]any{"require_verified_commits": true}},
	})
	if unverifiedRes["status"] != "NEEDS_OWNER" {
		t.Fatalf("expected NEEDS_OWNER for unverified commit, got %#v", unverifiedRes)
	}
	reason, _ := unverifiedRes["reason"].(string)
	if !strings.Contains(reason, unsignedSHA[:12]) || !strings.Contains(reason, "unsigned") {
		t.Fatalf("expected reason to include unverified SHA and reason, got %q (%#v)", reason, unverifiedRes)
	}
	if strings.Contains(reason, verifiedSHA[:12]) {
		t.Fatalf("did not expect verified commit SHA in reason, got %q", reason)
	}

	missingVerifiedRes := evalOnce(t, map[string]any{
		"pr": map[string]any{
			"base_ref":      "main",
			"body":          "",
			"labels":        []any{},
			"changed_files": []any{},
			"commits": []any{
				map[string]any{"sha": missingSHA, "message": "no verification field"},
			},
		},
		"context": map[string]any{"options": map[string]any{"require_verified_commits": true}},
	})
	if missingVerifiedRes["status"] != "NEEDS_OWNER" {
		t.Fatalf("expected NEEDS_OWNER when verified field is missing, got %#v", missingVerifiedRes)
	}
	missingReason, _ := missingVerifiedRes["reason"].(string)
	if !strings.Contains(missingReason, missingSHA[:12]) {
		t.Fatalf("expected reason to include missing-verification commit SHA, got %q (%#v)", missingReason, missingVerifiedRes)
	}

	disabledExplicit := evalOnce(t, map[string]any{
		"pr": map[string]any{
			"base_ref":      "main",
			"body":          "",
			"labels":        []any{},
			"changed_files": []any{},
			"commits": []any{
				map[string]any{"sha": unsignedSHA, "message": "unsigned", "verified": false, "verification_reason": "unsigned"},
			},
		},
		"context": map[string]any{"options": map[string]any{"require_verified_commits": false}},
	})
	if disabledExplicit["status"] != "CLEAN" {
		t.Fatalf("expected CLEAN when require_verified_commits=false, got %#v", disabledExplicit)
	}

	disabledDefault := evalOnce(t, map[string]any{
		"pr": map[string]any{
			"base_ref":      "main",
			"body":          "",
			"labels":        []any{},
			"changed_files": []any{},
			"commits": []any{
				map[string]any{"sha": unsignedSHA, "message": "unsigned", "verified": false, "verification_reason": "unsigned"},
			},
		},
		"context": map[string]any{},
	})
	if disabledDefault["status"] != "CLEAN" {
		t.Fatalf("expected CLEAN when require_verified_commits is omitted, got %#v", disabledDefault)
	}
}

func TestReadyNoMergeModesAndClean(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]any
		want   string
	}{
		{
			name: "manual policy",
			params: map[string]any{
				"pr":      map[string]any{"base_ref": "main", "body": "", "labels": []any{}, "changed_files": []any{}},
				"context": map[string]any{"options": map[string]any{"merge_policy": "manual"}},
			},
			want: "READY_NO_MERGE",
		},
		{
			name: "staging_only targeting main",
			params: map[string]any{
				"pr":      map[string]any{"base_ref": "main", "body": "", "labels": []any{}, "changed_files": []any{}},
				"context": map[string]any{"options": map[string]any{"merge_policy": "staging_only"}},
			},
			want: "READY_NO_MERGE",
		},
		{
			name: "staging_only targeting staging branch",
			params: map[string]any{
				"pr":      map[string]any{"base_ref": "staging/feat", "body": "", "labels": []any{}, "changed_files": []any{}},
				"context": map[string]any{"options": map[string]any{"merge_policy": "staging_only"}},
			},
			want: "CLEAN",
		},
		{
			name: "manual merge label",
			params: map[string]any{
				"pr":      map[string]any{"base_ref": "main", "body": "", "labels": []any{"Manual-Merge"}, "changed_files": []any{}},
				"context": map[string]any{"options": map[string]any{"manual_merge_labels": []any{"manual-merge"}}},
			},
			want: "READY_NO_MERGE",
		},
		{
			name: "body manual directive honored",
			params: map[string]any{
				"pr":      map[string]any{"base_ref": "main", "body": "Notes\n<!-- GATE: merge = manual -->", "labels": []any{}, "changed_files": []any{}},
				"context": map[string]any{},
			},
			want: "READY_NO_MERGE",
		},
		{
			name: "body manual directive ignored",
			params: map[string]any{
				"pr":      map[string]any{"base_ref": "main", "body": "<!-- gate: merge = manual -->", "labels": []any{}, "changed_files": []any{}},
				"context": map[string]any{"options": map[string]any{"honor_body_manual_directive": false}},
			},
			want: "CLEAN",
		},
	}

	for _, tc := range cases {
		res := evalOnce(t, tc.params)
		if res["status"] != tc.want {
			t.Fatalf("%s: expected %s, got %#v", tc.name, tc.want, res)
		}
	}
}

func TestValidateStagingBranchActionAndErrors(t *testing.T) {
	resps := runFrames(t,
		map[string]any{
			"api_version": 1, "id": 1, "method": "initialize",
			"params": map[string]any{"config": map[string]any{"default_branch": "main", "options": map[string]any{"protected_branch_globs": []any{"release/*"}}}},
		},
		map[string]any{"api_version": 1, "id": 2, "method": "action.run", "params": map[string]any{"action": "validate_staging_branch", "event": map[string]any{"branch": "staging/v3"}}},
		map[string]any{"api_version": 1, "id": 3, "method": "action.run", "params": map[string]any{"action": "validate_staging_branch", "event": map[string]any{"branch": "main"}}},
		map[string]any{"api_version": 1, "id": 4, "method": "action.run", "params": map[string]any{"action": "validate_staging_branch", "event": map[string]any{"branch": "release/1.0"}}},
		map[string]any{"api_version": 1, "id": 5, "method": "action.run", "params": map[string]any{"action": "bad", "event": map[string]any{}}},
		map[string]any{"api_version": 1, "id": 6, "method": "reviewer.evaluate", "params": map[string]any{"pr": map[string]any{"base_ref": "main"}, "context": map[string]any{"options": map[string]any{"merge_policy": "invalid"}}}},
		map[string]any{"api_version": 1, "id": 7, "method": "shutdown", "params": map[string]any{}},
	)
	okRes := resps[1]["result"].(map[string]any)
	if okRes["decision"] != "continue" || okRes["valid"] != true {
		t.Fatalf("expected valid staging/v3, got %#v", okRes)
	}
	mainRes := resps[2]["result"].(map[string]any)
	if mainRes["decision"] != "tighten" || mainRes["valid"] != false || mainRes["verdict"].(map[string]any)["status"] != "FIX_CONTRACT" {
		t.Fatalf("expected tighten on main, got %#v", mainRes)
	}
	relRes := resps[3]["result"].(map[string]any)
	if relRes["decision"] != "tighten" || relRes["valid"] != false {
		t.Fatalf("expected tighten on release/1.0, got %#v", relRes)
	}
	if ok, _ := resps[4]["ok"].(bool); ok || resps[4]["error"].(map[string]any)["code"] != "UNKNOWN_ACTION" {
		t.Fatalf("expected UNKNOWN_ACTION error, got %#v", resps[4])
	}
	if ok, _ := resps[5]["ok"].(bool); ok {
		t.Fatalf("expected error on invalid merge_policy, got %#v", resps[5])
	}
}

func TestHealthReturnsActivePolicySummary(t *testing.T) {
	resps := runFrames(t,
		map[string]any{
			"api_version": 1, "id": 1, "method": "initialize",
			"params": map[string]any{
				"app": "pr-policy",
				"config": map[string]any{
					"options": map[string]any{
						"merge_policy":          "staging_only",
						"max_review_rejections": 5,
						"protected_path_globs":  []any{"infra/**", "deploy/**"},
					},
				},
			},
		},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.health", "params": map[string]any{}},
		map[string]any{
			"api_version": 1, "id": 3, "method": "reviewer.health",
			"params": map[string]any{
				"options": map[string]any{
					"merge_policy":          "manual",
					"max_review_rejections": nil,
					"protected_path_globs":  []any{"secrets/**"},
				},
			},
		},
		map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	)
	initSum := resps[1]["result"].(map[string]any)["pr_policy"].(map[string]any)
	if initSum["merge_policy"] != "staging_only" || int(initSum["max_review_rejections"].(float64)) != 5 || int(initSum["protected_path_globs"].(float64)) != 2 {
		t.Fatalf("unexpected init health summary: %#v", initSum)
	}
	ovrSum := resps[2]["result"].(map[string]any)["pr_policy"].(map[string]any)
	if ovrSum["merge_policy"] != "manual" || ovrSum["max_review_rejections"] != nil || int(ovrSum["protected_path_globs"].(float64)) != 1 {
		t.Fatalf("unexpected override health summary: %#v", ovrSum)
	}
}

func TestManifestMigrationSchema(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	mig := mf["migration"].(map[string]any)
	if mig["legacy_role"] != "reviewer" {
		t.Fatalf("unexpected legacy_role: %#v", mig)
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newApp()
	})
}
