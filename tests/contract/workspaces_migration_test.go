package contract

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

func detectWorkspaceAllGoSDKImports(t *testing.T, appDir string) (usesPublic bool, usesInternal bool) {
	t.Helper()
	entries, err := os.ReadDir(appDir)
	if err != nil {
		t.Fatalf("read app directory %s: %v", appDir, err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(appDir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports for %s: %v", filepath.Join(appDir, name), err)
		}
		for _, imp := range file.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if unquoted == publicSDKImport {
				usesPublic = true
			}
			if unquoted == internalSDKImport {
				usesInternal = true
			}
		}
	}
	return usesPublic, usesInternal
}

func TestSliceB5WorkspacesSDKMigration(t *testing.T) {
	repoRoot := repoRootDir(t)
	binRoot := t.TempDir()

	specs := []struct {
		name             string
		wantProjectClone bool
	}{
		{name: "agent-devcontainers-orchestrator", wantProjectClone: true},
		{name: "local-worktree", wantProjectClone: false},
	}

	for _, tc := range specs {
		t.Run(tc.name, func(t *testing.T) {
			appDir := filepath.Join(repoRoot, "apps", tc.name)
			manifestPath := filepath.Join(appDir, "app.json")

			usesPublic, usesInternal := detectWorkspaceAllGoSDKImports(t, appDir)
			if !usesPublic {
				t.Errorf("%s must import %s", tc.name, publicSDKImport)
			}
			if usesInternal {
				t.Errorf("%s must not import %s", tc.name, internalSDKImport)
			}

			binPath := buildAppBinary(t, repoRoot, tc.name, binRoot)
			sdktest.RunBinaryContract(t, binPath, manifestPath)

			cmd := exec.Command(binPath, "--stdio")
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatalf("open stdin for %s: %v", tc.name, err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatalf("open stdout for %s: %v", tc.name, err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatalf("start %s --stdio: %v", tc.name, err)
			}

			enc := json.NewEncoder(stdin)
			dec := json.NewDecoder(stdout)

			initResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          1,
				"method":      "initialize",
				"params":      map[string]any{},
			})
			if initResp["ok"] != true {
				t.Fatalf("initialize failed for %s: %v", tc.name, initResp)
			}
			res, _ := initResp["result"].(map[string]any)
			wantProvides := []string{"guard", "workspace"}
			if gotProvides := toStringSlice(res["provides"]); !slices.Equal(gotProvides, wantProvides) {
				t.Errorf("%s provides = %v, want %v", tc.name, gotProvides, wantProvides)
			}

			guardResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          2,
				"method":      "guard.eval",
				"params":      map[string]any{"tool": "read_file", "args": map[string]any{}},
			})
			if errObj, _ := guardResp["error"].(map[string]any); errObj["code"] == sdk.ErrCodeMethodNotFound {
				t.Errorf("%s guard.eval returned %s; expected sdk.Guard handler", tc.name, sdk.ErrCodeMethodNotFound)
			}

			stopResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          3,
				"method":      "guard.stop",
				"params":      map[string]any{"events": []any{}},
			})
			if errObj, _ := stopResp["error"].(map[string]any); errObj["code"] == sdk.ErrCodeMethodNotFound {
				t.Errorf("%s guard.stop returned %s; expected sdk.StopGuard handler", tc.name, sdk.ErrCodeMethodNotFound)
			}

			cloneResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          4,
				"method":      "workspace.project_clone",
				"params":      map[string]any{},
			})
			cloneErr, _ := cloneResp["error"].(map[string]any)
			if tc.wantProjectClone {
				if cloneErr["code"] == sdk.ErrCodeMethodNotFound {
					t.Errorf("%s workspace.project_clone returned %s; expected sdk.ProjectCloneWorkspace handler", tc.name, sdk.ErrCodeMethodNotFound)
				}
			} else {
				if okVal, _ := cloneResp["ok"].(bool); okVal || cloneErr["code"] != sdk.ErrCodeMethodNotFound {
					t.Errorf("%s workspace.project_clone response = %v, want %s", tc.name, cloneResp, sdk.ErrCodeMethodNotFound)
				}
			}

			shutResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          5,
				"method":      "shutdown",
				"params":      map[string]any{},
			})
			if shutResp["ok"] != true {
				t.Errorf("%s shutdown failed: %v", tc.name, shutResp)
			}

			_ = stdin.Close()
			_, _ = io.Copy(io.Discard, stdout)
			if err := cmd.Wait(); err != nil {
				t.Fatalf("wait %s: %v", tc.name, err)
			}
		})
	}
}

func TestSliceB5WorkspaceGate0ManifestKeys(t *testing.T) {
	repoRoot := repoRootDir(t)

	t.Run("agent-devcontainers-orchestrator", func(t *testing.T) {
		p := filepath.Join(repoRoot, "apps", "agent-devcontainers-orchestrator", "app.json")
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		guard, _ := doc["guard"].(map[string]any)
		pm, _ := guard["payload_mapping"].(map[string]any)
		if pm == nil {
			t.Fatalf("%s missing guard.payload_mapping", p)
		}

		if keys := toStringSlice(pm["workspace_id_keys"]); !slices.Contains(keys, "slot_id") {
			t.Errorf("guard.payload_mapping.workspace_id_keys = %v, want to contain %q", keys, "slot_id")
		}
		if keys := toStringSlice(pm["repo_keys"]); !slices.Contains(keys, "project") {
			t.Errorf("guard.payload_mapping.repo_keys = %v, want to contain %q", keys, "project")
		}
		if keys := toStringSlice(pm["local_path_or_slug_keys"]); !slices.Contains(keys, "project") {
			t.Errorf("guard.payload_mapping.local_path_or_slug_keys = %v, want to contain %q", keys, "project")
		}
	})

	t.Run("local-worktree", func(t *testing.T) {
		p := filepath.Join(repoRoot, "apps", "local-worktree", "app.json")
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		schema, _ := doc["options_schema"].(map[string]any)
		if schema == nil {
			t.Fatalf("%s missing options_schema", p)
		}
		props, _ := schema["properties"].(map[string]any)
		wr, _ := props["writable_roots"].(map[string]any)
		if wr == nil {
			t.Fatalf("%s options_schema.properties missing writable_roots", p)
		}
		if wr["type"] != "array" {
			t.Errorf("writable_roots.type = %v, want %q", wr["type"], "array")
		}
		items, _ := wr["items"].(map[string]any)
		if items["type"] != "string" {
			t.Errorf("writable_roots.items.type = %v, want %q", items["type"], "string")
		}
	})
}