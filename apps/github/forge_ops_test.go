package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func newForgeFixtureRunner(t *testing.T) Runner {
	t.Helper()
	base := newFixtureGHRunner(t)
	const headSHA = "abc123def4567890abc123def4567890abc12345"
	return func(cmd []string, input *string) (ExecResult, error) {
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
			return base(cmd, input)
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
	runner := func(cmd []string, input *string) (ExecResult, error) {
		if strings.Contains(strings.Join(cmd, " "), "pulls/12/commits") {
			return ExecResult{Stdout: commitsPayload}, nil
		}
		return base(cmd, input)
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

func TestGitHubApp_EnsureRemoteBranch(t *testing.T) {
	httpErrs := loadGHHTTPErrors(t)

	// Existing branch returns its SHA directly from the git ref fixture.
	app1 := newGitHubApp(func(cmd []string, _ *string) (ExecResult, error) {
		return ExecResult{Stdout: loadGHFixture(t, "git_ref.json")}, nil
	})
	_ = callAppRPC(t, app1, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})
	r1 := callAppRPC(t, app1, 2, "forge.ensure_remote_branch", map[string]any{"branch": "staging/x", "from_ref": "main"})
	if r1["ok"] != true || r1["result"].(map[string]any)["sha"] != "1111111111111111111111111111111111111111" {
		t.Fatalf("existing branch failed: %#v", r1)
	}

	// Missing branch and base ref preserve "/" in ref paths and fall back to commit lookup.
	posted := false
	var seenEndpoints []string
	app2 := newGitHubApp(func(cmd []string, _ *string) (ExecResult, error) {
		j := strings.Join(cmd, " ")
		seenEndpoints = append(seenEndpoints, cmd[len(cmd)-1])
		switch {
		case strings.Contains(j, "/git/ref/heads/"):
			return httpErrs["404"], nil
		case strings.Contains(j, "/commits/"):
			return ExecResult{Stdout: loadGHFixture(t, "commit.json")}, nil
		case strings.Contains(j, "/git/refs") && strings.Contains(j, "-X POST"):
			posted = true
			return ExecResult{Stdout: loadGHFixture(t, "git_ref.json")}, nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
	})
	_ = callAppRPC(t, app2, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})
	r2 := callAppRPC(t, app2, 2, "forge.ensure_remote_branch", map[string]any{"branch": "staging/x", "from_ref": "release/v1"})
	if r2["ok"] != true || r2["result"].(map[string]any)["sha"] != "2222222222222222222222222222222222222222" || !posted {
		t.Fatalf("create branch fallback failed: r2=%#v posted=%v", r2, posted)
	}
	wantHead := "repos/acme/demo/git/ref/heads/staging/x"
	wantCommit := "repos/acme/demo/commits/release/v1"
	if len(seenEndpoints) < 3 || seenEndpoints[0] != wantHead || seenEndpoints[2] != wantCommit {
		t.Fatalf("expected unescaped slash ref paths (%q, %q), got %v", wantHead, wantCommit, seenEndpoints)
	}
	if got := escapeGitRef("feat/my branch#x"); got != "feat/my%20branch%23x" {
		t.Fatalf("escapeGitRef failed to encode segment special chars: %q", got)
	}
}

func TestGitHubApp_CreateAssignCommentActorApprove(t *testing.T) {
	actorCalls := 0
	var lastAssignCmd, lastApproveCmd string
	runner := func(cmd []string, _ *string) (ExecResult, error) {
		j := strings.Join(cmd, " ")
		switch {
		case strings.Contains(j, "repos/acme/demo/pulls") && strings.Contains(j, "-X POST") && !strings.Contains(j, "/reviews"):
			return ExecResult{Stdout: loadGHFixture(t, "create_pr_response.json")}, nil
		case strings.Contains(j, "pr edit 77"):
			lastAssignCmd = j
			return ExecResult{Stdout: ""}, nil
		case strings.Contains(j, "issues/77/comments"):
			return ExecResult{Stdout: loadGHFixture(t, "create_comment_response.json")}, nil
		case strings.Contains(j, "api user"):
			actorCalls++
			return ExecResult{Stdout: "octocat\n"}, nil
		case strings.Contains(j, "pulls/77/reviews"):
			lastApproveCmd = j
			return ExecResult{Stdout: loadGHFixture(t, "create_review_response.json")}, nil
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

	rA1 := callAppRPC(t, app, 5, "forge.current_actor", map[string]any{})
	rA2 := callAppRPC(t, app, 6, "forge.current_actor", map[string]any{})
	if rA1["result"].(map[string]any)["actor"] != "octocat" || rA2["result"].(map[string]any)["actor"] != "octocat" || actorCalls != 1 {
		t.Fatalf("current_actor caching failed: rA1=%#v rA2=%#v calls=%d", rA1, rA2, actorCalls)
	}

	rApprove := callAppRPC(t, app, 7, "forge.approve_pr", map[string]any{"pr_number": 77, "head_sha": "0123456789abcdef0123456789abcdef01234567"})
	if rApprove["ok"] != true || !strings.Contains(lastApproveCmd, "event=APPROVE") || !strings.Contains(lastApproveCmd, "0123456789ab") {
		t.Fatalf("approve_pr failed: resp=%#v cmd=%q", rApprove, lastApproveCmd)
	}
}

func TestGitHubApp_SquashMergeAndManifestMetadata(t *testing.T) {
	httpErrs := loadGHHTTPErrors(t)
	oid := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pollCalls := 0
	runner := func(cmd []string, _ *string) (ExecResult, error) {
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
		runner := func(cmd []string, _ *string) (ExecResult, error) {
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
		runner := func(cmd []string, _ *string) (ExecResult, error) {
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
		runner := func(cmd []string, _ *string) (ExecResult, error) {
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
		runner := func(cmd []string, _ *string) (ExecResult, error) {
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
	runner := func(cmd []string, input *string) (ExecResult, error) {
		if strings.Contains(strings.Join(cmd, " "), "commits/"+headSHA+"/check-runs") {
			return ExecResult{Stdout: checkRunsPayload}, nil
		}
		return base(cmd, input)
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
	runner := func(cmd []string, _ *string) (ExecResult, error) {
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
	runner := func(cmd []string, _ *string) (ExecResult, error) {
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

