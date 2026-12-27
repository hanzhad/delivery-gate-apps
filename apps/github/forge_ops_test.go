package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hanzhad/delivery-gate/sdk"
)

func newForgeFixtureRunner(t *testing.T) Runner {
	t.Helper()
	base := newFixtureGHRunner(t)
	const headSHA = "abc123def4567890abc123def4567890abc12345"
	return func(ctx context.Context, cmd []string, input *string) (ExecResult, error) {
		j := strings.Join(cmd, " ")
		switch {
		case strings.Contains(j, "pulls/12/files"):
			return ExecResult{Stdout: loadGHFixture(t, "pr_files_paginated.json")}, nil
		case strings.Contains(j, "pulls/12/commits"):
			return ExecResult{Stdout: loadGHFixture(t, "pr_commits_paginated.json")}, nil
		case strings.Contains(j, "pulls/12/reviews"):
			return ExecResult{Stdout: loadGHFixture(t, "pr_reviews_paginated.json")}, nil
		case strings.Contains(j, "issues/12/comments"):
			return ExecResult{Stdout: loadGHFixture(t, "issue_comments_paginated.json")}, nil
		case strings.Contains(j, "actions/runs?head_sha="+headSHA):
			return ExecResult{Stdout: loadGHFixture(t, "workflow_runs.json")}, nil
		case strings.Contains(j, "actions/runs/99/jobs"):
			return ExecResult{Stdout: loadGHFixture(t, "workflow_jobs.json")}, nil
		case strings.Contains(j, "commits/"+headSHA+"/statuses"):
			return ExecResult{Stdout: loadGHFixture(t, "commit_statuses.json")}, nil
		case strings.Contains(j, "pr view 12"):
			return ExecResult{Stdout: loadGHFixture(t, "pr_review_decision.json")}, nil
		default:
			return base(ctx, cmd, input)
		}
	}
}

func TestGitHubApp_GHExecContract(t *testing.T) {
	RunGHExecContract(t, func(t *testing.T) Runner {
		return newGitHubApp(newForgeFixtureRunner(t)).runner
	})
}

func TestGitHubApp_FetchPRSnapshotAndChecks(t *testing.T) {
	app := newGitHubApp(newForgeFixtureRunner(t))
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	resp := callAppRPC(t, app, 2, "forge.fetch_pr_snapshot", map[string]any{"pr_number": 12})
	if resp["ok"] != true {
		t.Fatalf("fetch_pr_snapshot failed: %#v", resp)
	}
	res := resp["result"].(map[string]any)
	if res["files_status"] != "ok" || res["review_decision"] != "APPROVED" {
		t.Fatalf("unexpected snapshot status/decision: %#v", res)
	}
	files := res["changed_files"].([]any)
	if len(files) != 2 || files[1].(map[string]any)["previous_path"] != "old_b.go" {
		t.Fatalf("expected 2 paginated changed files with rename metadata, got %#v", files)
	}
	checks := res["checks"].([]any)
	if len(checks) != 4 {
		t.Fatalf("expected 4 merged checks (2 check-runs with 1 replaced by job + 2 unique statuses), got %d: %#v", len(checks), checks)
	}
	verifyCheck := checks[0].(map[string]any)
	if len(verifyCheck["steps"].([]any)) != 1 {
		t.Fatalf("expected job steps merged into check-run, got %#v", verifyCheck)
	}
	reviews := res["reviews"].([]any)
	if reviews[0].(map[string]any)["is_bot"] != true {
		t.Fatalf("expected bot review detection, got %#v", reviews[0])
	}
}

func TestGitHubApp_FetchPRSnapshotCommitVerification(t *testing.T) {
	base := newForgeFixtureRunner(t)
	commitsPayload := `[[
		{
			"sha": "1111111111111111111111111111111111111111",
			"commit": {
				"message": "feat: signed commit",
				"verification": {"verified": true, "reason": "valid"}
			},
			"parents": [{"sha": "0000000000000000000000000000000000000000"}]
		},
		{
			"sha": "2222222222222222222222222222222222222222",
			"commit": {
				"message": "feat: unsigned commit",
				"verification": {"verified": false, "reason": "unsigned"}
			},
			"parents": [{"sha": "1111111111111111111111111111111111111111"}]
		},
		{
			"sha": "3333333333333333333333333333333333333333",
			"commit": {
				"message": "feat: missing verification"
			},
			"parents": [{"sha": "2222222222222222222222222222222222222222"}]
		}
	]]`
	runner := func(ctx context.Context, cmd []string, input *string) (ExecResult, error) {
		if strings.Contains(strings.Join(cmd, " "), "pulls/12/commits") {
			return ExecResult{Stdout: commitsPayload}, nil
		}
		return base(ctx, cmd, input)
	}
	app := newGitHubApp(runner)
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	resp := callAppRPC(t, app, 2, "forge.fetch_pr_snapshot", map[string]any{"pr_number": 12})
	if resp["ok"] != true {
		t.Fatalf("fetch_pr_snapshot failed: %#v", resp)
	}
	commits := resp["result"].(map[string]any)["commits"].([]any)
	if len(commits) != 3 {
		t.Fatalf("expected 3 commits, got %d: %#v", len(commits), commits)
	}

	want := []struct {
		sha      string
		verified bool
		reason   string
	}{
		{"1111111111111111111111111111111111111111", true, "valid"},
		{"2222222222222222222222222222222222222222", false, "unsigned"},
		{"3333333333333333333333333333333333333333", false, ""},
	}
	for i, tc := range want {
		cm := commits[i].(map[string]any)
		if cm["sha"] != tc.sha {
			t.Fatalf("commit[%d] sha = %v, want %s", i, cm["sha"], tc.sha)
		}
		gotVerified, ok := cm["verified"].(bool)
		if !ok || gotVerified != tc.verified {
			t.Fatalf("commit[%d] verified = %#v (ok=%v), want %v", i, cm["verified"], ok, tc.verified)
		}
		gotReason, ok := cm["verification_reason"].(string)
		if !ok || gotReason != tc.reason {
			t.Fatalf("commit[%d] verification_reason = %#v (ok=%v), want %q", i, cm["verification_reason"], ok, tc.reason)
		}
	}
}

func TestGitHubApp_CreateAssignComment(t *testing.T) {
	var lastAssignCmd string
	runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
		j := strings.Join(cmd, " ")
		switch {
		case strings.Contains(j, "repos/acme/demo/pulls") && strings.Contains(j, "-X POST") && !strings.Contains(j, "/reviews"):
			return ExecResult{Stdout: loadGHFixture(t, "create_pr_response.json")}, nil
		case strings.Contains(j, "pr edit 77"):
			lastAssignCmd = j
			return ExecResult{Stdout: ""}, nil
		case strings.Contains(j, "issues/77/comments"):
			return ExecResult{Stdout: loadGHFixture(t, "create_comment_response.json")}, nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
	}
	app := newGitHubApp(runner)
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	rCreate := callAppRPC(t, app, 2, "forge.create_pr", map[string]any{"title": "T", "head": "h", "base": "main", "body": "B"})
	if rCreate["ok"] != true || rCreate["result"].(map[string]any)["number"].(float64) != 77 {
		t.Fatalf("create_pr failed: %#v", rCreate)
	}

	rAssign := callAppRPC(t, app, 3, "forge.assign_pr", map[string]any{"pr_number": 77, "assignees": []any{"alice", "alice", nil, true, "bob"}})
	if rAssign["ok"] != true || !strings.Contains(lastAssignCmd, "--add-assignee alice,bob") {
		t.Fatalf("assign_pr failed: resp=%#v cmd=%q", rAssign, lastAssignCmd)
	}

	rComment := callAppRPC(t, app, 4, "forge.post_comment", map[string]any{"pr_number": 77, "body": "hello"})
	if rComment["ok"] != true {
		t.Fatalf("post_comment failed: %#v", rComment)
	}
}

func TestGitHubApp_SquashMergeAndManifestMetadata(t *testing.T) {
	httpErrs := loadGHHTTPErrors(t)
	oid := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pollCalls := 0
	runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
		j := strings.Join(cmd, " ")
		if strings.Contains(j, "pr merge 10") {
			return ExecResult{Stdout: "Merged " + oid + "\n"}, nil
		}
		if strings.Contains(j, "pr merge 11") {
			return ExecResult{Stdout: "Merged without sha\n"}, nil
		}
		if strings.Contains(j, "repos/acme/demo/pulls/11") {
			pollCalls++
			if pollCalls == 1 {
				return ExecResult{Stdout: `{"merge_commit_sha":""}`}, nil
			}
			return ExecResult{Stdout: loadGHFixture(t, "pr_merged.json")}, nil
		}
		if strings.Contains(j, "pr merge 12") {
			return ExecResult{ExitCode: 1, Stderr: "HTTP 409 head commit mismatch"}, nil
		}
		if strings.Contains(j, "pr merge 13") {
			return httpErrs["502"], nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
	}
	app := newGitHubApp(runner)
	app.sleepFn = func(time.Duration) {}
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	r1 := callAppRPC(t, app, 2, "forge.squash_merge", map[string]any{"pr_number": 10, "expected_head_sha": "abc"})
	if r1["ok"] != true || r1["result"].(map[string]any)["merge_commit_oid"] != oid {
		t.Fatalf("squash_merge stdout oid failed: %#v", r1)
	}
	r2 := callAppRPC(t, app, 3, "forge.squash_merge", map[string]any{"pr_number": 11, "expected_head_sha": "abc"})
	if r2["ok"] != true || r2["result"].(map[string]any)["merge_commit_oid"] != oid || pollCalls != 2 {
		t.Fatalf("squash_merge poll retry failed: %#v calls=%d", r2, pollCalls)
	}
	r3 := callAppRPC(t, app, 4, "forge.squash_merge", map[string]any{"pr_number": 12, "expected_head_sha": "abc"})
	if r3["ok"] != true || r3["result"].(map[string]any)["drifted"] != true || r3["result"].(map[string]any)["merged"] != false {
		t.Fatalf("squash_merge drift failed: %#v", r3)
	}
	r4 := callAppRPC(t, app, 5, "forge.squash_merge", map[string]any{"pr_number": 13, "expected_head_sha": "abc"})
	if ok, _ := r4["ok"].(bool); ok || r4["error"].(map[string]any)["code"] != "BLOCKED_INFRA" {
		t.Fatalf("squash_merge infra error failed: %#v", r4)
	}

	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("parse app.json: %v", err)
	}
	guard, _ := mf["guard"].(map[string]any)
	if guard["needs_tickets"] != false {
		t.Fatalf("expected guard.needs_tickets=false in app.json, got %#v", guard)
	}
}

func TestGitHubApp_SquashMergeAutoApprove(t *testing.T) {
	const (
		headSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		oid     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)

	t.Run("approves_before_merge_when_enabled_and_actor_differs_from_author", func(t *testing.T) {
		var order []string
		var approveCmd string
		runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
			j := strings.Join(cmd, " ")
			switch {
			case strings.Contains(j, "api user"):
				return ExecResult{Stdout: "bot-reviewer\n"}, nil
			case strings.Contains(j, "repos/acme/demo/pulls/20/reviews"):
				order = append(order, "approve")
				approveCmd = j
				return ExecResult{Stdout: loadGHFixture(t, "create_review_response.json")}, nil
			case strings.Contains(j, "repos/acme/demo/pulls/20"):
				return ExecResult{Stdout: `{"number":20,"user":{"login":"alice"},"reviewDecision":"REVIEW_REQUIRED"}`}, nil
			case strings.Contains(j, "pr view 20"):
				return ExecResult{Stdout: `{"author":{"login":"alice"},"reviewDecision":"REVIEW_REQUIRED"}`}, nil
			case strings.Contains(j, "pr merge 20"):
				order = append(order, "merge")
				return ExecResult{Stdout: "Merged " + oid + "\n"}, nil
			}
			return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
		}
		app := newGitHubApp(runner)
		app.sleepFn = func(time.Duration) {}
		_ = callAppRPC(t, app, 1, "initialize", map[string]any{
			"app": "github",
			"config": map[string]any{
				"repo":    "acme/demo",
				"options": map[string]any{"approve_on_merge": true},
			},
		})

		resp := callAppRPC(t, app, 2, "forge.squash_merge", map[string]any{
			"pr_number":         20,
			"expected_head_sha": headSHA,
		})
		if resp["ok"] != true {
			t.Fatalf("squash_merge failed: %#v", resp)
		}
		res := resp["result"].(map[string]any)
		if res["merged"] != true || res["merge_commit_oid"] != oid {
			t.Fatalf("unexpected squash_merge result: %#v", res)
		}
		if len(order) != 2 || order[0] != "approve" || order[1] != "merge" {
			t.Fatalf("expected [approve merge] call order, got %v", order)
		}
		if !strings.Contains(approveCmd, "event=APPROVE") || !strings.Contains(approveCmd, "commit_id="+headSHA) {
			t.Fatalf("expected APPROVE review with commit_id=%s, got %q", headSHA, approveCmd)
		}
	})

	t.Run("skips_auto_approve_when_actor_equals_author", func(t *testing.T) {
		approveCalled := false
		runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
			j := strings.Join(cmd, " ")
			switch {
			case strings.Contains(j, "api user"):
				return ExecResult{Stdout: "Alice\n"}, nil
			case strings.Contains(j, "repos/acme/demo/pulls/21/reviews"):
				approveCalled = true
				return ExecResult{Stdout: loadGHFixture(t, "create_review_response.json")}, nil
			case strings.Contains(j, "repos/acme/demo/pulls/21"):
				return ExecResult{Stdout: `{"number":21,"user":{"login":"alice"},"reviewDecision":"REVIEW_REQUIRED"}`}, nil
			case strings.Contains(j, "pr view 21"):
				return ExecResult{Stdout: `{"author":{"login":"alice"},"reviewDecision":"REVIEW_REQUIRED"}`}, nil
			case strings.Contains(j, "pr merge 21"):
				return ExecResult{Stdout: "Merged " + oid + "\n"}, nil
			}
			return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
		}
		app := newGitHubApp(runner)
		app.sleepFn = func(time.Duration) {}
		_ = callAppRPC(t, app, 1, "initialize", map[string]any{
			"app": "github",
			"config": map[string]any{
				"repo":    "acme/demo",
				"options": map[string]any{"approve_on_merge": true},
			},
		})

		resp := callAppRPC(t, app, 2, "forge.squash_merge", map[string]any{
			"pr_number":         21,
			"expected_head_sha": headSHA,
		})
		if resp["ok"] != true {
			t.Fatalf("squash_merge failed: %#v", resp)
		}
		if approveCalled {
			t.Fatalf("expected auto-approve to be skipped when actor equals PR author")
		}
	})

	t.Run("skips_auto_approve_when_option_false", func(t *testing.T) {
		approveCalled := false
		runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
			j := strings.Join(cmd, " ")
			switch {
			case strings.Contains(j, "pulls/22/reviews"):
				approveCalled = true
				return ExecResult{Stdout: loadGHFixture(t, "create_review_response.json")}, nil
			case strings.Contains(j, "pr merge 22"):
				return ExecResult{Stdout: "Merged " + oid + "\n"}, nil
			}
			return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
		}
		app := newGitHubApp(runner)
		app.sleepFn = func(time.Duration) {}
		_ = callAppRPC(t, app, 1, "initialize", map[string]any{
			"app": "github",
			"config": map[string]any{
				"repo":    "acme/demo",
				"options": map[string]any{"approve_on_merge": false},
			},
		})

		resp := callAppRPC(t, app, 2, "forge.squash_merge", map[string]any{
			"pr_number":         22,
			"expected_head_sha": headSHA,
		})
		if resp["ok"] != true || resp["result"].(map[string]any)["merged"] != true {
			t.Fatalf("squash_merge failed: %#v", resp)
		}
		if approveCalled {
			t.Fatalf("expected auto-approve to be skipped when approve_on_merge=false")
		}
	})

	t.Run("fails_closed_when_actor_lookup_fails", func(t *testing.T) {
		mergeCalled := false
		runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
			j := strings.Join(cmd, " ")
			switch {
			case strings.Contains(j, "api user"):
				return ExecResult{ExitCode: 1, Stderr: "HTTP 401 Unauthorized"}, nil
			case strings.Contains(j, "pr merge 23"):
				mergeCalled = true
				return ExecResult{Stdout: "Merged " + oid + "\n"}, nil
			}
			return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
		}
		app := newGitHubApp(runner)
		app.sleepFn = func(time.Duration) {}
		_ = callAppRPC(t, app, 1, "initialize", map[string]any{
			"app": "github",
			"config": map[string]any{
				"repo":    "acme/demo",
				"options": map[string]any{"approve_on_merge": true},
			},
		})

		resp := callAppRPC(t, app, 2, "forge.squash_merge", map[string]any{
			"pr_number":         23,
			"expected_head_sha": headSHA,
		})
		if ok, _ := resp["ok"].(bool); ok || resp["error"] == nil {
			t.Fatalf("expected error when actor lookup fails with approve_on_merge=true, got %#v", resp)
		}
		if mergeCalled {
			t.Fatalf("expected pr merge not to be called when actor lookup fails")
		}
	})
}

func TestGitHubApp_CollectChecksPopulatesAppSlug(t *testing.T) {
	base := newForgeFixtureRunner(t)
	const headSHA = "abc123def4567890abc123def4567890abc12345"
	checkRunsPayload := `[{
		"total_count": 3,
		"check_runs": [
			{"id": 1001, "name": "verify", "status": "completed", "conclusion": "success", "app": {"slug": "github-actions"}},
			{"id": 1002, "name": "auto-review", "status": "completed", "conclusion": "success", "app": {"slug": "auto-review-app"}},
			{"id": 1003, "name": "no-app", "status": "completed", "conclusion": "success"}
		]
	}]`
	runner := func(ctx context.Context, cmd []string, input *string) (ExecResult, error) {
		if strings.Contains(strings.Join(cmd, " "), "commits/"+headSHA+"/check-runs") {
			return ExecResult{Stdout: checkRunsPayload}, nil
		}
		return base(ctx, cmd, input)
	}
	app := newGitHubApp(runner)
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	resp := callAppRPC(t, app, 2, "forge.fetch_pr_snapshot", map[string]any{"pr_number": 12})
	if resp["ok"] != true {
		t.Fatalf("fetch_pr_snapshot failed: %#v", resp)
	}
	checks := resp["result"].(map[string]any)["checks"].([]any)
	byName := map[string]map[string]any{}
	for _, raw := range checks {
		c := raw.(map[string]any)
		byName[c["name"].(string)] = c
	}

	autoReview, ok := byName["auto-review"]
	if !ok {
		t.Fatalf("missing auto-review check in %#v", checks)
	}
	if autoReview["app_slug"] != "auto-review-app" {
		t.Fatalf("auto-review app_slug = %#v, want %q", autoReview["app_slug"], "auto-review-app")
	}

	verifyCheck, ok := byName["verify"]
	if !ok {
		t.Fatalf("missing verify check in %#v", checks)
	}
	if verifyCheck["app_slug"] != "github-actions" {
		t.Fatalf("verify app_slug = %#v, want %q after job merge", verifyCheck["app_slug"], "github-actions")
	}

	noApp, ok := byName["no-app"]
	if !ok {
		t.Fatalf("missing no-app check in %#v", checks)
	}
	if slug, _ := noApp["app_slug"].(string); slug != "" {
		t.Fatalf("no-app app_slug = %#v, want empty string", noApp["app_slug"])
	}
}

func TestGitHubApp_GetCommitTree(t *testing.T) {
	httpErrs := loadGHHTTPErrors(t)
	const (
		commitSHA = "1111111111111111111111111111111111111111"
		treeSHA   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)

	var seenEndpoint string
	runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
		j := strings.Join(cmd, " ")
		if len(cmd) > 0 {
			seenEndpoint = cmd[len(cmd)-1]
		}
		switch {
		case strings.Contains(j, "repos/acme/demo/git/commits/"+commitSHA):
			return ExecResult{Stdout: `{"sha":"` + commitSHA + `","tree":{"sha":"` + treeSHA + `"}}`}, nil
		case strings.Contains(j, "repos/acme/other/git/commits/"+commitSHA):
			return ExecResult{Stdout: `{"sha":"` + commitSHA + `","tree":{"sha":"` + treeSHA + `"}}`}, nil
		case strings.Contains(j, "repos/acme/demo/git/commits/infra502"):
			return httpErrs["502"], nil
		case strings.Contains(j, "repos/acme/demo/git/commits/missing404"):
			return httpErrs["404"], nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
	}

	app := newGitHubApp(runner)
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	rOK := callAppRPC(t, app, 2, "forge.get_commit_tree", map[string]any{"sha": commitSHA})
	if rOK["ok"] != true {
		t.Fatalf("get_commit_tree failed: %#v", rOK)
	}
	if got := rOK["result"].(map[string]any)["tree_sha"]; got != treeSHA {
		t.Fatalf("tree_sha = %#v, want %q", got, treeSHA)
	}
	if seenEndpoint != "repos/acme/demo/git/commits/"+commitSHA {
		t.Fatalf("endpoint = %q, want %q", seenEndpoint, "repos/acme/demo/git/commits/"+commitSHA)
	}

	rRepo := callAppRPC(t, app, 3, "forge.get_commit_tree", map[string]any{"repo": "acme/other", "sha": commitSHA})
	if rRepo["ok"] != true || rRepo["result"].(map[string]any)["tree_sha"] != treeSHA {
		t.Fatalf("get_commit_tree with explicit repo failed: %#v", rRepo)
	}

	rMissing := callAppRPC(t, app, 4, "forge.get_commit_tree", map[string]any{})
	if ok, _ := rMissing["ok"].(bool); ok || rMissing["error"].(map[string]any)["code"] != "INVALID_PARAMS" {
		t.Fatalf("expected INVALID_PARAMS on missing sha, got %#v", rMissing)
	}

	rInfra := callAppRPC(t, app, 5, "forge.get_commit_tree", map[string]any{"sha": "infra502"})
	if ok, _ := rInfra["ok"].(bool); ok || rInfra["error"].(map[string]any)["code"] != "BLOCKED_INFRA" {
		t.Fatalf("expected BLOCKED_INFRA on 502, got %#v", rInfra)
	}

	r404 := callAppRPC(t, app, 6, "forge.get_commit_tree", map[string]any{"sha": "missing404"})
	if ok, _ := r404["ok"].(bool); ok || r404["error"].(map[string]any)["code"] != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND on 404, got %#v", r404)
	}
}

func TestGitHubApp_GetMergeBase(t *testing.T) {
	httpErrs := loadGHHTTPErrors(t)
	const (
		baseSHA      = "1111111111111111111111111111111111111111"
		headSHA      = "2222222222222222222222222222222222222222"
		mergeBaseSHA = "3333333333333333333333333333333333333333"
	)

	var seenEndpoint string
	runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
		j := strings.Join(cmd, " ")
		if len(cmd) > 0 {
			seenEndpoint = cmd[len(cmd)-1]
		}
		switch {
		case strings.Contains(j, "repos/acme/demo/compare/"+baseSHA+"..."+headSHA):
			return ExecResult{Stdout: `{"status":"ahead","merge_base_commit":{"sha":"` + mergeBaseSHA + `"}}`}, nil
		case strings.Contains(j, "repos/acme/demo/compare/infra502..."+headSHA):
			return httpErrs["502"], nil
		case strings.Contains(j, "repos/acme/demo/compare/missing404..."+headSHA):
			return httpErrs["404"], nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
	}

	app := newGitHubApp(runner)
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	rOK := callAppRPC(t, app, 2, "forge.get_merge_base", map[string]any{"base": baseSHA, "head": headSHA})
	if rOK["ok"] != true {
		t.Fatalf("get_merge_base failed: %#v", rOK)
	}
	if got := rOK["result"].(map[string]any)["merge_base_sha"]; got != mergeBaseSHA {
		t.Fatalf("merge_base_sha = %#v, want %q", got, mergeBaseSHA)
	}
	if seenEndpoint != "repos/acme/demo/compare/"+baseSHA+"..."+headSHA {
		t.Fatalf("endpoint = %q, want %q", seenEndpoint, "repos/acme/demo/compare/"+baseSHA+"..."+headSHA)
	}

	rMissingBase := callAppRPC(t, app, 3, "forge.get_merge_base", map[string]any{"head": headSHA})
	if ok, _ := rMissingBase["ok"].(bool); ok || rMissingBase["error"].(map[string]any)["code"] != "INVALID_PARAMS" {
		t.Fatalf("expected INVALID_PARAMS on missing base, got %#v", rMissingBase)
	}

	rMissingHead := callAppRPC(t, app, 4, "forge.get_merge_base", map[string]any{"base": baseSHA})
	if ok, _ := rMissingHead["ok"].(bool); ok || rMissingHead["error"].(map[string]any)["code"] != "INVALID_PARAMS" {
		t.Fatalf("expected INVALID_PARAMS on missing head, got %#v", rMissingHead)
	}

	rInfra := callAppRPC(t, app, 5, "forge.get_merge_base", map[string]any{"base": "infra502", "head": headSHA})
	if ok, _ := rInfra["ok"].(bool); ok || rInfra["error"].(map[string]any)["code"] != "BLOCKED_INFRA" {
		t.Fatalf("expected BLOCKED_INFRA on 502, got %#v", rInfra)
	}

	r404 := callAppRPC(t, app, 6, "forge.get_merge_base", map[string]any{"base": "missing404", "head": headSHA})
	if ok, _ := r404["ok"].(bool); ok || r404["error"].(map[string]any)["code"] != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND on 404, got %#v", r404)
	}
}

func TestGitHubApp_EnsureRemoteBranch(t *testing.T) {
	httpErrs := loadGHHTTPErrors(t)
	const (
		baseSHA     = "1111111111111111111111111111111111111111"
		existingSHA = "2222222222222222222222222222222222222222"
	)

	t.Run("base_oid_short_circuit_and_escape_git_ref", func(t *testing.T) {
		var seenCmds []string
		var postBody string
		runner := func(_ context.Context, cmd []string, input *string) (ExecResult, error) {
			j := strings.Join(cmd, " ")
			seenCmds = append(seenCmds, j)
			ep := cmd[len(cmd)-1]
			switch {
			case ep == "repos/acme/demo/git/ref/heads/staging/feat%23a":
				return httpErrs["404"], nil
			case ep == "repos/acme/demo/git/refs" && strings.Contains(j, "-X POST"):
				if input != nil {
					postBody = *input
				}
				return ExecResult{Stdout: `{"ref":"refs/heads/staging/feat#a","object":{"sha":"` + baseSHA + `"}}`}, nil
			case strings.Contains(ep, "git/ref/heads/main"):
				t.Fatalf("expected base_oid short-circuit to skip GET git/ref/heads/main, got %q", j)
			}
			return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
		}
		app := newGitHubApp(runner)
		_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

		resp := callAppRPC(t, app, 2, "forge.ensure_remote_branch", map[string]any{
			"branch":         "staging/feat#a",
			"from_ref":       "main",
			"base_oid":       baseSHA,
			"fail_if_exists": true,
		})
		if resp["ok"] != true {
			t.Fatalf("ensure_remote_branch failed: %#v", resp)
		}
		res := resp["result"].(map[string]any)
		if res["branch"] != "staging/feat#a" || res["sha"] != baseSHA || res["created"] != true {
			t.Fatalf("unexpected result: %#v", res)
		}
		if !strings.Contains(postBody, `"ref":"refs/heads/staging/feat#a"`) || !strings.Contains(postBody, `"sha":"`+baseSHA+`"`) {
			t.Fatalf("unexpected POST payload: %s", postBody)
		}
		if len(seenCmds) != 2 {
			t.Fatalf("expected exactly 2 commands (GET branch + POST refs), got %d: %v", len(seenCmds), seenCmds)
		}
	})

	t.Run("idempotent_200_when_fail_if_exists_false", func(t *testing.T) {
		runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
			ep := cmd[len(cmd)-1]
			if ep == "repos/acme/demo/git/ref/heads/staging/x" {
				return ExecResult{Stdout: `{"ref":"refs/heads/staging/x","object":{"sha":"` + existingSHA + `"}}`}, nil
			}
			return ExecResult{ExitCode: 1, Stderr: "unexpected: " + strings.Join(cmd, " ")}, nil
		}
		app := newGitHubApp(runner)
		_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

		resp := callAppRPC(t, app, 2, "forge.ensure_remote_branch", map[string]any{
			"branch":         "staging/x",
			"from_ref":       "main",
			"fail_if_exists": false,
		})
		if resp["ok"] != true {
			t.Fatalf("expected idempotent ok, got %#v", resp)
		}
		res := resp["result"].(map[string]any)
		if res["branch"] != "staging/x" || res["sha"] != existingSHA || res["created"] != false {
			t.Fatalf("unexpected result: %#v", res)
		}
	})

	t.Run("conflict_200_when_fail_if_exists_true", func(t *testing.T) {
		runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
			ep := cmd[len(cmd)-1]
			if ep == "repos/acme/demo/git/ref/heads/staging/x" {
				return ExecResult{Stdout: `{"ref":"refs/heads/staging/x","object":{"sha":"` + existingSHA + `"}}`}, nil
			}
			return ExecResult{ExitCode: 1, Stderr: "unexpected: " + strings.Join(cmd, " ")}, nil
		}
		app := newGitHubApp(runner)
		_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

		resp := callAppRPC(t, app, 2, "forge.ensure_remote_branch", map[string]any{
			"branch":         "staging/x",
			"from_ref":       "main",
			"fail_if_exists": true,
		})
		if ok, _ := resp["ok"].(bool); ok || resp["error"].(map[string]any)["code"] != "CONFLICT" {
			t.Fatalf("expected CONFLICT, got %#v", resp)
		}
	})

	t.Run("race_422_reference_already_exists_fail_if_exists_true", func(t *testing.T) {
		runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
			ep := cmd[len(cmd)-1]
			switch ep {
			case "repos/acme/demo/git/ref/heads/staging/race":
				return httpErrs["404"], nil
			case "repos/acme/demo/git/refs":
				return ExecResult{ExitCode: 1, Stderr: `gh: Reference already exists (HTTP 422)`}, nil
			}
			return ExecResult{ExitCode: 1, Stderr: "unexpected: " + strings.Join(cmd, " ")}, nil
		}
		app := newGitHubApp(runner)
		_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

		resp := callAppRPC(t, app, 2, "forge.ensure_remote_branch", map[string]any{
			"branch":         "staging/race",
			"base_oid":       baseSHA,
			"fail_if_exists": true,
		})
		if ok, _ := resp["ok"].(bool); ok || resp["error"].(map[string]any)["code"] != "CONFLICT" {
			t.Fatalf("expected CONFLICT on 422 race, got %#v", resp)
		}
	})

	t.Run("race_422_reference_already_exists_fail_if_exists_false", func(t *testing.T) {
		refGets := 0
		runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
			ep := cmd[len(cmd)-1]
			switch ep {
			case "repos/acme/demo/git/ref/heads/staging/race":
				refGets++
				if refGets == 1 {
					return httpErrs["404"], nil
				}
				return ExecResult{Stdout: `{"ref":"refs/heads/staging/race","object":{"sha":"` + existingSHA + `"}}`}, nil
			case "repos/acme/demo/git/refs":
				return ExecResult{ExitCode: 1, Stderr: `gh: Reference already exists (HTTP 422)`}, nil
			}
			return ExecResult{ExitCode: 1, Stderr: "unexpected: " + strings.Join(cmd, " ")}, nil
		}
		app := newGitHubApp(runner)
		_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

		resp := callAppRPC(t, app, 2, "forge.ensure_remote_branch", map[string]any{
			"branch":         "staging/race",
			"base_oid":       baseSHA,
			"fail_if_exists": false,
		})
		if resp["ok"] != true {
			t.Fatalf("expected idempotent ok on 422 race when fail_if_exists=false, got %#v", resp)
		}
		res := resp["result"].(map[string]any)
		if res["sha"] != existingSHA || res["created"] != false {
			t.Fatalf("unexpected result on 422 race recovery: %#v", res)
		}
	})
}

func TestGitHubApp_CompareRefs(t *testing.T) {
	const (
		baseCommitSHA = "1111111111111111111111111111111111111111"
		mergeBaseSHA  = "2222222222222222222222222222222222222222"
	)

	t.Run("escapes_refs_maps_shas_and_truncates_over_250", func(t *testing.T) {
		commits := make([]map[string]any, 250)
		for i := 0; i < 250; i++ {
			commits[i] = map[string]any{
				"sha":     fmt.Sprintf("%040x", i+1),
				"parents": []map[string]any{{"sha": fmt.Sprintf("%040x", i)}},
				"commit": map[string]any{
					"verification": map[string]any{"verified": true, "reason": "valid"},
				},
			}
		}
		payload, _ := json.Marshal(map[string]any{
			"status":            "ahead",
			"ahead_by":          260,
			"behind_by":         0,
			"total_commits":     260,
			"base_commit":       map[string]any{"sha": baseCommitSHA},
			"merge_base_commit": map[string]any{"sha": mergeBaseSHA},
			"commits":           commits,
		})

		var seenEndpoint string
		runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
			seenEndpoint = cmd[len(cmd)-1]
			return ExecResult{Stdout: string(payload)}, nil
		}
		app := newGitHubApp(runner)
		_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

		resp := callAppRPC(t, app, 2, "forge.compare_refs", map[string]any{
			"base_ref": "staging/a#x",
			"head_ref": "feat/b#y",
		})
		if resp["ok"] != true {
			t.Fatalf("compare_refs failed: %#v", resp)
		}
		wantEp := "repos/acme/demo/compare/staging/a%23x...feat/b%23y"
		if seenEndpoint != wantEp {
			t.Fatalf("endpoint = %q, want %q", seenEndpoint, wantEp)
		}
		res := resp["result"].(map[string]any)
		if res["base_commit_sha"] != baseCommitSHA {
			t.Fatalf("base_commit_sha = %#v, want %q", res["base_commit_sha"], baseCommitSHA)
		}
		if res["merge_base_sha"] != mergeBaseSHA {
			t.Fatalf("merge_base_sha = %#v, want %q", res["merge_base_sha"], mergeBaseSHA)
		}
		if res["truncated"] != true {
			t.Fatalf("truncated = %#v, want true", res["truncated"])
		}
		if int(res["total_commits"].(float64)) != 260 {
			t.Fatalf("total_commits = %#v, want 260", res["total_commits"])
		}
		gotCommits := res["commits"].([]any)
		if len(gotCommits) != 250 {
			t.Fatalf("len(commits) = %d, want 250", len(gotCommits))
		}
		c0 := gotCommits[0].(map[string]any)
		if c0["verified"] != true || c0["verification_reason"] != "valid" {
			t.Fatalf("unexpected commit[0] verification metadata: %#v", c0)
		}
	})
}

func TestGitHubApp_MergeBranch(t *testing.T) {
	httpErrs := loadGHHTTPErrors(t)
	const mergeSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	runner := func(_ context.Context, cmd []string, input *string) (ExecResult, error) {
		j := strings.Join(cmd, " ")
		if !strings.Contains(j, "repos/acme/demo/merges") || !strings.Contains(j, "-X POST") {
			return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
		}
		body := ""
		if input != nil {
			body = *input
		}
		switch {
		case strings.Contains(body, `"head":"synced"`):
			return ExecResult{Stdout: `{"sha":"` + mergeSHA + `"}`}, nil
		case strings.Contains(body, `"head":"uptodate"`):
			return ExecResult{Stdout: ""}, nil
		case strings.Contains(body, `"head":"conflict"`):
			return ExecResult{ExitCode: 1, Stderr: `gh: Merge conflict (HTTP 409)`}, nil
		case strings.Contains(body, `"head":"missing"`):
			return httpErrs["404"], nil
		case strings.Contains(body, `"head":"release-409"`):
			return ExecResult{ExitCode: 1, Stderr: `gh: Not Found for release-409 (HTTP 404)`}, nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected body: " + body}, nil
	}
	app := newGitHubApp(runner)
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	rSynced := callAppRPC(t, app, 2, "forge.merge_branch", map[string]any{"base": "staging/x", "head": "synced", "commit_message": "sync"})
	if rSynced["ok"] != true {
		t.Fatalf("merge_branch synced failed: %#v", rSynced)
	}
	if res := rSynced["result"].(map[string]any); res["status"] != "synced" || res["merge_commit_sha"] != mergeSHA {
		t.Fatalf("unexpected synced result: %#v", res)
	}

	rUpToDate := callAppRPC(t, app, 3, "forge.merge_branch", map[string]any{"base": "staging/x", "head": "uptodate"})
	if rUpToDate["ok"] != true {
		t.Fatalf("merge_branch up_to_date failed: %#v", rUpToDate)
	}
	if res := rUpToDate["result"].(map[string]any); res["status"] != "up_to_date" {
		t.Fatalf("unexpected up_to_date result: %#v", res)
	}

	rConflict := callAppRPC(t, app, 4, "forge.merge_branch", map[string]any{"base": "staging/x", "head": "conflict"})
	if rConflict["ok"] != true {
		t.Fatalf("expected non-error conflict result, got %#v", rConflict)
	}
	if res := rConflict["result"].(map[string]any); res["status"] != "conflict" || res["conflict"] != true || strings.TrimSpace(fmt.Sprint(res["details"])) == "" {
		t.Fatalf("unexpected conflict result: %#v", res)
	}

	r404 := callAppRPC(t, app, 5, "forge.merge_branch", map[string]any{"base": "staging/x", "head": "missing"})
	if ok, _ := r404["ok"].(bool); ok || r404["error"].(map[string]any)["code"] != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND on 404, got %#v", r404)
	}

	r404With409Name := callAppRPC(t, app, 6, "forge.merge_branch", map[string]any{"base": "staging/x", "head": "release-409"})
	if ok, _ := r404With409Name["ok"].(bool); ok || r404With409Name["error"].(map[string]any)["code"] != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND (not conflict) for release-409 404, got %#v", r404With409Name)
	}
}

func TestGitHubApp_DeleteBranch(t *testing.T) {
	httpErrs := loadGHHTTPErrors(t)
	var seenEndpoints []string
	runner := func(_ context.Context, cmd []string, _ *string) (ExecResult, error) {
		ep := cmd[len(cmd)-1]
		seenEndpoints = append(seenEndpoints, ep)
		switch ep {
		case "repos/acme/demo/git/refs/heads/staging/del%23a":
			return ExecResult{Stdout: ""}, nil
		case "repos/acme/demo/git/refs/heads/staging/absent404":
			return httpErrs["404"], nil
		case "repos/acme/demo/git/refs/heads/staging/absent422":
			return ExecResult{ExitCode: 1, Stderr: `gh: Reference does not exist (HTTP 422)`}, nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected: " + ep}, nil
	}
	app := newGitHubApp(runner)
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	rDel := callAppRPC(t, app, 2, "forge.delete_branch", map[string]any{"branch": "staging/del#a"})
	if rDel["ok"] != true {
		t.Fatalf("delete_branch 204 failed: %#v", rDel)
	}
	resDel := rDel["result"].(map[string]any)
	if resDel["deleted"] != true || resDel["already_absent"] == true {
		t.Fatalf("unexpected 204 delete result: %#v", resDel)
	}
	if len(seenEndpoints) == 0 || seenEndpoints[0] != "repos/acme/demo/git/refs/heads/staging/del%23a" {
		t.Fatalf("expected escaped ref endpoint, got %v", seenEndpoints)
	}

	r404 := callAppRPC(t, app, 3, "forge.delete_branch", map[string]any{"branch": "staging/absent404"})
	if ok, _ := r404["ok"].(bool); ok || r404["error"].(map[string]any)["code"] != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND on plain HTTP 404, got %#v", r404)
	}

	r422 := callAppRPC(t, app, 4, "forge.delete_branch", map[string]any{"branch": "staging/absent422"})
	if r422["ok"] != true {
		t.Fatalf("delete_branch(staging/absent422) failed: %#v", r422)
	}
	res422 := r422["result"].(map[string]any)
	if res422["deleted"] != false || res422["already_absent"] != true {
		t.Fatalf("delete_branch(staging/absent422) = %#v, want deleted=false already_absent=true", res422)
	}

	t.Run("exit_127_command_not_found_returns_blocked_infra", func(t *testing.T) {
		cmdNotFoundRunner := func(_ context.Context, _ []string, _ *string) (ExecResult, error) {
			return ExecResult{ExitCode: 127, Stderr: "gh: command not found"}, nil
		}
		infraApp := newGitHubApp(cmdNotFoundRunner)
		_ = callAppRPC(t, infraApp, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

		rDelInfra := callAppRPC(t, infraApp, 2, "forge.delete_branch", map[string]any{"branch": "staging/x"})
		if ok, _ := rDelInfra["ok"].(bool); ok || rDelInfra["error"].(map[string]any)["code"] != "BLOCKED_INFRA" {
			t.Fatalf("expected BLOCKED_INFRA for delete_branch exit 127, got %#v", rDelInfra)
		}

		rEnsureInfra := callAppRPC(t, infraApp, 3, "forge.ensure_remote_branch", map[string]any{"branch": "staging/x", "base_oid": "1111111111111111111111111111111111111111"})
		if ok, _ := rEnsureInfra["ok"].(bool); ok || rEnsureInfra["error"].(map[string]any)["code"] != "BLOCKED_INFRA" {
			t.Fatalf("expected BLOCKED_INFRA for ensure_remote_branch exit 127, got %#v", rEnsureInfra)
		}
	})
}

func TestGitHubApp_CreatePRDraftAndURL(t *testing.T) {
	var lastPayload string
	runner := func(_ context.Context, cmd []string, input *string) (ExecResult, error) {
		if input != nil {
			lastPayload = *input
		}
		if strings.Contains(lastPayload, `"head":"h-html"`) {
			return ExecResult{Stdout: `{"number":88,"html_url":"https://github.com/acme/demo/pull/88","url":"https://api.github.com/repos/acme/demo/pulls/88"}`}, nil
		}
		if strings.Contains(lastPayload, `"head":"h-api-url"`) {
			return ExecResult{Stdout: `{"number":89,"url":"https://api.github.com/repos/acme/demo/pulls/89"}`}, nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected: " + lastPayload}, nil
	}
	app := newGitHubApp(runner)
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	rDraft := callAppRPC(t, app, 2, "forge.create_pr", map[string]any{
		"title": "Draft PR",
		"head":  "h-html",
		"base":  "main",
		"body":  "Body",
		"draft": true,
	})
	if rDraft["ok"] != true {
		t.Fatalf("create_pr draft failed: %#v", rDraft)
	}
	if !strings.Contains(lastPayload, `"draft":true`) {
		t.Fatalf("expected draft:true in payload, got %s", lastPayload)
	}
	resDraft := rDraft["result"].(map[string]any)
	if int(resDraft["number"].(float64)) != 88 || resDraft["url"] != "https://github.com/acme/demo/pull/88" {
		t.Fatalf("unexpected draft create_pr result: %#v", resDraft)
	}

	rFallback := callAppRPC(t, app, 3, "forge.create_pr", map[string]any{
		"title": "Fallback URL PR",
		"head":  "h-api-url",
		"base":  "main",
	})
	if rFallback["ok"] != true {
		t.Fatalf("create_pr url fallback failed: %#v", rFallback)
	}
	resFallback := rFallback["result"].(map[string]any)
	if int(resFallback["number"].(float64)) != 89 || resFallback["url"] != "https://api.github.com/repos/acme/demo/pulls/89" {
		t.Fatalf("unexpected fallback url create_pr result: %#v", resFallback)
	}
}

func TestGitHubApp_RunnerContextCancellation(t *testing.T) {
	t.Run("deadline_exceeded_maps_to_blocked_infra", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		runner := func(rctx context.Context, _ []string, _ *string) (ExecResult, error) {
			return ExecResult{}, rctx.Err()
		}
		_, err := invokeRunner(ctx, runner, []string{"gh", "api", "user"}, nil)
		var se *sdk.Error
		if !errors.As(err, &se) || se.Code != sdk.ErrCodeBlockedInfra {
			t.Fatalf("expected BLOCKED_INFRA on DeadlineExceeded, got %v", err)
		}
	})

	t.Run("canceled_ctx_in_runCmd_maps_to_blocked_infra", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := invokeRunner(ctx, runCmd, []string{"gh", "--version"}, nil)
		var se *sdk.Error
		if !errors.As(err, &se) || se.Code != sdk.ErrCodeBlockedInfra {
			t.Fatalf("expected BLOCKED_INFRA on canceled runCmd, got %v", err)
		}
	})
}


