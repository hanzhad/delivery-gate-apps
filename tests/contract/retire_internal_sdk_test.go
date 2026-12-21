package contract

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestInternalSDKDirectoryRetired(t *testing.T) {
	repoRoot := repoRootDir(t)
	internalSDKDir := filepath.Join(repoRoot, "internal", "sdk")
	if _, err := os.Stat(internalSDKDir); !os.IsNotExist(err) {
		t.Fatalf("internal/sdk directory must be deleted, got stat err=%v", err)
	}
}

func TestSegregationTestRelocatedAndUpdated(t *testing.T) {
	repoRoot := repoRootDir(t)
	segPath := filepath.Join(repoRoot, "tests", "contract", "segregation_test.go")
	raw, err := os.ReadFile(segPath)
	if err != nil {
		t.Fatalf("read relocated segregation_test.go at %s: %v", segPath, err)
	}
	src := string(raw)
	if strings.Contains(src, "antigravityGuardExtraEnv") {
		t.Errorf("tests/contract/segregation_test.go must not retain redundant antigravityGuardExtraEnv")
	}
	if !strings.Contains(src, publicSDKImport) {
		t.Errorf("tests/contract/segregation_test.go must permit %s", publicSDKImport)
	}
	if strings.Contains(src, internalSDKImport) {
		t.Errorf("tests/contract/segregation_test.go must not permit %s", internalSDKImport)
	}
}

func TestZeroInternalSDKImportsInAppsAndTests(t *testing.T) {
	repoRoot := repoRootDir(t)
	fset := token.NewFileSet()

	for _, rootDir := range []string{"apps", "tests"} {
		base := filepath.Join(repoRoot, rootDir)
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				t.Errorf("parse imports for %s: %v", path, err)
				return nil
			}
			for _, imp := range file.Imports {
				unquoted, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					continue
				}
				if unquoted == internalSDKImport {
					rel, _ := filepath.Rel(repoRoot, path)
					t.Errorf("%s must not import %s", filepath.ToSlash(rel), internalSDKImport)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", base, err)
		}
	}
}

func TestNightlyDriftAndReleasePlanRetiredInternalSDK(t *testing.T) {
	repoRoot := repoRootDir(t)

	driftPath := filepath.Join(repoRoot, ".github", "workflows", "nightly-drift.yml")
	driftRaw, err := os.ReadFile(driftPath)
	if err != nil {
		t.Fatalf("read %s: %v", driftPath, err)
	}
	driftText := string(driftRaw)
	if strings.Contains(driftText, "./internal/sdk/...") {
		t.Errorf("nightly-drift.yml must not reference ./internal/sdk/...")
	}
	if !strings.Contains(driftText, "./tests/...") {
		t.Errorf("nightly-drift.yml must run ./tests/... instead of ./internal/sdk/...")
	}

	planPath := filepath.Join(repoRoot, "scripts", "release_plan.py")
	planRaw, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatalf("read %s: %v", planPath, err)
	}
	if strings.Contains(string(planRaw), "internal/sdk/") {
		t.Errorf("scripts/release_plan.py must not reference internal/sdk/")
	}
}