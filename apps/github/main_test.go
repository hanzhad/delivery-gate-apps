package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

func callAppRPC(t *testing.T, app *githubApp, id int, method string, params map[string]any) map[string]any {
	t.Helper()
	req, _ := json.Marshal(map[string]any{"api_version": 1, "id": id, "method": method, "params": params})
	var out bytes.Buffer
	if err := sdk.Serve(context.Background(), app, app.Meta, bytes.NewReader(append(req, '\n')), &out); err != nil {
		t.Fatalf("Serve(%s) err: %v", method, err)
	}
	raw := bytes.TrimSpace(out.Bytes())
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal(%s) err: %v (%s)", method, err, string(raw))
	}
	return resp
}

func TestGitHubApp_InitializeAndGuardEval(t *testing.T) {
	app := newGitHubApp(func([]string, *string) (ExecResult, error) {
		return ExecResult{}, nil
	})
	initResp := callAppRPC(t, app, 1, "initialize", map[string]any{
		"app": "github",
		"config": map[string]any{
			"repo": "acme/demo",
			"options": map[string]any{
				"cli_guard": map[string]any{"pr_create": "deny"},
			},
		},
	})
	if initResp["ok"] != true {
		t.Fatalf("initialize failed: %#v", initResp)
	}
	if app.Meta.Version != "2.0.0" {
		t.Fatalf("app.Meta.Version = %q, want %q", app.Meta.Version, "2.0.0")
	}
	if len(app.Meta.ProtectedPathGlobs) != 0 {
		t.Fatalf("expected empty ProtectedPathGlobs in github v2.0.0, got %v", app.Meta.ProtectedPathGlobs)
	}

	gResp := callAppRPC(t, app, 2, "guard.eval", map[string]any{
		"tool_name": "run_command",
		"tokens":    []any{"gh", "pr", "create", "--title", "x"},
	})
	res, _ := gResp["result"].(map[string]any)
	dec, _ := res["decision"].(map[string]any)
	if dec == nil || dec["action"] != "deny" {
		t.Fatalf("expected deny from custom cli_guard, got %#v", gResp)
	}
}

func TestGitHubApp_WiredForgeHandlersAndRemovedRPCs(t *testing.T) {
	runner := func(cmd []string, _ *string) (ExecResult, error) {
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "/compare/") {
			return ExecResult{Stdout: `{"files":[{"filename":"a.go","additions":1,"deletions":0,"patch":"@@ -0,0 +1 @@\n+hi"}]}`}, nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected cmd: " + joined}, nil
	}
	app := newGitHubApp(runner)
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	rCompare := callAppRPC(t, app, 2, "forge.compare_commits", map[string]any{"base_oid": "aaa", "head_oid": "bbb"})
	if rCompare["ok"] != true {
		t.Fatalf("compare_commits failed: %#v", rCompare)
	}

	removedMethods := []struct {
		method string
		params map[string]any
	}{
		{"forge.find_open_prs_by_head", map[string]any{"head_ref": "feat/a"}},
		{"forge.ensure_remote_branch", map[string]any{"branch": "staging/x", "from_ref": "main"}},
		{"forge.current_actor", map[string]any{}},
		{"forge.approve_pr", map[string]any{"pr_number": 7, "head_sha": "0123456789abcdef0123456789abcdef01234567"}},
	}
	for i, tc := range removedMethods {
		resp := callAppRPC(t, app, i+10, tc.method, tc.params)
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("expected %s to be removed (METHOD_NOT_FOUND), got %#v", tc.method, resp)
		}
		errObj, _ := resp["error"].(map[string]any)
		if errObj == nil || errObj["code"] != "METHOD_NOT_FOUND" {
			t.Fatalf("expected METHOD_NOT_FOUND for %s, got %#v", tc.method, resp)
		}
	}
}

func TestGitHubApp_ManifestAndMetaV2Contract(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("parse app.json: %v", err)
	}

	if mf["version"] != "2.0.0" {
		t.Errorf("app.json version = %#v, want %q", mf["version"], "2.0.0")
	}
	if mf["min_engine_version"] != "3.1.0" {
		t.Errorf("app.json min_engine_version = %#v, want %q", mf["min_engine_version"], "3.1.0")
	}
	if !reflect.DeepEqual(mf["scopes"], []any{"project"}) {
		t.Errorf("app.json scopes = %#v, want [project]", mf["scopes"])
	}
	if !reflect.DeepEqual(mf["provides"], []any{"forge", "guard"}) {
		t.Errorf("app.json provides = %#v, want [forge guard]", mf["provides"])
	}

	guardCfg, _ := mf["guard"].(map[string]any)
	if !reflect.DeepEqual(guardCfg["trigger_commands"], []any{"gh"}) {
		t.Errorf("app.json guard.trigger_commands = %#v, want [gh]", guardCfg["trigger_commands"])
	}
	if guardCfg["needs_tickets"] != false {
		t.Errorf("app.json guard.needs_tickets = %#v, want false", guardCfg["needs_tickets"])
	}

	agent, _ := mf["agent"].(map[string]any)
	optSchema, _ := agent["options_schema"].(map[string]any)
	props, _ := optSchema["properties"].(map[string]any)
	for _, removed := range []string{"protect_workflows", "protected_branch_globs", "gh_guard"} {
		if _, exists := props[removed]; exists {
			t.Errorf("options_schema.properties must not declare legacy key %q", removed)
		}
	}
	if _, ok := props["cli_guard"].(map[string]any); !ok {
		t.Errorf("options_schema.properties must declare nested cli_guard object")
	}

	ow, _ := mf["option_weakening"].(map[string]any)
	for _, removed := range []string{"protect_workflows", "protected_branch_globs", "gh_guard"} {
		if _, exists := ow[removed]; exists {
			t.Errorf("option_weakening must not declare legacy key %q", removed)
		}
	}
	cliOW, _ := ow["cli_guard"].(map[string]any)
	if cliOW == nil || cliOW["mode"] != "object" {
		t.Errorf("option_weakening.cli_guard = %#v, want mode=object", ow["cli_guard"])
	}

	app := newGitHubApp(func([]string, *string) (ExecResult, error) {
		return ExecResult{}, nil
	})
	if app.Meta.Version != "2.0.0" {
		t.Errorf("newGitHubApp().Meta.Version = %q, want %q", app.Meta.Version, "2.0.0")
	}
	if len(app.Meta.ProtectedPathGlobs) != 0 {
		t.Errorf("newGitHubApp().Meta.ProtectedPathGlobs = %v, want empty", app.Meta.ProtectedPathGlobs)
	}
	initResp := callAppRPC(t, app, 1, "initialize", map[string]any{
		"app":    "github",
		"config": map[string]any{"repo": "acme/demo"},
	})
	if initResp["ok"] != true {
		t.Fatalf("initialize failed: %#v", initResp)
	}
	if len(app.Meta.ProtectedPathGlobs) != 0 {
		t.Errorf("ProtectedPathGlobs after initialize = %v, want empty", app.Meta.ProtectedPathGlobs)
	}
}

func TestSDKAppContract(t *testing.T) {
	app := newGitHubApp(nil)
	sdktest.RunContract(t, app, app.Meta, "app.json")
}
