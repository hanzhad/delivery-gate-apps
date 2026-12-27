package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
)

type ghErrorFixture struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

func loadGHFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(raw)
}

func loadGHHTTPErrors(t *testing.T) map[string]ExecResult {
	t.Helper()
	var parsed map[string]ghErrorFixture
	if err := json.Unmarshal([]byte(loadGHFixture(t, "http_errors.json")), &parsed); err != nil {
		t.Fatalf("parse http_errors.json: %v", err)
	}
	out := make(map[string]ExecResult, len(parsed))
	for status, fx := range parsed {
		out[status] = ExecResult{ExitCode: fx.ExitCode, Stdout: fx.Stdout, Stderr: fx.Stderr}
	}
	return out
}

func newFixtureGHRunner(t *testing.T) Runner {
	t.Helper()
	httpErrs := loadGHHTTPErrors(t)
	return func(_ context.Context, cmd []string, input *string) (ExecResult, error) {
		if len(cmd) < 3 || cmd[0] != "gh" || cmd[1] != "api" {
			return ExecResult{ExitCode: 1, Stderr: "unexpected cmd: " + strings.Join(cmd, " ")}, nil
		}
		ep := cmd[len(cmd)-1]
		switch ep {
		case "repos/acme/demo/pulls/12":
			return ExecResult{Stdout: loadGHFixture(t, "pr_rest.json")}, nil
		case "graphql":
			if input == nil || !strings.Contains(*input, "query") {
				return ExecResult{ExitCode: 1, Stderr: "missing graphql query payload"}, nil
			}
			return ExecResult{Stdout: loadGHFixture(t, "graphql_pr.json")}, nil
		case "repos/acme/demo/pulls?per_page=100":
			return ExecResult{Stdout: loadGHFixture(t, "pulls_paginated.json")}, nil
		case "repos/acme/demo/commits/abc123def4567890abc123def4567890abc12345/check-runs?per_page=100":
			return ExecResult{Stdout: loadGHFixture(t, "check_runs_paginated.json")}, nil
		case "repos/acme/demo/issues/77/comments":
			if input == nil || !strings.Contains(*input, `"body"`) {
				return ExecResult{ExitCode: 1, Stderr: "missing comment body"}, nil
			}
			return ExecResult{Stdout: loadGHFixture(t, "create_comment_response.json")}, nil
		case "errors/exec":
			return ExecResult{}, errors.New("exec: gh not found")
		}
		if status, ok := strings.CutPrefix(ep, "errors/"); ok {
			if res, found := httpErrs[status]; found {
				return res, nil
			}
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected endpoint: " + ep}, nil
	}
}

// RunGHExecContract verifies REST/GraphQL fixture parsing, pagination, and HTTP error classification.
func RunGHExecContract(t *testing.T, makeRunner func(t *testing.T) Runner) {
	t.Helper()
	const headSHA = "abc123def4567890abc123def4567890abc12345"

	t.Run("REST_PR_fixture", func(t *testing.T) {
		out, err := ghAPI(context.Background(), makeRunner(t), "repos/acme/demo/pulls/12", false, "GET", nil)
		if err != nil {
			t.Fatalf("ghAPI REST PR failed: %v", err)
		}
		pr, ok := out.(map[string]any)
		if !ok || mapInt(pr, "number") != 12 || mapStr(pr["head"], "sha", "") != headSHA || mergeableState(pr) != "MERGEABLE" {
			t.Fatalf("unexpected REST PR output: %#v", out)
		}
	})

	t.Run("GraphQL_fixture", func(t *testing.T) {
		payload := map[string]any{
			"query": `query { repository(owner: "acme", name: "demo") { pullRequest(number: 12) { reviewDecision mergeable } } }`,
		}
		out, err := ghAPI(context.Background(), makeRunner(t), "graphql", false, "POST", payload)
		if err != nil {
			t.Fatalf("ghAPI GraphQL failed: %v", err)
		}
		root, _ := out.(map[string]any)
		data, _ := root["data"].(map[string]any)
		repo, _ := data["repository"].(map[string]any)
		pr, _ := repo["pullRequest"].(map[string]any)
		if mapStr(pr, "reviewDecision", "") != "APPROVED" || mapStr(pr, "mergeable", "") != "MERGEABLE" {
			t.Fatalf("unexpected GraphQL PR output: %#v", out)
		}
	})

	t.Run("Paginated_nested_arrays", func(t *testing.T) {
		prs, err := ghList(context.Background(), makeRunner(t), "repos/acme/demo/pulls", "")
		if err != nil {
			t.Fatalf("ghList nested arrays failed: %v", err)
		}
		if len(prs) != 2 {
			t.Fatalf("expected 2 flattened PRs, got %d: %#v", len(prs), prs)
		}
		p0, _ := prs[0].(map[string]any)
		p1, _ := prs[1].(map[string]any)
		if mapInt(p0, "number") != 12 || mapInt(p1, "number") != 13 {
			t.Fatalf("unexpected PR numbers: %#v, %#v", p0, p1)
		}
	})

	t.Run("Paginated_keyed_pages", func(t *testing.T) {
		checks, err := ghList(context.Background(), makeRunner(t), "repos/acme/demo/commits/"+headSHA+"/check-runs", "check_runs")
		if err != nil {
			t.Fatalf("ghList keyed pages failed: %v", err)
		}
		if len(checks) != 2 {
			t.Fatalf("expected 2 check runs across pages, got %d: %#v", len(checks), checks)
		}
		if mapStr(checks[0], "name", "") != "verify" || mapStr(checks[1], "name", "") != "vet" {
			t.Fatalf("unexpected check run names: %#v", checks)
		}
	})

	t.Run("POST_with_stdin_json", func(t *testing.T) {
		out, err := ghAPI(context.Background(), makeRunner(t), "repos/acme/demo/issues/77/comments", false, "POST", map[string]any{"body": "hello"})
		if err != nil {
			t.Fatalf("ghAPI POST failed: %v", err)
		}
		comment, ok := out.(map[string]any)
		if !ok || mapInt(comment, "id") != 1001 || mapStr(comment, "body", "") != "hello" {
			t.Fatalf("unexpected comment output: %#v", out)
		}
	})

	t.Run("HTTP_error_classification", func(t *testing.T) {
		cases := []struct {
			status   string
			wantCode string
		}{
			{"401", "BLOCKED_INFRA"},
			{"403", "BLOCKED_INFRA"},
			{"404", "NOT_FOUND"},
			{"422", "INVALID_PARAMS"},
			{"502", "BLOCKED_INFRA"},
		}
		for _, tc := range cases {
			t.Run("HTTP_"+tc.status, func(t *testing.T) {
				_, err := ghAPI(context.Background(), makeRunner(t), "errors/"+tc.status, false, "GET", nil)
				var pe *sdk.Error
				if !errors.As(err, &pe) {
					t.Fatalf("expected *sdk.Error for HTTP %s, got %T (%v)", tc.status, err, err)
				}
				if pe.Code != tc.wantCode {
					t.Fatalf("HTTP %s code=%q want %q (msg=%q)", tc.status, pe.Code, tc.wantCode, pe.Message)
				}
			})
		}
	})

	t.Run("Runner_exec_error", func(t *testing.T) {
		if _, err := ghAPI(context.Background(), makeRunner(t), "errors/exec", false, "GET", nil); !isBlockedInfra(err) {
			t.Fatalf("expected BLOCKED_INFRA on runner error, got %v", err)
		}
	})
}

func TestGHExecContract_FixtureRunner(t *testing.T) {
	RunGHExecContract(t, newFixtureGHRunner)
}

func TestRaiseGHErrorClassification(t *testing.T) {
	httpErrs := loadGHHTTPErrors(t)
	cases := []struct {
		name     string
		res      ExecResult
		wantCode string
	}{
		{"exit 127 infra", ExecResult{ExitCode: 127, Stderr: "not found"}, "BLOCKED_INFRA"},
		{"http 401 infra", httpErrs["401"], "BLOCKED_INFRA"},
		{"http 403 rate limit infra", httpErrs["403"], "BLOCKED_INFRA"},
		{"http 502 bad gateway infra", httpErrs["502"], "BLOCKED_INFRA"},
		{"timeout infra", ExecResult{ExitCode: 1, Stderr: "context deadline exceeded"}, "BLOCKED_INFRA"},
		{"not found 404", httpErrs["404"], "NOT_FOUND"},
		{"validation 422", httpErrs["422"], "INVALID_PARAMS"},
		{"generic forge error", ExecResult{ExitCode: 1, Stderr: "unexpected failure"}, "FORGE_ERROR"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := raiseGHError(tc.res, "gh command failed")
			var pe *sdk.Error
			if !errors.As(err, &pe) {
				t.Fatalf("expected *sdk.Error, got %T", err)
			}
			if pe.Code != tc.wantCode {
				t.Fatalf("code=%q want %q (msg=%q)", pe.Code, tc.wantCode, pe.Message)
			}
		})
	}
}

func TestGHAPIArgumentShape(t *testing.T) {
	var seenCmd []string
	var seenInput string
	runner := func(_ context.Context, cmd []string, input *string) (ExecResult, error) {
		seenCmd = append([]string(nil), cmd...)
		if input != nil {
			seenInput = *input
		}
		return ExecResult{Stdout: loadGHFixture(t, "create_comment_response.json")}, nil
	}
	if _, err := ghAPI(context.Background(), runner, "repos/acme/demo/issues/77/comments", false, "POST", map[string]any{"body": "hello"}); err != nil {
		t.Fatalf("ghAPI error: %v", err)
	}
	wantCmd := []string{"gh", "api", "-X", "POST", "--input", "-", "repos/acme/demo/issues/77/comments"}
	if !reflect.DeepEqual(seenCmd, wantCmd) {
		t.Fatalf("cmd=%v want %v", seenCmd, wantCmd)
	}
	if seenInput != `{"body":"hello"}` {
		t.Fatalf("input=%q want json body", seenInput)
	}
}

func TestPatchBytesChangedFileAndPRSnapshot(t *testing.T) {
	if n := patchBytes("no hunk header"); n != 0 {
		t.Fatalf("expected 0 bytes without hunk, got %d", n)
	}
	patch := "@@ -1,2 +1,3 @@\n context\n+hello\n-old\n+привет"
	if got, want := patchBytes(patch), len("hello")+len("привет"); got != want {
		t.Fatalf("patchBytes=%d want %d", got, want)
	}

	cf := changedFile(map[string]any{
		"filename":          "a.go",
		"additions":         float64(2),
		"deletions":         float64(1),
		"status":            "renamed",
		"previous_filename": "old.go",
		"patch":             patch,
	})
	if cf["path"] != "a.go" || cf["additions"] != 2 || cf["deletions"] != 1 || cf["previous_path"] != "old.go" {
		t.Fatalf("unexpected changedFile: %#v", cf)
	}

	if mergeableState(map[string]any{"mergeable": true}) != "MERGEABLE" {
		t.Fatalf("expected MERGEABLE for true")
	}
	if mergeableState(map[string]any{"mergeable": false}) != "CONFLICTING" {
		t.Fatalf("expected CONFLICTING for false")
	}
	if mergeableState(map[string]any{"mergeable_state": "dirty"}) != "CONFLICTING" {
		t.Fatalf("expected CONFLICTING for dirty")
	}
	if mergeableState(map[string]any{}) != "UNKNOWN" {
		t.Fatalf("expected UNKNOWN for empty")
	}

	var pr map[string]any
	if err := json.Unmarshal([]byte(loadGHFixture(t, "pr_rest.json")), &pr); err != nil {
		t.Fatalf("unmarshal pr_rest.json: %v", err)
	}
	snap := prSnapshot("acme/demo", pr, map[string]any{"review_decision": "APPROVED"})
	if snap["number"] != 12 || snap["state"] != "OPEN" || snap["head_sha"] != "abc123def4567890abc123def4567890abc12345" || snap["review_decision"] != "APPROVED" {
		t.Fatalf("unexpected snapshot: %#v", snap)
	}
}
