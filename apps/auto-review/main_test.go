package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

type hostCallbackFunc func(method string, params map[string]any) (any, *sdk.Error)

func runSessionWithHost(t *testing.T, app *autoReviewApp, cb hostCallbackFunc, frames ...map[string]any) []map[string]any {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	done := make(chan error, 1)
	go func() {
		err := sdk.Serve(context.Background(), app, appMeta(), inR, outW, appServeOpts(app)...)
		_ = outW.Close()
		done <- err
	}()

	reader := bufio.NewReader(outR)
	writeFrame := func(frame map[string]any) {
		b, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}

	var resps []map[string]any
	for _, f := range frames {
		writeFrame(f)
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatalf("read response for %v: %v", f["method"], err)
			}
			trimmed := strings.TrimSpace(string(line))
			if trimmed == "" {
				continue
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(trimmed), &msg); err != nil {
				t.Fatalf("unmarshal response %q: %v", trimmed, err)
			}
			if method, isCB := msg["method"].(string); isCB && method != "" {
				cbParams, _ := msg["params"].(map[string]any)
				if cb == nil {
					writeFrame(map[string]any{
						"api_version": 1,
						"id":          msg["id"],
						"ok":          false,
						"error": map[string]any{
							"code":    "HOST_UNAVAILABLE",
							"message": "unexpected host callback: " + method,
						},
					})
					continue
				}
				res, pe := cb(method, cbParams)
				if pe != nil {
					writeFrame(map[string]any{
						"api_version": 1,
						"id":          msg["id"],
						"ok":          false,
						"error": map[string]any{
							"code":    pe.Code,
							"message": pe.Message,
						},
					})
				} else {
					writeFrame(map[string]any{
						"api_version": 1,
						"id":          msg["id"],
						"ok":          true,
						"result":      res,
					})
				}
				continue
			}
			resps = append(resps, msg)
			break
		}
	}

	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}
	return resps
}

func assertPassiveHealthy(t *testing.T, health map[string]any) {
	t.Helper()
	ar, ok := health["auto_review"].(map[string]any)
	if !ok {
		t.Fatalf("missing auto_review health object: %#v", health)
	}
	if ar["registered"] != true || ar["enabled"] != true || ar["paused"] != false {
		t.Fatalf("expected passive healthy status, got %#v", ar)
	}
}

func findingCommits(t *testing.T, res map[string]any) []string {
	t.Helper()
	raw, ok := res["finding_commits"].([]any)
	if !ok {
		t.Fatalf("missing finding_commits slice in %#v", res)
	}
	out := make([]string, len(raw))
	for i, v := range raw {
		out[i] = v.(string)
	}
	return out
}

func evalAutoReview(
	t *testing.T,
	initOpts map[string]any,
	pr map[string]any,
	ctx map[string]any,
	cb hostCallbackFunc,
) map[string]any {
	t.Helper()
	app := newAutoReviewApp()
	initParams := map[string]any{"app": "auto-review"}
	if initOpts != nil {
		initParams["config"] = map[string]any{"repo": "acme/demo", "options": initOpts}
	}
	resps := runSessionWithHost(t, app, cb,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": initParams},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.evaluate", "params": map[string]any{"pr": pr, "context": ctx}},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	if ok, _ := resps[1]["ok"].(bool); !ok {
		t.Fatalf("reviewer.evaluate failed: %#v", resps[1])
	}
	return resps[1]["result"].(map[string]any)
}

func TestPassiveHealthAndEvaluateWithoutCLIOrEnv(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("AUTO_REVIEW_SSH_TARGET", "unreachable.invalid")
	t.Setenv("AUTO_REVIEW_PROJECTS_FILE", "/nonexistent/auto-review-projects.json")

	headSHA := strings.Repeat("a", 40)
	app := newAutoReviewApp()
	resps := runSessionWithHost(t, app, nil,
		map[string]any{
			"api_version": 1, "id": 1, "method": "initialize",
			"params": map[string]any{
				"app":    "auto-review",
				"config": map[string]any{"repo": "acme/demo"},
			},
		},
		map[string]any{
			"api_version": 1, "id": 2, "method": "reviewer.health",
			"params": map[string]any{"repo": "acme/demo"},
		},
		map[string]any{
			"api_version": 1, "id": 3, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr": map[string]any{
					"repo": "acme/demo", "number": 5, "author": "alice", "head_sha": headSHA,
					"reviews": []any{map[string]any{
						"author": "review-bot[bot]", "is_bot": true, "state": "APPROVED",
						"commit_oid": headSHA, "submitted_at": "2026-12-15T10:00:00Z", "body": "LGTM",
					}},
					"comments": []any{},
					"checks":   []any{},
				},
				"context": map[string]any{
					"repo": "acme/demo", "pr_number": 5, "head_sha": headSHA,
				},
			},
		},
		map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	)

	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("resp %d not ok: %#v", i, r)
		}
	}
	initRes := resps[0]["result"].(map[string]any)
	if initRes["name"] != "auto-review" || initRes["counts_toward_breaker"] != true {
		t.Fatalf("unexpected initRes: %#v", initRes)
	}
	assertPassiveHealthy(t, resps[1]["result"].(map[string]any))

	evalRes := resps[2]["result"].(map[string]any)
	if evalRes["status"] != "CLEAN" {
		t.Fatalf("expected CLEAN, got %#v", evalRes)
	}
	assertPassiveHealthy(t, evalRes["health"].(map[string]any))
}

func TestNativePRReviews(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	head := strings.Repeat("c", 40)
	oldSHA := strings.Repeat("b", 40)

	cases := []struct {
		name         string
		ctxOpts      map[string]any
		prAuthor     string
		reviews      []any
		wantStatus   string
		wantFindings []string
	}{
		{
			name:         "no_reviews_waits",
			prAuthor:     "alice",
			reviews:      []any{},
			wantStatus:   "WAIT",
			wantFindings: []string{},
		},
		{
			name:     "trusted_bot_approved_on_head_is_clean",
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true, "state": "APPROVED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z", "body": "",
			}},
			wantStatus:   "CLEAN",
			wantFindings: []string{},
		},
		{
			name:     "trusted_bot_changes_requested_on_head_is_findings",
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true, "state": "CHANGES_REQUESTED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z", "body": "Fix bug.",
			}},
			wantStatus:   "FINDINGS",
			wantFindings: []string{head},
		},
		{
			name:     "trusted_bot_commented_on_head_is_wait_never_clean",
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true, "state": "COMMENTED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z", "body": "Looks good!",
			}},
			wantStatus:   "WAIT",
			wantFindings: []string{},
		},
		{
			name:     "dismissed_review_ignored",
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true, "state": "DISMISSED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z", "body": "",
			}},
			wantStatus:   "WAIT",
			wantFindings: []string{},
		},
		{
			name:     "changes_requested_then_approved_returns_clean_and_keeps_finding_commits",
			prAuthor: "alice",
			reviews: []any{
				map[string]any{
					"author": "auto-review[bot]", "is_bot": true, "state": "CHANGES_REQUESTED",
					"commit_oid": oldSHA, "submitted_at": "2026-12-15T09:00:00Z", "body": "Fix bug.",
				},
				map[string]any{
					"author": "auto-review[bot]", "is_bot": true, "state": "APPROVED",
					"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z", "body": "Fixed.",
				},
			},
			wantStatus:   "CLEAN",
			wantFindings: []string{oldSHA},
		},
		{
			name:     "default_bot_only_ignores_human_approved",
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "bob", "is_bot": false, "state": "APPROVED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z", "body": "LGTM",
			}},
			wantStatus:   "WAIT",
			wantFindings: []string{},
		},
		{
			name:     "default_bot_only_ignores_pr_author_bot",
			prAuthor: "auto-review[bot]",
			reviews: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true, "state": "APPROVED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z", "body": "Self approve",
			}},
			wantStatus:   "WAIT",
			wantFindings: []string{},
		},
		{
			name:     "explicit_trusted_logins_accepts_listed_human",
			ctxOpts:  map[string]any{"trusted_logins": []any{"ci-reviewer"}},
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "ci-reviewer", "is_bot": false, "state": "APPROVED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z", "body": "OK",
			}},
			wantStatus:   "CLEAN",
			wantFindings: []string{},
		},
		{
			name:     "explicit_trusted_logins_ignores_unlisted_bot",
			ctxOpts:  map[string]any{"trusted_logins": []any{"ci-reviewer"}},
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true, "state": "APPROVED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z", "body": "OK",
			}},
			wantStatus:   "WAIT",
			wantFindings: []string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := map[string]any{"repo": "acme/demo", "head_sha": head}
			if tc.ctxOpts != nil {
				ctx["options"] = tc.ctxOpts
			}
			res := evalAutoReview(t, nil, map[string]any{
				"repo": "acme/demo", "number": 9, "author": tc.prAuthor, "head_sha": head,
				"reviews": tc.reviews, "comments": []any{}, "checks": []any{},
			}, ctx, nil)
			if res["status"] != tc.wantStatus {
				t.Fatalf("status = %v, want %s (full=%#v)", res["status"], tc.wantStatus, res)
			}
			if got := findingCommits(t, res); !slices.Equal(got, tc.wantFindings) {
				t.Fatalf("finding_commits = %#v, want %#v", got, tc.wantFindings)
			}
			assertPassiveHealthy(t, res["health"].(map[string]any))
		})
	}
}

func TestNativeCheckRuns(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	head := strings.Repeat("d", 40)

	cases := []struct {
		name         string
		extraOpts    map[string]any
		checks       []any
		wantStatus   string
		wantFindings []string
	}{
		{
			name: "queued_waits",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "auto-review-app",
				"status": "queued", "conclusion": nil,
			}},
			wantStatus:   "WAIT",
			wantFindings: []string{},
		},
		{
			name: "in_progress_waits",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "auto-review-app",
				"status": "in_progress", "conclusion": nil,
			}},
			wantStatus:   "WAIT",
			wantFindings: []string{},
		},
		{
			name: "success_is_clean",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "auto-review-app",
				"status": "completed", "conclusion": "success",
			}},
			wantStatus:   "CLEAN",
			wantFindings: []string{},
		},
		{
			name: "failure_is_findings_with_head_sha",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "auto-review-app",
				"status": "completed", "conclusion": "failure",
			}},
			wantStatus:   "FINDINGS",
			wantFindings: []string{head},
		},
		{
			name: "action_required_is_findings_with_head_sha",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "auto-review-app",
				"status": "completed", "conclusion": "action_required",
			}},
			wantStatus:   "FINDINGS",
			wantFindings: []string{head},
		},
		{
			name: "neutral_defaults_to_needs_owner",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "auto-review-app",
				"status": "completed", "conclusion": "neutral",
			}},
			wantStatus:   "NEEDS_OWNER",
			wantFindings: []string{},
		},
		{
			name:      "neutral_allowed_returns_clean",
			extraOpts: map[string]any{"allow_neutral": true},
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "auto-review-app",
				"status": "completed", "conclusion": "neutral",
			}},
			wantStatus:   "CLEAN",
			wantFindings: []string{},
		},
		{
			name: "timed_out_is_blocked_infra",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "auto-review-app",
				"status": "completed", "conclusion": "timed_out",
			}},
			wantStatus:   "BLOCKED_INFRA",
			wantFindings: []string{},
		},
		{
			name: "cancelled_is_blocked_infra",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "auto-review-app",
				"status": "completed", "conclusion": "cancelled",
			}},
			wantStatus:   "BLOCKED_INFRA",
			wantFindings: []string{},
		},
		{
			name: "stale_is_blocked_infra",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "auto-review-app",
				"status": "completed", "conclusion": "stale",
			}},
			wantStatus:   "BLOCKED_INFRA",
			wantFindings: []string{},
		},
		{
			name: "startup_failure_is_blocked_infra",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "auto-review-app",
				"status": "completed", "conclusion": "startup_failure",
			}},
			wantStatus:   "BLOCKED_INFRA",
			wantFindings: []string{},
		},
		{
			name: "untrusted_app_slug_spoofing_by_github_actions_ignored",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "github-actions",
				"status": "completed", "conclusion": "success",
			}},
			wantStatus:   "WAIT",
			wantFindings: []string{},
		},
		{
			name: "empty_app_slug_ignored",
			checks: []any{map[string]any{
				"name": "auto-review", "app_slug": "",
				"status": "completed", "conclusion": "success",
			}},
			wantStatus:   "WAIT",
			wantFindings: []string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := map[string]any{
				"check_run_name":    "auto-review",
				"trusted_app_slugs": []any{"auto-review-app"},
			}
			for k, v := range tc.extraOpts {
				opts[k] = v
			}
			res := evalAutoReview(t, nil, map[string]any{
				"repo": "acme/demo", "number": 10, "author": "alice", "head_sha": head,
				"reviews": []any{}, "comments": []any{}, "checks": tc.checks,
			}, map[string]any{
				"repo": "acme/demo", "head_sha": head, "options": opts,
			}, nil)
			if res["status"] != tc.wantStatus {
				t.Fatalf("status = %v, want %s (full=%#v)", res["status"], tc.wantStatus, res)
			}
			if got := findingCommits(t, res); !slices.Equal(got, tc.wantFindings) {
				t.Fatalf("finding_commits = %#v, want %#v", got, tc.wantFindings)
			}
		})
	}
}

func TestModeHandling(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	head := strings.Repeat("e", 40)

	approvedReview := []any{map[string]any{
		"author": "review-bot[bot]", "is_bot": true, "state": "APPROVED",
		"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z", "body": "",
	}}
	changesRequestedReview := []any{map[string]any{
		"author": "review-bot[bot]", "is_bot": true, "state": "CHANGES_REQUESTED",
		"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z", "body": "Fix issue.",
	}}
	successCheck := []any{map[string]any{
		"name": "auto-review", "app_slug": "auto-review-app",
		"status": "completed", "conclusion": "success",
	}}
	failureCheck := []any{map[string]any{
		"name": "auto-review", "app_slug": "auto-review-app",
		"status": "completed", "conclusion": "failure",
	}}
	inProgressCheck := []any{map[string]any{
		"name": "auto-review", "app_slug": "auto-review-app",
		"status": "in_progress", "conclusion": nil,
	}}

	cases := []struct {
		name       string
		mode       string
		reviews    []any
		checks     []any
		wantStatus string
	}{
		{"any_default_review_only_clean", "", approvedReview, []any{}, "CLEAN"},
		{"any_default_check_only_clean", "", []any{}, successCheck, "CLEAN"},
		{"any_fail_closed_when_check_fails", "any", approvedReview, failureCheck, "FINDINGS"},
		{"any_fail_closed_when_review_requests_changes", "any", changesRequestedReview, successCheck, "FINDINGS"},
		{"any_fail_closed_when_check_in_progress", "any", approvedReview, inProgressCheck, "WAIT"},
		{"review_mode_accepts_review_ignores_failing_check", "review", approvedReview, failureCheck, "CLEAN"},
		{"review_mode_ignores_passing_check_without_review", "review", []any{}, successCheck, "WAIT"},
		{"check_run_mode_accepts_passing_check", "check_run", []any{}, successCheck, "CLEAN"},
		{"check_run_mode_ignores_approved_review_without_check", "check_run", approvedReview, []any{}, "WAIT"},
		{"check_run_mode_ignores_changes_requested_review", "check_run", changesRequestedReview, successCheck, "CLEAN"},
		{"both_mode_requires_both_clean", "both", approvedReview, successCheck, "CLEAN"},
		{"both_mode_waits_without_check", "both", approvedReview, []any{}, "WAIT"},
		{"both_mode_waits_without_review", "both", []any{}, successCheck, "WAIT"},
		{"both_mode_waits_when_check_in_progress", "both", approvedReview, inProgressCheck, "WAIT"},
		{"both_mode_findings_when_check_fails", "both", approvedReview, failureCheck, "FINDINGS"},
		{"both_mode_findings_when_review_requests_changes", "both", changesRequestedReview, successCheck, "FINDINGS"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := map[string]any{
				"check_run_name":    "auto-review",
				"trusted_app_slugs": []any{"auto-review-app"},
			}
			if tc.mode != "" {
				opts["mode"] = tc.mode
			}
			res := evalAutoReview(t, nil, map[string]any{
				"repo": "acme/demo", "number": 11, "author": "alice", "head_sha": head,
				"reviews": tc.reviews, "comments": []any{}, "checks": tc.checks,
			}, map[string]any{
				"repo": "acme/demo", "head_sha": head, "options": opts,
			}, nil)
			if res["status"] != tc.wantStatus {
				t.Fatalf("mode=%q status=%v, want %s (full=%#v)", tc.mode, res["status"], tc.wantStatus, res)
			}
		})
	}
}

func TestCommitEquivalence(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	const (
		baseSHA      = "1111111111111111111111111111111111111111"
		reviewedSHA  = "2222222222222222222222222222222222222222"
		headSHA      = "3333333333333333333333333333333333333333"
		treeSame     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		treeDiff     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		mergeBase1   = "cccccccccccccccccccccccccccccccccccccccc"
		mergeBase2   = "dddddddddddddddddddddddddddddddddddddddd"
	)

	makePR := func(reviews []any) map[string]any {
		return map[string]any{
			"repo": "acme/demo", "number": 12, "author": "alice",
			"base_sha": baseSHA, "head_sha": headSHA,
			"reviews": reviews, "comments": []any{}, "checks": []any{},
		}
	}
	approvedOnPrior := []any{map[string]any{
		"author": "review-bot[bot]", "is_bot": true, "state": "APPROVED",
		"commit_oid": reviewedSHA, "submitted_at": "2026-12-21T10:00:00Z", "body": "",
	}}

	t.Run("default_tree_carries_over_when_tree_and_merge_base_match", func(t *testing.T) {
		var treeCalls, mbCalls int
		cb := func(method string, params map[string]any) (any, *sdk.Error) {
			switch method {
			case "host.forge_commit_tree":
				treeCalls++
				sha, _ := params["sha"].(string)
				if sha == reviewedSHA || sha == headSHA {
					return map[string]any{"tree_sha": treeSame}, nil
				}
				return nil, sdk.NewError("NOT_FOUND", "unknown sha", nil)
			case "host.forge_merge_base":
				mbCalls++
				return map[string]any{"merge_base_sha": mergeBase1}, nil
			}
			return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
		}
		res := evalAutoReview(t, nil, makePR(approvedOnPrior), map[string]any{
			"repo": "acme/demo", "base_sha": baseSHA, "head_sha": headSHA,
		}, cb)
		if res["status"] != "CLEAN" {
			t.Fatalf("expected CLEAN when tree and merge-base match, got %#v", res)
		}
		if treeCalls < 2 || mbCalls < 2 {
			t.Fatalf("expected host callbacks for tree (%d) and merge_base (%d)", treeCalls, mbCalls)
		}
	})

	t.Run("tree_fails_closed_when_tree_differs", func(t *testing.T) {
		cb := func(method string, params map[string]any) (any, *sdk.Error) {
			switch method {
			case "host.forge_commit_tree":
				if params["sha"] == reviewedSHA {
					return map[string]any{"tree_sha": treeSame}, nil
				}
				return map[string]any{"tree_sha": treeDiff}, nil
			case "host.forge_merge_base":
				return map[string]any{"merge_base_sha": mergeBase1}, nil
			}
			return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
		}
		res := evalAutoReview(t, nil, makePR(approvedOnPrior), map[string]any{
			"repo": "acme/demo", "base_sha": baseSHA, "head_sha": headSHA,
			"options": map[string]any{"commit_equivalence": "tree"},
		}, cb)
		if res["status"] != "WAIT" {
			t.Fatalf("expected WAIT when tree differs, got %#v", res)
		}
	})

	t.Run("tree_fails_closed_when_merge_base_differs", func(t *testing.T) {
		cb := func(method string, params map[string]any) (any, *sdk.Error) {
			switch method {
			case "host.forge_commit_tree":
				return map[string]any{"tree_sha": treeSame}, nil
			case "host.forge_merge_base":
				if params["head"] == reviewedSHA {
					return map[string]any{"merge_base_sha": mergeBase1}, nil
				}
				return map[string]any{"merge_base_sha": mergeBase2}, nil
			}
			return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
		}
		res := evalAutoReview(t, nil, makePR(approvedOnPrior), map[string]any{
			"repo": "acme/demo", "base_sha": baseSHA, "head_sha": headSHA,
			"options": map[string]any{"commit_equivalence": "tree"},
		}, cb)
		if res["status"] != "WAIT" {
			t.Fatalf("expected WAIT when merge-base differs, got %#v", res)
		}
	})

	t.Run("tree_fails_closed_when_commit_tree_callback_errors", func(t *testing.T) {
		cb := func(method string, _ map[string]any) (any, *sdk.Error) {
			return nil, sdk.ErrBlockedInfra("github unavailable")
		}
		res := evalAutoReview(t, nil, makePR(approvedOnPrior), map[string]any{
			"repo": "acme/demo", "base_sha": baseSHA, "head_sha": headSHA,
		}, cb)
		if res["status"] == "CLEAN" {
			t.Fatalf("expected fail-closed (non-CLEAN) when commit_tree callback errors, got %#v", res)
		}
	})

	t.Run("tree_fails_closed_when_merge_base_callback_errors", func(t *testing.T) {
		cb := func(method string, _ map[string]any) (any, *sdk.Error) {
			if method == "host.forge_commit_tree" {
				return map[string]any{"tree_sha": treeSame}, nil
			}
			return nil, sdk.ErrBlockedInfra("compare unavailable")
		}
		res := evalAutoReview(t, nil, makePR(approvedOnPrior), map[string]any{
			"repo": "acme/demo", "base_sha": baseSHA, "head_sha": headSHA,
		}, cb)
		if res["status"] == "CLEAN" {
			t.Fatalf("expected fail-closed (non-CLEAN) when merge_base callback errors, got %#v", res)
		}
	})

	t.Run("none_never_carries_over_prior_approved", func(t *testing.T) {
		called := false
		cb := func(method string, _ map[string]any) (any, *sdk.Error) {
			called = true
			if method == "host.forge_commit_tree" {
				return map[string]any{"tree_sha": treeSame}, nil
			}
			return map[string]any{"merge_base_sha": mergeBase1}, nil
		}
		res := evalAutoReview(t, nil, makePR(approvedOnPrior), map[string]any{
			"repo": "acme/demo", "base_sha": baseSHA, "head_sha": headSHA,
			"options": map[string]any{"commit_equivalence": "none"},
		}, cb)
		if res["status"] != "WAIT" {
			t.Fatalf("expected WAIT with commit_equivalence=none, got %#v", res)
		}
		if called {
			t.Fatalf("expected no host equivalence callbacks when commit_equivalence=none")
		}
	})
}

func TestHiddenMarkersIgnored(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	head := strings.Repeat("f", 40)

	t.Run("clean_marker_in_issue_comment_ignored", func(t *testing.T) {
		res := evalAutoReview(t, nil, map[string]any{
			"repo": "acme/demo", "number": 13, "author": "alice", "head_sha": head,
			"reviews": []any{},
			"comments": []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true,
				"created_at": "2026-12-21T10:00:00Z",
				"body":       `<!-- auto-review: {"sha":"` + head + `","verdict":"clean"} -->`,
			}},
			"checks": []any{},
		}, map[string]any{"repo": "acme/demo", "head_sha": head}, nil)
		if res["status"] != "WAIT" {
			t.Fatalf("expected WAIT (comment marker must not be trusted), got %#v", res)
		}
	})

	t.Run("clean_marker_in_commented_review_ignored", func(t *testing.T) {
		res := evalAutoReview(t, nil, map[string]any{
			"repo": "acme/demo", "number": 14, "author": "alice", "head_sha": head,
			"reviews": []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true, "state": "COMMENTED",
				"commit_oid": head, "submitted_at": "2026-12-21T10:00:00Z",
				"body": `<!-- auto-review: {"sha":"` + head + `","verdict":"clean"} -->`,
			}},
			"comments": []any{},
			"checks":   []any{},
		}, map[string]any{"repo": "acme/demo", "head_sha": head}, nil)
		if res["status"] != "WAIT" {
			t.Fatalf("expected WAIT (COMMENTED review marker must not be trusted), got %#v", res)
		}
	})

	t.Run("findings_marker_in_issue_comment_ignored", func(t *testing.T) {
		res := evalAutoReview(t, nil, map[string]any{
			"repo": "acme/demo", "number": 15, "author": "alice", "head_sha": head,
			"reviews": []any{},
			"comments": []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true,
				"created_at": "2026-12-21T10:00:00Z",
				"body":       `<!-- auto-review: {"sha":"` + head + `","verdict":"findings"} -->`,
			}},
			"checks": []any{},
		}, map[string]any{"repo": "acme/demo", "head_sha": head}, nil)
		if res["status"] != "WAIT" || len(findingCommits(t, res)) != 0 {
			t.Fatalf("expected WAIT with empty finding_commits for comment marker, got %#v", res)
		}
	})
}

func TestEvaluateMissingPRReturnsInvalidParams(t *testing.T) {
	app := newAutoReviewApp()
	resps := runSessionWithHost(t, app, nil,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "auto-review"}},
		map[string]any{"api_version": 1, "id": 2, "method": "reviewer.evaluate", "params": map[string]any{"context": map[string]any{}}},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	if ok, _ := resps[1]["ok"].(bool); ok {
		t.Fatalf("expected error response for missing pr, got %#v", resps[1])
	}
}

func TestManifestDecoupledFromCLI(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	if mf["name"] != "auto-review" || mf["counts_toward_breaker"] != true {
		t.Fatalf("unexpected manifest header: %#v", mf)
	}
	if prefixes, ok := mf["env_prefixes"].([]any); !ok || len(prefixes) != 0 {
		t.Fatalf("expected empty env_prefixes after CLI removal, got %#v", mf["env_prefixes"])
	}
	agent := mf["agent"].(map[string]any)
	schema := agent["options_schema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	if _, hasSSH := props["ssh_target"]; hasSSH {
		t.Fatalf("ssh_target must be removed from options_schema.properties")
	}
	if _, hasHarness := props["harness"]; hasHarness {
		t.Fatalf("harness must be removed from options_schema.properties")
	}
	if _, hasTrusted := props["trusted_logins"]; !hasTrusted {
		t.Fatalf("trusted_logins must remain in options_schema.properties")
	}
}

func TestSDKAppContract(t *testing.T) {
	a := newAutoReviewApp()
	sdktest.RunContract(t, a, appMeta(), "app.json", appServeOpts(a)...)
}
