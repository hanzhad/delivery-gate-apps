package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
)

type hostCallbackFunc func(method string, params map[string]any) (any, *sdk.Error)

type recordedHostCall struct {
	Method string
	Params map[string]any
}

type stagingHostSession struct {
	t      *testing.T
	inW    *io.PipeWriter
	reader *bufio.Reader
	cb     hostCallbackFunc
	done   chan error
	nextID int
	calls  []recordedHostCall
}

func startStagingHostSession(t *testing.T, stateDir string, cb hostCallbackFunc) *stagingHostSession {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	done := make(chan error, 1)
	go func() {
		err := sdk.Serve(context.Background(), newApp(), appMeta(), inR, outW)
		_ = outW.Close()
		done <- err
	}()

	s := &stagingHostSession{
		t:      t,
		inW:    inW,
		reader: bufio.NewReader(outR),
		cb:     cb,
		done:   done,
		nextID: 1,
	}
	t.Cleanup(func() {
		_ = inW.Close()
		if err := <-done; err != nil {
			t.Errorf("sdk.Serve exited with error: %v", err)
		}
	})

	s.callOK("initialize", map[string]any{
		"app": "staging-workflow",
		"config": map[string]any{
			"repo":           "acme/demo",
			"default_branch": "main",
		},
		"env": map[string]any{
			"state_dir": stateDir,
		},
	})
	return s
}

func (s *stagingHostSession) writeFrame(frame map[string]any) {
	s.t.Helper()
	b, err := json.Marshal(frame)
	if err != nil {
		s.t.Fatalf("marshal frame: %v", err)
	}
	if _, err := s.inW.Write(append(b, '\n')); err != nil {
		s.t.Fatalf("write frame: %v", err)
	}
}

func (s *stagingHostSession) callRaw(method string, params map[string]any) map[string]any {
	s.t.Helper()
	id := s.nextID
	s.nextID++
	s.writeFrame(map[string]any{
		"api_version": sdk.APIVersion,
		"id":          id,
		"method":      method,
		"params":      params,
	})
	for {
		line, err := s.reader.ReadBytes('\n')
		if err != nil {
			s.t.Fatalf("read response for %s: %v", method, err)
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal([]byte(trimmed), &msg); err != nil {
			s.t.Fatalf("unmarshal frame %q: %v", trimmed, err)
		}
		if cbMethod, isCB := msg["method"].(string); isCB && cbMethod != "" {
			cbParams, _ := msg["params"].(map[string]any)
			s.calls = append(s.calls, recordedHostCall{Method: cbMethod, Params: cbParams})
			if s.cb == nil {
				s.writeFrame(map[string]any{
					"api_version": sdk.APIVersion,
					"id":          msg["id"],
					"ok":          false,
					"error": map[string]any{
						"code":    "HOST_UNAVAILABLE",
						"message": "unexpected host callback: " + cbMethod,
					},
				})
				continue
			}
			res, pe := s.cb(cbMethod, cbParams)
			if pe != nil {
				errObj := map[string]any{
					"code":    pe.Code,
					"message": pe.Message,
				}
				if pe.Details != nil {
					errObj["details"] = pe.Details
				}
				s.writeFrame(map[string]any{
					"api_version": sdk.APIVersion,
					"id":          msg["id"],
					"ok":          false,
					"error":       errObj,
				})
			} else {
				s.writeFrame(map[string]any{
					"api_version": sdk.APIVersion,
					"id":          msg["id"],
					"ok":          true,
					"result":      res,
				})
			}
			continue
		}
		return msg
	}
}

func (s *stagingHostSession) callOK(method string, params map[string]any) map[string]any {
	s.t.Helper()
	resp := s.callRaw(method, params)
	if ok, _ := resp["ok"].(bool); !ok {
		s.t.Fatalf("%s failed: %#v", method, resp)
	}
	res, ok := resp["result"].(map[string]any)
	if !ok {
		s.t.Fatalf("%s result is not an object: %#v", method, resp["result"])
	}
	return res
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
		desc, _ := tool["description"].(string)
		if strings.TrimSpace(desc) == "" {
			t.Errorf("mcp_tools[%s].description must be non-empty", name)
		}
		if name == "staging_sync" && !strings.Contains(desc, "via the active forge") {
			t.Errorf("mcp_tools[staging_sync].description = %q, want phrase %q", desc, "via the active forge")
		}
		schema, ok := tool["inputSchema"].(map[string]any)
		if !ok || schema["type"] != "object" {
			t.Errorf("mcp_tools[%s].inputSchema must be a JSON object schema, got %#v", name, tool["inputSchema"])
		}
	}
}

func TestStagingActionsMetadata(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	sess := startStagingHostSession(t, stateDir, nil)

	desc := sess.callOK("action.describe", map[string]any{})
	rawActions, ok := desc["actions"].(map[string]any)
	if !ok {
		t.Fatalf("expected actions map in action.describe, got %#v", desc)
	}

	wantReadOnly := map[string]bool{
		"staging_status":       true,
		"staging_check":        true,
		"staging_rollup_check": true,
		"staging_init":         false,
		"staging_record_merge": false,
		"staging_start":        false,
		"staging_sync":         false,
		"staging_promote":      false,
		"staging_close":        false,
	}
	if len(rawActions) != len(wantReadOnly) {
		t.Fatalf("expected %d actions, got %d (%#v)", len(wantReadOnly), len(rawActions), rawActions)
	}
	for name, wantRO := range wantReadOnly {
		meta, ok := rawActions[name].(map[string]any)
		if !ok {
			t.Fatalf("action %q metadata missing or non-object: %#v", name, rawActions[name])
		}
		gotRO, hasRO := meta["read_only"].(bool)
		if !hasRO || gotRO != wantRO {
			t.Errorf("action %q read_only = (%v, present=%v), want %v", name, gotRO, hasRO, wantRO)
		}
		gotMut, hasMut := meta["mutating"].(bool)
		if !hasMut || gotMut != !wantRO {
			t.Errorf("action %q mutating = (%v, present=%v), want %v", name, gotMut, hasMut, !wantRO)
		}
	}
}

func TestStagingStartValidation(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	sess := startStagingHostSession(t, stateDir, nil)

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
			resp := sess.callRaw("action.run", map[string]any{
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
			errObj, _ := resp["error"].(map[string]any)
			if code, _ := errObj["code"].(string); code != sdk.ErrCodeInvalidParams {
				t.Fatalf("staging_start(%q) error code = %q, want INVALID_PARAMS (%#v)", tc.branch, code, resp)
			}
		})
	}

	if len(sess.calls) != 0 {
		t.Fatalf("rejected staging_start calls must not invoke host callbacks, got %#v", sess.calls)
	}
}

func TestStagingStartCreateRemoteAndLocalOnly(t *testing.T) {
	const (
		fetchedBaseOID  = "1111111111111111111111111111111111111111"
		explicitBaseOID = "2222222222222222222222222222222222222222"
	)

	t.Run("create_remote_true_without_base_oid", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, params map[string]any) (any, *sdk.Error) {
			if method != "host.forge_ensure_remote_branch" {
				return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
			}
			if params["repo"] != "acme/demo" || params["branch"] != "epic/42-billing" || params["from_ref"] != "main" || params["base_oid"] != "" || params["fail_if_exists"] != true {
				t.Errorf("unexpected ensure_remote_branch params: %#v", params)
			}
			return map[string]any{
				"branch":  "epic/42-billing",
				"sha":     fetchedBaseOID,
				"created": true,
			}, nil
		})

		res := sess.callOK("action.run", map[string]any{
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
			t.Fatalf("expected resolved base_oid=%s, got %#v", fetchedBaseOID, res)
		}
		if res["remote_created"] != true {
			t.Fatalf("expected remote_created=true, got %#v", res)
		}

		chk := sess.callOK("action.run", map[string]any{
			"action": "staging_check",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-billing",
			},
		})
		if valid, _ := chk["valid"].(bool); !valid || chk["base_oid"] != fetchedBaseOID {
			t.Fatalf("expected persisted staging record with base_oid=%s, got %#v", fetchedBaseOID, chk)
		}
		if len(sess.calls) != 1 || sess.calls[0].Method != "host.forge_ensure_remote_branch" {
			t.Fatalf("expected 1 host.forge_ensure_remote_branch callback, got %#v", sess.calls)
		}
	})

	t.Run("create_remote_true_with_base_oid", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, params map[string]any) (any, *sdk.Error) {
			if method != "host.forge_ensure_remote_branch" {
				return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
			}
			if params["base_oid"] != explicitBaseOID || params["fail_if_exists"] != true {
				t.Errorf("unexpected ensure_remote_branch params: %#v", params)
			}
			return map[string]any{
				"branch":  "epic/42-explicit",
				"sha":     explicitBaseOID,
				"created": true,
			}, nil
		})

		res := sess.callOK("action.run", map[string]any{
			"action": "staging_start",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-explicit",
				"default_branch": "main",
				"base_oid":       explicitBaseOID,
				"create_remote":  true,
			},
		})
		if res["base_oid"] != explicitBaseOID || res["remote_created"] != true {
			t.Fatalf("expected base_oid=%s and remote_created=true, got %#v", explicitBaseOID, res)
		}
	})

	t.Run("create_remote_false", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, nil)

		res := sess.callOK("action.run", map[string]any{
			"action": "staging_start",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-local",
				"default_branch": "main",
				"base_oid":       explicitBaseOID,
				"create_remote":  false,
			},
		})
		if res["staging_branch"] != "epic/42-local" || res["remote_created"] != false {
			t.Fatalf("expected staging_branch=epic/42-local and remote_created=false, got %#v", res)
		}

		chk := sess.callOK("action.run", map[string]any{
			"action": "staging_check",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-local",
			},
		})
		if valid, _ := chk["valid"].(bool); !valid || chk["base_oid"] != explicitBaseOID {
			t.Fatalf("expected local state persisted with base_oid=%s, got %#v", explicitBaseOID, chk)
		}
		if len(sess.calls) != 0 {
			t.Fatalf("create_remote=false must not invoke host callbacks, got %#v", sess.calls)
		}
	})
}

func TestStagingStatus(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	sess := startStagingHostSession(t, stateDir, func(method string, params map[string]any) (any, *sdk.Error) {
		if method != "host.forge_compare_refs" {
			return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
		}
		if params["repo"] != "acme/demo" || params["base_ref"] != "main" || params["head_ref"] != "epic/42-billing" {
			t.Errorf("unexpected compare_refs params: %#v", params)
		}
		return map[string]any{
			"status":        "ahead",
			"ahead_by":      2,
			"behind_by":     1,
			"total_commits": 2,
		}, nil
	})

	for _, br := range []string{"epic/42-billing", "epic/43-auth"} {
		sess.callOK("action.run", map[string]any{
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
		sess.callOK("action.run", map[string]any{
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

	listRes := sess.callOK("action.run", map[string]any{
		"action": "staging_status",
		"args":   map[string]any{"repo": "acme/demo"},
	})
	rawBranches, ok := listRes["branches"].([]any)
	if !ok || len(rawBranches) != 2 {
		t.Fatalf("expected 2 active branches in staging_status, got %#v", listRes)
	}
	encodedList, _ := json.Marshal(rawBranches)
	if !strings.Contains(string(encodedList), "epic/42-billing") || !strings.Contains(string(encodedList), "epic/43-auth") {
		t.Fatalf("expected both registered branches in staging_status list, got %s", string(encodedList))
	}

	branchRes := sess.callOK("action.run", map[string]any{
		"action": "staging_status",
		"args": map[string]any{
			"repo":            "acme/demo",
			"branch":          "epic/42-billing",
			"include_compare": true,
		},
	})
	if branchRes["staging_branch"] != "epic/42-billing" {
		t.Fatalf("expected staging_branch=epic/42-billing, got %#v", branchRes)
	}
	if vc, _ := branchRes["verified_commits"].(float64); int(vc) != 2 {
		t.Fatalf("expected verified_commits=2, got %#v", branchRes)
	}
	cmp, ok := branchRes["compare"].(map[string]any)
	if !ok {
		t.Fatalf("expected compare summary in staging_status, got %#v", branchRes)
	}
	if cmp["status"] != "ahead" || int(cmp["ahead_by"].(float64)) != 2 || int(cmp["behind_by"].(float64)) != 1 || int(cmp["total_commits"].(float64)) != 2 {
		t.Fatalf("unexpected compare summary: %#v", cmp)
	}
	if len(sess.calls) != 1 || sess.calls[0].Method != "host.forge_compare_refs" {
		t.Fatalf("expected 1 host.forge_compare_refs callback, got %#v", sess.calls)
	}
}

func TestStagingSync(t *testing.T) {
	const (
		baseOID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		syncSHA = "3333333333333333333333333333333333333333"
	)

	initBranch := func(sess *stagingHostSession) {
		sess.callOK("action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})
	}

	t.Run("merge_success", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, params map[string]any) (any, *sdk.Error) {
			if method != "host.forge_merge_branch" {
				return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
			}
			if params["repo"] != "acme/demo" || params["base"] != "epic/42-billing" || params["head"] != "main" || params["commit_message"] != "sync main" {
				t.Errorf("unexpected merge_branch params: %#v", params)
			}
			return map[string]any{
				"status":           "synced",
				"merge_commit_sha": syncSHA,
				"conflict":         false,
			}, nil
		})
		initBranch(sess)

		res := sess.callOK("action.run", map[string]any{
			"action": "staging_sync",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"commit_message": "sync main",
			},
		})
		if res["ok"] != true || res["status"] != "synced" || res["conflict"] != false || res["merge_commit_sha"] != syncSHA {
			t.Fatalf("unexpected sync result: %#v", res)
		}
		chk := sess.callOK("action.run", map[string]any{
			"action": "staging_check",
			"args":   map[string]any{"repo": "acme/demo", "branch": "epic/42-billing"},
		})
		if vc, _ := chk["verified_commits"].(float64); int(vc) != 1 {
			t.Fatalf("expected merge_commit_sha recorded in verified_commits, got %#v", chk)
		}
	})

	t.Run("up_to_date_with_empty_sha", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, _ map[string]any) (any, *sdk.Error) {
			if method != "host.forge_merge_branch" {
				return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
			}
			return map[string]any{
				"status":           "up_to_date",
				"merge_commit_sha": "",
				"conflict":         false,
			}, nil
		})
		initBranch(sess)

		res := sess.callOK("action.run", map[string]any{
			"action": "staging_sync",
			"args":   map[string]any{"repo": "acme/demo", "branch": "epic/42-billing"},
		})
		if res["ok"] != true || res["status"] != "up_to_date" || res["conflict"] != false || res["merge_commit_sha"] != "" {
			t.Fatalf("expected up_to_date outcome, got %#v", res)
		}
	})

	t.Run("merge_conflict_structured", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, _ map[string]any) (any, *sdk.Error) {
			if method != "host.forge_merge_branch" {
				return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
			}
			return map[string]any{
				"status":   "conflict",
				"conflict": true,
				"details":  "merge conflict in go.mod",
			}, nil
		})
		initBranch(sess)

		res := sess.callOK("action.run", map[string]any{
			"action": "staging_sync",
			"args":   map[string]any{"repo": "acme/demo", "branch": "epic/42-billing"},
		})
		if res["ok"] != false || res["status"] != "conflict" || res["conflict"] != true || res["details"] != "merge conflict in go.mod" {
			t.Fatalf("expected structured conflict outcome, got %#v", res)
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

	initWithCommitOne := func(sess *stagingHostSession) {
		sess.callOK("action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})
		sess.callOK("action.run", map[string]any{
			"action": "staging_record_merge",
			"event": map[string]any{
				"stage":            "merge",
				"when":             "after",
				"repo":             "acme/demo",
				"base_branch":      "epic/42-billing",
				"merge_commit_sha": commitOne,
			},
		})
	}

	t.Run("blocks_unverified_commits", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, _ map[string]any) (any, *sdk.Error) {
			if method == "host.forge_compare_refs" {
				return map[string]any{
					"status":          "ahead",
					"total_commits":   2,
					"base_commit_sha": baseOID,
					"merge_base_sha":  baseOID,
					"truncated":       false,
					"commits": []any{
						map[string]any{"sha": commitOne, "parents": []string{baseOID}},
						map[string]any{"sha": rogueOID, "parents": []string{commitOne}},
					},
				}, nil
			}
			return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
		})
		initWithCommitOne(sess)

		resp := sess.callRaw("action.run", map[string]any{
			"action": "staging_promote",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-billing",
				"title":  "Rollup epic/42-billing",
			},
		})
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("expected UNVERIFIED_COMMITS failure, got %#v", resp)
		}
		errObj, _ := resp["error"].(map[string]any)
		if code, _ := errObj["code"].(string); code != "UNVERIFIED_COMMITS" {
			t.Fatalf("expected UNVERIFIED_COMMITS, got %#v", resp)
		}
		for _, c := range sess.calls {
			if c.Method == "host.forge_create_pr" {
				t.Fatalf("staging_promote must not call host.forge_create_pr when unverified commits exist")
			}
		}
	})

	t.Run("opens_rollup_pr_with_draft_and_url", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, params map[string]any) (any, *sdk.Error) {
			switch method {
			case "host.forge_compare_refs":
				return map[string]any{
					"status":          "ahead",
					"total_commits":   2,
					"base_commit_sha": mainTip,
					"merge_base_sha":  baseOID,
					"truncated":       false,
					"commits": []any{
						map[string]any{"sha": commitOne, "parents": []string{baseOID}},
						map[string]any{"sha": mergeMain, "parents": []string{commitOne, mainTip}},
					},
				}, nil
			case "host.forge_create_pr":
				if params["repo"] != "acme/demo" || params["head"] != "epic/42-billing" || params["base"] != "main" || params["draft"] != true {
					t.Errorf("unexpected create_pr params: %#v", params)
				}
				return map[string]any{
					"number": 99,
					"url":    "https://forge.example/acme/demo/pull/99",
				}, nil
			default:
				return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
			}
		})
		initWithCommitOne(sess)

		res := sess.callOK("action.run", map[string]any{
			"action": "staging_promote",
			"args": map[string]any{
				"repo":   "acme/demo",
				"branch": "epic/42-billing",
				"title":  "Rollup epic/42-billing",
				"draft":  true,
			},
		})
		if int(res["pr_number"].(float64)) != 99 || int(res["number"].(float64)) != 99 {
			t.Fatalf("expected pr_number=99 and number=99, got %#v", res)
		}
		if res["url"] != "https://forge.example/acme/demo/pull/99" || res["pr_url"] != "https://forge.example/acme/demo/pull/99" {
			t.Fatalf("expected rollup PR URL in response, got %#v", res)
		}
	})

	t.Run("refuses_truncated_flag", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, _ map[string]any) (any, *sdk.Error) {
			if method == "host.forge_compare_refs" {
				return map[string]any{
					"status":          "ahead",
					"total_commits":   1,
					"base_commit_sha": baseOID,
					"merge_base_sha":  baseOID,
					"truncated":       true,
					"commits": []any{
						map[string]any{"sha": commitOne, "parents": []string{baseOID}},
					},
				}, nil
			}
			return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
		})
		initWithCommitOne(sess)

		resp := sess.callRaw("action.run", map[string]any{
			"action": "staging_promote",
			"args":   map[string]any{"repo": "acme/demo", "branch": "epic/42-billing"},
		})
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("expected BLOCKED_INFRA on truncated=true, got %#v", resp)
		}
		errObj, _ := resp["error"].(map[string]any)
		if code, _ := errObj["code"].(string); code != sdk.ErrCodeBlockedInfra {
			t.Fatalf("expected BLOCKED_INFRA, got %#v", resp)
		}
	})

	t.Run("refuses_total_commits_greater_than_len", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, _ map[string]any) (any, *sdk.Error) {
			if method == "host.forge_compare_refs" {
				return map[string]any{
					"status":          "ahead",
					"total_commits":   300,
					"base_commit_sha": baseOID,
					"merge_base_sha":  baseOID,
					"truncated":       false,
					"commits": []any{
						map[string]any{"sha": commitOne, "parents": []string{baseOID}},
					},
				}, nil
			}
			return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
		})
		initWithCommitOne(sess)

		resp := sess.callRaw("action.run", map[string]any{
			"action": "staging_promote",
			"args":   map[string]any{"repo": "acme/demo", "branch": "epic/42-billing"},
		})
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("expected BLOCKED_INFRA on total_commits > len(commits), got %#v", resp)
		}
		errObj, _ := resp["error"].(map[string]any)
		if code, _ := errObj["code"].(string); code != sdk.ErrCodeBlockedInfra {
			t.Fatalf("expected BLOCKED_INFRA, got %#v", resp)
		}
	})
}

func TestStagingClose(t *testing.T) {
	const baseOID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Run("local_only", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, nil)

		sess.callOK("action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})
		res := sess.callOK("action.run", map[string]any{
			"action": "staging_close",
			"args": map[string]any{
				"repo":          "acme/demo",
				"branch":        "epic/42-billing",
				"delete_remote": false,
			},
		})
		if res["closed"] != true || res["remote_deleted"] != false {
			t.Fatalf("unexpected local close result: %#v", res)
		}
		chk := sess.callOK("action.run", map[string]any{
			"action": "staging_check",
			"args":   map[string]any{"repo": "acme/demo", "branch": "epic/42-billing"},
		})
		if valid, _ := chk["valid"].(bool); valid {
			t.Fatalf("expected valid=false after staging_close, got %#v", chk)
		}
		if len(sess.calls) != 0 {
			t.Fatalf("staging_close(delete_remote=false) must not invoke host callbacks, got %#v", sess.calls)
		}
	})

	t.Run("delete_remote_true", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, params map[string]any) (any, *sdk.Error) {
			if method != "host.forge_delete_branch" {
				return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
			}
			if params["repo"] != "acme/demo" || params["branch"] != "epic/43-auth" {
				t.Errorf("unexpected delete_branch params: %#v", params)
			}
			return map[string]any{"deleted": true, "already_absent": false}, nil
		})
		sess.callOK("action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/43-auth",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})
		res := sess.callOK("action.run", map[string]any{
			"action": "staging_close",
			"args": map[string]any{
				"repo":          "acme/demo",
				"branch":        "epic/43-auth",
				"delete_remote": true,
			},
		})
		if res["closed"] != true || res["remote_deleted"] != true || res["already_absent"] != false {
			t.Fatalf("unexpected remote delete close result: %#v", res)
		}
	})

	t.Run("delete_remote_already_absent", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, _ map[string]any) (any, *sdk.Error) {
			if method != "host.forge_delete_branch" {
				return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
			}
			return map[string]any{"deleted": false, "already_absent": true}, nil
		})
		sess.callOK("action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/44-gone",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})
		res := sess.callOK("action.run", map[string]any{
			"action": "staging_close",
			"args": map[string]any{
				"repo":          "acme/demo",
				"branch":        "epic/44-gone",
				"delete_remote": true,
			},
		})
		if res["closed"] != true || res["remote_deleted"] != false || res["already_absent"] != true {
			t.Fatalf("expected already_absent=true and remote_deleted=false, got %#v", res)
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
				sess := startStagingHostSession(t, stateDir, nil)

				resp := sess.callRaw("action.run", map[string]any{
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
				if code, _ := errObj["code"].(string); code != sdk.ErrCodeInvalidParams {
					t.Fatalf("staging_close(%q) error code = %q, want INVALID_PARAMS (%#v)", tc.branch, code, resp)
				}
				if len(sess.calls) != 0 {
					t.Fatalf("rejected staging_close(%q) must not invoke host callbacks, got %#v", tc.branch, sess.calls)
				}
			})
		}
	})
}

func TestHostErrorPropagation(t *testing.T) {
	const baseOID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	for _, code := range []string{
		sdk.ErrCodeUnsupportedOperation,
		"FORBIDDEN_CALLBACK",
		sdk.ErrCodeBlockedInfra,
		sdk.ErrCodeNotFound,
	} {
		t.Run("staging_start_"+code, func(t *testing.T) {
			stateDir := filepath.Join(t.TempDir(), "state")
			sess := startStagingHostSession(t, stateDir, func(method string, _ map[string]any) (any, *sdk.Error) {
				return nil, sdk.NewError(code, "simulated "+code, nil)
			})
			resp := sess.callRaw("action.run", map[string]any{
				"action": "staging_start",
				"args": map[string]any{
					"repo":           "acme/demo",
					"branch":         "epic/42-err",
					"default_branch": "main",
					"create_remote":  true,
				},
			})
			if ok, _ := resp["ok"].(bool); ok {
				t.Fatalf("expected error %s, got ok response: %#v", code, resp)
			}
			errObj, _ := resp["error"].(map[string]any)
			if gotCode, _ := errObj["code"].(string); gotCode != code {
				t.Fatalf("error code = %q, want %q (%#v)", gotCode, code, resp)
			}
		})
	}

	t.Run("staging_start_conflict_propagates", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, _ map[string]any) (any, *sdk.Error) {
			return nil, sdk.ErrConflict("branch already exists")
		})
		resp := sess.callRaw("action.run", map[string]any{
			"action": "staging_start",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-exists",
				"default_branch": "main",
				"create_remote":  true,
			},
		})
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("expected CONFLICT error, got ok response: %#v", resp)
		}
		errObj, _ := resp["error"].(map[string]any)
		if gotCode, _ := errObj["code"].(string); gotCode != sdk.ErrCodeConflict {
			t.Fatalf("error code = %q, want CONFLICT (%#v)", gotCode, resp)
		}
	})

	t.Run("staging_sync_conflict_error_fallback", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, _ map[string]any) (any, *sdk.Error) {
			if method == "host.forge_merge_branch" {
				return nil, sdk.ErrConflict("merge conflict from forge error")
			}
			return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
		})
		sess.callOK("action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         "epic/42-billing",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})
		res := sess.callOK("action.run", map[string]any{
			"action": "staging_sync",
			"args":   map[string]any{"repo": "acme/demo", "branch": "epic/42-billing"},
		})
		if res["ok"] != false || res["status"] != "conflict" || res["conflict"] != true {
			t.Fatalf("expected structured conflict fallback from CONFLICT error, got %#v", res)
		}
		if details, _ := res["details"].(string); !strings.Contains(details, "merge conflict from forge error") {
			t.Fatalf("expected conflict details preserved, got %#v", res)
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

func TestStagingActionParamsEnvelopeAndPrecedence(t *testing.T) {
	const (
		baseOID   = "1111111111111111111111111111111111111111"
		commitOne = "2222222222222222222222222222222222222222"
		syncSHA   = "3333333333333333333333333333333333333333"
	)

	t.Run("staging_start_reads_params_over_empty_event", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, params map[string]any) (any, *sdk.Error) {
			if method != "host.forge_ensure_remote_branch" {
				return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
			}
			if params["repo"] != "owner/repo" || params["branch"] != "epic/foo" {
				t.Errorf("unexpected ensure_remote_branch params: %#v", params)
			}
			return map[string]any{
				"branch":  "epic/foo",
				"sha":     baseOID,
				"created": true,
			}, nil
		})

		res := sess.callOK("action.run", map[string]any{
			"action": "staging_start",
			"params": map[string]any{
				"repo":   "owner/repo",
				"branch": "epic/foo",
			},
			"event": map[string]any{
				"repo": "",
			},
		})
		if res["repo"] != "owner/repo" || res["staging_branch"] != "epic/foo" || res["remote_created"] != true {
			t.Fatalf("expected epic/foo registered for owner/repo, got %#v", res)
		}

		chk := sess.callOK("action.run", map[string]any{
			"action": "staging_check",
			"args": map[string]any{
				"repo":   "owner/repo",
				"branch": "epic/foo",
			},
		})
		if valid, _ := chk["valid"].(bool); !valid || chk["staging_branch"] != "epic/foo" {
			t.Fatalf("expected epic/foo persisted for owner/repo, got %#v", chk)
		}
	})

	t.Run("staging_start_falls_back_to_event_repo_and_default_branch", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, params map[string]any) (any, *sdk.Error) {
			if method != "host.forge_ensure_remote_branch" {
				return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
			}
			if params["repo"] != "owner/repo" || params["branch"] != "epic/bar" || params["from_ref"] != "main" {
				t.Errorf("unexpected ensure_remote_branch params: %#v", params)
			}
			return map[string]any{
				"branch":  "epic/bar",
				"sha":     baseOID,
				"created": true,
			}, nil
		})

		res := sess.callOK("action.run", map[string]any{
			"action": "staging_start",
			"params": map[string]any{
				"branch": "epic/bar",
			},
			"event": map[string]any{
				"repo":           "owner/repo",
				"default_branch": "main",
			},
		})
		if res["repo"] != "owner/repo" || res["staging_branch"] != "epic/bar" || res["default_branch"] != "main" {
			t.Fatalf("expected epic/bar registered for owner/repo on main, got %#v", res)
		}

		chk := sess.callOK("action.run", map[string]any{
			"action": "staging_check",
			"args": map[string]any{
				"repo":   "owner/repo",
				"branch": "epic/bar",
			},
		})
		if valid, _ := chk["valid"].(bool); !valid || chk["staging_branch"] != "epic/bar" {
			t.Fatalf("expected epic/bar persisted for owner/repo, got %#v", chk)
		}
	})

	t.Run("lifecycle_actions_read_params_with_event_fallback_and_keep_args_compat", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, func(method string, params map[string]any) (any, *sdk.Error) {
			switch method {
			case "host.forge_compare_refs":
				if params["repo"] != "owner/repo" || params["base_ref"] != "main" || params["head_ref"] != "epic/ops" {
					t.Errorf("unexpected compare_refs params: %#v", params)
				}
				return map[string]any{
					"status":          "ahead",
					"ahead_by":        1,
					"behind_by":       0,
					"total_commits":   1,
					"base_commit_sha": baseOID,
					"merge_base_sha":  baseOID,
					"truncated":       false,
					"commits": []any{
						map[string]any{"sha": commitOne, "parents": []string{baseOID}},
					},
				}, nil
			case "host.forge_merge_branch":
				if params["repo"] != "owner/repo" || params["base"] != "epic/ops" || params["head"] != "main" {
					t.Errorf("unexpected merge_branch params: %#v", params)
				}
				return map[string]any{
					"status":           "synced",
					"merge_commit_sha": syncSHA,
					"conflict":         false,
				}, nil
			case "host.forge_create_pr":
				if params["repo"] != "owner/repo" || params["head"] != "epic/ops" || params["base"] != "main" || params["draft"] != true {
					t.Errorf("unexpected create_pr params: %#v", params)
				}
				return map[string]any{
					"number": 77,
					"url":    "https://forge.example/owner/repo/pull/77",
				}, nil
			case "host.forge_delete_branch":
				if params["repo"] != "owner/repo" || params["branch"] != "epic/ops" {
					t.Errorf("unexpected delete_branch params: %#v", params)
				}
				return map[string]any{
					"deleted":        true,
					"already_absent": false,
				}, nil
			default:
				return nil, sdk.NewError("METHOD_NOT_FOUND", "unexpected "+method, nil)
			}
		})

		// Register epic/ops under owner/repo via staging_init.
		sess.callOK("action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "owner/repo",
				"branch":         "epic/ops",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})
		sess.callOK("action.run", map[string]any{
			"action": "staging_record_merge",
			"event": map[string]any{
				"stage":            "merge",
				"when":             "after",
				"repo":             "owner/repo",
				"base_branch":      "epic/ops",
				"merge_commit_sha": commitOne,
			},
		})

		// staging_status via params + event fallback.
		statusParams := sess.callOK("action.run", map[string]any{
			"action": "staging_status",
			"params": map[string]any{
				"branch":          "epic/ops",
				"include_compare": true,
			},
			"event": map[string]any{
				"repo":           "owner/repo",
				"default_branch": "main",
			},
		})
		if statusParams["registered"] != true || statusParams["repo"] != "owner/repo" || statusParams["staging_branch"] != "epic/ops" {
			t.Fatalf("staging_status via params failed: %#v", statusParams)
		}

		// staging_status via legacy args.
		statusArgs := sess.callOK("action.run", map[string]any{
			"action": "staging_status",
			"args": map[string]any{
				"repo":   "owner/repo",
				"branch": "epic/ops",
			},
		})
		if statusArgs["registered"] != true || statusArgs["repo"] != "owner/repo" || statusArgs["staging_branch"] != "epic/ops" {
			t.Fatalf("staging_status via args failed: %#v", statusArgs)
		}

		// staging_sync via params + event fallback.
		syncParams := sess.callOK("action.run", map[string]any{
			"action": "staging_sync",
			"params": map[string]any{
				"branch":         "epic/ops",
				"commit_message": "sync main via params",
			},
			"event": map[string]any{
				"repo":           "owner/repo",
				"default_branch": "main",
			},
		})
		if syncParams["ok"] != true || syncParams["status"] != "synced" || syncParams["repo"] != "owner/repo" || syncParams["merge_commit_sha"] != syncSHA {
			t.Fatalf("staging_sync via params failed: %#v", syncParams)
		}

		// staging_sync via legacy args.
		syncArgs := sess.callOK("action.run", map[string]any{
			"action": "staging_sync",
			"args": map[string]any{
				"repo":           "owner/repo",
				"branch":         "epic/ops",
				"commit_message": "sync main via args",
			},
		})
		if syncArgs["ok"] != true || syncArgs["status"] != "synced" || syncArgs["repo"] != "owner/repo" {
			t.Fatalf("staging_sync via args failed: %#v", syncArgs)
		}

		// staging_promote via params + event fallback.
		promoteParams := sess.callOK("action.run", map[string]any{
			"action": "staging_promote",
			"params": map[string]any{
				"branch": "epic/ops",
				"title":  "Rollup via params",
				"draft":  true,
			},
			"event": map[string]any{
				"repo":           "owner/repo",
				"default_branch": "main",
			},
		})
		if promoteParams["ok"] != true || int(promoteParams["pr_number"].(float64)) != 77 || promoteParams["repo"] != "owner/repo" {
			t.Fatalf("staging_promote via params failed: %#v", promoteParams)
		}

		// staging_promote via legacy args.
		promoteArgs := sess.callOK("action.run", map[string]any{
			"action": "staging_promote",
			"args": map[string]any{
				"repo":   "owner/repo",
				"branch": "epic/ops",
				"title":  "Rollup via args",
				"draft":  true,
			},
		})
		if promoteArgs["ok"] != true || int(promoteArgs["pr_number"].(float64)) != 77 || promoteArgs["repo"] != "owner/repo" {
			t.Fatalf("staging_promote via args failed: %#v", promoteArgs)
		}

		// staging_close via legacy args (local only so epic/ops remains for params test).
		closeArgs := sess.callOK("action.run", map[string]any{
			"action": "staging_close",
			"args": map[string]any{
				"repo":          "owner/repo",
				"branch":        "epic/ops",
				"delete_remote": false,
			},
		})
		if closeArgs["closed"] != true || closeArgs["remote_deleted"] != false || closeArgs["repo"] != "owner/repo" {
			t.Fatalf("staging_close via args failed: %#v", closeArgs)
		}

		// Re-register epic/ops and close via params + event fallback.
		sess.callOK("action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "owner/repo",
				"branch":         "epic/ops",
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})
		closeParams := sess.callOK("action.run", map[string]any{
			"action": "staging_close",
			"params": map[string]any{
				"branch":        "epic/ops",
				"delete_remote": true,
			},
			"event": map[string]any{
				"repo":           "owner/repo",
				"default_branch": "main",
			},
		})
		if closeParams["closed"] != true || closeParams["remote_deleted"] != true || closeParams["repo"] != "owner/repo" {
			t.Fatalf("staging_close via params failed: %#v", closeParams)
		}
	})

	t.Run("precedence_params_over_args_over_event", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "state")
		sess := startStagingHostSession(t, stateDir, nil)

		res := sess.callOK("action.run", map[string]any{
			"action": "staging_start",
			"params": map[string]any{
				"branch":        "epic/from-params",
				"create_remote": false,
			},
			"args": map[string]any{
				"repo":           "args/repo",
				"branch":         "epic/from-args",
				"default_branch": "release",
			},
			"event": map[string]any{
				"repo":           "event/repo",
				"branch":         "epic/from-event",
				"default_branch": "develop",
				"base_oid":       baseOID,
			},
		})
		if res["staging_branch"] != "epic/from-params" {
			t.Fatalf("expected params.branch to beat args.branch and event.branch, got %#v", res)
		}
		if res["repo"] != "args/repo" {
			t.Fatalf("expected args.repo to beat event.repo, got %#v", res)
		}
		if res["default_branch"] != "release" {
			t.Fatalf("expected args.default_branch to beat event.default_branch, got %#v", res)
		}
		if res["base_oid"] != baseOID {
			t.Fatalf("expected event.base_oid fallback when absent from params and args, got %#v", res)
		}
	})
}
