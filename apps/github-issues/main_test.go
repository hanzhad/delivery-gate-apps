package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

type fakeGHStep struct {
	match  string
	result execResult
}

func makeFakeRunner(t *testing.T, steps []fakeGHStep) cmdRunner {
	t.Helper()
	return func(cmd []string, _ string) (execResult, error) {
		joined := strings.Join(cmd, " ")
		for _, st := range steps {
			if strings.Contains(joined, st.match) {
				return st.result, nil
			}
		}
		return execResult{ExitCode: 1, Stderr: "unexpected gh command: " + joined}, nil
	}
}

func initTestApp(t *testing.T, runner cmdRunner, repo string, repos []string) *ghIssuesApp {
	t.Helper()
	app := newGHIssuesApp(runner)
	rawRepos := make([]any, len(repos))
	for i, r := range repos {
		rawRepos[i] = r
	}
	err := app.Initialize(context.Background(), map[string]any{
		"config": map[string]any{
			"repo":    repo,
			"options": map[string]any{"repos": rawRepos},
		},
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return app
}

func TestTrackerHealthAndExtractRefs(t *testing.T) {
	okApp := initTestApp(t, makeFakeRunner(t, []fakeGHStep{
		{match: "gh auth status", result: execResult{ExitCode: 0, Stdout: "Logged in"}},
	}), "acme/demo", []string{"acme/demo"})

	ctx := context.Background()
	m, err := okApp.Health(ctx, map[string]any{})
	if err != nil {
		t.Fatalf("Health error: %v", err)
	}
	if m["ok"] != true || m["status"] != "OK" {
		t.Fatalf("Health = %v, want ok/OK", m)
	}

	failApp := initTestApp(t, makeFakeRunner(t, []fakeGHStep{
		{match: "gh auth status", result: execResult{ExitCode: 1, Stderr: "not logged in"}},
	}), "acme/demo", []string{"acme/demo"})
	fm, _ := failApp.Health(ctx, map[string]any{})
	if fm["ok"] != false || fm["status"] != "BLOCKED_INFRA" {
		t.Errorf("Health(fail) = %v, want BLOCKED_INFRA", fm)
	}

	// Extract explicit repo#N, bare #N, skip hex colors, and extract branch refs.
	refs, err := okApp.ExtractRefs(ctx, map[string]any{"text": "Fixes acme/demo#12 and #34 color #123456 other/repo#99"})
	if err != nil {
		t.Fatalf("ExtractRefs: %v", err)
	}
	if len(refs) != 2 || refs[0].Key != "acme/demo#12" || refs[1].Key != "acme/demo#34" {
		t.Fatalf("ExtractRefs = %+v, want [acme/demo#12, acme/demo#34]", refs)
	}

	for _, tc := range []struct{ branch, want string }{
		{"feat/issue-42-fix", "acme/demo#42"},
		{"feat/55-add-go", "acme/demo#55"},
		{"fix/77", "acme/demo#77"},
	} {
		brRefs, _ := okApp.ExtractRefs(ctx, map[string]any{"text": tc.branch})
		if len(brRefs) != 1 || brRefs[0].Key != tc.want {
			t.Errorf("ExtractRefs(%q) = %+v, want %s", tc.branch, brRefs, tc.want)
		}
	}
}

func TestValidateOpenAndGetTicketsWithParent(t *testing.T) {
	childJSON, _ := json.Marshal(map[string]any{
		"number": 12, "state": "open", "title": "Child slice", "body": "Part of #10\nDetails",
	})
	parentJSON, _ := json.Marshal(map[string]any{
		"number": 10, "state": "open", "title": "Parent plan", "body": "Plan body",
	})
	prJSON, _ := json.Marshal(map[string]any{
		"number": 99, "state": "open", "title": "A PR", "pull_request": map[string]any{"url": "x"},
	})
	app := initTestApp(t, makeFakeRunner(t, []fakeGHStep{
		{match: "repos/acme/demo/issues/12", result: execResult{ExitCode: 0, Stdout: string(childJSON)}},
		{match: "repos/acme/demo/issues/10", result: execResult{ExitCode: 0, Stdout: string(parentJSON)}},
		{match: "repos/acme/demo/issues/99", result: execResult{ExitCode: 0, Stdout: string(prJSON)}},
		{match: "repos/acme/demo/issues/404", result: execResult{ExitCode: 1, Stderr: "gh: Not Found (HTTP 404)"}},
		{match: "repos/acme/demo/issues/500", result: execResult{ExitCode: 1, Stderr: "HTTP 502 Bad Gateway"}},
	}), "acme/demo", []string{"acme/demo"})

	ctx := context.Background()
	res, err := app.ValidateOpen(ctx, map[string]any{"key": "acme/demo#12"})
	if err != nil {
		t.Fatalf("ValidateOpen: %v", err)
	}
	if !res.Valid || res.Status != "VALID" {
		t.Fatalf("ValidateOpen(12) = %+v, want VALID", res)
	}
	if len(res.Tickets) != 1 || res.Tickets[0]["parent"] == nil {
		t.Fatalf("expected parent ticket populated, got %+v", res.Tickets)
	}

	prRes, _ := app.ValidateOpen(ctx, map[string]any{"key": "acme/demo#99"})
	if prRes.Valid || prRes.Status != "INVALID" {
		t.Errorf("ValidateOpen(PR) = %+v, want INVALID", prRes)
	}
	nfRes, _ := app.ValidateOpen(ctx, map[string]any{"key": "acme/demo#404"})
	if nfRes.Status != "INVALID" || !strings.Contains(nfRes.Reason, "not_found") {
		t.Errorf("ValidateOpen(404) = %+v, want INVALID/not_found", nfRes)
	}
	infRes, _ := app.ValidateOpen(ctx, map[string]any{"key": "acme/demo#500"})
	if infRes.Status != "BLOCKED_INFRA" {
		t.Errorf("ValidateOpen(500) = %+v, want BLOCKED_INFRA", infRes)
	}

	gtRes, _ := app.GetTickets(ctx, map[string]any{"refs": []any{map[string]any{"key": "acme/demo#12"}}})
	if !gtRes.Valid || gtRes.Status != "VALID" {
		t.Errorf("GetTickets = %+v, want VALID", gtRes)
	}
}

func TestEnsurePlanTicketsChecklistAndSubIssues(t *testing.T) {
	var patchedBody string
	var postedTitles []string
	runner := func(cmd []string, inp string) (execResult, error) {
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "state=open") {
			existing := []map[string]any{{
				"number": 5, "title": "[staging/s1] Plan",
				"body": "<!-- plan:staging/s1 -->\nstaging/s1\n- [x] t1: First (Part of acme/demo#5)",
			}}
			b, _ := json.Marshal(existing)
			return execResult{ExitCode: 0, Stdout: string(b)}, nil
		}
		if strings.Contains(joined, "-X PATCH") {
			var p map[string]any
			_ = json.Unmarshal([]byte(inp), &p)
			patchedBody = p["body"].(string)
			return execResult{ExitCode: 0, Stdout: `{"number":5}`}, nil
		}
		if strings.Contains(joined, "-X POST") {
			var p map[string]any
			_ = json.Unmarshal([]byte(inp), &p)
			postedTitles = append(postedTitles, p["title"].(string))
			num := 100 + len(postedTitles)
			b, _ := json.Marshal(map[string]any{"number": num, "title": p["title"], "body": p["body"]})
			return execResult{ExitCode: 0, Stdout: string(b)}, nil
		}
		return execResult{ExitCode: 1, Stderr: "unexpected: " + joined}, nil
	}

	ctx := context.Background()
	app := initTestApp(t, runner, "acme/demo", []string{"acme/demo"})
	res, err := app.EnsurePlanTickets(ctx, map[string]any{
		"staging_branch": "staging/s1",
		"plan": []any{
			map[string]any{"task_id": "t1", "title": "First"},
			map[string]any{"task_id": "t2", "title": "Second"},
		},
	})
	if err != nil {
		t.Fatalf("EnsurePlanTickets(checklist): %v", err)
	}
	m := res.(map[string]any)
	if m["mode"] != "checklist" || m["parent_id"] != "acme/demo#5" {
		t.Fatalf("checklist res = %v", m)
	}
	if !strings.Contains(patchedBody, "- [x] t1: First") || !strings.Contains(patchedBody, "- [ ] t2: Second") {
		t.Errorf("checklist body did not preserve checked item: %q", patchedBody)
	}

	resSub, err := app.EnsurePlanTickets(ctx, map[string]any{
		"staging_branch": "staging/s2",
		"plan": []any{
			map[string]any{"task_id": "a", "title": "A"},
			map[string]any{"task_id": "b", "title": "B"},
			map[string]any{"task_id": "c", "title": "C"},
			map[string]any{"task_id": "d", "title": "D", "depends_on": []any{"c"}},
		},
	})
	if err != nil {
		t.Fatalf("EnsurePlanTickets(sub_issues): %v", err)
	}
	if sm := resSub.(map[string]any); sm["mode"] != "sub_issues" || len(postedTitles) != 5 {
		t.Errorf("sub_issues res = (%v, posted=%v)", sm, postedTitles)
	}
}

func TestEnsurePlanTicketsMalformedIssueResponse(t *testing.T) {
	runner := func(cmd []string, _ string) (execResult, error) {
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "state=open") {
			return execResult{ExitCode: 0, Stdout: "[]"}, nil
		}
		return execResult{ExitCode: 0, Stdout: ""}, nil
	}
	app := initTestApp(t, runner, "acme/demo", []string{"acme/demo"})
	_, err := app.EnsurePlanTickets(context.Background(), map[string]any{
		"staging_branch": "staging/s-bad",
		"plan":           []any{map[string]any{"task_id": "t1", "title": "First"}},
	})
	var se *sdk.Error
	if !errors.As(err, &se) || se.Code != sdk.ErrCodeBlockedInfra {
		t.Fatalf("expected BLOCKED_INFRA error on empty POST response, got %v", err)
	}
}

func TestSDKAppContract(t *testing.T) {
	app := newGHIssuesApp(nil)
	sdktest.RunContract(t, app, app.meta, "app.json")
}
