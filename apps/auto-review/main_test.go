package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk/sdktest"
)

func runFrames(t *testing.T, app *autoReviewApp, frames ...map[string]any) []map[string]any {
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
	if err := app.sdkApp.ServeStdio(&in, &out); err != nil {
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

func TestPassiveHealthAndEvaluateWithoutCLIOrEnv(t *testing.T) {
	// Clear PATH and point legacy env vars at nonexistent targets to prove zero subprocess or file I/O.
	t.Setenv("PATH", t.TempDir())
	t.Setenv("AUTO_REVIEW_SSH_TARGET", "unreachable.invalid")
	t.Setenv("AUTO_REVIEW_PROJECTS_FILE", "/nonexistent/auto-review-projects.json")

	headSHA := strings.Repeat("a", 40)
	app := newAutoReviewApp()
	resps := runFrames(t, app,
		map[string]any{
			"api_version": 1, "id": 1, "method": "initialize",
			"params": map[string]any{
				"app": "auto-review",
				"config": map[string]any{
					"repo":    "acme/demo",
					"options": map[string]any{"ssh_target": "wsl", "harness": "codex"},
				},
			},
		},
		map[string]any{
			"api_version": 1, "id": 2, "method": "reviewer.health",
			"params": map[string]any{"repo": "acme/demo", "options": map[string]any{"ssh_target": "ssh-host"}},
		},
		map[string]any{
			"api_version": 1, "id": 3, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr": map[string]any{
					"repo": "acme/demo", "number": 5, "head_sha": headSHA,
					"reviews": []any{map[string]any{
						"author": "acme", "state": "COMMENTED", "commit_oid": headSHA,
						"submitted_at": "2026-12-15T10:00:00Z",
						"body":         `<!-- auto-review: {"sha":"` + headSHA + `","verdict":"clean"} -->`,
					}},
					"comments": []any{},
				},
				"context": map[string]any{
					"repo": "acme/demo", "pr_number": 5, "head_sha": headSHA,
					"options": map[string]any{"ssh_target": "wsl", "harness": "codex", "trusted_logins": []any{"acme"}},
					"gates":   map[string]any{"allow_commit_status": false, "reviewers": []any{}},
				},
			},
		},
		map[string]any{
			"api_version": 1, "id": 4, "method": "reviewer.format_rollup_bypass_marker",
			"params": map[string]any{"head_sha": headSHA, "slice_count": 3},
		},
		map[string]any{"api_version": 1, "id": 5, "method": "shutdown", "params": map[string]any{}},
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
	if evalRes["status"] != "CLEAN" || evalRes["reason"] != "clean" {
		t.Fatalf("expected CLEAN/clean, got %#v", evalRes)
	}
	assertPassiveHealthy(t, evalRes["health"].(map[string]any))

	wantMarker := `<!-- auto-review: {"sha":"` + headSHA + `","verdict":"clean","source":"pr-gate-rollup","slices":3} -->`
	if got := resps[3]["result"].(map[string]any)["marker"]; got != wantMarker {
		t.Fatalf("rollup marker = %q, want %q", got, wantMarker)
	}
}

func TestEvaluateVerdictAndBoundaryMatrix(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	head := strings.Repeat("c", 40)
	stale := strings.Repeat("f", 40)

	cases := []struct {
		name         string
		initOpts     map[string]any
		ctxOpts      map[string]any
		extraCtx     map[string]any
		headSHA      string
		prAuthor     string
		reviews      []any
		comments     []any
		wantStatus   string
		wantReason   string
		wantFindings []string
	}{
		{
			name:         "no_markers_waits",
			headSHA:      head,
			prAuthor:     "alice",
			wantStatus:   "WAIT",
			wantReason:   "awaiting",
			wantFindings: []string{},
		},
		{
			name:     "clean_7char_prefix_boundary_L",
			headSHA:  head,
			prAuthor: "alice",
			comments: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true,
				"created_at": "2026-12-15T10:00:00Z",
				"body":       `<!-- auto-review: {"sha":"` + head[:7] + `","verdict":"clean"} -->`,
			}},
			wantStatus:   "CLEAN",
			wantReason:   "clean",
			wantFindings: []string{},
		},
		{
			name:     "6char_prefix_below_boundary_L_minus_1_waits",
			headSHA:  head,
			prAuthor: "alice",
			comments: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true,
				"created_at": "2026-12-15T10:00:00Z",
				"body":       `<!-- auto-review: {"sha":"` + head[:6] + `","verdict":"clean"} -->`,
			}},
			wantStatus:   "WAIT",
			wantReason:   "awaiting",
			wantFindings: []string{},
		},
		{
			name:     "stale_sha_rejected",
			headSHA:  head,
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true, "state": "COMMENTED",
				"commit_oid": stale, "submitted_at": "2026-12-15T10:00:00Z",
				"body": `<!-- auto-review: {"sha":"` + stale + `","verdict":"clean"} -->`,
			}},
			wantStatus:   "WAIT",
			wantReason:   "awaiting",
			wantFindings: []string{},
		},
		{
			name:     "dismissed_review_ignored",
			headSHA:  head,
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true, "state": "DISMISSED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z",
				"body": `<!-- auto-review: {"sha":"` + head + `","verdict":"clean"} -->`,
			}},
			wantStatus:   "WAIT",
			wantReason:   "awaiting",
			wantFindings: []string{},
		},
		{
			name:     "skipped_low_risk_defaults_to_needs_owner",
			ctxOpts:  map[string]any{"trusted_logins": []any{"review-bot"}},
			extraCtx: map[string]any{"docs_only": true},
			headSHA:  head,
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "review-bot", "is_bot": false, "state": "COMMENTED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z",
				"body": `<!-- auto-review: {"sha":"` + head + `","verdict":"skipped_low_risk"} -->`,
			}},
			wantStatus:   "NEEDS_OWNER",
			wantReason:   "skipped_low_risk",
			wantFindings: []string{},
		},
		{
			name:     "skipped_low_risk_allowed_via_context_option",
			ctxOpts:  map[string]any{"trusted_logins": []any{"review-bot"}, "allow_skipped_low_risk": true},
			headSHA:  head,
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "review-bot", "is_bot": false, "state": "COMMENTED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z",
				"body": `<!-- auto-review: {"sha":"` + head + `","verdict":"skipped_low_risk"} -->`,
			}},
			wantStatus:   "CLEAN",
			wantReason:   "skipped_low_risk",
			wantFindings: []string{},
		},
		{
			name:     "skipped_low_risk_allowed_via_init_option",
			initOpts: map[string]any{"allow_skipped_low_risk": true},
			ctxOpts:  map[string]any{"trusted_logins": []any{"review-bot"}},
			headSHA:  head,
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "review-bot", "is_bot": false, "state": "COMMENTED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z",
				"body": `<!-- auto-review: {"sha":"` + head + `","verdict":"skipped_low_risk"} -->`,
			}},
			wantStatus:   "CLEAN",
			wantReason:   "skipped_low_risk",
			wantFindings: []string{},
		},
		{
			name:     "refused_size_verdict",
			headSHA:  head,
			prAuthor: "alice",
			comments: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true,
				"created_at": "2026-12-15T10:00:00Z",
				"body":       `<!-- auto-review: {"sha":"` + head + `","verdict":"refused_size"} -->`,
			}},
			wantStatus:   "REFUSED_SIZE",
			wantReason:   "refused_size",
			wantFindings: []string{},
		},
		{
			name:     "omitted_trusted_logins_rejects_human",
			headSHA:  head,
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "acme", "is_bot": false, "state": "COMMENTED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z",
				"body": `<!-- auto-review: {"sha":"` + head + `","verdict":"clean"} -->`,
			}},
			wantStatus:   "WAIT",
			wantReason:   "awaiting",
			wantFindings: []string{},
		},
		{
			name:     "omitted_trusted_logins_rejects_pr_author_bot",
			headSHA:  head,
			prAuthor: "auto-review[bot]",
			reviews: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true, "state": "COMMENTED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z",
				"body": `<!-- auto-review: {"sha":"` + head + `","verdict":"clean"} -->`,
			}},
			wantStatus:   "WAIT",
			wantReason:   "awaiting",
			wantFindings: []string{},
		},
		{
			name:     "explicit_trusted_logins_accepts_listed_and_rejects_unlisted",
			ctxOpts:  map[string]any{"trusted_logins": []any{"ci-reviewer"}},
			headSHA:  head,
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "auto-review[bot]", "is_bot": true, "state": "COMMENTED",
				"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z",
				"body": `<!-- auto-review: {"sha":"` + head + `","verdict":"clean"} -->`,
			}},
			wantStatus:   "WAIT",
			wantReason:   "awaiting",
			wantFindings: []string{},
		},
		{
			name:     "legacy_findings_review_and_newer_findings_comment",
			headSHA:  head,
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "bot[bot]", "is_bot": true, "state": "CHANGES_REQUESTED",
				"commit_oid": stale, "submitted_at": "2026-12-15T09:00:00Z",
				"body": "Automated review. Not an approval.\nFix bug.",
			}},
			comments: []any{map[string]any{
				"author": "bot[bot]", "is_bot": true,
				"created_at": "2026-12-15T10:00:00Z",
				"body":       `<!-- auto-review: {"sha":"` + head[:7] + `","verdict":"findings"} -->`,
			}},
			wantStatus:   "FINDINGS",
			wantReason:   "findings",
			wantFindings: []string{head[:7], stale},
		},
		{
			name:     "chronological_findings_then_clean_on_head_returns_clean_and_keeps_finding_commits",
			headSHA:  head,
			prAuthor: "alice",
			reviews: []any{map[string]any{
				"author": "bot[bot]", "is_bot": true, "state": "CHANGES_REQUESTED",
				"commit_oid": head, "submitted_at": "2026-12-15T09:00:00Z",
				"body": `<!-- auto-review: {"sha":"` + head + `","verdict":"findings"} -->`,
			}},
			comments: []any{map[string]any{
				"author": "bot[bot]", "is_bot": true,
				"created_at": "2026-12-15T10:00:00Z",
				"body":       `<!-- auto-review: {"sha":"` + head + `","verdict":"clean"} -->`,
			}},
			wantStatus:   "CLEAN",
			wantReason:   "clean",
			wantFindings: []string{head},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := newAutoReviewApp()
			initParams := map[string]any{"app": "auto-review"}
			if tc.initOpts != nil {
				initParams["config"] = map[string]any{"repo": "acme/demo", "options": tc.initOpts}
			}
			ctx := map[string]any{"repo": "acme/demo", "head_sha": tc.headSHA}
			if tc.ctxOpts != nil {
				ctx["options"] = tc.ctxOpts
			}
			for k, v := range tc.extraCtx {
				ctx[k] = v
			}
			reviews := tc.reviews
			if reviews == nil {
				reviews = []any{}
			}
			comments := tc.comments
			if comments == nil {
				comments = []any{}
			}

			resps := runFrames(t, app,
				map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": initParams},
				map[string]any{
					"api_version": 1, "id": 2, "method": "reviewer.evaluate",
					"params": map[string]any{
						"pr": map[string]any{
							"repo": "acme/demo", "number": 9, "author": tc.prAuthor, "head_sha": tc.headSHA,
							"reviews": reviews, "comments": comments,
						},
						"context": ctx,
					},
				},
				map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
			)
			res := resps[1]["result"].(map[string]any)
			if res["status"] != tc.wantStatus || res["reason"] != tc.wantReason {
				t.Fatalf("got status=%v reason=%v, want status=%s reason=%s (full=%#v)", res["status"], res["reason"], tc.wantStatus, tc.wantReason, res)
			}
			rawFcs := res["finding_commits"].([]any)
			gotFcs := make([]string, len(rawFcs))
			for i, v := range rawFcs {
				gotFcs[i] = v.(string)
			}
			if !slices.Equal(gotFcs, tc.wantFindings) {
				t.Fatalf("finding_commits = %#v, want %#v", gotFcs, tc.wantFindings)
			}
			assertPassiveHealthy(t, res["health"].(map[string]any))
		})
	}
}

func TestEvaluateNonBlockingFindingsExclusion(t *testing.T) {
	c1 := strings.Repeat("1", 40)
	c2 := strings.Repeat("2", 40)
	c3 := strings.Repeat("3", 40)
	head := strings.Repeat("4", 40)

	cases := []struct {
		name         string
		reviews      []any
		comments     []any
		wantStatus   string
		wantReason   string
		wantFindings []string
	}{
		{
			name: "head_non_blocking_findings_commented",
			reviews: []any{map[string]any{
				"author": "bot[bot]", "is_bot": true, "state": "COMMENTED", "commit_oid": head,
				"submitted_at": "2026-12-21T10:00:00Z",
				"body":         `<!-- auto-review: {"sha":"` + head + `","verdict":"findings","non_blocking":true} -->`,
			}},
			wantStatus:   "FINDINGS",
			wantReason:   "findings",
			wantFindings: []string{},
		},
		{
			name: "head_non_blocking_findings_changes_requested",
			reviews: []any{map[string]any{
				"author": "bot[bot]", "is_bot": true, "state": "CHANGES_REQUESTED", "commit_oid": head,
				"submitted_at": "2026-12-21T10:00:00Z",
				"body":         `<!-- auto-review: {"sha":"` + head + `","verdict":"findings","non_blocking":true} -->`,
			}},
			wantStatus:   "FINDINGS",
			wantReason:   "findings",
			wantFindings: []string{},
		},
		{
			name: "historical_non_blocking_findings_before_clean_head",
			reviews: []any{
				map[string]any{
					"author": "bot[bot]", "is_bot": true, "state": "CHANGES_REQUESTED", "commit_oid": c1,
					"submitted_at": "2026-12-21T09:00:00Z",
					"body":         `<!-- auto-review: {"sha":"` + c1 + `","verdict":"findings","non_blocking":true} -->`,
				},
				map[string]any{
					"author": "bot[bot]", "is_bot": true, "state": "COMMENTED", "commit_oid": head,
					"submitted_at": "2026-12-21T10:00:00Z",
					"body":         `<!-- auto-review: {"sha":"` + head + `","verdict":"clean"} -->`,
				},
			},
			wantStatus:   "CLEAN",
			wantReason:   "clean",
			wantFindings: []string{},
		},
		{
			name: "mixed_non_blocking_and_blocking_commits",
			reviews: []any{
				map[string]any{
					"author": "bot[bot]", "is_bot": true, "state": "CHANGES_REQUESTED", "commit_oid": c1,
					"submitted_at": "2026-12-21T09:00:00Z",
					"body":         `<!-- auto-review: {"sha":"` + c1 + `","verdict":"findings","non_blocking":true} -->`,
				},
				map[string]any{
					"author": "bot[bot]", "is_bot": true, "state": "CHANGES_REQUESTED", "commit_oid": c2,
					"submitted_at": "2026-12-21T09:10:00Z",
					"body":         `<!-- auto-review: {"sha":"` + c2 + `","verdict":"findings","non_blocking":false} -->`,
				},
				map[string]any{
					"author": "bot[bot]", "is_bot": true, "state": "COMMENTED", "commit_oid": c3,
					"submitted_at": "2026-12-21T09:20:00Z",
					"body":         `<!-- auto-review: {"sha":"` + c3 + `","verdict":"findings"} -->`,
				},
				map[string]any{
					"author": "bot[bot]", "is_bot": true, "state": "COMMENTED", "commit_oid": head,
					"submitted_at": "2026-12-21T10:00:00Z",
					"body":         `<!-- auto-review: {"sha":"` + head + `","verdict":"clean"} -->`,
				},
			},
			wantStatus:   "CLEAN",
			wantReason:   "clean",
			wantFindings: []string{c2, c3},
		},
		{
			name: "head_blocking_findings_non_blocking_false",
			reviews: []any{map[string]any{
				"author": "bot[bot]", "is_bot": true, "state": "CHANGES_REQUESTED", "commit_oid": head,
				"submitted_at": "2026-12-21T10:00:00Z",
				"body":         `<!-- auto-review: {"sha":"` + head + `","verdict":"findings","non_blocking":false} -->`,
			}},
			wantStatus:   "FINDINGS",
			wantReason:   "findings",
			wantFindings: []string{head},
		},
		{
			name: "head_blocking_findings_non_blocking_omitted",
			comments: []any{map[string]any{
				"author": "bot[bot]", "is_bot": true,
				"created_at": "2026-12-21T10:00:00Z",
				"body":       `<!-- auto-review: {"sha":"` + head + `","verdict":"findings"} -->`,
			}},
			wantStatus:   "FINDINGS",
			wantReason:   "findings",
			wantFindings: []string{head},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := newAutoReviewApp()
			reviews := tc.reviews
			if reviews == nil {
				reviews = []any{}
			}
			comments := tc.comments
			if comments == nil {
				comments = []any{}
			}
			resps := runFrames(t, app,
				map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "auto-review"}},
				map[string]any{
					"api_version": 1, "id": 2, "method": "reviewer.evaluate",
					"params": map[string]any{
						"pr": map[string]any{
							"repo": "acme/demo", "number": 125, "head_sha": head,
							"reviews": reviews, "comments": comments,
						},
						"context": map[string]any{"repo": "acme/demo", "head_sha": head},
					},
				},
				map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
			)
			res := resps[1]["result"].(map[string]any)
			if res["status"] != tc.wantStatus || res["reason"] != tc.wantReason {
				t.Fatalf("got status=%v reason=%v, want status=%s reason=%s (full=%#v)", res["status"], res["reason"], tc.wantStatus, tc.wantReason, res)
			}
			rawFcs := res["finding_commits"].([]any)
			gotFcs := make([]string, len(rawFcs))
			for i, v := range rawFcs {
				gotFcs[i] = v.(string)
			}
			if !slices.Equal(gotFcs, tc.wantFindings) {
				t.Fatalf("finding_commits = %#v, want %#v", gotFcs, tc.wantFindings)
			}
			assertPassiveHealthy(t, res["health"].(map[string]any))
		})
	}
}

func TestEvaluateMissingPRReturnsInvalidParams(t *testing.T) {
	app := newAutoReviewApp()
	resps := runFrames(t, app,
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
	if schema["additionalProperties"] != true {
		t.Fatalf("expected additionalProperties=true for legacy config compatibility, got %#v", schema["additionalProperties"])
	}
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
	if _, hasAllow := props["allow_skipped_low_risk"]; !hasAllow {
		t.Fatalf("allow_skipped_low_risk must remain in options_schema.properties")
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newAutoReviewApp().sdkApp
	})
}
