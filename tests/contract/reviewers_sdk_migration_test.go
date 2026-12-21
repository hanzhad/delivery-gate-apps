package contract

import (
	"encoding/json"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

type reviewerSDKSpec struct {
	name         string
	provides     []string
	capabilities []string
	hasHooks     bool
	hasGuard     bool
	hasDiffCheck bool
}

var sliceB3ReviewerSpecs = []reviewerSDKSpec{
	{
		name:         "auto-review",
		provides:     []string{"reviewer"},
		capabilities: []string{},
	},
	{
		name:         "check-run",
		provides:     []string{"reviewer"},
		capabilities: []string{},
	},
	{
		name:         "human-approval",
		provides:     []string{"reviewer"},
		capabilities: []string{},
	},
	{
		name:         "diff-budget",
		provides:     []string{"hooks", "reviewer"},
		capabilities: []string{sdk.CapDiffCheck},
		hasHooks:     true,
		hasDiffCheck: true,
	},
	{
		name:         "executors",
		provides:     []string{"hooks", "reviewer"},
		capabilities: []string{},
		hasHooks:     true,
	},
	{
		name:         "pr-policy",
		provides:     []string{"hooks", "reviewer"},
		capabilities: []string{},
		hasHooks:     true,
	},
	{
		name:         "task-spec",
		provides:     []string{"guard", "reviewer"},
		capabilities: []string{},
		hasGuard:     true,
	},
	{
		name:         "test-writer",
		provides:     []string{"guard", "hooks", "reviewer"},
		capabilities: []string{},
		hasHooks:     true,
		hasGuard:     true,
	},
}

// TestSliceB3ReviewersSDKMigration verifies that all 8 Slice B3 reviewer apps
// import github.com/hanzhad/delivery-gate/sdk, satisfy their required SDK
// interfaces and capabilities, and pass sdktest.RunBinaryContract.
func TestSliceB3ReviewersSDKMigration(t *testing.T) {
	repoRoot := repoRootDir(t)
	binRoot := t.TempDir()

	for _, spec := range sliceB3ReviewerSpecs {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			appDir := filepath.Join(repoRoot, "apps", spec.name)
			manifestPath := filepath.Join(appDir, "app.json")

			usesPublic, usesInternal := detectAppSDKImports(t, appDir)
			if !usesPublic {
				t.Errorf("%s must import %s", spec.name, publicSDKImport)
			}
			if usesInternal {
				t.Errorf("%s must not import %s", spec.name, internalSDKImport)
			}

			mf := loadAppManifest(t, manifestPath)
			if got := sortedCopy(mf.Provides); !slices.Equal(got, spec.provides) {
				t.Errorf("%s manifest provides = %v, want %v", spec.name, got, spec.provides)
			}
			if got := sortedCopy(mf.Capabilities); !slices.Equal(got, spec.capabilities) {
				t.Errorf("%s manifest capabilities = %v, want %v", spec.name, got, spec.capabilities)
			}

			binPath := buildAppBinary(t, repoRoot, spec.name, binRoot)
			sdktest.RunBinaryContract(t, binPath, manifestPath)

			verifyReviewerStdioInterfaces(t, binPath, spec)
		})
	}
}

func verifyReviewerStdioInterfaces(t *testing.T, binPath string, spec reviewerSDKSpec) {
	t.Helper()

	cmd := exec.Command(binPath, "--stdio")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("open stdin for %s: %v", spec.name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("open stdout for %s: %v", spec.name, err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s --stdio: %v", spec.name, err)
	}

	enc := json.NewEncoder(stdin)
	dec := json.NewDecoder(stdout)
	nextID := 1
	rpc := func(method string, params map[string]any) map[string]any {
		id := nextID
		nextID++
		return callJSONRPC(t, enc, dec, map[string]any{
			"api_version": sdk.APIVersion,
			"id":          id,
			"method":      method,
			"params":      params,
		})
	}

	initResp := rpc("initialize", map[string]any{})
	if initResp["ok"] != true {
		t.Fatalf("%s initialize failed: %v", spec.name, initResp)
	}
	res, _ := initResp["result"].(map[string]any)
	if got := sortedCopy(toStringSlice(res["provides"])); !slices.Equal(got, spec.provides) {
		t.Errorf("%s initialize provides = %v, want %v", spec.name, got, spec.provides)
	}
	if got := sortedCopy(toStringSlice(res["capabilities"])); !slices.Equal(got, spec.capabilities) {
		t.Errorf("%s initialize capabilities = %v, want %v", spec.name, got, spec.capabilities)
	}

	// Verify sdk.Reviewer via reviewer.health.
	healthResp := rpc("reviewer.health", map[string]any{})
	if healthResp["ok"] != true {
		t.Errorf("%s reviewer.health failed: %v", spec.name, healthResp)
	}

	// Verify sdk.Hooks via action.describe when required.
	if spec.hasHooks {
		descResp := rpc("action.describe", map[string]any{})
		if descResp["ok"] != true {
			t.Errorf("%s action.describe failed: %v", spec.name, descResp)
		}
	}

	// Verify sdk.Guard via guard.eval when required.
	if spec.hasGuard {
		guardResp := rpc("guard.eval", map[string]any{
			"tool_name": "read_file",
			"args":      map[string]any{},
			"context":   map[string]any{},
		})
		if guardResp["ok"] != true {
			t.Errorf("%s guard.eval failed: %v", spec.name, guardResp)
		} else {
			gRes, _ := guardResp["result"].(map[string]any)
			decMap, _ := gRes["decision"].(map[string]any)
			if decMap["action"] != "allow" {
				t.Errorf("%s guard.eval decision.action = %v, want allow", spec.name, decMap["action"])
			}
		}
	}

	// Verify sdk.DiffCheckReviewer via reviewer.diff_check.
	if spec.hasDiffCheck {
		const sampleDiff = "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-old\n+new\n"
		diffResp := rpc("reviewer.diff_check", map[string]any{
			"diff_text": sampleDiff,
		})
		if diffResp["ok"] != true {
			t.Errorf("%s reviewer.diff_check failed: %v", spec.name, diffResp)
		}
	} else {
		diffResp := rpc("reviewer.diff_check", map[string]any{})
		errObj, _ := diffResp["error"].(map[string]any)
		okVal, _ := diffResp["ok"].(bool)
		if okVal || errObj["code"] != sdk.ErrCodeUnsupportedCapability {
			t.Errorf("%s reviewer.diff_check = %v, want error code %s", spec.name, diffResp, sdk.ErrCodeUnsupportedCapability)
		}
	}

	shutResp := rpc("shutdown", map[string]any{})
	if shutResp["ok"] != true {
		t.Errorf("%s shutdown failed: %v", spec.name, shutResp)
	}

	_ = stdin.Close()
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("wait %s --stdio: %v", spec.name, err)
	}
}
