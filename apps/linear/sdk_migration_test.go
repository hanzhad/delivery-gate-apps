package main

import (
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

const (
	linearPublicSDKImport   = "github.com/hanzhad/delivery-gate/sdk"
	linearInternalSDKPrefix = "github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

func TestLinearUsesPublicSDK(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read app directory: %v", err)
	}
	fset := token.NewFileSet()
	usesPublic := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports for %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if path == linearPublicSDKImport {
				usesPublic = true
			}
			if path == linearInternalSDKPrefix || strings.HasPrefix(path, linearInternalSDKPrefix+"/") {
				t.Errorf("%s imports internal SDK %q; migrate to %q", name, path, linearPublicSDKImport)
			}
		}
	}
	if !usesPublic {
		t.Fatalf("linear app does not import %q", linearPublicSDKImport)
	}
}

func TestLinearImplementsSDKInterfaces(t *testing.T) {
	var app any = newApp(nil)
	if _, ok := app.(sdk.Tracker); !ok {
		t.Errorf("newApp(nil) (%T) does not implement sdk.Tracker", app)
	}
	if _, ok := app.(sdk.Guard); !ok {
		t.Errorf("newApp(nil) (%T) does not implement sdk.Guard", app)
	}
	if _, ok := app.(sdk.PlanSyncTracker); !ok {
		t.Errorf("newApp(nil) (%T) does not implement sdk.PlanSyncTracker", app)
	}
}

func TestLinearBinaryContract(t *testing.T) {
	binName := "linear"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	cmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build linear binary failed: %v\n%s", err, string(out))
	}
	sdktest.RunBinaryContract(t, binPath, "app.json")
}
