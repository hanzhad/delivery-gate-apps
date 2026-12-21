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
	githubPublicSDKImport   = "github.com/hanzhad/delivery-gate/sdk"
	githubInternalSDKPrefix = "github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

func TestGitHubUsesPublicSDK(t *testing.T) {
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
			if path == githubPublicSDKImport {
				usesPublic = true
			}
			if path == githubInternalSDKPrefix || strings.HasPrefix(path, githubInternalSDKPrefix+"/") {
				t.Errorf("%s imports internal SDK %q; migrate to %q", name, path, githubPublicSDKImport)
			}
		}
	}
	if !usesPublic {
		t.Fatalf("github app does not import %q", githubPublicSDKImport)
	}
}

func TestGitHubImplementsSDKInterfaces(t *testing.T) {
	var app any = newGitHubApp(nil)
	if _, ok := app.(sdk.Forge); !ok {
		t.Errorf("newGitHubApp(nil) (%T) does not implement sdk.Forge", app)
	}
	if _, ok := app.(sdk.Guard); !ok {
		t.Errorf("newGitHubApp(nil) (%T) does not implement sdk.Guard", app)
	}
}

func TestGitHubBinaryContract(t *testing.T) {
	binName := "github"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	cmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build github binary failed: %v\n%s", err, string(out))
	}
	sdktest.RunBinaryContract(t, binPath, "app.json")
}
