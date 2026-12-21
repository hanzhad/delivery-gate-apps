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

func detectHarnessAllGoSDKImports(t *testing.T, appDir string) (usesPublic bool, usesInternal bool) {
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

func TestSliceB6aHarnessesSDKMigration(t *testing.T) {
	repoRoot := repoRootDir(t)
	binRoot := t.TempDir()

	specs := []struct {
		name              string
		forbidSessionCaps bool
	}{
		{name: "antigravity", forbidSessionCaps: false},
		{name: "claude-code", forbidSessionCaps: true},
		{name: "cursor", forbidSessionCaps: true},
	}

	for _, tc := range specs {
		t.Run(tc.name, func(t *testing.T) {
			appDir := filepath.Join(repoRoot, "apps", tc.name)
			manifestPath := filepath.Join(appDir, "app.json")
			mf := loadAppManifest(t, manifestPath)

			usesPublic, usesInternal := detectHarnessAllGoSDKImports(t, appDir)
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
			wantProvides := []string{"harness"}
			if gotProvides := toStringSlice(res["provides"]); !slices.Equal(gotProvides, wantProvides) {
				t.Errorf("%s provides = %v, want %v", tc.name, gotProvides, wantProvides)
			}
			gotCaps := toStringSlice(res["capabilities"])
			if !slices.Contains(gotCaps, sdk.CapGlobalRulesSync) {
				t.Errorf("%s capabilities = %v, want %q", tc.name, gotCaps, sdk.CapGlobalRulesSync)
			}
			if tc.forbidSessionCaps {
				wantCaps := []string{sdk.CapGlobalRulesSync}
				if !slices.Equal(gotCaps, wantCaps) {
					t.Errorf("%s capabilities = %v, want %v", tc.name, gotCaps, wantCaps)
				}
			}

			statusResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          2,
				"method":      "harness.status",
				"params":      map[string]any{},
			})
			if errObj, _ := statusResp["error"].(map[string]any); errObj["code"] == sdk.ErrCodeMethodNotFound {
				t.Errorf("%s harness.status returned %s; expected sdk.Harness handler", tc.name, sdk.ErrCodeMethodNotFound)
			}

			checkResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          3,
				"method":      "harness.check",
				"params":      map[string]any{},
			})
			if errObj, _ := checkResp["error"].(map[string]any); checkResp["ok"] != false || errObj["code"] != sdk.ErrCodeMethodNotFound {
				t.Errorf("%s legacy harness.check response = %v, want %s", tc.name, checkResp, sdk.ErrCodeMethodNotFound)
			}

			nextID := 4
			for _, capCheck := range []struct {
				method string
				cap    string
			}{
				{method: "harness.session_transcript", cap: sdk.CapSessionTranscript},
				{method: "harness.session_spawn", cap: sdk.CapSessionSpawn},
			} {
				if tc.forbidSessionCaps || !slices.Contains(mf.Capabilities, capCheck.cap) {
					resp := callJSONRPC(t, enc, dec, map[string]any{
						"api_version": sdk.APIVersion,
						"id":          nextID,
						"method":      capCheck.method,
						"params":      map[string]any{},
					})
					nextID++
					errObj, _ := resp["error"].(map[string]any)
					if resp["ok"] != false || errObj["code"] != sdk.ErrCodeUnsupportedCapability {
						t.Errorf("%s %s response = %v, want %s", tc.name, capCheck.method, resp, sdk.ErrCodeUnsupportedCapability)
					}
					details, _ := errObj["details"].(map[string]any)
					if details["capability"] != capCheck.cap {
						t.Errorf("%s %s details = %v, want capability %q", tc.name, capCheck.method, details, capCheck.cap)
					}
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

func TestSliceB6aHarnessGate0Manifests(t *testing.T) {
	repoRoot := repoRootDir(t)

	t.Run("antigravity", func(t *testing.T) {
		p := filepath.Join(repoRoot, "apps", "antigravity", "app.json")
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		if provides := toStringSlice(doc["provides"]); !slices.Equal(provides, []string{"harness"}) {
			t.Errorf("antigravity provides = %v, want [harness]", provides)
		}

		guard, _ := doc["guard"].(map[string]any)
		pm, _ := guard["payload_mapping"].(map[string]any)
		if pm == nil {
			t.Fatalf("%s missing guard.payload_mapping", p)
		}

		cmdKeys := toStringSlice(pm["command_keys"])
		for _, want := range []string{"CommandLine", "commandLine"} {
			if !slices.Contains(cmdKeys, want) {
				t.Errorf("antigravity guard.payload_mapping.command_keys = %v, want to contain %q", cmdKeys, want)
			}
		}

		pathKeys := toStringSlice(pm["path_keys"])
		for _, want := range []string{"TargetFile", "AbsolutePath", "DirectoryPath", "SearchPath", "SearchDirectory"} {
			if !slices.Contains(pathKeys, want) {
				t.Errorf("antigravity guard.payload_mapping.path_keys = %v, want to contain %q", pathKeys, want)
			}
		}

		wrappers, _ := guard["mcp_wrappers"].([]any)
		foundWrapper := false
		for _, rawWrap := range wrappers {
			w, _ := rawWrap.(map[string]any)
			if w["tool"] == "call_mcp_tool" {
				nameKeys := toStringSlice(w["name_keys"])
				argsKeys := toStringSlice(w["args_keys"])
				if slices.Contains(nameKeys, "ToolName") && slices.Contains(argsKeys, "Arguments") {
					foundWrapper = true
					break
				}
			}
		}
		if !foundWrapper {
			t.Errorf("antigravity guard.mcp_wrappers = %v, want call_mcp_tool with ToolName and Arguments", wrappers)
		}
	})

	t.Run("claude-code", func(t *testing.T) {
		p := filepath.Join(repoRoot, "apps", "claude-code", "app.json")
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		if provides := toStringSlice(doc["provides"]); !slices.Equal(provides, []string{"harness"}) {
			t.Errorf("claude-code provides = %v, want [harness]", provides)
		}
		guard, _ := doc["guard"].(map[string]any)
		pm, _ := guard["payload_mapping"].(map[string]any)
		pathKeys := toStringSlice(pm["path_keys"])
		for _, want := range []string{"file_path", "notebook_path"} {
			if !slices.Contains(pathKeys, want) {
				t.Errorf("claude-code guard.payload_mapping.path_keys = %v, want to contain %q", pathKeys, want)
			}
		}
	})
}