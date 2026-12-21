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

func TestInitializeHealthAndBypassMarker(t *testing.T) {
	resps := runFrames(t,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "human-approval"}},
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
	if initRes["name"] != "human-approval" || initRes["version"] != "0.3.0" {
		t.Fatalf("unexpected init name/version: %#v", initRes)
	}
	provides, _ := initRes["provides"].([]any)
	if len(provides) != 1 || provides[0] != "reviewer" {
		t.Fatalf("expected provides=[reviewer], got %#v", provides)
	}
	if initRes["run_last"] != true {
		t.Fatalf("expected run_last=true, got %#v", initRes["run_last"])
	}
	ha := resps[1]["result"].(map[string]any)["human_approval"].(map[string]any)
	if ha["registered"] != true || ha["enabled"] != true {
		t.Fatalf("unexpected health: %#v", ha)
	}
	if resps[2]["result"].(map[string]any)["marker"] != nil {
		t.Fatalf("expected nil marker, got %#v", resps[2]["result"])
	}
	if resps[3]["result"].(map[string]any)["ok"] != true {
		t.Fatalf("expected ok=true, got %#v", resps[3]["result"])
	}
}

func TestEvaluateApprovalsBotsAuthorsAndSHAMatching(t *testing.T) {
	head := "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	oldSHA := strings.Repeat("f", 40)

	cases := []struct {
		name         string
		reviews      []any
		opts         map[string]any
		wantStatus   string
		wantFindings []string
	}{
		{
			name:       "no_reviews",
			reviews:    []any{},
			opts:       map[string]any{},
			wantStatus: "NEEDS_OWNER",
		},
		{
			name: "pr_author_self_approval_ignored",
			reviews: []any{
				map[string]any{"author": "alice", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
			},
			opts:       map[string]any{},
			wantStatus: "NEEDS_OWNER",
		},
		{
			name: "bot_flag_ignored_by_default",
			reviews: []any{
				map[string]any{"author": "helper", "is_bot": true, "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
			},
			opts:       map[string]any{},
			wantStatus: "NEEDS_OWNER",
		},
		{
			name: "bot_suffix_ignored_by_default",
			reviews: []any{
				map[string]any{"author": "ci-app[bot]", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
			},
			opts:       map[string]any{},
			wantStatus: "NEEDS_OWNER",
		},
		{
			name: "stale_head_sha_ignored",
			reviews: []any{
				map[string]any{"author": "bob", "state": "APPROVED", "commit_oid": oldSHA, "submitted_at": "2026-12-15T10:00:00Z"},
			},
			opts:       map[string]any{},
			wantStatus: "NEEDS_OWNER",
		},
		{
			name: "excluded_login_and_marker_ignored",
			reviews: []any{
				map[string]any{"author": "carol", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
				map[string]any{"author": "dave", "state": "APPROVED", "commit_oid": head, "body": "<!-- bot-review: ok -->", "submitted_at": "2026-12-15T10:01:00Z"},
			},
			opts:       map[string]any{"exclude_logins": []any{"carol"}, "exclude_body_markers": []any{"<!-- bot-review:"}},
			wantStatus: "NEEDS_OWNER",
		},
		{
			name: "valid_human_approval_exact_sha",
			reviews: []any{
				map[string]any{"author": "bob", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
			},
			opts:       map[string]any{},
			wantStatus: "CLEAN",
		},
		{
			name: "valid_human_approval_prefix_sha",
			reviews: []any{
				map[string]any{"author": "bob", "state": "APPROVED", "commit_oid": head[:7], "submitted_at": "2026-12-15T10:00:00Z"},
			},
			opts:       map[string]any{},
			wantStatus: "CLEAN",
		},
		{
			name: "min_approvals_two_needs_second_human",
			reviews: []any{
				map[string]any{"author": "bob", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
			},
			opts:       map[string]any{"min_approvals": 2},
			wantStatus: "NEEDS_OWNER",
		},
		{
			name: "min_approvals_two_satisfied",
			reviews: []any{
				map[string]any{"author": "bob", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
				map[string]any{"author": "carol", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:01:00Z"},
			},
			opts:       map[string]any{"min_approvals": 2},
			wantStatus: "CLEAN",
		},
		{
			name: "ignore_bots_false_accepts_bot",
			reviews: []any{
				map[string]any{"author": "ci-app[bot]", "is_bot": true, "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
			},
			opts:       map[string]any{"ignore_bots": false},
			wantStatus: "CLEAN",
		},
		{
			name: "active_changes_requested_returns_findings",
			reviews: []any{
				map[string]any{"author": "bob", "state": "CHANGES_REQUESTED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
				map[string]any{"author": "carol", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:01:00Z"},
			},
			opts:         map[string]any{},
			wantStatus:   "FINDINGS",
			wantFindings: []string{head},
		},
		{
			name: "changes_requested_superseded_by_approval",
			reviews: []any{
				map[string]any{"author": "bob", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:05:00Z"},
				map[string]any{"author": "bob", "state": "CHANGES_REQUESTED", "commit_oid": oldSHA, "submitted_at": "2026-12-15T10:00:00Z"},
			},
			opts:         map[string]any{},
			wantStatus:   "CLEAN",
			wantFindings: []string{oldSHA},
		},
		{
			name: "dismissed_approval_returns_needs_owner",
			reviews: []any{
				map[string]any{"author": "bob", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
				map[string]any{"author": "bob", "state": "DISMISSED", "commit_oid": head, "submitted_at": "2026-12-15T10:02:00Z"},
			},
			opts:       map[string]any{},
			wantStatus: "NEEDS_OWNER",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resps := runFrames(t,
				map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "human-approval"}},
				map[string]any{
					"api_version": 1, "id": 2, "method": "reviewer.evaluate",
					"params": map[string]any{
						"pr":      map[string]any{"author": "alice", "head_sha": head, "reviews": tc.reviews},
						"context": map[string]any{"head_sha": head, "options": tc.opts},
					},
				},
				map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
			)
			if ok, _ := resps[1]["ok"].(bool); !ok {
				t.Fatalf("evaluate failed: %#v", resps[1])
			}
			res := resps[1]["result"].(map[string]any)
			if res["status"] != tc.wantStatus {
				t.Fatalf("status=%v, want %s (full=%#v)", res["status"], tc.wantStatus, res)
			}
			if tc.wantFindings != nil {
				got, _ := res["finding_commits"].([]any)
				if len(got) != len(tc.wantFindings) {
					t.Fatalf("finding_commits=%#v, want %#v", got, tc.wantFindings)
				}
				for i, want := range tc.wantFindings {
					if got[i] != want {
						t.Fatalf("finding_commits[%d]=%v, want %s", i, got[i], want)
					}
				}
			}
		})
	}
}

func TestEvaluateOptionsMergeAndMissingPR(t *testing.T) {
	head := "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	resps := runFrames(t,
		map[string]any{
			"api_version": 1, "id": 1, "method": "initialize",
			"params": map[string]any{
				"app": "human-approval",
				"config": map[string]any{
					"options": map[string]any{"exclude_body_markers": "<!-- auto:"},
				},
			},
		},
		map[string]any{
			"api_version": 1, "id": 2, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr": map[string]any{
					"author":   "alice",
					"head_sha": head,
					"reviews": []any{
						map[string]any{"author": "bob", "state": "APPROVED", "commit_oid": head, "body": "<!-- auto: ok -->", "submitted_at": "2026-12-15T10:00:00Z"},
						map[string]any{"author": "carol", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:01:00+00:00"},
					},
				},
				"context": map[string]any{
					"gates": map[string]any{
						"reviewers": []any{
							map[string]any{"kind": "human-approval", "min_approvals": 2},
						},
					},
				},
			},
		},
		map[string]any{
			"api_version": 1, "id": 3, "method": "reviewer.evaluate",
			"params": map[string]any{"context": map[string]any{}},
		},
		map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	)
	res := resps[1]["result"].(map[string]any)
	if res["status"] != "NEEDS_OWNER" {
		t.Fatalf("expected NEEDS_OWNER with min_approvals=2 and marker excluded, got %#v", res)
	}
	if ok, _ := resps[2]["ok"].(bool); ok {
		t.Fatalf("expected error on missing pr, got %#v", resps[2])
	}
}

func TestManifestRunLastAndVersion(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	if mf["name"] != "human-approval" || mf["kind"] != "reviewer" || mf["run_last"] != true {
		t.Fatalf("unexpected manifest header: %#v", mf)
	}
	ow := mf["option_weakening"].(map[string]any)
	if ow["min_approvals"] != "decrease" || ow["ignore_bots"] != "false" {
		t.Fatalf("unexpected option_weakening: %#v", ow)
	}
}

func TestSDKAppContract(t *testing.T) {
	a := newApp()
	sdktest.RunContract(t, a, appMeta(), "app.json", appServeOpts(a)...)
}
