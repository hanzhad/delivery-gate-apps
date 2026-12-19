package linearcore

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractRefsIgnoresProsePrefixesAndSupportsBranches(t *testing.T) {
	allTeams := map[string]bool{"*": true}
	refs := ExtractRefs("Use UTF-8, SHA-256, ISO-8601, UTF-16, SHA-512; fixes ENG-42 and OPS-7.", allTeams)
	if len(refs) != 2 || refs[0]["key"] != "ENG-42" || refs[1]["key"] != "OPS-7" {
		t.Fatalf("unexpected refs: %#v", refs)
	}

	engOnly := map[string]bool{"ENG": true}
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"feat/eng-42-guard", []string{"ENG-42"}},
		{"fix/eng-42-and-ENG-42", []string{"ENG-42"}},
		{"feat/ops-7-other", nil},
	} {
		got := ExtractRefs(tc.text, engOnly)
		if len(got) != len(tc.want) {
			t.Errorf("%q: expected %v, got %#v", tc.text, tc.want, got)
			continue
		}
		for i := range tc.want {
			if got[i]["key"] != tc.want[i] {
				t.Errorf("%q[%d]: expected %s, got %v", tc.text, i, tc.want[i], got[i]["key"])
			}
		}
	}

	branchRefs := ExtractRefs("chore/utf-8-sha-256-eng-7", allTeams)
	if len(branchRefs) != 1 || branchRefs[0]["key"] != "ENG-7" {
		t.Fatalf("expected [ENG-7], got %#v", branchRefs)
	}

	mdTeams := map[string]bool{"MD": true}
	mdRefs := ExtractRefs("Use UTF-8 and MD-12", mdTeams)
	if len(mdRefs) != 1 || mdRefs[0]["key"] != "MD-12" {
		t.Fatalf("expected [MD-12] when MD is explicitly configured, got %#v", mdRefs)
	}
	mdBranch := ExtractRefs("feat/md-12-docs", mdTeams)
	if len(mdBranch) != 1 || mdBranch[0]["key"] != "MD-12" {
		t.Fatalf("expected [MD-12] from branch, got %#v", mdBranch)
	}
}

func TestParseRefAndEffectiveTeams(t *testing.T) {
	teams, defTeam := EffectiveTeams(map[string]any{"teams": []any{"eng", "ops"}}, map[string]bool{"*": true}, "")
	if !teams["ENG"] || !teams["OPS"] || defTeam != "ENG" {
		t.Fatalf("unexpected teams=%#v defTeam=%q", teams, defTeam)
	}

	if k, st, _ := ParseRef(map[string]any{"key": "ENG-12"}, teams); k != "ENG-12" || st != "" {
		t.Errorf("expected valid ENG-12, got key=%q st=%q", k, st)
	}
	if _, st, _ := ParseRef("not-a-key", teams); st != "invalid" {
		t.Errorf("expected invalid, got %q", st)
	}
	if _, st, _ := ParseRef("SEC-9", teams); st != "out_of_scope" {
		t.Errorf("expected out_of_scope, got %q", st)
	}
}

func TestClientGQLHTTPAndAuthAndErrors(t *testing.T) {
	var seenAuth string
	var statusCode int
	var respBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte(respBody))
	}))
	defer srv.Close()

	// Missing API key returns InfraError without calling HTTP.
	t.Setenv("LINEAR_API_KEY", "")
	cNoKey := &Client{Endpoint: srv.URL, Env: map[string]string{}}
	if _, err := cNoKey.GQL("query{viewer{id}}", nil); !IsInfraError(err) {
		t.Fatalf("expected InfraError for missing API key, got %v", err)
	}

	// Self env takes precedence over os.Environ.
	statusCode = http.StatusOK
	respBody = `{"data":{"viewer":{"id":"v1"}}}`
	t.Setenv("LINEAR_API_KEY", "lin_os")
	cEnv := &Client{Endpoint: srv.URL, Env: map[string]string{"LINEAR_API_KEY": "lin_self"}}
	data, err := cEnv.GQL("query{viewer{id}}", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if seenAuth != "lin_self" {
		t.Errorf("expected Authorization lin_self, got %q", seenAuth)
	}
	if AsMap(data["viewer"])["id"] != "v1" {
		t.Errorf("unexpected data: %#v", data)
	}

	// Falls back to os.Getenv when Env lacks LINEAR_API_KEY.
	cOS := &Client{Endpoint: srv.URL, Env: map[string]string{}}
	if _, err := cOS.GQL("query{viewer{id}}", nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if seenAuth != "lin_os" {
		t.Errorf("expected Authorization lin_os, got %q", seenAuth)
	}

	// HTTP 429 and 503 return InfraError.
	for _, code := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		statusCode = code
		respBody = `rate limited`
		if _, err := cEnv.GQL("query{viewer{id}}", nil); !IsInfraError(err) {
			t.Errorf("status %d: expected InfraError, got %v", code, err)
		}
	}

	// GraphQL "Entity not found" returns NotFoundError; other GQL errors return InfraError.
	statusCode = http.StatusOK
	respBody = `{"errors":[{"message":"Entity not found"}]}`
	if _, err := cEnv.GQL("query{issue(id:\"ENG-404\"){id}}", nil); !IsNotFoundError(err) {
		t.Errorf("expected NotFoundError, got %v", err)
	}

	respBody = `{"errors":[{"message":"Internal failure"}]}`
	if _, err := cEnv.GQL("query{viewer{id}}", nil); !IsInfraError(err) {
		t.Errorf("expected InfraError for generic GQL error, got %v", err)
	}
}

func TestFetchTicketWithParentAndStates(t *testing.T) {
	c := &Client{
		Transport: func(_ string, vars map[string]any) (map[string]any, error) {
			switch vars["id"] {
			case "ENG-42":
				return map[string]any{
					"data": map[string]any{
						"issue": map[string]any{
							"id":          "u-42",
							"identifier":  "ENG-42",
							"title":       "Add guard",
							"description": "Problem\nBoundaries",
							"state":       map[string]any{"name": "In Progress", "type": "started"},
							"parent": map[string]any{
								"identifier":  "ENG-10",
								"title":       "Parent epic",
								"description": "Epic context",
								"state":       map[string]any{"name": "Backlog", "type": "backlog"},
							},
						},
					},
				}, nil
			case "ENG-44":
				return map[string]any{
					"data": map[string]any{
						"issue": map[string]any{
							"id":          "u-44",
							"identifier":  "ENG-44",
							"title":       "Done",
							"description": "Finished",
							"state":       map[string]any{"name": "Done", "type": "completed"},
							"parent":      nil,
						},
					},
				}, nil
			default:
				return map[string]any{"data": map[string]any{"issue": nil}}, nil
			}
		},
	}

	ft, err := c.FetchTicket("ENG-42")
	if err != nil || ft == nil || !ft.Open || ft.RawState != "In Progress" {
		t.Fatalf("unexpected ENG-42 fetch: ft=%#v err=%v", ft, err)
	}
	if ft.Ticket["state"] != "open" || ft.Ticket["key"] != "ENG-42" {
		t.Errorf("unexpected ticket: %#v", ft.Ticket)
	}
	parent := AsMap(ft.Ticket["parent"])
	if parent["key"] != "ENG-10" || parent["state"] != "open" {
		t.Errorf("unexpected parent: %#v", parent)
	}

	closed, err := c.FetchTicket("ENG-44")
	if err != nil || closed == nil || closed.Open || closed.Ticket["state"] != "closed" {
		t.Fatalf("unexpected ENG-44 fetch: closed=%#v err=%v", closed, err)
	}
	if closed.Ticket["parent"] != nil {
		t.Errorf("expected nil parent, got %#v", closed.Ticket["parent"])
	}

	missing, err := c.FetchTicket("ENG-404")
	if err != nil || missing != nil {
		t.Fatalf("expected nil, nil for ENG-404, got %#v, %v", missing, err)
	}
}

func TestEnsurePlanTicketsChecklistAndSubIssuesPagination(t *testing.T) {
	// 1) Checklist mode preserves existing non-checklist prose and checked items.
	var updatedDesc string
	c1 := &Client{
		Transport: func(query string, vars map[string]any) (map[string]any, error) {
			if strings.Contains(query, "issues(filter:") {
				return map[string]any{
					"data": map[string]any{
						"issues": map[string]any{
							"nodes": []any{
								map[string]any{
									"id":         "p-1",
									"identifier": "ENG-10",
									"title":      "[feat/s2] Plan",
									"description": "<!-- plan:feat/s2 -->\nfeat/s2\n\n" +
										"Context: preserve me\n" +
										"- [x] t1: First (Part of ENG-10)\n" +
										"- [ ] t2: Second (Part of ENG-10)",
									"state":    map[string]any{"type": "started"},
									"team":     map[string]any{"id": "t-eng"},
									"children": map[string]any{"nodes": []any{}},
								},
							},
						},
					},
				}, nil
			}
			if strings.Contains(query, "issueUpdate") {
				updatedDesc = StrVal(vars["d"])
				return map[string]any{"data": map[string]any{"issueUpdate": map[string]any{"success": true}}}, nil
			}
			return map[string]any{"data": map[string]any{}}, nil
		},
	}

	chkRes, err := c1.EnsurePlanTickets("feat/s2", "ENG", []map[string]any{
		{"task_id": "t1", "title": "First"},
		{"task_id": "t2", "title": "Second"},
		{"task_id": "t3", "title": "Third"},
	})
	if err != nil {
		t.Fatalf("checklist EnsurePlanTickets failed: %v", err)
	}
	if chkRes["mode"] != "checklist" || chkRes["parent_id"] != "ENG-10" {
		t.Fatalf("unexpected checklist result: %#v", chkRes)
	}
	if !strings.Contains(updatedDesc, "Context: preserve me") ||
		!strings.Contains(updatedDesc, "- [x] t1: First") ||
		!strings.Contains(updatedDesc, "- [ ] t3: Third") {
		t.Errorf("unexpected updatedDesc:\n%s", updatedDesc)
	}

	// 2) Sub-issues mode paginates children, skips canceled, and deduplicates blocks relations.
	var createdTitles []string
	var createdRels []map[string]any
	c2 := &Client{
		Transport: func(query string, vars map[string]any) (map[string]any, error) {
			if strings.Contains(query, "issues(filter:") {
				return map[string]any{
					"data": map[string]any{
						"issues": map[string]any{
							"nodes": []any{
								map[string]any{
									"id":          "p-2",
									"identifier":  "ENG-20",
									"title":       "[feat/s4] Plan",
									"description": "<!-- plan:feat/s4 -->\nfeat/s4",
									"state":       map[string]any{"type": "started"},
									"team":        map[string]any{"id": "t-eng"},
									"children": map[string]any{
										"nodes": []any{
											map[string]any{
												"id":          "c-canceled",
												"identifier":  "ENG-21",
												"title":       "[t1] One",
												"description": "<!-- task:ENG-20:t1 -->\nPart of ENG-20\nt1",
												"state":       map[string]any{"type": "canceled"},
											},
											map[string]any{
												"id":               "c-2",
												"identifier":       "ENG-22",
												"title":            "[t2] Two",
												"description":      "<!-- task:ENG-20:t2 -->\nPart of ENG-20\nt2",
												"state":            map[string]any{"type": "started"},
												"relations":        map[string]any{"nodes": []any{}},
												"inverseRelations": map[string]any{"nodes": []any{}},
											},
										},
										"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "cur-1"},
									},
								},
							},
						},
					},
				}, nil
			}
			if strings.Contains(query, "children") && vars["after"] == "cur-1" {
				return map[string]any{
					"data": map[string]any{
						"issue": map[string]any{
							"children": map[string]any{
								"nodes": []any{
									map[string]any{
										"id":          "c-3",
										"identifier":  "ENG-23",
										"title":       "[t3] Three",
										"description": "<!-- task:ENG-20:t3 -->\nPart of ENG-20\nt3",
										"state":       map[string]any{"type": "started"},
										"relations": map[string]any{
											"nodes": []any{
												map[string]any{"type": "blocks", "relatedIssue": map[string]any{"id": "c-4", "identifier": "ENG-24"}},
											},
										},
										"inverseRelations": map[string]any{"nodes": []any{}},
									},
									map[string]any{
										"id":          "c-4",
										"identifier":  "ENG-24",
										"title":       "[t4] Four",
										"description": "<!-- task:ENG-20:t4 -->\nPart of ENG-20\nt4",
										"state":       map[string]any{"type": "unstarted"},
										"relations":   map[string]any{"nodes": []any{}},
										"inverseRelations": map[string]any{
											"nodes": []any{
												map[string]any{"type": "blocks", "issue": map[string]any{"id": "c-3", "identifier": "ENG-23"}},
											},
										},
									},
								},
								"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
							},
						},
					},
				}, nil
			}
			if strings.Contains(query, "issueCreate") {
				inp := AsMap(vars["i"])
				createdTitles = append(createdTitles, StrVal(inp["title"]))
				return map[string]any{"data": map[string]any{"issueCreate": map[string]any{"issue": map[string]any{"id": "c-1-new", "identifier": "ENG-25"}}}}, nil
			}
			if strings.Contains(query, "issueRelationCreate") {
				createdRels = append(createdRels, AsMap(vars["i"]))
				return map[string]any{"data": map[string]any{"issueRelationCreate": map[string]any{"success": true}}}, nil
			}
			return map[string]any{"data": map[string]any{}}, nil
		},
	}

	subRes, err := c2.EnsurePlanTickets("feat/s4", "ENG", []map[string]any{
		{"task_id": "t1", "title": "One", "depends_on": []any{}},
		{"task_id": "t2", "title": "Two", "depends_on": []any{"t1"}},
		{"task_id": "t3", "title": "Three", "depends_on": []any{}},
		{"task_id": "t4", "title": "Four", "depends_on": []any{"t3"}},
	})
	if err != nil {
		t.Fatalf("sub_issues EnsurePlanTickets failed: %v", err)
	}
	if subRes["mode"] != "sub_issues" {
		t.Fatalf("expected sub_issues mode, got %#v", subRes)
	}
	tickets, _ := subRes["slice_tickets"].(map[string]string)
	if tickets["t1"] != "ENG-25" || tickets["t2"] != "ENG-22" || tickets["t3"] != "ENG-23" || tickets["t4"] != "ENG-24" {
		t.Errorf("unexpected slice_tickets: %#v", tickets)
	}
	if len(createdTitles) != 1 || createdTitles[0] != "[t1] One" {
		t.Errorf("unexpected createdTitles: %#v", createdTitles)
	}
	if len(createdRels) != 1 || createdRels[0]["issueId"] != "c-1-new" || createdRels[0]["relatedIssueId"] != "c-2" {
		t.Errorf("unexpected createdRels: %#v", createdRels)
	}

	// Infra error propagates as InfraError.
	cErr := &Client{
		Transport: func(_ string, _ map[string]any) (map[string]any, error) {
			return nil, &InfraError{Msg: "boom"}
		},
	}
	if _, err := cErr.EnsurePlanTickets("feat/s5", "ENG", []map[string]any{{"task_id": "t1", "title": "One"}}); !IsInfraError(err) {
		t.Errorf("expected InfraError, got %v", err)
	}
}

func TestGuardCacheAndUnwrapTool(t *testing.T) {
	tmp := t.TempDir()
	sd := filepath.Join(tmp, "state")
	cp := GuardCachePath(sd, "ws-1", "feat/eng-42")
	if ReadGuardCache(sd, cp, "ws-1", "feat/eng-42") {
		t.Fatalf("expected cache miss before write")
	}
	WriteGuardCache(sd, cp, map[string]any{
		"workspace_id": "ws-1",
		"branch":       "feat/eng-42",
		"key":          "ENG-42",
		"state":        "open",
	})
	if !ReadGuardCache(sd, cp, "ws-1", "feat/eng-42") {
		t.Fatalf("expected cache hit after write")
	}
	if ReadGuardCache(sd, cp, "ws-2", "feat/eng-42") {
		t.Errorf("expected cache miss for different workspace_id")
	}
	if ReadGuardCache(sd, cp, "ws-1", "feat/eng-99") {
		t.Errorf("expected cache miss for different branch")
	}

	// Symlinked cache file must be rejected.
	linkPath := filepath.Join(tmp, "link.json")
	if err := os.Symlink(cp, linkPath); err == nil {
		if ReadGuardCache(sd, linkPath, "ws-1", "feat/eng-42") {
			t.Errorf("expected symlinked cache path to be rejected")
		}
	}

	// UnwrapTool covers call_mcp_tool, mcp_ prefixes, and save_issue.
	tn, args := UnwrapTool("call_mcp_tool", map[string]any{
		"ServerName": "linear_linear",
		"ToolName":   "save_issue",
		"Arguments":  `{"title":"New"}`,
	})
	if tn != "save_issue" || AsMap(args)["title"] != "New" {
		t.Errorf("unexpected unwrap for call_mcp_tool: tn=%q args=%#v", tn, args)
	}
	tn2, _ := UnwrapTool("mcp_linear_save_issue", map[string]any{"title": "New"})
	if tn2 != "save_issue" {
		t.Errorf("expected save_issue, got %q", tn2)
	}
	tn3, _ := UnwrapTool("agent-devcontainers-orchestrator_mcp__slot_edit", map[string]any{"path": "a.go"})
	if tn3 != "slot_edit" {
		t.Errorf("expected slot_edit, got %q", tn3)
	}

	// Verify JSON serialization sanity of Sentinel errors.
	if b, err := json.Marshal(errors.New("x").Error()); err != nil || len(b) == 0 {
		t.Errorf("unexpected marshal error: %v", err)
	}
}
