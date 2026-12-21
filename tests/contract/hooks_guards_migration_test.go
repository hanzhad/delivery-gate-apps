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

func detectAllGoFileSDKImports(t *testing.T, appDir string) (usesPublic bool, usesInternal bool) {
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

func TestSliceB2HooksAndGuardsSDKMigration(t *testing.T) {
	repoRoot := repoRootDir(t)
	binRoot := t.TempDir()

	specs := []struct {
		name         string
		wantProvides []string
		wantGuard    bool
		wantActions  bool
	}{
		{name: "breaker-auto-park", wantProvides: []string{"hooks"}, wantActions: true},
		{name: "pr-auto-assign", wantProvides: []string{"hooks"}, wantActions: true},
		{name: "downstream-remind", wantProvides: []string{"hooks"}, wantActions: true},
		{name: "local-checkout-sync", wantProvides: []string{"hooks"}, wantActions: true},
		{name: "release-receipt-gate", wantProvides: []string{"hooks"}, wantActions: true},
		{name: "self-review", wantProvides: []string{"hooks"}, wantActions: true},
		{name: "starter", wantProvides: []string{"hooks"}, wantActions: true},
		{name: "staging-workflow", wantProvides: []string{"guard", "hooks"}, wantGuard: true},
	}

	for _, tc := range specs {
		t.Run(tc.name, func(t *testing.T) {
			appDir := filepath.Join(repoRoot, "apps", tc.name)
			manifestPath := filepath.Join(appDir, "app.json")

			usesPublic, usesInternal := detectAllGoFileSDKImports(t, appDir)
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
			gotProvides := toStringSlice(res["provides"])
			if !slices.Equal(gotProvides, tc.wantProvides) {
				t.Errorf("%s provides = %v, want %v", tc.name, gotProvides, tc.wantProvides)
			}
			if tc.wantActions {
				actions, _ := res["actions"].(map[string]any)
				if len(actions) == 0 {
					t.Errorf("%s initialize missing non-empty actions metadata", tc.name)
				}
			}

			descResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          2,
				"method":      "action.describe",
				"params":      map[string]any{},
			})
			if descResp["ok"] != true {
				t.Errorf("%s action.describe failed: %v", tc.name, descResp)
			}

			runResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          3,
				"method":      "action.run",
				"params":      map[string]any{"action": "unknown_contract_probe"},
			})
			if errObj, _ := runResp["error"].(map[string]any); errObj["code"] == sdk.ErrCodeMethodNotFound {
				t.Errorf("%s action.run returned %s; expected sdk.Hooks handler", tc.name, sdk.ErrCodeMethodNotFound)
			}

			nextID := 4
			if tc.wantGuard {
				guardResp := callJSONRPC(t, enc, dec, map[string]any{
					"api_version": sdk.APIVersion,
					"id":          nextID,
					"method":      "guard.eval",
					"params":      map[string]any{"tool": "read_file", "args": map[string]any{}},
				})
				nextID++
				if errObj, _ := guardResp["error"].(map[string]any); errObj["code"] == sdk.ErrCodeMethodNotFound {
					t.Errorf("%s guard.eval returned %s; expected sdk.Guard handler", tc.name, sdk.ErrCodeMethodNotFound)
				}
			}

			shutResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          nextID,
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