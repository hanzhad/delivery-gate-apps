package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func installFakeGH(t *testing.T, baseOID string, syncConflict bool, compareJSON string) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "gh.log")
	comparePath := filepath.Join(dir, "compare.json")
	if compareJSON != "" {
		if err := os.WriteFile(comparePath, []byte(compareJSON), 0o600); err != nil {
			t.Fatalf("write compare fixture: %v", err)
		}
	}

	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$GH_LOG"
args="$*"

case "$args" in
  *"/merges"*)
    if [ "${GH_SYNC_CONFLICT:-0}" = "1" ]; then
      echo "gh: Merge conflict (HTTP 409)" >&2
      exit 1
    fi
    printf '{"sha":"3333333333333333333333333333333333333333"}\n'
    exit 0
    ;;
  *"/compare/"*)
    cat "$GH_COMPARE_JSON"
    exit 0
    ;;
  *"DELETE"*"/git/refs/heads/"*|*"/git/refs/heads/"*"DELETE"*)
    exit 0
    ;;
  *"/git/ref/heads/"*|*"/branches/"*)
    case "$args" in
      *"--jq"*)
        printf '%s\n' "$GH_BASE_OID"
        ;;
      *)
        printf '{"ref":"refs/heads/main","object":{"sha":"%s"},"commit":{"sha":"%s"}}\n' "$GH_BASE_OID" "$GH_BASE_OID"
        ;;
    esac
    exit 0
    ;;
  *"/git/refs"*)
    printf '{"ref":"refs/heads/epic/42-billing","object":{"sha":"%s"}}\n' "$GH_BASE_OID"
    exit 0
    ;;
  *"pr create"*|*"/pulls"*)
    case "$args" in
      *"--json"*|*"/pulls"*)
        printf '{"number":99,"url":"https://github.com/acme/demo/pull/99","html_url":"https://github.com/acme/demo/pull/99"}\n'
        ;;
      *)
        printf 'https://github.com/acme/demo/pull/99\n'
        ;;
    esac
    exit 0
    ;;
esac

echo "unexpected gh invocation: $args" >&2
exit 1
`
	ghPath := filepath.Join(dir, "gh")
	if err := os.WriteFile(ghPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH_LOG", logPath)
	t.Setenv("GH_BASE_OID", baseOID)
	if syncConflict {
		t.Setenv("GH_SYNC_CONFLICT", "1")
	} else {
		t.Setenv("GH_SYNC_CONFLICT", "0")
	}
	t.Setenv("GH_COMPARE_JSON", comparePath)
	return logPath
}

func readGHLog(t *testing.T, logPath string) string {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatalf("read gh log: %v", err)
	}
	return string(raw)
}

func TestManifestMCPTools(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse app.json: %v", err)
	}
	rawTools, ok := manifest["mcp_tools"].([]any)
	if !ok || len(rawTools) == 0 {
		t.Fatalf("expected non-empty mcp_tools array in app.json, got %#v", manifest["mcp_tools"])
	}

	byName := map[string]map[string]any{}
	for _, item := range rawTools {
		tool, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("mcp_tools item is not an object: %#v", item)
		}
		name, _ := tool["name"].(string)
		byName[name] = tool
	}

	want := map[string]string{
		"staging_start":   "rw",
		"staging_status":  "ro",
		"staging_sync":    "rw",
		"staging_promote": "rw",
		"staging_close":   "rw",
	}
	for name, wantMode := range want {
		tool, exists := byName[name]
		if !exists {
			t.Errorf("app.json mcp_tools missing %q", name)
			continue
		}
		if mode, _ := tool["mode"].(string); mode != wantMode {
			t.Errorf("mcp_tools[%s].mode = %q, want %q", name, mode, wantMode)
		}
		if action, _ := tool["action"].(string); action != name {
			t.Errorf("mcp_tools[%s].action = %q, want %q", name, action, name)
		}
		if desc, _ := tool["description"].(string); strings.TrimSpace(desc) == "" {
			t.Errorf("mcp_tools[%s].description must be non-empty", name)
		}
		schema, ok := tool["inputSchema"].(map[string]any)
		if !ok || schema["type"] != "object" {
			t.Errorf("mcp_tools[%s].inputSchema must be a JSON object schema, got %#v", name, tool["inputSchema"])
		}
	}
}

func TestStagingStartValidation(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	logPath := installFakeGH(t, "1111111111111111111111111111111111111111", false, "")
	app := initStagingApp(t, stateDir)

	badCases := []struct {
		name          string
		branch        string
		defaultBranch string
	}{
		{"protected_main", "main", "main"},
		{"protected_master", "master", "main"},
		{"protected_staging", "staging", "main"},
		{"protected_development", "development", "main"},
		{"custom_default_branch", "trunk", "trunk"},
		{"empty", "", "main"},
		{"whitespace_only", "   ", "main"},
		{"contains_space", "epic/42 billing", "main"},
		{"double_dot", "epic/42..43", "main"},
		{"leading_slash", "/epic/42-billing", "main"},
		{"leading_dash", "-epic/42-billing", "main"},
		{"control_bell", "epic/42\x07-billing", "main"},
		{"control_newline", "epic/42\n-billing", "main"},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			resp := callStagingRaw(t, app, "action.run", map[string]any{
				"action": "staging_start",
				"args": map[string]any{
					"repo":           "acme/demo",
					"branch":         tc.branch,
					"default_branch": tc.defaultBranch,
					"create_remote":  false,
				},
			})
			if ok, _ := resp["ok"].(bool); ok {
				t.Fatalf("staging_start(%q) should fail, got %#v", tc.branch, resp)
			}
			if errObj, _ := resp["error"].(map[string]any); errObj != nil {
				if code, _ := errObj["code"].(string); code == "UNKNOWN_ACTION" {
					t.Fatalf("staging_start action is not implemented: %#v", resp)
				}
			}
		})
	}

	if gotLog := readGHLog(t, logPath); gotLog != "" {
		t.Fatalf("rejected staging_start calls must not invoke gh, got log:\n%s", gotLog)
	}
}

func TestStagingStartCreateRemoteAndLocalOnly(t *testing.T) {
	const fetchedBaseOID = "1111111111111111111111111111111111111111"
	const localBaseOID = "2222222222222222222222222222222222222222"

	t.Run("create_remote_true", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		logPath := installFakeGH(t, fetchedBaseOID, false, "")
		app := initStagingApp(t, stateDir)

		res := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_start",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"create_remote":  true,
			},
		})
		if res["staging_branch"] != "epic/42-billing" {
			t.Fatalf("expected staging_branch=epic/42-billing, got %#v", res)
		}
		if res["base_oid"] != fetchedBaseOID {
			t.Fatalf("expected fetched base_oid=%s, got %#v", fetchedBaseOID, res)
		}

		chk := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_check",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-billing",
			},
		})
		if valid, _ := chk["valid"].(bool); !valid || chk["base_oid"] != fetchedBaseOID {
			t.Fatalf("expected persisted staging record with base_oid=%s, got %#v", fetchedBaseOID, chk)
		}

		ghLog := readGHLog(t, logPath)
		if !strings.Contains(ghLog, "git/refs") || !strings.Contains(ghLog, "epic/42-billing") {
			t.Fatalf("expected gh call creating remote ref for epic/42-billing, got log:\n%s", ghLog)
		}
	})

	t.Run("create_remote_false", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		logPath := installFakeGH(t, fetchedBaseOID, false, "")
		app := initStagingApp(t, stateDir)

		res := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_start",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-local",
				"default_branch": "main",
				"base_oid":       localBaseOID,
				"create_remote":  false,
			},
		})
		if res["staging_branch"] != "epic/42-local" {
			t.Fatalf("expected staging_branch=epic/42-local, got %#v", res)
		}

		chk := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_check",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-local",
			},
		})
		if valid, _ := chk["valid"].(bool); !valid || chk["base_oid"] != localBaseOID {
			t.Fatalf("expected local state persisted with base_oid=%s, got %#v", localBaseOID, chk)
		}

		if ghLog := readGHLog(t, logPath); ghLog != "" {
			t.Fatalf("create_remote=false must not call gh, got log:\n%s", ghLog)
		}
	})
}

func TestStagingStatus(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	app := initStagingApp(t, stateDir)

	for _, br := range []string{"epic/42-billing", "epic/43-auth"} {
		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         br,
				"default_branch": "main",
				"base_oid":       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			},
		})
	}
	for _, sha := range []string{"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "cccccccccccccccccccccccccccccccccccccccc"} {
		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_record_merge",
			"event": map[string]any{
				"stage":            "merge",
				"when":             "after",
				"repo":             "acme/demo",
				"base_branch":      "epic/42-billing",
				"merge_commit_sha": sha,
			},
		})
	}

	// List all active staging branches for repo.
	listRes := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_status",
		"args": map[string]any{
			"repo": "acme/demo",
		},
	})
	rawBranches, ok := listRes["branches"].([]any)
	if !ok || len(rawBranches) != 2 {
		t.Fatalf("expected 2 active branches in staging_status, got %#v", listRes)
	}
	encodedList, _ := json.Marshal(rawBranches)
	if !strings.Contains(string(encodedList), "epic/42-billing") || !strings.Contains(string(encodedList), "epic/43-auth") {
		t.Fatalf("expected both registered branches in staging_status list, got %s", string(encodedList))
	}

	// Inspect specific branch with verified_commits count.
	branchRes := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_status",
		"args": map[string]any{
			"repo":   "acme/demo",
			"branch": "epic/42-billing",
		},
	})
	if branchRes["staging_branch"] != "epic/42-billing" {
		t.Fatalf("expected staging_branch=epic/42-billing, got %#v", branchRes)
	}
	switch vc := branchRes["verified_commits"].(type) {
	case float64:
		if int(vc) != 2 {
			t.Fatalf("expected verified_commits=2, got %v (%#v)", vc, branchRes)
		}
	case []any:
		if len(vc) != 2 {
			t.Fatalf("expected 2 verified_commits entries, got %d (%#v)", len(vc), branchRes)
		}
	default:
		t.Fatalf("expected verified_commits count=2, got %#v", branchRes)
	}
}

func TestStagingSync(t *testing.T) {
	const baseOID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Run("merge_success", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		logPath := installFakeGH(t, baseOID, false, "")
		app := initStagingApp(t, stateDir)

		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})

		res := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_sync",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-billing",
			},
		})
		if conflict, _ := res["conflict"].(bool); conflict {
			t.Fatalf("expected non-conflict sync outcome, got %#v", res)
		}
		ghLog := readGHLog(t, logPath)
		if !strings.Contains(ghLog, "/merges") || !strings.Contains(ghLog, "epic/42-billing") || !strings.Contains(ghLog, "main") {
			t.Fatalf("expected gh merges call syncing main into epic/42-billing, got log:\n%s", ghLog)
		}
		if strings.Contains(ghLog, "--force") || strings.Contains(ghLog, "push") {
			t.Fatalf("staging_sync must never force-push, got log:\n%s", ghLog)
		}
	})

	t.Run("merge_conflict_structured", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		logPath := installFakeGH(t, baseOID, true, "")
		app := initStagingApp(t, stateDir)

		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})

		res := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_sync",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-billing",
			},
		})
		isConflict, _ := res["conflict"].(bool)
		statusStr := strings.ToLower(fmt.Sprint(res["status"]))
		if !isConflict && !strings.Contains(statusStr, "conflict") {
			t.Fatalf("expected structured conflict outcome, got %#v", res)
		}
		ghLog := readGHLog(t, logPath)
		if strings.Contains(ghLog, "--force") || strings.Contains(ghLog, "push") {
			t.Fatalf("staging_sync conflict must not force-push, got log:\n%s", ghLog)
		}
	})

	t.Run("http_404_with_409_in_repo_path_is_blocked_infra", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		binDir := t.TempDir()
		script := `#!/bin/sh
echo "HTTP 404: Not Found (repos/org/repo409/merges)" >&2
exit 1
`
		if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(script), 0o755); err != nil {
			t.Fatalf("write fake gh: %v", err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		app := initStagingApp(t, stateDir)

		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "org/repo409",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})

		resp := callStagingRaw(t, app, "action.run", map[string]any{
			"action": "staging_sync",
			"args": map[string]any{
				"repo":   "org/repo409",
				"branch": "epic/42-billing",
			},
		})
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("expected BLOCKED_INFRA error, got ok response: %#v", resp)
		}
		errObj, _ := resp["error"].(map[string]any)
		if code, _ := errObj["code"].(string); code != "BLOCKED_INFRA" {
			t.Fatalf("expected error code BLOCKED_INFRA, got %#v", resp)
		}
	})
}

func TestStagingPromote(t *testing.T) {
	const (
		baseOID   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		commitOne = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		mergeMain = "cccccccccccccccccccccccccccccccccccccccc"
		mainTip   = "dddddddddddddddddddddddddddddddddddddddd"
		rogueOID  = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	)

	t.Run("blocks_unverified_commits", func(t *testing.T) {
		compareJSON := fmt.Sprintf(`{
			"base_commit": {"sha": %q},
			"merge_base_commit": {"sha": %q},
			"commits": [
				{"sha": %q, "parents": [{"sha": %q}]},
				{"sha": %q, "parents": [{"sha": %q}]}
			]
		}`, baseOID, baseOID, commitOne, baseOID, rogueOID, commitOne)

		stateDir := filepath.Join(t.TempDir(), "state")
		logPath := installFakeGH(t, baseOID, false, compareJSON)
		app := initStagingApp(t, stateDir)

		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})
		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_record_merge",
			"event": map[string]any{
				"stage":            "merge",
				"when":             "after",
				"repo":             "acme/demo",
				"base_branch":      "epic/42-billing",
				"merge_commit_sha": commitOne,
			},
		})

		resp := callStagingRaw(t, app, "action.run", map[string]any{
			"action": "staging_promote",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-billing",
				"title":  "Rollup epic/42-billing",
			},
		})
		rawResp, _ := json.Marshal(resp)
		if !strings.Contains(string(rawResp), "UNVERIFIED_COMMITS") {
			t.Fatalf("expected UNVERIFIED_COMMITS block, got %s", string(rawResp))
		}
		ghLog := readGHLog(t, logPath)
		if strings.Contains(ghLog, "pr create") || strings.Contains(ghLog, "/pulls") {
			t.Fatalf("staging_promote must not open a PR when unverified commits exist, got log:\n%s", ghLog)
		}
	})

	t.Run("opens_rollup_pr_with_verified_and_base_merge", func(t *testing.T) {
		compareJSON := fmt.Sprintf(`{
			"base_commit": {"sha": %q},
			"merge_base_commit": {"sha": %q},
			"commits": [
				{"sha": %q, "parents": [{"sha": %q}]},
				{"sha": %q, "parents": [{"sha": %q}, {"sha": %q}]}
			]
		}`, mainTip, baseOID, commitOne, baseOID, mergeMain, commitOne, mainTip)

		stateDir := filepath.Join(t.TempDir(), "state")
		logPath := installFakeGH(t, mainTip, false, compareJSON)
		app := initStagingApp(t, stateDir)

		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})
		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_record_merge",
			"event": map[string]any{
				"stage":            "merge",
				"when":             "after",
				"repo":             "acme/demo",
				"base_branch":      "epic/42-billing",
				"merge_commit_sha": commitOne,
			},
		})

		res := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_promote",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-billing",
				"title":  "Rollup epic/42-billing",
			},
		})
		rawRes, _ := json.Marshal(res)
		if !strings.Contains(string(rawRes), "pull/99") && !strings.Contains(string(rawRes), "99") {
			t.Fatalf("expected rollup PR details in staging_promote response, got %s", string(rawRes))
		}
		ghLog := readGHLog(t, logPath)
		if !strings.Contains(ghLog, "pr create") && !strings.Contains(ghLog, "/pulls") {
			t.Fatalf("expected gh call creating rollup PR, got log:\n%s", ghLog)
		}
	})

	t.Run("refuses_truncated_compare_response", func(t *testing.T) {
		commits := make([]map[string]any, 0, 250)
		prev := baseOID
		for i := 0; i < 250; i++ {
			sha := fmt.Sprintf("%040x", i+1)
			commits = append(commits, map[string]any{
				"sha":     sha,
				"parents": []map[string]string{{"sha": prev}},
			})
			prev = sha
		}
		payload, err := json.Marshal(map[string]any{
			"total_commits":     300,
			"base_commit":       map[string]string{"sha": baseOID},
			"merge_base_commit": map[string]string{"sha": baseOID},
			"commits":           commits,
		})
		if err != nil {
			t.Fatalf("marshal compare fixture: %v", err)
		}

		stateDir := filepath.Join(t.TempDir(), "state")
		logPath := installFakeGH(t, baseOID, false, string(payload))
		app := initStagingApp(t, stateDir)

		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})

		resp := callStagingRaw(t, app, "action.run", map[string]any{
			"action": "staging_promote",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-billing",
				"title":  "Rollup epic/42-billing",
			},
		})
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("expected staging_promote to fail on truncated compare response, got %#v", resp)
		}
		errObj, _ := resp["error"].(map[string]any)
		if code, _ := errObj["code"].(string); code != "BLOCKED_INFRA" {
			t.Fatalf("expected BLOCKED_INFRA error for truncated compare response, got %#v", resp)
		}
		ghLog := readGHLog(t, logPath)
		if strings.Contains(ghLog, "pr create") || strings.Contains(ghLog, "/pulls") {
			t.Fatalf("staging_promote must not open a PR when compare response is truncated, got log:\n%s", ghLog)
		}
	})
}

func TestStagingClose(t *testing.T) {
	const baseOID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Run("local_only", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		logPath := installFakeGH(t, baseOID, false, "")
		app := initStagingApp(t, stateDir)

		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})

		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_close",
			"args": map[string]any{
				"repo":          "acme/demo",
				"branch":        "epic/42-billing",
				"delete_remote": false,
			},
		})

		chk := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_check",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-billing",
			},
		})
		if valid, _ := chk["valid"].(bool); valid {
			t.Fatalf("expected staging_check valid=false after staging_close, got %#v", chk)
		}
		if ghLog := readGHLog(t, logPath); ghLog != "" {
			t.Fatalf("staging_close(delete_remote=false) must not invoke gh, got log:\n%s", ghLog)
		}
	})

	t.Run("delete_remote_true", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		logPath := installFakeGH(t, baseOID, false, "")
		app := initStagingApp(t, stateDir)

		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/43-auth",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})

		callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_close",
			"args": map[string]any{
				"repo":          "acme/demo",
				"branch":        "epic/43-auth",
				"delete_remote": true,
			},
		})

		chk := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_check",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/43-auth",
			},
		})
		if valid, _ := chk["valid"].(bool); valid {
			t.Fatalf("expected staging_check valid=false after remote staging_close, got %#v", chk)
		}
		ghLog := readGHLog(t, logPath)
		if !strings.Contains(ghLog, "DELETE") || !strings.Contains(ghLog, "epic/43-auth") {
			t.Fatalf("expected gh DELETE call for epic/43-auth, got log:\n%s", ghLog)
		}
	})

	t.Run("rejects_protected_and_unregistered_delete_remote", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			branch string
		}{
			{"protected_main", "main"},
			{"unregistered_branch", "epic/99-unregistered"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				stateDir := filepath.Join(t.TempDir(), "state")
				logPath := installFakeGH(t, baseOID, false, "")
				app := initStagingApp(t, stateDir)

				resp := callStagingRaw(t, app, "action.run", map[string]any{
					"action": "staging_close",
					"args": map[string]any{
						"repo":          "acme/demo",
						"branch":        tc.branch,
						"delete_remote": true,
					},
				})
				if ok, _ := resp["ok"].(bool); ok {
					t.Fatalf("staging_close(%q, delete_remote=true) must fail, got %#v", tc.branch, resp)
				}
				errObj, _ := resp["error"].(map[string]any)
				if code, _ := errObj["code"].(string); code != "INVALID_PARAMS" {
					t.Fatalf("staging_close(%q, delete_remote=true) error code = %q, want INVALID_PARAMS (%#v)", tc.branch, code, resp)
				}
				if ghLog := readGHLog(t, logPath); ghLog != "" {
					t.Fatalf("rejected staging_close(%q) must not invoke gh, got log:\n%s", tc.branch, ghLog)
				}
			})
		}
	})
}

func TestStagingRollupCheckVerdicts(t *testing.T) {
	const (
		baseOID   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		commitOne = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		rogueOID  = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	)

	stateDir := filepath.Join(t.TempDir(), "state")
	app := initStagingApp(t, stateDir)

	callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_init",
		"args": map[string]any{
			"repo":           "acme/demo",
			"branch":         "epic/42-billing",
			"default_branch": "main",
			"base_oid":       baseOID,
		},
	})
	callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_record_merge",
		"event": map[string]any{
			"stage":            "merge",
			"when":             "after",
			"repo":             "acme/demo",
			"base_branch":      "epic/42-billing",
			"merge_commit_sha": commitOne,
		},
	})

	assertVerdict := func(t *testing.T, res map[string]any, wantCode int, wantStatus string) {
		t.Helper()
		if res["decision"] != "tighten" {
			t.Fatalf("expected decision=tighten, got %#v", res)
		}
		verdict, ok := res["verdict"].(map[string]any)
		if !ok || verdict == nil {
			t.Fatalf("expected non-nil verdict on tighten, got %#v", res)
		}
		code, _ := verdict["exit_code"].(float64)
		status, _ := verdict["status"].(string)
		if int(code) != wantCode || status != wantStatus {
			t.Fatalf("verdict = {exit_code:%v, status:%q}, want {exit_code:%d, status:%q}", verdict["exit_code"], status, wantCode, wantStatus)
		}
	}

	t.Run("unverified_commit_fix_contract", func(t *testing.T) {
		res := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_rollup_check",
			"event": map[string]any{
				"stage": "gate_evaluate",
				"when":  "before",
				"repo":  "acme/demo",
				"pr": map[string]any{
					"repo":     "acme/demo",
					"head_ref": "epic/42-billing",
					"base_ref": "main",
					"base_sha": baseOID,
					"commits": []any{
						map[string]any{"sha": commitOne, "parents": []any{baseOID}},
						map[string]any{"sha": rogueOID, "parents": []any{commitOne}},
					},
				},
			},
		})
		assertVerdict(t, res, 3, "FIX_CONTRACT")
	})

	t.Run("wrong_target_base_fix_contract", func(t *testing.T) {
		res := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_rollup_check",
			"event": map[string]any{
				"stage": "gate_evaluate",
				"when":  "before",
				"repo":  "acme/demo",
				"pr": map[string]any{
					"repo":     "acme/demo",
					"head_ref": "epic/42-billing",
					"base_ref": "release/v2",
					"base_sha": baseOID,
					"commits": []any{
						map[string]any{"sha": commitOne, "parents": []any{baseOID}},
					},
				},
			},
		})
		assertVerdict(t, res, 3, "FIX_CONTRACT")
	})

	t.Run("verified_rollup_default_needs_owner", func(t *testing.T) {
		res := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_rollup_check",
			"event": map[string]any{
				"stage": "gate_evaluate",
				"when":  "before",
				"repo":  "acme/demo",
				"pr": map[string]any{
					"repo":     "acme/demo",
					"head_ref": "epic/42-billing",
					"base_ref": "main",
					"base_sha": baseOID,
					"commits": []any{
						map[string]any{"sha": commitOne, "parents": []any{baseOID}},
					},
				},
			},
		})
		assertVerdict(t, res, 5, "NEEDS_OWNER")
	})

	t.Run("verified_rollup_owner_disabled_continues", func(t *testing.T) {
		res := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_rollup_check",
			"event": map[string]any{
				"stage":   "gate_evaluate",
				"when":    "before",
				"repo":    "acme/demo",
				"options": map[string]any{"require_owner_on_rollup": false},
				"pr": map[string]any{
					"repo":     "acme/demo",
					"head_ref": "epic/42-billing",
					"base_ref": "main",
					"base_sha": baseOID,
					"commits": []any{
						map[string]any{"sha": commitOne, "parents": []any{baseOID}},
					},
				},
			},
		})
		if res["decision"] != "continue" || res["is_rollup"] != true {
			t.Fatalf("expected decision=continue and is_rollup=true when require_owner_on_rollup=false, got %#v", res)
		}
	})
}

func TestStagingRecordMergeAutoCleanup(t *testing.T) {
	const (
		baseOID        = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		commitOne      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		rollupMergeSHA = "ffffffffffffffffffffffffffffffffffffffff"
	)

	stateDir := filepath.Join(t.TempDir(), "state")
	app := initStagingApp(t, stateDir)

	callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_init",
		"args": map[string]any{
			"repo":           "acme/demo",
			"branch":         "epic/42-billing",
			"default_branch": "main",
			"base_oid":       baseOID,
		},
	})
	callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_record_merge",
		"event": map[string]any{
			"stage":            "merge",
			"when":             "after",
			"repo":             "acme/demo",
			"base_branch":      "epic/42-billing",
			"merge_commit_sha": commitOne,
		},
	})

	// Merging the registered staging branch itself into default_branch removes the state record.
	res := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_record_merge",
		"event": map[string]any{
			"stage":            "merge",
			"when":             "after",
			"repo":             "acme/demo",
			"branch":           "epic/42-billing",
			"base_branch":      "main",
			"merge_commit_sha": rollupMergeSHA,
			"pr": map[string]any{
				"head_ref": "epic/42-billing",
				"base_ref": "main",
			},
		},
	})
	if res["decision"] != "continue" {
		t.Fatalf("expected decision=continue on rollup merge cleanup, got %#v", res)
	}

	chk := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_check",
		"args": map[string]any{
			"repo":   "acme/demo",
			"branch": "epic/42-billing",
		},
	})
	if valid, _ := chk["valid"].(bool); valid {
		t.Fatalf("expected staging branch state record to be removed after merging into default_branch, got %#v", chk)
	}
}
