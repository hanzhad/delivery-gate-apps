package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestGitHubApp_FetchPRSnapshotAndChecks(t *testing.T) {
	runner := func(cmd []string, _ *string) (ExecResult, error) {
		j := strings.Join(cmd, " ")
		switch {
		case strings.HasSuffix(j, "repos/acme/demo/pulls/12"):
			return ExecResult{Stdout: `{"number":12,"state":"open","draft":false,"mergeable":true,"title":"T","body":"B","head":{"ref":"feat/x","sha":"abc123"},"base":{"ref":"main","sha":"000111"},"user":{"login":"dev"},"labels":[{"name":"go"}]}`}, nil
		case strings.Contains(j, "pulls/12/files"):
			return ExecResult{Stdout: `[{"filename":"a.go","additions":3,"deletions":1,"status":"modified","patch":"@@ -1 +1 @@\n+abc"}]`}, nil
		case strings.Contains(j, "pulls/12/commits"):
			return ExecResult{Stdout: `[{"sha":"c1","commit":{"message":"init"},"parents":[{"sha":"p0"}]}]`}, nil
		case strings.Contains(j, "pulls/12/reviews"):
			return ExecResult{Stdout: `[{"user":{"login":"bot[bot]","type":"Bot"},"state":"commented","commit_id":"abc123","body":"ok","submitted_at":"2026-01-01T00:00:00Z"}]`}, nil
		case strings.Contains(j, "issues/12/comments"):
			return ExecResult{Stdout: `[{"id":5,"user":{"login":"u1"},"body":"hi","created_at":"2026-01-01T00:00:00Z"}]`}, nil
		case strings.Contains(j, "commits/abc123/check-runs"):
			return ExecResult{Stdout: `{"check_runs":[{"name":"verify","status":"completed","conclusion":"success"}]}`}, nil
		case strings.Contains(j, "actions/runs?head_sha=abc123"):
			return ExecResult{Stdout: `{"workflow_runs":[{"id":99,"name":"CI"}]}`}, nil
		case strings.Contains(j, "actions/runs/99/jobs"):
			return ExecResult{Stdout: `{"jobs":[{"name":"verify","status":"completed","conclusion":"success","steps":[{"name":"test","status":"completed","conclusion":"success"}]}]}`}, nil
		case strings.Contains(j, "commits/abc123/statuses"):
			return ExecResult{Stdout: `[{"context":"lint","state":"success"},{"context":"lint","state":"failure"},{"context":"deploy","state":"pending"}]`}, nil
		case strings.Contains(j, "pr view 12"):
			return ExecResult{Stdout: `{"reviewDecision":"APPROVED"}`}, nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
	}
	app := newGitHubApp(runner)
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	resp := callAppRPC(t, app, 2, "forge.fetch_pr_snapshot", map[string]any{"pr_number": 12})
	if resp["ok"] != true {
		t.Fatalf("fetch_pr_snapshot failed: %#v", resp)
	}
	res := resp["result"].(map[string]any)
	if res["files_status"] != "ok" || res["review_decision"] != "APPROVED" {
		t.Fatalf("unexpected snapshot status/decision: %#v", res)
	}
	checks := res["checks"].([]any)
	if len(checks) != 3 {
		t.Fatalf("expected 3 merged checks (1 job replacing check-run + 2 unique statuses), got %d: %#v", len(checks), checks)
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

func TestGitHubApp_EnsureRemoteBranch(t *testing.T) {
	// 1. Existing branch returns its SHA directly.
	app1 := newGitHubApp(func(cmd []string, _ *string) (ExecResult, error) {
		return ExecResult{Stdout: `{"object":{"sha":"exist111"}}`}, nil
	})
	_ = callAppRPC(t, app1, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})
	r1 := callAppRPC(t, app1, 2, "forge.ensure_remote_branch", map[string]any{"branch": "staging/x", "from_ref": "main"})
	if r1["ok"] != true || r1["result"].(map[string]any)["sha"] != "exist111" {
		t.Fatalf("existing branch failed: %#v", r1)
	}

	// 2. Missing branch + missing base ref preserves "/" in ref paths and falls back to commit lookup.
	posted := false
	var seenEndpoints []string
	app2 := newGitHubApp(func(cmd []string, _ *string) (ExecResult, error) {
		j := strings.Join(cmd, " ")
		seenEndpoints = append(seenEndpoints, cmd[len(cmd)-1])
		switch {
		case strings.Contains(j, "/git/ref/heads/"):
			return ExecResult{ExitCode: 1, Stderr: "HTTP 404 Not Found"}, nil
		case strings.Contains(j, "/commits/"):
			return ExecResult{Stdout: `{"sha":"commit222"}`}, nil
		case strings.Contains(j, "/git/refs") && strings.Contains(j, "-X POST"):
			posted = true
			return ExecResult{Stdout: `{"ref":"refs/heads/staging/x"}`}, nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected: " + j}, nil
	})
	_ = callAppRPC(t, app2, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})
	r2 := callAppRPC(t, app2, 2, "forge.ensure_remote_branch", map[string]any{"branch": "staging/x", "from_ref": "release/v1"})
	if r2["ok"] != true || r2["result"].(map[string]any)["sha"] != "commit222" || !posted {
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
			return ExecResult{Stdout: `{"number":77}`}, nil
		case strings.Contains(j, "pr edit 77"):
			lastAssignCmd = j
			return ExecResult{Stdout: ""}, nil
		case strings.Contains(j, "issues/77/comments"):
			return ExecResult{Stdout: `{"id":1}`}, nil
		case strings.Contains(j, "api user"):
			actorCalls++
			return ExecResult{Stdout: "octocat\n"}, nil
		case strings.Contains(j, "pulls/77/reviews"):
			lastApproveCmd = j
			return ExecResult{Stdout: `{"id":2}`}, nil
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
			return ExecResult{Stdout: `{"merge_commit_sha":"` + oid + `"}`}, nil
		}
		if strings.Contains(j, "pr merge 12") {
			return ExecResult{ExitCode: 1, Stderr: "HTTP 409 head commit mismatch"}, nil
		}
		if strings.Contains(j, "pr merge 13") {
			return ExecResult{ExitCode: 1, Stderr: "HTTP 503 service unavailable"}, nil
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
	if r4["ok"] != false || r4["error"].(map[string]any)["code"] != "BLOCKED_INFRA" {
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
