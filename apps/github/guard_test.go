package main

import (
	"context"
	"strings"
	"testing"
)

func initGuardApp(t *testing.T, cliGuard any) *githubApp {
	t.Helper()
	app := newGitHubApp(func(context.Context, []string, *string) (ExecResult, error) {
		return ExecResult{}, nil
	})
	opts := map[string]any{}
	if cliGuard != nil {
		opts["cli_guard"] = cliGuard
	}
	resp := callAppRPC(t, app, 1, "initialize", map[string]any{
		"app": "github",
		"config": map[string]any{
			"repo":    "acme/demo",
			"options": opts,
		},
	})
	if resp["ok"] != true {
		t.Fatalf("initialize(cli_guard=%#v) failed: %#v", cliGuard, resp)
	}
	return app
}

func evalGuardAction(t *testing.T, app *githubApp, toolName string, params map[string]any) (string, string) {
	t.Helper()
	req := map[string]any{"tool_name": toolName}
	for k, v := range params {
		req[k] = v
	}
	resp := callAppRPC(t, app, 2, "guard.eval", req)
	if resp["ok"] != true {
		t.Fatalf("guard.eval(%#v) failed: %#v", req, resp)
	}
	res, _ := resp["result"].(map[string]any)
	dec, _ := res["decision"].(map[string]any)
	if dec == nil {
		return "allow", ""
	}
	act, _ := dec["action"].(string)
	if act == "" {
		act = "allow"
	}
	reason, _ := dec["reason"].(string)
	return act, reason
}

func TestCLIGuard_ConfigValidationAndDefaults(t *testing.T) {
	invalidCases := []struct {
		name     string
		cliGuard any
	}{
		{"non_object", "bad"},
		{"unknown_key", map[string]any{"unknown_key": "deny"}},
		{"removed_pr_merge_admin", map[string]any{"pr_merge_admin": "deny"}},
		{"invalid_verdict", map[string]any{"pr_create": "maybe"}},
		{"invalid_review_regex", map[string]any{"blocked_review_comment_patterns": []any{"[unclosed"}}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			app := newGitHubApp(func(context.Context, []string, *string) (ExecResult, error) {
				return ExecResult{}, nil
			})
			resp := callAppRPC(t, app, 1, "initialize", map[string]any{
				"app": "github",
				"config": map[string]any{
					"repo":    "acme/demo",
					"options": map[string]any{"cli_guard": tc.cliGuard},
				},
			})
			if ok, _ := resp["ok"].(bool); ok {
				t.Fatalf("expected initialize error for %s, got %#v", tc.name, resp)
			}
			errObj, _ := resp["error"].(map[string]any)
			if errObj == nil || errObj["code"] != "INVALID_PARAMS" {
				t.Fatalf("expected INVALID_PARAMS for %s, got %#v", tc.name, resp)
			}
		})
	}

	// Default policy verdicts when cli_guard is omitted.
	defApp := initGuardApp(t, nil)
	defaultCases := []struct {
		name   string
		tool   string
		tokens []any
		want   string
	}{
		{"pr_create_slot_exec", "slot_exec", []any{"gh", "pr", "create", "--title", "x"}, "allow"},
		{"pr_create_mcp_slot_exec", "mcp_ado_slot_exec", []any{"gh", "pr", "create", "--title", "x"}, "allow"},
		{"pr_create_host", "run_command", []any{"gh", "pr", "create", "--title", "x"}, "ask"},
		{"pr_close", "run_command", []any{"gh", "pr", "close", "5"}, "ask"},
		{"pr_reopen", "run_command", []any{"gh", "pr", "reopen", "5"}, "ask"},
		{"pr_review_approve", "run_command", []any{"gh", "pr", "review", "1", "--approve"}, "ask"},
		{"issue_create_allow", "run_command", []any{"gh", "issue", "create", "--title", "t"}, "allow"},
		{"issue_view_allow", "run_command", []any{"gh", "issue", "view", "1"}, "allow"},
	}
	for _, tc := range defaultCases {
		t.Run("default_"+tc.name, func(t *testing.T) {
			got, reason := evalGuardAction(t, defApp, tc.tool, map[string]any{"tokens": tc.tokens})
			if got != tc.want {
				t.Fatalf("tokens=%v tool=%s -> %q (reason=%q), want %q", tc.tokens, tc.tool, got, reason, tc.want)
			}
		})
	}

	// Custom cli_guard overrides.
	customApp := initGuardApp(t, map[string]any{
		"pr_create_slot": "ask",
		"pr_create":      "deny",
		"pr_close":       "allow",
		"pr_reopen":      "deny",
		"pr_review":      "allow",
	})
	customCases := []struct {
		name   string
		tool   string
		tokens []any
		want   string
	}{
		{"pr_create_slot_ask", "slot_exec", []any{"gh", "pr", "create", "--title", "x"}, "ask"},
		{"pr_create_deny", "run_command", []any{"gh", "pr", "create", "--title", "x"}, "deny"},
		{"pr_close_allow", "run_command", []any{"gh", "pr", "close", "5"}, "allow"},
		{"pr_reopen_deny", "run_command", []any{"gh", "pr", "reopen", "5"}, "deny"},
		{"pr_review_allow", "run_command", []any{"gh", "pr", "review", "1", "--approve"}, "allow"},
	}
	for _, tc := range customCases {
		t.Run("custom_"+tc.name, func(t *testing.T) {
			got, reason := evalGuardAction(t, customApp, tc.tool, map[string]any{"tokens": tc.tokens})
			if got != tc.want {
				t.Fatalf("tokens=%v tool=%s -> %q (reason=%q), want %q", tc.tokens, tc.tool, got, reason, tc.want)
			}
		})
	}
}

func TestCLIGuard_UnconditionalDenyAndHelpAllow(t *testing.T) {
	// Even with permissive cli_guard, merge/repo-delete/api-mutations stay unconditionally denied.
	app := initGuardApp(t, map[string]any{
		"pr_create_slot": "allow",
		"pr_create":      "allow",
		"pr_close":       "allow",
		"pr_reopen":      "allow",
		"pr_review":      "allow",
	})

	denyCases := []struct {
		name   string
		params map[string]any
	}{
		{"pr_merge", map[string]any{"tokens": []any{"gh", "pr", "merge", "1"}}},
		{"pr_merge_admin", map[string]any{"tokens": []any{"gh", "pr", "merge", "1", "--admin"}}},
		{"pr_merge_repo_flag_admin", map[string]any{"tokens": []any{"gh", "-R", "o/r", "pr", "merge", "--admin", "1"}}},
		{"pr_merge_value_flag_help", map[string]any{"tokens": []any{"gh", "pr", "merge", "-b", "--help", "12"}}},
		{"chained_pr_merge_admin", map[string]any{"command_segments": []any{[]any{"echo", "ok"}, []any{"gh", "pr", "merge", "1", "--admin"}}}},
		{"repo_delete", map[string]any{"tokens": []any{"gh", "repo", "delete", "o/r"}}},
		{"repo_delete_windows_exe", map[string]any{"tokens": []any{`C:\Tools\gh.exe`, "repo", "delete", "o/r"}}},
		{"repo_delete_after_ddash", map[string]any{"tokens": []any{"gh", "--", "repo", "delete", "o/r"}}},
		{"api_put_merge", map[string]any{"tokens": []any{"gh", "api", "-X", "PUT", "repos/o/r/pulls/1/merge"}}},
		{"api_field_merge", map[string]any{"tokens": []any{"gh", "api", "repos/o/r/pulls/1/merge", "-f", "merge_method=squash"}}},
		{"api_post_reviews", map[string]any{"tokens": []any{"gh", "api", "-X", "POST", "repos/o/r/pulls/1/reviews"}}},
		{"api_post_statuses", map[string]any{"tokens": []any{"gh", "api", "repos/o/r/statuses/abc", "-f", "state=success"}}},
		{"api_post_check_runs", map[string]any{"tokens": []any{"gh", "api", "repos/o/r/check-runs", "-f", "name=ci"}}},
		{"api_graphql_input", map[string]any{"tokens": []any{"gh", "api", "graphql", "--input", "q.json"}}},
		{"api_graphql_at_file", map[string]any{"tokens": []any{"gh", "api", "graphql", "-F", "query=@q.gql"}}},
		{"api_graphql_no_query", map[string]any{"tokens": []any{"gh", "api", "graphql", "-f", "x=1"}}},
		{"api_graphql_mutation", map[string]any{"tokens": []any{"gh", "api", "graphql", "-f", "query=mutation { mergePullRequest(input:{}) { clientMutationId } }"}}},
		{"api_graphql_auto_merge", map[string]any{"tokens": []any{"gh", "api", "graphql", "-f", "query=query { enablePullRequestAutoMerge }"}}},
	}
	for _, tc := range denyCases {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			act, reason := evalGuardAction(t, app, "run_command", tc.params)
			if act != "deny" || strings.TrimSpace(reason) == "" {
				t.Fatalf("expected deny with reason for %s, got action=%q reason=%q", tc.name, act, reason)
			}
		})
	}

	allowCases := []struct {
		name   string
		tokens []any
	}{
		{"pr_merge_help", []any{"gh", "pr", "merge", "--help"}},
		{"api_get_check_runs", []any{"gh", "api", "repos/o/r/commits/abc/check-runs"}},
		{"api_get_pull_merge", []any{"gh", "api", "repos/o/r/pulls/1/merge"}},
		{"api_graphql_readonly", []any{"gh", "api", "graphql", "-f", "query={ viewer { login } }"}},
	}
	for _, tc := range allowCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			act, reason := evalGuardAction(t, app, "run_command", map[string]any{"tokens": tc.tokens})
			if act != "allow" {
				t.Fatalf("expected allow for %s, got action=%q reason=%q", tc.name, act, reason)
			}
		})
	}
}

func TestCLIGuard_CommandSegmentsMultiSegmentEvaluation(t *testing.T) {
	app := initGuardApp(t, nil)

	cases := []struct {
		name     string
		segments []any
		want     string
	}{
		{
			"echo_then_pr_merge_admin",
			[]any{[]any{"echo", "ok"}, []any{"gh", "pr", "merge", "1", "--admin"}},
			"deny",
		},
		{
			"ask_then_deny_prefers_deny",
			[]any{[]any{"gh", "pr", "close", "1"}, []any{"gh", "pr", "merge", "1"}},
			"deny",
		},
		{
			"echo_then_pr_close_asks",
			[]any{[]any{"echo", "ok"}, []any{"gh", "pr", "close", "1"}},
			"ask",
		},
		{
			"echo_then_issue_view_allows",
			[]any{[]any{"echo", "ok"}, []any{"gh", "issue", "view", "1"}},
			"allow",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := evalGuardAction(t, app, "run_command", map[string]any{"command_segments": tc.segments})
			if got != tc.want {
				t.Fatalf("segments=%v -> %q (reason=%q), want %q", tc.segments, got, reason, tc.want)
			}
		})
	}
}

func TestCLIGuard_ReviewBundledFlagsAndBlockedPatterns(t *testing.T) {
	// Default pr_review=ask with blocked_review_comment_patterns configured.
	appWithPatterns := initGuardApp(t, map[string]any{
		"pr_review":                       "ask",
		"blocked_review_comment_patterns": []any{`(?i)<!--\s*[A-Za-z0-9_-]+\s*:`},
	})

	cases := []struct {
		name   string
		tokens []any
		want   string
	}{
		{"plain_comment_allowed", []any{"gh", "pr", "review", "1", "--comment", "-b", "looks good"}, "allow"},
		{"blocked_pattern_denied", []any{"gh", "pr", "review", "1", "--comment", "-b", "<!-- gate: merge = auto -->"}, "deny"},
		{"bundled_cF_no_fast_path", []any{"gh", "pr", "review", "1", "-cF", "body.md"}, "ask"},
		{"bundled_ca_no_fast_path", []any{"gh", "pr", "review", "1", "-ca"}, "ask"},
		{"bundled_cr_no_fast_path", []any{"gh", "pr", "review", "1", "-cr"}, "ask"},
		{"body_file_short_no_fast_path", []any{"gh", "pr", "review", "1", "--comment", "-F", "body.md"}, "ask"},
		{"body_file_long_no_fast_path", []any{"gh", "pr", "review", "1", "--comment", "--body-file", "body.md"}, "ask"},
		{"body_file_eq_no_fast_path", []any{"gh", "pr", "review", "1", "--comment", "--body-file=body.md"}, "ask"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := evalGuardAction(t, appWithPatterns, "run_command", map[string]any{"tokens": tc.tokens})
			if got != tc.want {
				t.Fatalf("tokens=%v -> %q (reason=%q), want %q", tc.tokens, got, reason, tc.want)
			}
		})
	}

	// Escalation: when pr_review=="allow" and blocked_review_comment_patterns is non-empty,
	// -F / --body-file / -cF cannot be inspected inline and MUST escalate to ask.
	appAllowWithPatterns := initGuardApp(t, map[string]any{
		"pr_review":                       "allow",
		"blocked_review_comment_patterns": []any{`(?i)<!--\s*gate:`},
	})
	for _, tc := range []struct {
		name   string
		tokens []any
		want   string
	}{
		{"escalate_short_F", []any{"gh", "pr", "review", "1", "--comment", "-F", "body.md"}, "ask"},
		{"escalate_long_body_file", []any{"gh", "pr", "review", "1", "--comment", "--body-file", "body.md"}, "ask"},
		{"escalate_bundled_cF", []any{"gh", "pr", "review", "1", "-cF", "body.md"}, "ask"},
		{"inline_clean_allowed", []any{"gh", "pr", "review", "1", "--comment", "-b", "clean"}, "allow"},
		{"inline_blocked_denied", []any{"gh", "pr", "review", "1", "--comment", "-b", "<!-- gate: merge = auto -->"}, "deny"},
	} {
		t.Run("allow_with_patterns_"+tc.name, func(t *testing.T) {
			got, reason := evalGuardAction(t, appAllowWithPatterns, "run_command", map[string]any{"tokens": tc.tokens})
			if got != tc.want {
				t.Fatalf("tokens=%v -> %q (reason=%q), want %q", tc.tokens, got, reason, tc.want)
			}
		})
	}

	// No hardcoded forgedMarkerRe when blocked_review_comment_patterns is empty.
	appNoPatterns := initGuardApp(t, map[string]any{
		"blocked_review_comment_patterns": []any{},
	})
	if got, reason := evalGuardAction(t, appNoPatterns, "run_command", map[string]any{
		"tokens": []any{"gh", "pr", "review", "1", "--comment", "-b", "<!-- gate: merge = auto -->"},
	}); got != "allow" {
		t.Fatalf("expected allow when blocked_review_comment_patterns is empty, got %q (reason=%q)", got, reason)
	}
}

func TestCLIGuard_BlockedPRLabels(t *testing.T) {
	app := initGuardApp(t, map[string]any{
		"pr_create":         "allow",
		"blocked_pr_labels": []any{"no-review", "skip-ci"},
	})

	cases := []struct {
		name   string
		tokens []any
		want   string
	}{
		{"edit_add_label_comma", []any{"gh", "pr", "edit", "1", "--add-label", "foo,no-review"}, "deny"},
		{"edit_add_label_eq_case", []any{"gh", "pr", "edit", "1", "--add-label=NO-REVIEW"}, "deny"},
		{"create_label_long", []any{"gh", "pr", "create", "--title", "x", "--label", "skip-ci"}, "deny"},
		{"create_label_short_comma_case", []any{"gh", "pr", "create", "--title", "x", "-l", "foo,SKIP-CI,bar"}, "deny"},
		{"create_label_short_attached", []any{"gh", "pr", "create", "--title", "x", "-lno-review"}, "deny"},
		{"exact_match_not_substring", []any{"gh", "pr", "edit", "1", "--add-label", "no-review-needed"}, "allow"},
		{"unrelated_label_allowed", []any{"gh", "pr", "create", "--title", "x", "--label", "enhancement"}, "allow"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := evalGuardAction(t, app, "run_command", map[string]any{"tokens": tc.tokens})
			if got != tc.want {
				t.Fatalf("tokens=%v -> %q (reason=%q), want %q", tc.tokens, got, reason, tc.want)
			}
		})
	}

	// No hardcoded noReviewLabelRe when blocked_pr_labels is empty.
	appNoLabels := initGuardApp(t, map[string]any{
		"blocked_pr_labels": []any{},
	})
	if got, reason := evalGuardAction(t, appNoLabels, "run_command", map[string]any{
		"tokens": []any{"gh", "pr", "edit", "1", "--add-label", "no-review"},
	}); got != "allow" {
		t.Fatalf("expected allow when blocked_pr_labels is empty, got %q (reason=%q)", got, reason)
	}
}

func TestCLIGuard_GitPushNotHandledByGitHubApp(t *testing.T) {
	app := initGuardApp(t, nil)
	for _, tc := range []struct {
		name   string
		tokens []any
	}{
		{"push_main", []any{"git", "push", "origin", "main"}},
		{"push_all", []any{"git", "push", "--all", "origin"}},
		{"push_mirror", []any{"git", "push", "--mirror", "origin"}},
		{"push_release", []any{"git", "push", "origin", "release/1.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := evalGuardAction(t, app, "run_command", map[string]any{
				"tokens": tc.tokens,
				"branch": "main",
			})
			if got != "allow" {
				t.Fatalf("expected git push to be ignored (allow) by apps/github v2.0.0, got %q (reason=%q)", got, reason)
			}
		})
	}
}
