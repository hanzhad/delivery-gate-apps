package main

import (
	"context"
	"go/ast"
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

var _ sdk.BranchForge = (*githubApp)(nil)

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
	// Structural check matching sdk.CommitGraphForge so tests compile before go.mod bump.
	type commitGraphForge interface {
		GetCommitTree(context.Context, map[string]any) (string, error)
		GetMergeBase(context.Context, map[string]any) (string, error)
	}
	if _, ok := app.(commitGraphForge); !ok {
		t.Errorf("newGitHubApp(nil) (%T) does not implement sdk.CommitGraphForge (GetCommitTree, GetMergeBase)", app)
	}
	if _, ok := app.(sdk.BranchForge); !ok {
		t.Errorf("newGitHubApp(nil) (%T) does not implement sdk.BranchForge", app)
	}
}

func TestGitHubRemovesLegacyExtraHandlers(t *testing.T) {
	forbidden := map[string]bool{
		"forge.squash_merge":          true,
		"forge.find_open_prs_by_head": true,
		"forge.ensure_remote_branch":  true,
		"forge.current_actor":         true,
		"forge.approve_pr":            true,
		"forge.get_commit_tree":       true,
		"forge.get_merge_base":        true,
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read app directory: %v", err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "WithExtraHandler" || len(call.Args) == 0 {
				return true
			}
			if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if method, err := strconv.Unquote(lit.Value); err == nil && forbidden[method] {
					t.Errorf("%s registers forbidden WithExtraHandler(%q)", name, method)
				}
			}
			return true
		})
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
