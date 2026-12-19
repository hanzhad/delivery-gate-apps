package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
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

func readyRunner(statusPayload map[string]any) cmdRunner {
	return func(cmd []string) (execResult, error) {
		if strings.Contains(strings.Join(cmd, " "), "list") {
			b, _ := json.Marshal(map[string]any{"projects": map[string]any{"acme/demo": map[string]any{"enabled": true, "paused": false}}})
			return execResult{exitCode: 0, stdout: string(b)}, nil
		}
		b, _ := json.Marshal(statusPayload)
		return execResult{exitCode: 0, stdout: string(b)}, nil
	}
}

func TestHealthEvaluateAndWSLFallbackCommand(t *testing.T) {
	var cmds [][]string
	app := newAutoReviewApp(func(cmd []string) (execResult, error) {
		cmds = append(cmds, slices.Clone(cmd))
		if strings.Contains(strings.Join(cmd, " "), "list") {
			return execResult{stdout: `{"projects":{"acme/demo":{"enabled":true,"paused":false}}}`}, nil
		}
		return execResult{stdout: `{"tokens":[],"active_harness":"codex","harnesses":{"codex":{"state":"ready"}}}`}, nil
	})
	headSHA := strings.Repeat("a", 40)
	resps := runFrames(t, app,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "auto-review"}},
		map[string]any{
			"api_version": 1, "id": 2, "method": "reviewer.evaluate",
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
					"options": map[string]any{"ssh_target": "wsl", "trusted_logins": []any{"acme"}},
					"gates":   map[string]any{"allow_commit_status": false, "reviewers": []any{}},
				},
			},
		},
		map[string]any{
			"api_version": 1, "id": 3, "method": "reviewer.format_rollup_bypass_marker",
			"params": map[string]any{"head_sha": headSHA, "slice_count": 3},
		},
		map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}},
	)
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("resp %d not ok: %#v", i, r)
		}
	}
	initRes := resps[0]["result"].(map[string]any)
	if initRes["name"] != "auto-review" || initRes["version"] != "0.3.0" || initRes["counts_toward_breaker"] != true {
		t.Fatalf("unexpected initRes: %#v", initRes)
	}
	if resps[1]["result"].(map[string]any)["status"] != "CLEAN" {
		t.Fatalf("expected CLEAN, got %#v", resps[1]["result"])
	}
	if len(cmds) == 0 || !slices.Contains(cmds[0], "wsl.exe") {
		t.Fatalf("expected wsl.exe in cmd, got %#v", cmds)
	}
	marker := resps[2]["result"].(map[string]any)["marker"].(string)
	if !strings.Contains(marker, `"slices":3`) || !strings.Contains(marker, `"source":"pr-gate-rollup"`) {
		t.Fatalf("unexpected rollup marker: %q", marker)
	}
}

func TestTokenAndHarnessBlockedInfra(t *testing.T) {
	head := strings.Repeat("b", 40)
	blockedPayloads := []map[string]any{
		{"tokens": []any{map[string]any{"name": "gh-acme.token", "kind": "forge", "problem": "expired"}}},
		{"tokens": []any{map[string]any{"name": "acme-demo.token", "problem": "revoked"}}},
		{"tokens": []any{map[string]any{"name": "custom.token", "repo": "acme/demo", "problem": "expired"}}},
		{"tokens": []any{map[string]any{"name": "llm.token", "problem": "short"}}},
		{"tokens": []any{}, "active_harness": "codex", "harnesses": map[string]any{"codex": map[string]any{"state": "fault"}}},
	}
	for i, payload := range blockedPayloads {
		app := newAutoReviewApp(readyRunner(payload))
		resps := runFrames(t, app,
			map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "auto-review"}},
			map[string]any{
				"api_version": 1, "id": 2, "method": "reviewer.evaluate",
				"params": map[string]any{
					"pr":      map[string]any{"repo": "acme/demo", "number": 1, "head_sha": head, "reviews": []any{}, "comments": []any{}},
					"context": map[string]any{"repo": "acme/demo", "head_sha": head, "options": map[string]any{"ssh_target": "local"}},
				},
			},
			map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
		)
		res := resps[1]["result"].(map[string]any)
		if res["status"] != "BLOCKED_INFRA" {
			t.Fatalf("case %d: expected BLOCKED_INFRA, got %#v", i, res)
		}
	}

	// Unrelated owner token with non-"short" problem does not block acme/demo.
	appOK := newAutoReviewApp(readyRunner(map[string]any{
		"tokens": []any{map[string]any{"name": "gh-other.token", "problem": "expired"}},
	}))
	resps := runFrames(t, appOK,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "auto-review"}},
		map[string]any{
			"api_version": 1, "id": 2, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr":      map[string]any{"repo": "acme/demo", "number": 1, "head_sha": head, "reviews": []any{}, "comments": []any{}},
				"context": map[string]any{"repo": "acme/demo", "head_sha": head, "options": map[string]any{"ssh_target": "local"}},
			},
		},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	if resps[1]["result"].(map[string]any)["status"] != "WAIT" {
		t.Fatalf("expected WAIT for unrelated token, got %#v", resps[1]["result"])
	}

	// Daemon error or unregistered repo returns BLOCKED_INFRA.
	appErr := newAutoReviewApp(func(_ []string) (execResult, error) {
		return execResult{exitCode: 1, stderr: "daemon down"}, errors.New("daemon down")
	})
	errResps := runFrames(t, appErr,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "auto-review"}},
		map[string]any{
			"api_version": 1, "id": 2, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr":      map[string]any{"repo": "acme/demo", "head_sha": head},
				"context": map[string]any{"repo": "acme/demo", "head_sha": head},
			},
		},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	if errResps[1]["result"].(map[string]any)["status"] != "BLOCKED_INFRA" {
		t.Fatalf("expected BLOCKED_INFRA on daemon error, got %#v", errResps[1]["result"])
	}
}

func TestAllowSkippedLowRiskAndTrustedLogins(t *testing.T) {
	head := strings.Repeat("c", 40)
	evalMarker := func(verdict, markerAuthor, prAuthor string, isBot bool, opts, initOpts, extraCtx map[string]any) map[string]any {
		app := newAutoReviewApp(readyRunner(map[string]any{"tokens": []any{}, "harnesses": map[string]any{}}))
		initParams := map[string]any{"app": "auto-review"}
		if initOpts != nil {
			initParams["config"] = map[string]any{"repo": "acme/demo", "options": initOpts}
		}
		ctxOpts := map[string]any{"ssh_target": "local"}
		for k, v := range opts {
			ctxOpts[k] = v
		}
		ctx := map[string]any{"repo": "acme/demo", "head_sha": head, "options": ctxOpts}
		for k, v := range extraCtx {
			ctx[k] = v
		}
		resps := runFrames(t, app,
			map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": initParams},
			map[string]any{
				"api_version": 1, "id": 2, "method": "reviewer.evaluate",
				"params": map[string]any{
					"pr": map[string]any{
						"repo": "acme/demo", "number": 9, "author": prAuthor, "head_sha": head,
						"reviews": []any{map[string]any{
							"author": markerAuthor, "is_bot": isBot, "state": "COMMENTED",
							"commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z",
							"body": `<!-- auto-review: {"sha":"` + head + `","verdict":"` + verdict + `"} -->`,
						}},
						"comments": []any{},
					},
					"context": ctx,
				},
			},
			map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
		)
		return resps[1]["result"].(map[string]any)
	}

	if got := evalMarker("skipped_low_risk", "review-bot", "alice", false, map[string]any{"trusted_logins": []any{"review-bot"}}, nil, map[string]any{"docs_only": true})["status"]; got != "NEEDS_OWNER" {
		t.Fatalf("default skipped_low_risk: got %v, want NEEDS_OWNER", got)
	}
	if got := evalMarker("skipped_low_risk", "review-bot", "alice", false, map[string]any{"trusted_logins": []any{"review-bot"}, "allow_skipped_low_risk": true}, nil, nil)["status"]; got != "CLEAN" {
		t.Fatalf("context allow_skipped_low_risk=true: got %v, want CLEAN", got)
	}
	if got := evalMarker("skipped_low_risk", "review-bot", "alice", false, map[string]any{"trusted_logins": []any{"review-bot"}}, map[string]any{"allow_skipped_low_risk": true}, nil)["status"]; got != "CLEAN" {
		t.Fatalf("init allow_skipped_low_risk=true: got %v, want CLEAN", got)
	}

	trustCases := []struct {
		name    string
		author  string
		isBot   bool
		trusted []any
		want    string
	}{
		{"omitted_rejects_owner", "acme", false, nil, "WAIT"},
		{"omitted_rejects_pr_author", "alice", false, nil, "WAIT"},
		{"omitted_accepts_bot", "auto-review[bot]", true, nil, "CLEAN"},
		{"explicit_accepts_listed", "ci-reviewer", false, []any{"ci-reviewer"}, "CLEAN"},
		{"explicit_rejects_unlisted", "auto-review[bot]", true, []any{"ci-reviewer"}, "WAIT"},
	}
	for _, tc := range trustCases {
		t.Run(tc.name, func(t *testing.T) {
			var opts map[string]any
			if tc.trusted != nil {
				opts = map[string]any{"trusted_logins": tc.trusted}
			}
			if got := evalMarker("clean", tc.author, "alice", tc.isBot, opts, nil, nil)["status"]; got != tc.want {
				t.Fatalf("got %v, want %s", got, tc.want)
			}
		})
	}
}

func TestFindingsLegacyMarkerAndComments(t *testing.T) {
	head := strings.Repeat("d", 40)
	oldSHA := strings.Repeat("e", 40)
	app := newAutoReviewApp(readyRunner(map[string]any{"tokens": []any{}, "harnesses": map[string]any{}}))
	resps := runFrames(t, app,
		map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{"app": "auto-review"}},
		map[string]any{
			"api_version": 1, "id": 2, "method": "reviewer.evaluate",
			"params": map[string]any{
				"pr": map[string]any{
					"repo": "acme/demo", "author": "alice", "head_sha": head,
					"reviews": []any{
						map[string]any{
							"author": "bot[bot]", "is_bot": true, "state": "CHANGES_REQUESTED",
							"commit_oid": oldSHA, "submitted_at": "2026-12-15T09:00:00Z",
							"body": "Automated review. Not an approval.\nFix bug.",
						},
					},
					"comments": []any{
						map[string]any{
							"author": "bot[bot]", "is_bot": true, "created_at": "2026-12-15T10:00:00Z",
							"body": `<!-- auto-review: {"sha":"` + head[:7] + `","verdict":"findings"} -->`,
						},
					},
				},
				"context": map[string]any{"repo": "acme/demo", "head_sha": head, "options": map[string]any{"ssh_target": "local"}},
			},
		},
		map[string]any{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	)
	res := resps[1]["result"].(map[string]any)
	if res["status"] != "FINDINGS" {
		t.Fatalf("expected FINDINGS, got %#v", res)
	}
	fcs := res["finding_commits"].([]any)
	if len(fcs) != 2 || fcs[0] != head[:7] || fcs[1] != oldSHA {
		t.Fatalf("unexpected finding_commits: %#v", fcs)
	}
}

func TestSSHTargetAndWindowsSelfShadowing(t *testing.T) {
	app := newAutoReviewApp(nil)
	runFrames(t, app,
		map[string]any{
			"api_version": 1, "id": 1, "method": "initialize",
			"params": map[string]any{"app": "auto-review", "env": map[string]any{"AUTO_REVIEW_SSH_TARGET": "review-host"}},
		},
		map[string]any{"api_version": 1, "id": 2, "method": "shutdown", "params": map[string]any{}},
	)
	got := app.buildCmd("status", map[string]any{})
	want := []string{"ssh", "-T", "review-host", "auto-review status --json"}
	if !slices.Equal(got, want) {
		t.Fatalf("buildCmd=%#v, want %#v", got, want)
	}

	// Windows self-shadowing falls back to WSL.
	winApp := newAutoReviewApp(nil)
	winApp.isWindowsFn = func() bool { return true }
	winApp.lookPathFn = func(name string) (string, error) {
		if name == "wsl.exe" {
			return `C:\Windows\System32\wsl.exe`, nil
		}
		return "", errors.New("not found")
	}
	t.Setenv("PATH", "")
	t.Setenv("AUTO_REVIEW_SSH_TARGET", "")
	winCmd := winApp.buildCmd("list", map[string]any{})
	wantWSL := []string{"wsl.exe", "--", "bash", "-lc", "auto-review list --json"}
	if !slices.Equal(winCmd, wantWSL) {
		t.Fatalf("winCmd=%#v, want %#v", winCmd, wantWSL)
	}

	// Sibling binary in PATH next to another executable is discovered.
	tmp := t.TempDir()
	cliName := "auto-review"
	if runtime.GOOS == "windows" {
		cliName = "auto-review.exe"
	}
	cliPath := filepath.Join(tmp, cliName)
	if err := os.WriteFile(cliPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write fake cli: %v", err)
	}
	sibApp := newAutoReviewApp(nil)
	sibApp.exePathsFn = func() []string { return []string{filepath.Join(tmp, "other-bin")} }
	t.Setenv("PATH", tmp)
	found := sibApp.whichAutoReview()
	if found == "" {
		t.Fatalf("expected sibling cli %s to be found", cliPath)
	}
}

func TestManifestCountsTowardBreaker(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	if mf["name"] != "auto-review" || mf["counts_toward_breaker"] != true {
		t.Fatalf("unexpected manifest: %#v", mf)
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newAutoReviewApp(nil).sdkApp
	})
}
