package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	if err := sdk.Serve(context.Background(), app, app.Meta, bytes.NewReader(append(req, '\n')), &out, app.serveOptions()...); err != nil {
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
				"protect_workflows": false,
				"gh_guard":          map[string]any{"pr_create": "deny"},
			},
		},
	})
	if initResp["ok"] != true {
		t.Fatalf("initialize failed: %#v", initResp)
	}
	if len(app.Meta.ProtectedPathGlobs) != 0 {
		t.Fatalf("expected empty protected globs when protect_workflows=false, got %v", app.Meta.ProtectedPathGlobs)
	}

	gResp := callAppRPC(t, app, 2, "guard.eval", map[string]any{
		"tool_name": "run_command",
		"tokens":    []any{"gh", "pr", "create", "--title", "x"},
	})
	res, _ := gResp["result"].(map[string]any)
	dec, _ := res["decision"].(map[string]any)
	if dec == nil || dec["action"] != "deny" {
		t.Fatalf("expected deny from custom gh_guard, got %#v", gResp)
	}
}

func TestGitHubApp_WiredForgeHandlers(t *testing.T) {
	runner := func(cmd []string, _ *string) (ExecResult, error) {
		joined := strings.Join(cmd, " ")
		switch {
		case strings.Contains(joined, "pulls?state=open"):
			return ExecResult{Stdout: `[{"number":7,"state":"open","head":{"ref":"feat/a","sha":"aaa"},"base":{"ref":"main","sha":"bbb"}}]`}, nil
		case strings.Contains(joined, "/compare/"):
			return ExecResult{Stdout: `{"files":[{"filename":"a.go","additions":1,"deletions":0,"patch":"@@ -0,0 +1 @@\n+hi"}]}`}, nil
		}
		return ExecResult{ExitCode: 1, Stderr: "unexpected cmd: " + joined}, nil
	}
	app := newGitHubApp(runner)
	_ = callAppRPC(t, app, 1, "initialize", map[string]any{"app": "github", "config": map[string]any{"repo": "acme/demo"}})

	r1 := callAppRPC(t, app, 2, "forge.find_open_prs_by_head", map[string]any{"head_ref": "feat/a"})
	if r1["ok"] != true {
		t.Fatalf("find_open_prs_by_head failed: %#v", r1)
	}
	r2 := callAppRPC(t, app, 3, "forge.compare_commits", map[string]any{"base_oid": "aaa", "head_oid": "bbb"})
	if r2["ok"] != true {
		t.Fatalf("compare_commits failed: %#v", r2)
	}
}

func TestGitHubApp_ProtectWorkflowsDefaultAndExplicit(t *testing.T) {
	noop := func([]string, *string) (ExecResult, error) {
		return ExecResult{}, nil
	}

	appDefault := newGitHubApp(noop)
	initDefault := callAppRPC(t, appDefault, 1, "initialize", map[string]any{
		"app":    "github",
		"config": map[string]any{"repo": "acme/demo"},
	})
	if initDefault["ok"] != true {
		t.Fatalf("initialize default failed: %#v", initDefault)
	}
	if len(appDefault.Meta.ProtectedPathGlobs) != 0 {
		t.Fatalf("expected empty ProtectedPathGlobs when protect_workflows is omitted, got %v", appDefault.Meta.ProtectedPathGlobs)
	}

	appEnabled := newGitHubApp(noop)
	initEnabled := callAppRPC(t, appEnabled, 1, "initialize", map[string]any{
		"app": "github",
		"config": map[string]any{
			"repo":    "acme/demo",
			"options": map[string]any{"protect_workflows": true},
		},
	})
	if initEnabled["ok"] != true {
		t.Fatalf("initialize protect_workflows=true failed: %#v", initEnabled)
	}
	wantGlobs := []string{".github/workflows/**"}
	if !reflect.DeepEqual(appEnabled.Meta.ProtectedPathGlobs, wantGlobs) {
		t.Fatalf("expected ProtectedPathGlobs=%v when protect_workflows=true, got %v", wantGlobs, appEnabled.Meta.ProtectedPathGlobs)
	}
}

func TestSDKAppContract(t *testing.T) {
	app := newGitHubApp(nil)
	sdktest.RunContract(t, app, app.Meta, "app.json", app.serveOptions()...)
}
