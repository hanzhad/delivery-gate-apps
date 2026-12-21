// Package contract verifies stdio protocol and capability contracts for catalog apps.
package contract

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

const (
	publicSDKImport   = "github.com/hanzhad/delivery-gate/sdk"
	internalSDKImport = "github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

type appManifest struct {
	Name         string   `json:"name"`
	APIVersion   int      `json:"api_version"`
	Provides     []string `json:"provides"`
	Capabilities []string `json:"capabilities"`
}

func repoRootDir(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
}

func loadAppManifest(t *testing.T, manifestPath string) appManifest {
	t.Helper()
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read manifest %s: %v", manifestPath, err)
	}
	var mf appManifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("parse manifest %s: %v", manifestPath, err)
	}
	if mf.APIVersion != sdk.APIVersion {
		t.Fatalf("manifest %s api_version = %d, want %d", manifestPath, mf.APIVersion, sdk.APIVersion)
	}
	if strings.TrimSpace(mf.Name) == "" {
		t.Fatalf("manifest %s has empty name", manifestPath)
	}
	if len(mf.Provides) == 0 {
		t.Fatalf("manifest %s has empty provides", manifestPath)
	}
	return mf
}

func sortedCopy(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func toStringSlice(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func binaryPathInDir(dir, name string) string {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(dir, name)
}

func buildAppBinary(t *testing.T, repoRoot, appName, outDir string) string {
	t.Helper()
	binPath := binaryPathInDir(outDir, appName)
	cmd := exec.Command("go", "build", "-o", binPath, "./apps/"+appName)
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./apps/%s failed: %v\n%s", appName, err, string(out))
	}
	return binPath
}

func detectAppSDKImports(t *testing.T, appDir string) (usesPublic bool, usesInternal bool) {
	t.Helper()
	entries, err := os.ReadDir(appDir)
	if err != nil {
		t.Fatalf("read app directory %s: %v", appDir, err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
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

func callJSONRPC(t *testing.T, enc *json.Encoder, dec *json.Decoder, req map[string]any) map[string]any {
	t.Helper()
	if err := enc.Encode(req); err != nil {
		t.Fatalf("encode request %v: %v", req["method"], err)
	}
	var resp map[string]any
	if err := dec.Decode(&resp); err != nil {
		t.Fatalf("decode response for %v: %v", req["method"], err)
	}
	return resp
}

func runLegacyBinaryContract(t *testing.T, binPath, manifestPath string) {
	t.Helper()
	mf := loadAppManifest(t, manifestPath)
	cmd := exec.Command(binPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("open stdin pipe for %s: %v", binPath, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("open stdout pipe for %s: %v", binPath, err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", binPath, err)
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
		t.Fatalf("initialize failed for %s: %v", mf.Name, initResp)
	}
	res, _ := initResp["result"].(map[string]any)
	if res["name"] != mf.Name {
		t.Errorf("initialize name = %v, want %s", res["name"], mf.Name)
	}
	gotProvides := sortedCopy(toStringSlice(res["provides"]))
	wantProvides := sortedCopy(mf.Provides)
	if !slices.Equal(gotProvides, wantProvides) {
		t.Errorf("initialize provides = %v, want %v", gotProvides, wantProvides)
	}
	gotCaps := sortedCopy(toStringSlice(res["capabilities"]))
	wantCaps := sortedCopy(mf.Capabilities)
	if !slices.Equal(gotCaps, wantCaps) {
		t.Errorf("initialize capabilities = %v, want %v", gotCaps, wantCaps)
	}

	unknownResp := callJSONRPC(t, enc, dec, map[string]any{
		"api_version": sdk.APIVersion,
		"id":          2,
		"method":      "contract.unknown",
		"params":      map[string]any{},
	})
	errObj, _ := unknownResp["error"].(map[string]any)
	if unknownResp["ok"] != false || errObj["code"] != sdk.ErrCodeMethodNotFound {
		t.Errorf("unknown method response = %v, want %s", unknownResp, sdk.ErrCodeMethodNotFound)
	}

	shutResp := callJSONRPC(t, enc, dec, map[string]any{
		"api_version": sdk.APIVersion,
		"id":          3,
		"method":      "shutdown",
		"params":      map[string]any{},
	})
	if shutResp["ok"] != true {
		t.Errorf("shutdown failed for %s: %v", mf.Name, shutResp)
	}

	_ = stdin.Close()
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("binary %s exit error: %v", binPath, err)
	}
}

func TestSDKBinaryContractHarness(t *testing.T) {
	repoRoot := repoRootDir(t)
	tmpDir := t.TempDir()

	manifest := map[string]any{
		"schema":       1,
		"name":         "synthetic-sdk-harness",
		"version":      "1.0.0",
		"api_version":  sdk.APIVersion,
		"provides":     []string{"harness"},
		"capabilities": []string{sdk.CapGlobalRulesSync},
	}
	mfBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal synthetic manifest: %v", err)
	}
	manifestPath := filepath.Join(tmpDir, "app.json")
	if err := os.WriteFile(manifestPath, mfBytes, 0o600); err != nil {
		t.Fatalf("write synthetic manifest: %v", err)
	}

	mainSrc := `package main

import (
	"context"
	"os"

	"github.com/hanzhad/delivery-gate/sdk"
)

type syntheticHarness struct{}

func (s *syntheticHarness) Install(context.Context, map[string]any) (any, error) {
	return map[string]any{"ok": true}, nil
}

func (s *syntheticHarness) Uninstall(context.Context, map[string]any) (any, error) {
	return map[string]any{"ok": true}, nil
}

func (s *syntheticHarness) Status(context.Context, map[string]any) (any, error) {
	return map[string]any{"ok": true}, nil
}

func (s *syntheticHarness) SyncRules(context.Context, map[string]any) (any, error) {
	return map[string]any{"ok": true}, nil
}

func (s *syntheticHarness) SyncGlobalRules(context.Context, map[string]any) (any, error) {
	return map[string]any{"ok": true}, nil
}

func main() {
	meta := sdk.AppMeta{Name: "synthetic-sdk-harness", Version: "1.0.0"}
	os.Exit(sdk.RunCLI(&syntheticHarness{}, meta, os.Args[1:], os.Stdin, os.Stdout))
}
`
	srcDir := filepath.Join(tmpDir, "cmd")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("create synthetic cmd dir: %v", err)
	}
	srcPath := filepath.Join(srcDir, "main.go")
	if err := os.WriteFile(srcPath, []byte(mainSrc), 0o600); err != nil {
		t.Fatalf("write synthetic main.go: %v", err)
	}

	binPath := binaryPathInDir(tmpDir, "synthetic-sdk-harness")
	cmd := exec.Command("go", "build", "-o", binPath, srcPath)
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build synthetic sdk binary: %v\n%s", err, string(out))
	}

	sdktest.RunBinaryContract(t, binPath, manifestPath)
}

func TestCatalogAppsStdioContract(t *testing.T) {
	repoRoot := repoRootDir(t)
	manifests, err := filepath.Glob(filepath.Join(repoRoot, "apps", "*", "app.json"))
	if err != nil {
		t.Fatalf("glob app manifests: %v", err)
	}
	sort.Strings(manifests)

	_, internalSDKErr := os.Stat(filepath.Join(repoRoot, "internal", "sdk"))
	internalSDKExists := internalSDKErr == nil

	binRoot := t.TempDir()
	compiledApps := 0
	for _, manifestPath := range manifests {
		appDir := filepath.Dir(manifestPath)
		if _, err := os.Stat(filepath.Join(appDir, "main.go")); os.IsNotExist(err) {
			continue
		}
		compiledApps++
		appName := filepath.Base(appDir)

		t.Run(appName, func(t *testing.T) {
			mf := loadAppManifest(t, manifestPath)
			if mf.Name != appName {
				t.Fatalf("manifest name %q does not match directory %q", mf.Name, appName)
			}

			usesPublic, usesInternal := detectAppSDKImports(t, appDir)
			if !usesPublic && !usesInternal {
				t.Fatalf("app %s imports neither %s nor %s", appName, publicSDKImport, internalSDKImport)
			}
			if !internalSDKExists && !usesPublic {
				t.Fatalf("internal/sdk is retired; app %s must import %s", appName, publicSDKImport)
			}

			binPath := buildAppBinary(t, repoRoot, appName, binRoot)
			if usesPublic {
				sdktest.RunBinaryContract(t, binPath, manifestPath)
				return
			}
			runLegacyBinaryContract(t, binPath, manifestPath)
		})
	}

	if compiledApps < 24 {
		t.Fatalf("discovered %d compiled Go apps under apps/*, want at least 24", compiledApps)
	}
}

func TestHarnessSessionCapabilityBoundaries(t *testing.T) {
	repoRoot := repoRootDir(t)
	binRoot := t.TempDir()

	for _, harnessName := range []string{"claude-code", "cursor"} {
		t.Run(harnessName, func(t *testing.T) {
			appDir := filepath.Join(repoRoot, "apps", harnessName)
			manifestPath := filepath.Join(appDir, "app.json")
			mf := loadAppManifest(t, manifestPath)

			for _, forbidden := range []string{sdk.CapSessionTranscript, sdk.CapSessionSpawn} {
				if slices.Contains(mf.Capabilities, forbidden) {
					t.Errorf("%s manifest must not advertise capability %q", harnessName, forbidden)
				}
			}

			usesPublic, _ := detectAppSDKImports(t, appDir)
			binPath := buildAppBinary(t, repoRoot, harnessName, binRoot)

			var cmd *exec.Cmd
			if usesPublic {
				cmd = exec.Command(binPath, "--stdio")
			} else {
				cmd = exec.Command(binPath)
			}
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatalf("open stdin for %s: %v", harnessName, err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatalf("open stdout for %s: %v", harnessName, err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatalf("start %s: %v", harnessName, err)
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
				t.Fatalf("initialize failed for %s: %v", harnessName, initResp)
			}
			res, _ := initResp["result"].(map[string]any)
			caps := toStringSlice(res["capabilities"])
			for _, forbidden := range []string{sdk.CapSessionTranscript, sdk.CapSessionSpawn} {
				if slices.Contains(caps, forbidden) {
					t.Errorf("%s initialize must not advertise capability %q", harnessName, forbidden)
				}
			}

			wantCode := sdk.ErrCodeMethodNotFound
			if usesPublic {
				wantCode = sdk.ErrCodeUnsupportedCapability
			}
			for i, tc := range []struct {
				method string
				cap    string
			}{
				{method: "harness.session_transcript", cap: sdk.CapSessionTranscript},
				{method: "harness.session_spawn", cap: sdk.CapSessionSpawn},
			} {
				resp := callJSONRPC(t, enc, dec, map[string]any{
					"api_version": sdk.APIVersion,
					"id":          i + 2,
					"method":      tc.method,
					"params":      map[string]any{},
				})
				errObj, _ := resp["error"].(map[string]any)
				if okFlag, _ := resp["ok"].(bool); okFlag || errObj["code"] != wantCode {
					t.Errorf("%s %s response = %v, want error code %s", harnessName, tc.method, resp, wantCode)
				}
				if usesPublic {
					details, _ := errObj["details"].(map[string]any)
					if details["capability"] != tc.cap {
						t.Errorf("%s %s error details = %v, want capability %q", harnessName, tc.method, details, tc.cap)
					}
				}
			}

			shutResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          4,
				"method":      "shutdown",
				"params":      map[string]any{},
			})
			if shutResp["ok"] != true {
				t.Errorf("shutdown failed for %s: %v", harnessName, shutResp)
			}

			_ = stdin.Close()
			_, _ = io.Copy(io.Discard, stdout)
			if err := cmd.Wait(); err != nil {
				t.Fatalf("wait %s: %v", harnessName, err)
			}
		})
	}
}

func TestCIWorkflowTriggersV2AndWindowsContractSmoke(t *testing.T) {
	repoRoot := repoRootDir(t)
	ciPath := filepath.Join(repoRoot, ".github", "workflows", "ci.yml")
	raw, err := os.ReadFile(ciPath)
	if err != nil {
		t.Fatalf("read %s: %v", ciPath, err)
	}
	workflow := string(raw)

	jobsIdx := strings.Index(workflow, "\njobs:\n")
	if jobsIdx == -1 {
		t.Fatalf("ci.yml missing jobs section")
	}
	header := workflow[:jobsIdx]
	pushIdx := strings.Index(header, "push:")
	prIdx := strings.Index(header, "pull_request:")
	if pushIdx == -1 || prIdx == -1 {
		t.Fatalf("ci.yml missing push or pull_request trigger")
	}
	pushBlock := header[pushIdx:prIdx]
	prBlock := header[prIdx:]
	if !strings.Contains(pushBlock, "v2") {
		t.Errorf("ci.yml push trigger must include v2 branch; got:\n%s", pushBlock)
	}
	if !strings.Contains(prBlock, "v2") {
		t.Errorf("ci.yml pull_request trigger must include v2 branch; got:\n%s", prBlock)
	}

	winIdx := strings.Index(workflow, "windows-smoke:")
	if winIdx == -1 {
		t.Fatalf("ci.yml missing windows-smoke job")
	}
	winBlock := workflow[winIdx:]
	if !strings.Contains(winBlock, "./tests/contract/...") {
		t.Errorf("ci.yml windows-smoke job must run ./tests/contract/...; got:\n%s", winBlock)
	}
}
