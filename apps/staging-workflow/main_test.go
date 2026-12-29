package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

type stagingClient struct {
	enc *json.Encoder
	dec *json.Decoder
}

func callStagingRaw(t *testing.T, app *stagingClient, method string, params map[string]any) map[string]any {
	t.Helper()
	if err := app.enc.Encode(map[string]any{
		"api_version": sdk.APIVersion,
		"id":          1,
		"method":      method,
		"params":      params,
	}); err != nil {
		t.Fatalf("encode request(%s): %v", method, err)
	}
	var resp map[string]any
	if err := app.dec.Decode(&resp); err != nil {
		t.Fatalf("decode response(%s): %v", method, err)
	}
	return resp
}

func callStagingOK(t *testing.T, app *stagingClient, method string, params map[string]any) map[string]any {
	t.Helper()
	resp := callStagingRaw(t, app, method, params)
	if ok, _ := resp["ok"].(bool); !ok {
		t.Fatalf("%s failed: %#v", method, resp)
	}
	res, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("%s result is not an object: %#v", method, resp["result"])
	}
	return res
}

func initStagingApp(t *testing.T, stateDir string) *stagingClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- sdk.Serve(context.Background(), newApp(), appMeta(), inR, outW)
		_ = outW.Close()
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		<-done
	})
	app := &stagingClient{enc: json.NewEncoder(inW), dec: json.NewDecoder(outR)}
	callStagingOK(t, app, "initialize", map[string]any{
		"app": "staging-workflow",
		"config": map[string]any{
			"repo":           "acme/demo",
			"default_branch": "main",
		},
		"env": map[string]any{
			"state_dir": stateDir,
		},
	})
	return app
}

func TestStagingInitCheckAndMergeRollupFlow(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	app := initStagingApp(t, stateDir)

	const (
		baseOID   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		commitOne = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		mergeMain = "cccccccccccccccccccccccccccccccccccccccc"
		mainTip   = "dddddddddddddddddddddddddddddddddddddddd"
		rogueOID  = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	)

	// staging_init rejects default_branch and empty branch.
	for _, badBranch := range []string{"", "main"} {
		resp := callStagingRaw(t, app, "action.run", map[string]any{
			"action": "staging_init",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         badBranch,
				"default_branch": "main",
				"base_oid":       baseOID,
			},
		})
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("staging_init(%q) should fail, got %#v", badBranch, resp)
		}
	}

	// staging_init registers staging/sprint-1.
	initRes := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_init",
		"args": map[string]any{
			"repo":           "acme/demo",
			"branch":         "staging/sprint-1",
			"default_branch": "main",
			"base_oid":       baseOID,
		},
	})
	if initRes["staging_branch"] != "staging/sprint-1" {
		t.Fatalf("expected staging_branch=staging/sprint-1, got %#v", initRes)
	}

	// staging_check succeeds for registered branch and rejects unregistered or default branch.
	chkOK := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_check",
		"args": map[string]any{
			"repo":           "acme/demo",
			"branch":         "staging/sprint-1",
			"default_branch": "main",
		},
	})
	if valid, _ := chkOK["valid"].(bool); !valid {
		t.Fatalf("staging_check for registered branch should be valid, got %#v", chkOK)
	}
	for _, badBranch := range []string{"staging/unregistered", "main"} {
		chkBad := callStagingOK(t, app, "action.run", map[string]any{
			"action": "staging_check",
			"args": map[string]any{
				"repo":           "acme/demo",
				"branch":         badBranch,
				"default_branch": "main",
			},
		})
		if valid, _ := chkBad["valid"].(bool); valid {
			t.Fatalf("staging_check(%q) should be invalid, got %#v", badBranch, chkBad)
		}
	}

	// staging_record_merge records verified commit merged into staging/sprint-1.
	recRes := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_record_merge",
		"event": map[string]any{
			"stage":            "merge",
			"when":             "after",
			"repo":             "acme/demo",
			"base_branch":      "staging/sprint-1",
			"merge_commit_sha": commitOne,
		},
	})
	if recRes["decision"] != "continue" {
		t.Fatalf("staging_record_merge expected continue, got %#v", recRes)
	}

	// staging_record_merge is a no-op when merging into main.
	noopRes := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_record_merge",
		"event": map[string]any{
			"stage":            "merge",
			"when":             "after",
			"repo":             "acme/demo",
			"base_branch":      "main",
			"merge_commit_sha": mainTip,
		},
	})
	if noopRes["decision"] != "continue" {
		t.Fatalf("staging_record_merge on main expected continue, got %#v", noopRes)
	}

	// staging_rollup_check accepts valid rollup PR containing only verified commits.
	rollupOK := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_rollup_check",
		"event": map[string]any{
			"stage":   "gate_evaluate",
			"when":    "before",
			"repo":    "acme/demo",
			"options": map[string]any{"require_owner_on_rollup": false},
			"pr": map[string]any{
				"repo":     "acme/demo",
				"head_ref": "staging/sprint-1",
				"base_ref": "main",
				"base_sha": baseOID,
				"commits": []any{
					map[string]any{"sha": commitOne, "parents": []any{baseOID}},
				},
			},
		},
	})
	if rollupOK["decision"] != "continue" || rollupOK["is_rollup"] != true {
		t.Fatalf("expected valid rollup continue, got %#v", rollupOK)
	}

	// staging_rollup_check also accepts a rollup PR with a merge commit from base_sha.
	rollupMergeOK := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_rollup_check",
		"event": map[string]any{
			"stage":   "gate_evaluate",
			"when":    "before",
			"repo":    "acme/demo",
			"options": map[string]any{"require_owner_on_rollup": false},
			"pr": map[string]any{
				"repo":     "acme/demo",
				"head_ref": "staging/sprint-1",
				"base_ref": "main",
				"base_sha": mainTip,
				"commits": []any{
					map[string]any{"sha": commitOne, "parents": []any{baseOID}},
					map[string]any{"sha": mergeMain, "parents": []any{commitOne, mainTip}},
				},
			},
		},
	})
	if rollupMergeOK["decision"] != "continue" || rollupMergeOK["is_rollup"] != true {
		t.Fatalf("expected valid rollup with base merge commit, got %#v", rollupMergeOK)
	}

	// staging_rollup_check tightens when an unverified commit is on staging.
	rollupBad := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_rollup_check",
		"event": map[string]any{
			"stage": "gate_evaluate",
			"when":  "before",
			"repo":  "acme/demo",
			"pr": map[string]any{
				"repo":     "acme/demo",
				"head_ref": "staging/sprint-1",
				"base_ref": "main",
				"base_sha": baseOID,
				"commits": []any{
					map[string]any{"sha": commitOne, "parents": []any{baseOID}},
					map[string]any{"sha": rogueOID, "parents": []any{commitOne}},
				},
			},
		},
	})
	if rollupBad["decision"] != "tighten" || rollupBad["is_rollup"] != false {
		t.Fatalf("expected tighten on unverified staging commit, got %#v", rollupBad)
	}

	// Non-staging PR passes through with is_rollup=false.
	normalPR := callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_rollup_check",
		"event": map[string]any{
			"stage": "gate_evaluate",
			"when":  "before",
			"repo":  "acme/demo",
			"pr": map[string]any{
				"repo":     "acme/demo",
				"head_ref": "feat/42-normal",
				"base_ref": "main",
				"base_sha": baseOID,
				"commits": []any{
					map[string]any{"sha": rogueOID, "parents": []any{baseOID}},
				},
			},
		},
	})
	if normalPR["decision"] != "continue" || normalPR["is_rollup"] != false {
		t.Fatalf("expected continue with is_rollup=false for normal PR, got %#v", normalPR)
	}
}

func TestStagingPushGuard(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	app := initStagingApp(t, stateDir)

	callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_init",
		"args": map[string]any{
			"repo":           "acme/demo",
			"branch":         "staging/sprint-1",
			"default_branch": "main",
			"base_oid":       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
	})

	denyCases := []struct {
		name   string
		tokens []string
		branch string
	}{
		{"explicit_branch", []string{"git", "push", "origin", "staging/sprint-1"}, "feat/1"},
		{"refs_heads", []string{"git", "push", "origin", "HEAD:refs/heads/staging/sprint-1"}, "feat/1"},
		{"force_refspec", []string{"git", "push", "origin", "+HEAD:staging/sprint-1"}, "feat/1"},
		{"push_all", []string{"git", "push", "--all"}, "feat/1"},
		{"push_mirror", []string{"git", "push", "--mirror"}, "feat/1"},
		{"implicit_on_staging", []string{"git", "push"}, "staging/sprint-1"},
	}
	for _, tc := range denyCases {
		t.Run(tc.name, func(t *testing.T) {
			res := callStagingOK(t, app, "guard.eval", map[string]any{
				"tool_name": "run_command",
				"tokens":    tc.tokens,
				"context":   map[string]any{"repo": "acme/demo", "branch": tc.branch},
			})
			dec, _ := res["decision"].(map[string]any)
			if dec == nil || dec["action"] != "deny" {
				t.Fatalf("case %s: expected deny, got %#v", tc.name, res)
			}
		})
	}

	// Implicit push with unknown branch asks owner.
	askRes := callStagingOK(t, app, "guard.eval", map[string]any{
		"tool_name": "run_command",
		"tokens":    []string{"git", "push"},
		"context":   map[string]any{"repo": "acme/demo", "branch": ""},
	})
	askDec, _ := askRes["decision"].(map[string]any)
	if askDec == nil || askDec["action"] != "ask" {
		t.Fatalf("implicit push with empty branch: expected ask, got %#v", askRes)
	}

	// Normal feature branch push and tags-only push are allowed (decision == nil).
	for _, toks := range [][]string{
		{"git", "push", "origin", "feat/42-normal"},
		{"git", "push", "--tags"},
	} {
		res := callStagingOK(t, app, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    toks,
			"context":   map[string]any{"repo": "acme/demo", "branch": "feat/42-normal"},
		})
		if res["decision"] != nil {
			t.Fatalf("push %v should be allowed (nil decision), got %#v", toks, res)
		}
	}

	// Verify unknown action returns structured error.
	badAct := callStagingRaw(t, app, "action.run", map[string]any{"action": "nope"})
	if ok, _ := badAct["ok"].(bool); ok {
		t.Fatalf("unknown action should fail, got %#v", badAct)
	}
	if errObj, _ := badAct["error"].(map[string]any); errObj == nil || !strings.Contains(errObj["code"].(string), "ACTION") {
		t.Fatalf("expected action error code, got %#v", badAct)
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunContract(t, newApp(), appMeta(), "app.json")
}

func TestStagingPushGuardSymbolicAndGlobRefspecs(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	app := initStagingApp(t, stateDir)
	callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_init",
		"args": map[string]any{
			"repo": "acme/demo", "branch": "staging/sprint-1", "default_branch": "main",
			"base_oid": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
	})
	for _, tc := range []struct {
		name   string
		tokens []string
		branch string
		want   string
	}{
		{"head_on_staging", []string{"git", "push", "origin", "HEAD"}, "staging/sprint-1", "deny"},
		{"at_on_staging", []string{"git", "push", "origin", "@"}, "staging/sprint-1", "deny"},
		{"head_colon_on_staging", []string{"git", "push", "origin", "HEAD:"}, "staging/sprint-1", "deny"},
		{"head_unknown_branch", []string{"git", "push", "origin", "HEAD"}, "", "ask"},
		{"glob_refspec", []string{"git", "push", "origin", "refs/heads/*:refs/heads/*"}, "feat/1", "deny"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := callStagingOK(t, app, "guard.eval", map[string]any{
				"tool_name": "run_command",
				"tokens":    tc.tokens,
				"context":   map[string]any{"repo": "acme/demo", "branch": tc.branch},
			})
			dec, _ := res["decision"].(map[string]any)
			if dec == nil || dec["action"] != tc.want {
				t.Fatalf("case %s: expected %s, got %#v", tc.name, tc.want, res)
			}
		})
	}
	okRes := callStagingOK(t, app, "guard.eval", map[string]any{
		"tool_name": "run_command",
		"tokens":    []string{"git", "push", "origin", "HEAD"},
		"context":   map[string]any{"repo": "acme/demo", "branch": "feat/42"},
	})
	if okRes["decision"] != nil {
		t.Fatalf("HEAD push on feature branch should be allowed, got %#v", okRes)
	}
}

func TestStagingPushGuardCommandSegmentsAndRepoFlag(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	app := initStagingApp(t, stateDir)
	callStagingOK(t, app, "action.run", map[string]any{
		"action": "staging_init",
		"args": map[string]any{
			"repo": "acme/demo", "branch": "staging/sprint-1", "default_branch": "main",
			"base_oid": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
	})

	cases := []struct {
		name     string
		tokens   []string
		segments [][]string
		branch   string
		want     string
	}{
		{
			name:     "multi_segment_explicit_staging",
			tokens:   []string{"cd", "repo"},
			segments: [][]string{{"cd", "repo"}, {"git", "push", "origin", "staging/sprint-1"}},
			branch:   "feat/1",
			want:     "deny",
		},
		{
			name:     "multi_segment_implicit_on_staging_context_branch",
			tokens:   []string{"cd", "repo"},
			segments: [][]string{{"cd", "repo"}, {"git", "push"}},
			branch:   "staging/sprint-1",
			want:     "deny",
		},
		{
			name:     "multi_segment_unknown_branch_asks",
			tokens:   []string{"cd", "repo"},
			segments: [][]string{{"cd", "repo"}, {"git", "push"}},
			branch:   "",
			want:     "ask",
		},
		{
			name:   "repo_flag_space_staging",
			tokens: []string{"git", "push", "--repo", "origin", "staging/sprint-1"},
			branch: "feat/1",
			want:   "deny",
		},
		{
			name:   "repo_flag_equals_staging",
			tokens: []string{"git", "push", "--repo=origin", "staging/sprint-1"},
			branch: "feat/1",
			want:   "deny",
		},
		{
			name:   "delete_with_repo_flag_staging",
			tokens: []string{"git", "push", "-d", "--repo", "origin", "staging/sprint-1"},
			branch: "feat/1",
			want:   "deny",
		},
		{
			name:   "repo_flag_implicit_unknown_branch_asks",
			tokens: []string{"git", "push", "--repo=origin"},
			branch: "",
			want:   "ask",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{
				"tool_name": "run_command",
				"tokens":    tc.tokens,
				"context":   map[string]any{"repo": "acme/demo", "branch": tc.branch},
			}
			if len(tc.segments) > 0 {
				params["command_segments"] = tc.segments
			}
			res := callStagingOK(t, app, "guard.eval", params)
			dec, _ := res["decision"].(map[string]any)
			if dec == nil || dec["action"] != tc.want {
				t.Fatalf("case %s: expected %s, got %#v", tc.name, tc.want, res)
			}
		})
	}

	allowRes := callStagingOK(t, app, "guard.eval", map[string]any{
		"tool_name":        "run_command",
		"tokens":           []string{"cd", "repo"},
		"command_segments": [][]string{{"cd", "repo"}, {"git", "push", "origin", "feat/42"}},
		"context":          map[string]any{"repo": "acme/demo", "branch": "feat/42"},
	})
	if allowRes["decision"] != nil {
		t.Fatalf("multi-segment feature branch push should be allowed, got %#v", allowRes)
	}
}

func TestStagingWorkflowVersion(t *testing.T) {
	const wantVersion = "1.5.1"

	t.Run("app_meta", func(t *testing.T) {
		if got := appMeta().Version; got != wantVersion {
			t.Fatalf("appMeta().Version = %q, want %q", got, wantVersion)
		}
	})

	t.Run("manifest", func(t *testing.T) {
		data, err := os.ReadFile("app.json")
		if err != nil {
			t.Fatalf("read app.json: %v", err)
		}
		var manifest struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(data, &manifest); err != nil {
			t.Fatalf("unmarshal app.json: %v", err)
		}
		if manifest.Version != wantVersion {
			t.Fatalf("app.json version = %q, want %q", manifest.Version, wantVersion)
		}
	})
}
