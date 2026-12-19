package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk/sdktest"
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
	err := app.sdkApp.OnInitialize(map[string]any{
		"config": map[string]any{
			"repo":    repo,
			"options": map[string]any{"repos": rawRepos},
		},
	})
	if err != nil {
		t.Fatalf("OnInitialize: %v", err)
	}
	return app
}

func TestTrackerHealthAndExtractRefs(t *testing.T) {
	okApp := initTestApp(t, makeFakeRunner(t, []fakeGHStep{
		{match: "gh auth status", result: execResult{ExitCode: 0, Stdout: "Logged in"}},
	}), "acme/demo", []string{"acme/demo"})

	res, err := okApp.health(map[string]any{})
	if err != nil {
		t.Fatalf("health error: %v", err)
	}
	m := res.(map[string]any)
	if m["ok"] != true || m["status"] != "OK" {
		t.Fatalf("health = %v, want ok/OK", m)
	}

	failApp := initTestApp(t, makeFakeRunner(t, []fakeGHStep{
		{match: "gh auth status", result: execResult{ExitCode: 1, Stderr: "not logged in"}},
	}), "acme/demo", []string{"acme/demo"})
	fRes, _ := failApp.health(map[string]any{})
	if fm := fRes.(map[string]any); fm["ok"] != false || fm["status"] != "BLOCKED_INFRA" {
		t.Errorf("health(fail) = %v, want BLOCKED_INFRA", fm)
	}

	// Extract explicit repo#N, bare #N, skip hex colors, and extract branch refs.
	er, err := okApp.extractRefs(map[string]any{"text": "Fixes acme/demo#12 and #34 color #123456 other/repo#99"})
	if err != nil {
		t.Fatalf("extractRefs: %v", err)
	}
	refs := er.(map[string]any)["refs"].([]map[string]string)
	if len(refs) != 2 || refs[0]["key"] != "acme/demo#12" || refs[1]["key"] != "acme/demo#34" {
		t.Fatalf("extractRefs = %+v, want [acme/demo#12, acme/demo#34]", refs)
	}

	for _, tc := range []struct{ branch, want string }{
		{"feat/issue-42-fix", "acme/demo#42"},
		{"feat/55-add-go", "acme/demo#55"},
		{"fix/77", "acme/demo#77"},
	} {
		brRes, _ := okApp.extractRefs(map[string]any{"text": tc.branch})
		brRefs := brRes.(map[string]any)["refs"].([]map[string]string)
		if len(brRefs) != 1 || brRefs[0]["key"] != tc.want {
			t.Errorf("extractRefs(%q) = %+v, want %s", tc.branch, brRefs, tc.want)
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

	res, err := app.validateOpen(map[string]any{"key": "acme/demo#12"})
	if err != nil {
		t.Fatalf("validateOpen: %v", err)
	}
	m := res.(map[string]any)
	if m["valid"] != true || m["status"] != "VALID" {
		t.Fatalf("validateOpen(12) = %v, want VALID", m)
	}
	tkts := m["tickets"].([]map[string]any)
	if len(tkts) != 1 || tkts[0]["parent"] == nil {
		t.Fatalf("expected parent ticket populated, got %+v", tkts)
	}

	prRes, _ := app.validateOpen(map[string]any{"key": "acme/demo#99"})
	if pm := prRes.(map[string]any); pm["valid"] != false || pm["status"] != "INVALID" {
		t.Errorf("validateOpen(PR) = %v, want INVALID", pm)
	}
	nfRes, _ := app.validateOpen(map[string]any{"key": "acme/demo#404"})
	if nm := nfRes.(map[string]any); nm["status"] != "INVALID" || nm["state"] != "not_found" {
		t.Errorf("validateOpen(404) = %v, want INVALID/not_found", nm)
	}
	infRes, _ := app.validateOpen(map[string]any{"key": "acme/demo#500"})
	if im := infRes.(map[string]any); im["status"] != "BLOCKED_INFRA" {
		t.Errorf("validateOpen(500) = %v, want BLOCKED_INFRA", im)
	}

	gtRes, _ := app.getTickets(map[string]any{"refs": []any{map[string]any{"key": "acme/demo#12"}}})
	if gm := gtRes.(map[string]any); gm["valid"] != true || gm["status"] != "VALID" {
		t.Errorf("getTickets = %v, want VALID", gm)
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

	app := initTestApp(t, runner, "acme/demo", []string{"acme/demo"})
	res, err := app.ensurePlanTickets(map[string]any{
		"staging_branch": "staging/s1",
		"plan": []any{
			map[string]any{"task_id": "t1", "title": "First"},
			map[string]any{"task_id": "t2", "title": "Second"},
		},
	})
	if err != nil {
		t.Fatalf("ensurePlanTickets(checklist): %v", err)
	}
	m := res.(map[string]any)
	if m["mode"] != "checklist" || m["parent_id"] != "acme/demo#5" {
		t.Fatalf("checklist res = %v", m)
	}
	if !strings.Contains(patchedBody, "- [x] t1: First") || !strings.Contains(patchedBody, "- [ ] t2: Second") {
		t.Errorf("checklist body did not preserve checked item: %q", patchedBody)
	}

	resSub, err := app.ensurePlanTickets(map[string]any{
		"staging_branch": "staging/s2",
		"plan": []any{
			map[string]any{"task_id": "a", "title": "A"},
			map[string]any{"task_id": "b", "title": "B"},
			map[string]any{"task_id": "c", "title": "C"},
			map[string]any{"task_id": "d", "title": "D", "depends_on": []any{"c"}},
		},
	})
	if err != nil {
		t.Fatalf("ensurePlanTickets(sub_issues): %v", err)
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
	_, err := app.ensurePlanTickets(map[string]any{
		"staging_branch": "staging/s-bad",
		"plan":           []any{map[string]any{"task_id": "t1", "title": "First"}},
	})
	if !sdk.IsBlockedInfra(err) {
		t.Fatalf("expected BLOCKED_INFRA error on empty POST response, got %v", err)
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newGHIssuesApp(nil).sdkApp
	})
}
