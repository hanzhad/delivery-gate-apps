package github

import (
	"errors"
	"reflect"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

func TestRaiseGHErrorClassification(t *testing.T) {
	cases := []struct {
		name     string
		res      ExecResult
		wantCode string
	}{
		{"exit 127 infra", ExecResult{ExitCode: 127, Stderr: "not found"}, "BLOCKED_INFRA"},
		{"http 401 infra", ExecResult{ExitCode: 1, Stderr: "gh: HTTP 401: Bad credentials"}, "BLOCKED_INFRA"},
		{"rate limit infra", ExecResult{ExitCode: 1, Stderr: "API rate limit exceeded"}, "BLOCKED_INFRA"},
		{"timeout infra", ExecResult{ExitCode: 1, Stderr: "context deadline exceeded"}, "BLOCKED_INFRA"},
		{"not found 404", ExecResult{ExitCode: 1, Stderr: "gh: Not Found (HTTP 404)"}, "NOT_FOUND"},
		{"validation 422", ExecResult{ExitCode: 1, Stderr: "gh: Validation Failed (HTTP 422)"}, "INVALID_PARAMS"},
		{"generic forge error", ExecResult{ExitCode: 1, Stderr: "unexpected failure"}, "FORGE_ERROR"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := RaiseGHError(tc.res, "gh command failed")
			var pe *sdk.ProtoError
			if !errors.As(err, &pe) {
				t.Fatalf("expected *sdk.ProtoError, got %T", err)
			}
			if pe.Code != tc.wantCode {
				t.Fatalf("code=%q want %q (msg=%q)", pe.Code, tc.wantCode, pe.Message)
			}
		})
	}
}

func TestGHAPIAndGHList(t *testing.T) {
	var seenCmd []string
	var seenInput string
	runner := func(cmd []string, input *string) (ExecResult, error) {
		seenCmd = append([]string(nil), cmd...)
		if input != nil {
			seenInput = *input
		}
		return ExecResult{ExitCode: 0, Stdout: `{"ok":true}`}, nil
	}
	out, err := GHAPI(runner, "repos/o/r/issues/1/comments", false, "POST", map[string]any{"body": "hi"})
	if err != nil {
		t.Fatalf("ghAPI error: %v", err)
	}
	wantCmd := []string{"gh", "api", "-X", "POST", "--input", "-", "repos/o/r/issues/1/comments"}
	if !reflect.DeepEqual(seenCmd, wantCmd) {
		t.Fatalf("cmd=%v want %v", seenCmd, wantCmd)
	}
	if seenInput != `{"body":"hi"}` {
		t.Fatalf("input=%q want json body", seenInput)
	}
	m, ok := out.(map[string]any)
	if !ok || m["ok"] != true {
		t.Fatalf("unexpected ghAPI output: %#v", out)
	}

	// Runner OS error maps to BLOCKED_INFRA.
	errRunner := func([]string, *string) (ExecResult, error) {
		return ExecResult{}, errors.New("exec: gh not found")
	}
	if _, err := GHAPI(errRunner, "user", false, "GET", nil); !sdk.IsBlockedInfra(err) {
		t.Fatalf("expected BLOCKED_INFRA on runner error, got %v", err)
	}

	// ghList flattens nested arrays and extracts keyed pages.
	listRunner := func(cmd []string, _ *string) (ExecResult, error) {
		ep := cmd[len(cmd)-1]
		if ep == "repos/o/r/pulls?per_page=100" {
			return ExecResult{ExitCode: 0, Stdout: `[[{"number":1}],[{"number":2}]]`}, nil
		}
		if ep == "repos/o/r/commits/abc/check-runs?per_page=100" {
			return ExecResult{ExitCode: 0, Stdout: `[{"check_runs":[{"name":"ci"}]},{"check_runs":[{"name":"lint"}]}]`}, nil
		}
		return ExecResult{ExitCode: 1, Stderr: "HTTP 404"}, nil
	}
	prs, err := GHList(listRunner, "repos/o/r/pulls", "")
	if err != nil || len(prs) != 2 {
		t.Fatalf("ghList nested arrays: len=%d err=%v", len(prs), err)
	}
	checks, err := GHList(listRunner, "repos/o/r/commits/abc/check-runs", "check_runs")
	if err != nil || len(checks) != 2 {
		t.Fatalf("ghList keyed pages: len=%d err=%v", len(checks), err)
	}
}

func TestPatchBytesChangedFileAndPRSnapshot(t *testing.T) {
	if n := PatchBytes("no hunk header"); n != 0 {
		t.Fatalf("expected 0 bytes without hunk, got %d", n)
	}
	patch := "@@ -1,2 +1,3 @@\n context\n+hello\n-old\n+привет"
	if got, want := PatchBytes(patch), len("hello")+len("привет"); got != want {
		t.Fatalf("patchBytes=%d want %d", got, want)
	}

	cf := ChangedFile(map[string]any{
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

	if MergeableState(map[string]any{"mergeable": true}) != "MERGEABLE" {
		t.Fatalf("expected MERGEABLE for true")
	}
	if MergeableState(map[string]any{"mergeable": false}) != "CONFLICTING" {
		t.Fatalf("expected CONFLICTING for false")
	}
	if MergeableState(map[string]any{"mergeable_state": "dirty"}) != "CONFLICTING" {
		t.Fatalf("expected CONFLICTING for dirty")
	}
	if MergeableState(map[string]any{}) != "UNKNOWN" {
		t.Fatalf("expected UNKNOWN for empty")
	}

	snap := PRSnapshot("o/r", map[string]any{
		"number":    float64(12),
		"state":     "open",
		"draft":     false,
		"mergeable": true,
		"title":     "feat: x",
		"body":      "Fixes #1",
		"head":      map[string]any{"ref": "feat/x", "sha": "aaa"},
		"base":      map[string]any{"ref": "main", "sha": "bbb"},
		"user":      map[string]any{"login": "dev"},
		"labels":    []any{map[string]any{"name": "bug"}},
	}, map[string]any{"review_decision": "APPROVED"})
	if snap["number"] != 12 || snap["state"] != "OPEN" || snap["head_sha"] != "aaa" || snap["review_decision"] != "APPROVED" {
		t.Fatalf("unexpected snapshot: %#v", snap)
	}
}
