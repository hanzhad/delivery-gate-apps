package main

import (
	"context"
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
	ghIssuesPublicSDKImport   = "github.com/hanzhad/delivery-gate/sdk"
	ghIssuesInternalSDKPrefix = "github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

func TestGitHubIssuesUsesPublicSDK(t *testing.T) {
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
			if path == ghIssuesPublicSDKImport {
				usesPublic = true
			}
			if path == ghIssuesInternalSDKPrefix || strings.HasPrefix(path, ghIssuesInternalSDKPrefix+"/") {
				t.Errorf("%s imports internal SDK %q; migrate to %q", name, path, ghIssuesPublicSDKImport)
			}
		}
	}
	if !usesPublic {
		t.Fatalf("github-issues app does not import %q", ghIssuesPublicSDKImport)
	}
}

func TestGitHubIssuesImplementsSDKInterfaces(t *testing.T) {
	var app any = newGHIssuesApp(nil)
	if _, ok := app.(sdk.Tracker); !ok {
		t.Errorf("newGHIssuesApp(nil) (%T) does not implement sdk.Tracker", app)
	}
	if _, ok := app.(sdk.Guard); !ok {
		t.Errorf("newGHIssuesApp(nil) (%T) does not implement sdk.Guard", app)
	}
	if _, ok := app.(sdk.PlanSyncTracker); !ok {
		t.Errorf("newGHIssuesApp(nil) (%T) does not implement sdk.PlanSyncTracker", app)
	}
}

func TestGitHubIssuesBinaryContract(t *testing.T) {
	binName := "github-issues"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	cmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build github-issues binary failed: %v\n%s", err, string(out))
	}
	sdktest.RunBinaryContract(t, binPath, "app.json")
}

func requireGHIssuesTracker(t *testing.T, runner cmdRunner) sdk.Tracker {
	t.Helper()
	var app any = newGHIssuesApp(runner)
	tr, ok := app.(sdk.Tracker)
	if !ok {
		t.Fatalf("newGHIssuesApp (%T) does not implement sdk.Tracker", app)
	}
	return tr
}

func TestGitHubIssuesTargetRepoExtractRefs(t *testing.T) {
	tr := requireGHIssuesTracker(t, nil)
	ctx := context.Background()

	t.Run("multi_repo_prefers_target_repo", func(t *testing.T) {
		refs, err := tr.ExtractRefs(ctx, map[string]any{
			"text":        "Fixes #42",
			"target_repo": "acme/target",
			"options":     map[string]any{"repos": []any{"acme/first", "acme/target"}},
		})
		if err != nil {
			t.Fatalf("ExtractRefs error: %v", err)
		}
		if len(refs) != 1 || refs[0].Key != "acme/target#42" {
			t.Fatalf("ExtractRefs = %+v, want single ref acme/target#42", refs)
		}
	})

	t.Run("wildcard_repos_uses_target_repo", func(t *testing.T) {
		refs, err := tr.ExtractRefs(ctx, map[string]any{
			"text":        "feat/42-demo",
			"target_repo": "acme/target",
			"options":     map[string]any{"repos": []any{"*"}},
		})
		if err != nil {
			t.Fatalf("ExtractRefs error: %v", err)
		}
		if len(refs) != 1 || refs[0].Key != "acme/target#42" {
			t.Fatalf("ExtractRefs = %+v, want single ref acme/target#42", refs)
		}
	})

	t.Run("disallowed_target_repo_not_extracted", func(t *testing.T) {
		refs, err := tr.ExtractRefs(ctx, map[string]any{
			"text":        "Fixes #42",
			"target_repo": "other/unlisted",
			"options":     map[string]any{"repos": []any{"acme/allowed"}},
		})
		if err != nil {
			t.Fatalf("ExtractRefs error: %v", err)
		}
		for _, ref := range refs {
			if strings.EqualFold(ref.Key, "other/unlisted#42") {
				t.Fatalf("ExtractRefs returned disallowed target_repo ref: %+v", refs)
			}
		}
	})
}

func TestGitHubIssuesTargetRepoValidateOpen(t *testing.T) {
	ctx := context.Background()

	t.Run("multi_repo_bare_ref", func(t *testing.T) {
		var calls []string
		runner := func(cmd []string, _ string) (execResult, error) {
			joined := strings.Join(cmd, " ")
			calls = append(calls, joined)
			if strings.Contains(joined, "repos/acme/target/issues/42") {
				return execResult{ExitCode: 0, Stdout: `{"number":42,"title":"Target issue","body":"Spec","state":"open"}`}, nil
			}
			return execResult{ExitCode: 1, Stderr: "HTTP 404 Not Found: " + joined}, nil
		}
		tr := requireGHIssuesTracker(t, runner)
		val, err := tr.ValidateOpen(ctx, map[string]any{
			"ref":         "#42",
			"target_repo": "acme/target",
			"options":     map[string]any{"repos": []any{"acme/first", "acme/target"}},
		})
		if err != nil {
			t.Fatalf("ValidateOpen error: %v", err)
		}
		if !val.Valid || val.Status != "VALID" || len(val.Tickets) != 1 || val.Tickets[0]["key"] != "acme/target#42" {
			t.Fatalf("ValidateOpen = %+v (calls=%v), want VALID acme/target#42", val, calls)
		}
	})

	t.Run("wildcard_bare_ref", func(t *testing.T) {
		runner := func(cmd []string, _ string) (execResult, error) {
			joined := strings.Join(cmd, " ")
			if strings.Contains(joined, "repos/acme/target/issues/42") {
				return execResult{ExitCode: 0, Stdout: `{"number":42,"title":"Target issue","body":"Spec","state":"open"}`}, nil
			}
			return execResult{ExitCode: 1, Stderr: "HTTP 404 Not Found: " + joined}, nil
		}
		tr := requireGHIssuesTracker(t, runner)
		val, err := tr.ValidateOpen(ctx, map[string]any{
			"ref":         "#42",
			"target_repo": "acme/target",
			"options":     map[string]any{"repos": []any{"*"}},
		})
		if err != nil {
			t.Fatalf("ValidateOpen error: %v", err)
		}
		if !val.Valid || val.Status != "VALID" || len(val.Tickets) != 1 || val.Tickets[0]["key"] != "acme/target#42" {
			t.Fatalf("ValidateOpen = %+v, want VALID acme/target#42", val)
		}
	})

	t.Run("disallowed_target_repo_rejected", func(t *testing.T) {
		var calls []string
		runner := func(cmd []string, _ string) (execResult, error) {
			joined := strings.Join(cmd, " ")
			calls = append(calls, joined)
			return execResult{ExitCode: 1, Stderr: "HTTP 404 Not Found"}, nil
		}
		tr := requireGHIssuesTracker(t, runner)
		val, err := tr.ValidateOpen(ctx, map[string]any{
			"ref":         "#42",
			"target_repo": "other/unlisted",
			"options":     map[string]any{"repos": []any{"acme/allowed"}},
		})
		if err != nil {
			t.Fatalf("ValidateOpen error: %v", err)
		}
		if val.Valid || val.Status != "INVALID" {
			t.Fatalf("ValidateOpen = %+v, want INVALID for disallowed target_repo", val)
		}
		for _, call := range calls {
			if strings.Contains(call, "other/unlisted") {
				t.Fatalf("ValidateOpen called gh api for disallowed target_repo: %v", calls)
			}
		}
	})
}

func TestGitHubIssuesTargetRepoGetTickets(t *testing.T) {
	ctx := context.Background()

	t.Run("multi_repo_bare_ref", func(t *testing.T) {
		var calls []string
		runner := func(cmd []string, _ string) (execResult, error) {
			joined := strings.Join(cmd, " ")
			calls = append(calls, joined)
			if strings.Contains(joined, "repos/acme/target/issues/42") {
				return execResult{ExitCode: 0, Stdout: `{"number":42,"title":"Target issue","body":"Spec","state":"open"}`}, nil
			}
			return execResult{ExitCode: 1, Stderr: "HTTP 404 Not Found: " + joined}, nil
		}
		tr := requireGHIssuesTracker(t, runner)
		val, err := tr.GetTickets(ctx, map[string]any{
			"refs":        []any{"#42"},
			"target_repo": "acme/target",
			"options":     map[string]any{"repos": []any{"acme/first", "acme/target"}},
		})
		if err != nil {
			t.Fatalf("GetTickets error: %v", err)
		}
		if !val.Valid || val.Status != "VALID" || len(val.Tickets) != 1 || val.Tickets[0]["key"] != "acme/target#42" {
			t.Fatalf("GetTickets = %+v (calls=%v), want VALID acme/target#42", val, calls)
		}
	})

	t.Run("wildcard_bare_ref", func(t *testing.T) {
		runner := func(cmd []string, _ string) (execResult, error) {
			joined := strings.Join(cmd, " ")
			if strings.Contains(joined, "repos/acme/target/issues/42") {
				return execResult{ExitCode: 0, Stdout: `{"number":42,"title":"Target issue","body":"Spec","state":"open"}`}, nil
			}
			return execResult{ExitCode: 1, Stderr: "HTTP 404 Not Found: " + joined}, nil
		}
		tr := requireGHIssuesTracker(t, runner)
		val, err := tr.GetTickets(ctx, map[string]any{
			"refs":        []any{"#42"},
			"target_repo": "acme/target",
			"options":     map[string]any{"repos": []any{"*"}},
		})
		if err != nil {
			t.Fatalf("GetTickets error: %v", err)
		}
		if !val.Valid || val.Status != "VALID" || len(val.Tickets) != 1 || val.Tickets[0]["key"] != "acme/target#42" {
			t.Fatalf("GetTickets = %+v, want VALID acme/target#42", val)
		}
	})

	t.Run("disallowed_target_repo_rejected", func(t *testing.T) {
		var calls []string
		runner := func(cmd []string, _ string) (execResult, error) {
			joined := strings.Join(cmd, " ")
			calls = append(calls, joined)
			return execResult{ExitCode: 1, Stderr: "HTTP 404 Not Found"}, nil
		}
		tr := requireGHIssuesTracker(t, runner)
		val, err := tr.GetTickets(ctx, map[string]any{
			"refs":        []any{"#42"},
			"target_repo": "other/unlisted",
			"options":     map[string]any{"repos": []any{"acme/allowed"}},
		})
		if err != nil {
			t.Fatalf("GetTickets error: %v", err)
		}
		if val.Valid || val.Status != "INVALID" {
			t.Fatalf("GetTickets = %+v, want INVALID for disallowed target_repo", val)
		}
		for _, call := range calls {
			if strings.Contains(call, "other/unlisted") {
				t.Fatalf("GetTickets called gh api for disallowed target_repo: %v", calls)
			}
		}
	})
}
