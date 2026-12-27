package contract

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const appsModulePrefix = "github.com/hanzhad/delivery-gate-apps/apps/"

var expectedCatalogApps = []string{
	"agent-devcontainers-orchestrator",
	"ai-config-guard",
	"antigravity",
	"archive-ingress-guard",
	"auto-review",
	"breaker-auto-park",
	"check-run",
	"claude-code",
	"coordinator-barrier",
	"cursor",
	"destructive-cmd-guard",
	"diff-budget",
	"downstream-remind",
	"engine-self-protection",
	"fast-tests",
	"git-push-guard",
	"github",
	"github-issues",
	"host-barrier",
	"host-node-guard",
	"host-shell-exec-guard",
	"host-tools-guard",
	"human-approval",
	"linear",
	"local-checkout-sync",
	"local-worktree",
	"lockfile-integrity-guard",
	"osv-pkg-guard",
	"pr-auto-assign",
	"pr-policy",
	"pr-slicing",
	"release-receipt-gate",
	"secrets-guard",
	"shell-harness",
	"skill-authoring",
	"socket-pkg-guard",
	"ssh-guard",
	"staging-workflow",
	"starter",
	"task-spec",
	"test-audit",
	"test-writer",
	"ui-architecture",
	"ui-delivery",
	"untrusted-repo-guard",
}

var declarativeGuardApps = map[string]bool{
	"coordinator-barrier":    true,
	"engine-self-protection": true,
	"host-barrier":           true,
	"secrets-guard":          true,
	"ssh-guard":              true,
}

var pureSkillApps = map[string]bool{
	"fast-tests":      true,
	"pr-slicing":      true,
	"skill-authoring": true,
	"test-audit":      true,
	"ui-architecture": true,
	"ui-delivery":     true,
}

var forbiddenManifestKeys = []string{
	"extends",
	"dependencies",
	"requires_apps",
}

// osBaseEnv lists non-secret runtime and OS environment variables that any app may read.
// Never add secret variables such as GH_TOKEN, GITHUB_TOKEN, or LINEAR_API_KEY here.
var osBaseEnv = map[string]bool{
	"APPDATA":                     true,
	"CI":                          true,
	"COMSPEC":                     true,
	"DELIVERY_GATE_HOME":          true,
	"HOME":                        true,
	"LOCALAPPDATA":                true,
	"NO_COLOR":                    true,
	"PATH":                        true,
	"PATHEXT":                     true,
	"PR_GATE_STATE_DIR":           true,
	"SHELL":                       true,
	"SYSTEMROOT":                  true,
	"TEMP":                        true,
	"TERM":                        true,
	"TMP":                         true,
	"TMPDIR":                      true,
	"USER":                        true,
	"USERNAME":                    true,
	"USERPROFILE":                 true,
	"WINDIR":                      true,
	"DELIVERY_GATE_BIN":           true,
	"DELIVERY_GATE_GUARD_TIMEOUT": true,
}

var (
	urlRepoRe        = regexp.MustCompile(`https://github\.com/hanzhad/[^\s"')]+`)
	gqlCursorRe      = regexp.MustCompile(`(?:\bendCursor\b|"after":\s*cursor|\bcursor\s*=\s*page_info\b|\bnot\s+cursor\b|\bcursor\s*:=\s*StrVal\(|\bcursor\s*==\s*"")`)
	twNonProdRe      = regexp.MustCompile(`\.github/\*\*`)
	arCheckRunModeRe = regexp.MustCompile(`"check_run"`)
	aiConfigPathRe   = regexp.MustCompile(`\.(?:cursor/mcp\.json|cursor/rules/(?:\*\*)?|github/copilot-instructions\.md)`)
	archiveCfgDirRe  = regexp.MustCompile(`\.(?:cursor|github)(?:/workflows)?`)
	forbiddenPyImp   = []string{"from core", "import core", "from runtime", "import runtime", "from adapters", "import adapters"}
)

type segregationManifest struct {
	Name         string         `json:"name"`
	Provides     []string       `json:"provides"`
	EnvAllowlist []string       `json:"env_allowlist"`
	EnvPrefixes  []string       `json:"env_prefixes"`
	Guard        map[string]any `json:"guard"`
}

func repoRootFromSDK(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("locate repo root from %s: %v", wd, err)
	}
	return root
}

func loadSegregationManifest(t *testing.T, appsDir, appName string) (segregationManifest, map[string]any) {
	t.Helper()
	manifestPath := filepath.Join(appsDir, appName, "app.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read %s: %v", manifestPath, err)
	}
	var mf segregationManifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("parse %s: %v", manifestPath, err)
	}
	var rawMap map[string]any
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		t.Fatalf("parse raw map %s: %v", manifestPath, err)
	}
	return mf, rawMap
}

func auditGoFile(appName, relPath string, src any, allowlist []string, prefixes []string, extraEnv map[string]bool, allowDotDeliveryGate bool) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, err
	}

	var violations []string
	osAliases := map[string]bool{}
	dotImportsOS := false

	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		pos := fset.Position(imp.Pos())

		if importPath == "os" {
			if imp.Name == nil {
				osAliases["os"] = true
			} else if imp.Name.Name == "." {
				dotImportsOS = true
			} else if imp.Name.Name != "_" {
				osAliases[imp.Name.Name] = true
			}
		}

		if strings.HasPrefix(importPath, appsModulePrefix) {
			rest := strings.TrimPrefix(importPath, appsModulePrefix)
			targetApp := strings.SplitN(rest, "/", 2)[0]
			if targetApp != appName {
				violations = append(violations, fmt.Sprintf("%s:%d: cross-app import %q", relPath, pos.Line, importPath))
			}
		}
		if strings.Contains(importPath, "/apps/") && !strings.HasPrefix(importPath, appsModulePrefix+appName) {
			if !strings.HasPrefix(importPath, appsModulePrefix) {
				violations = append(violations, fmt.Sprintf("%s:%d: foreign app import %q", relPath, pos.Line, importPath))
			}
		}
		if strings.HasPrefix(importPath, "github.com/hanzhad/delivery-gate/") && importPath != "github.com/hanzhad/delivery-gate/sdk" && !strings.HasPrefix(importPath, "github.com/hanzhad/delivery-gate/sdk/") {
			violations = append(violations, fmt.Sprintf("%s:%d: host core import %q", relPath, pos.Line, importPath))
		}
		if strings.HasSuffix(importPath, "/internal/sdk") || strings.Contains(importPath, "/internal/sdk/") {
			violations = append(violations, fmt.Sprintf("%s:%d: retired internal SDK import %q", relPath, pos.Line, importPath))
		}
	}

	allowSet := make(map[string]bool, len(allowlist))
	for _, k := range allowlist {
		allowSet[k] = true
	}

	isEnvAllowed := func(key string) bool {
		if osBaseEnv[key] || allowSet[key] || extraEnv[key] {
			return true
		}
		if appName == "shell-harness" && (key == "DELIVERY_GATE_GUARDED" || key == "DELIVERY_GATE_BYPASS") {
			return true
		}
		for _, p := range prefixes {
			if p != "" && strings.HasPrefix(key, p) {
				return true
			}
		}
		return false
	}

	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		funcName := ""
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			if ident, ok := fn.X.(*ast.Ident); ok && osAliases[ident.Name] {
				funcName = fn.Sel.Name
			}
		case *ast.Ident:
			if dotImportsOS {
				funcName = fn.Name
			}
		}
		if funcName == "" {
			return true
		}

		pos := fset.Position(call.Pos())
		switch funcName {
		case "Getenv", "LookupEnv":
			if len(call.Args) == 0 {
				violations = append(violations, fmt.Sprintf("%s:%d: os.%s missing argument", relPath, pos.Line, funcName))
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				violations = append(violations, fmt.Sprintf("%s:%d: os.%s uses non-literal env key", relPath, pos.Line, funcName))
				return true
			}
			key, err := strconv.Unquote(lit.Value)
			if err != nil {
				violations = append(violations, fmt.Sprintf("%s:%d: os.%s invalid string literal", relPath, pos.Line, funcName))
				return true
			}
			if !isEnvAllowed(key) {
				violations = append(violations, fmt.Sprintf("%s:%d: undeclared env var %q in os.%s", relPath, pos.Line, key, funcName))
			}
		case "ReadFile", "Open", "OpenFile":
			for _, arg := range call.Args {
				ast.Inspect(arg, func(sub ast.Node) bool {
					lit, ok := sub.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						return true
					}
					val, err := strconv.Unquote(lit.Value)
					if err != nil {
						return true
					}
					if strings.Contains(val, ".env") {
						violations = append(violations, fmt.Sprintf("%s:%d: os.%s references .env path %q", relPath, pos.Line, funcName, val))
					}
					if !allowDotDeliveryGate && strings.Contains(val, ".delivery-gate") {
						violations = append(violations, fmt.Sprintf("%s:%d: os.%s references .delivery-gate path %q", relPath, pos.Line, funcName, val))
					}
					return true
				})
			}
		}
		return true
	})

	return violations, nil
}

func isWordBoundaryChar(b byte, includeHyphen bool) bool {
	if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' {
		return true
	}
	return includeHyphen && b == '-'
}

func containsToken(haystack, needle string, includeHyphen bool) bool {
	start := 0
	for {
		idx := strings.Index(haystack[start:], needle)
		if idx < 0 {
			return false
		}
		abs := start + idx
		end := abs + len(needle)
		leftOK := abs == 0 || !isWordBoundaryChar(haystack[abs-1], includeHyphen)
		rightOK := end == len(haystack) || !isWordBoundaryChar(haystack[end], includeHyphen)
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
	}
}

func TestAppSegregation(t *testing.T) {
	root := repoRootFromSDK(t)
	appsDir := filepath.Join(root, "apps")

	t.Run("ExactCatalog", func(t *testing.T) {
		entries, err := os.ReadDir(appsDir)
		if err != nil {
			t.Fatalf("read apps dir: %v", err)
		}
		var actual []string
		for _, entry := range entries {
			if entry.IsDir() {
				actual = append(actual, entry.Name())
			}
		}
		slices.Sort(actual)
		if !slices.Equal(actual, expectedCatalogApps) {
			t.Fatalf("apps/ directories mismatch:\ngot:  %v\nwant: %v", actual, expectedCatalogApps)
		}

		for _, appName := range expectedCatalogApps {
			mf, _ := loadSegregationManifest(t, appsDir, appName)
			if mf.Name != appName {
				t.Errorf("apps/%s/app.json name = %q, want %q", appName, mf.Name, appName)
			}
			hasGoTest := false
			err := filepath.WalkDir(filepath.Join(appsDir, appName), func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if !d.IsDir() && strings.HasSuffix(d.Name(), "_test.go") {
					hasGoTest = true
				}
				return nil
			})
			if err != nil {
				t.Fatalf("walk apps/%s: %v", appName, err)
			}
			if !hasGoTest && !declarativeGuardApps[appName] && !pureSkillApps[appName] {
				t.Errorf("apps/%s: missing *_test.go", appName)
			}
			if declarativeGuardApps[appName] {
				askRules, _ := mf.Guard["ask_rules"].([]any)
				barriers, _ := mf.Guard["barriers"].([]any)
				if len(askRules) == 0 && len(barriers) == 0 {
					t.Errorf("apps/%s/app.json: missing guard.ask_rules or guard.barriers", appName)
				}
				for idx, rawRule := range askRules {
					rule, _ := rawRule.(map[string]any)
					pat, _ := rule["pattern"].(string)
					if _, err := regexp.Compile(pat); err != nil {
						t.Errorf("apps/%s/app.json guard.ask_rules[%d] invalid RE2 pattern %q: %v", appName, idx, pat, err)
					}
				}
				validBarriers := map[string]bool{
					"host_checkout_write":        true,
					"coordinator_mutating_tools": true,
					"engine_perimeter":           true,
				}
				for idx, rawBarrier := range barriers {
					b, ok := rawBarrier.(string)
					if !ok || !validBarriers[b] {
						t.Errorf("apps/%s/app.json guard.barriers[%d] invalid barrier %#v", appName, idx, rawBarrier)
					}
				}
			}
		}
	})

	t.Run("ManifestSegregation", func(t *testing.T) {
		for _, appName := range expectedCatalogApps {
			mf, rawMap := loadSegregationManifest(t, appsDir, appName)
			for _, key := range forbiddenManifestKeys {
				if _, exists := rawMap[key]; exists {
					t.Errorf("apps/%s/app.json must not declare %q", appName, key)
				}
			}
			if appName == "antigravity" || appName == "claude-code" || appName == "cursor" {
				if mf.Guard == nil {
					t.Errorf("apps/%s/app.json missing guard section", appName)
					continue
				}
				required := []string{"protected_paths", "mutating_tools", "exec_tools", "payload_mapping", "response_mapping"}
				if appName == "antigravity" {
					cbt, ok := mf.Guard["coordinator_blocked_tools"].([]any)
					if !ok || len(cbt) != 0 {
						t.Errorf("apps/%s/app.json must have empty guard.coordinator_blocked_tools, got %#v", appName, mf.Guard["coordinator_blocked_tools"])
					}
				} else {
					required = append(required, "coordinator_blocked_tools")
				}
				for _, k := range required {
					v, ok := mf.Guard[k]
					if !ok || v == nil {
						t.Errorf("apps/%s/app.json missing guard.%s", appName, k)
					}
				}
			}
		}
	})

	t.Run("GoASTImportAndEnvAllowlist", func(t *testing.T) {
		var allViolations []string
		for _, appName := range expectedCatalogApps {
			mf, _ := loadSegregationManifest(t, appsDir, appName)
			appDir := filepath.Join(appsDir, appName)
			err := filepath.WalkDir(appDir, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
					return nil
				}
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				relSlash := filepath.ToSlash(rel)
				allowDotDG := strings.HasPrefix(relSlash, "apps/antigravity/cmd/guard/")
				raw, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				violations, err := auditGoFile(appName, relSlash, raw, mf.EnvAllowlist, mf.EnvPrefixes, nil, allowDotDG)
				if err != nil {
					return fmt.Errorf("parse %s: %w", relSlash, err)
				}
				allViolations = append(allViolations, violations...)
				return nil
			})
			if err != nil {
				t.Fatalf("walk apps/%s: %v", appName, err)
			}
		}
		if len(allViolations) > 0 {
			t.Fatalf("Go AST segregation or env_allowlist violations:\n%s", strings.Join(allViolations, "\n"))
		}
	})

	t.Run("CrossAppTextSegregation", func(t *testing.T) {
		var findings []string
		underscores := make([]string, len(expectedCatalogApps))
		for i, a := range expectedCatalogApps {
			underscores[i] = strings.ReplaceAll(a, "-", "_")
		}
		for appIdx, appName := range expectedCatalogApps {
			appDir := filepath.Join(appsDir, appName)
			selfUnderscore := underscores[appIdx]
			selfPkg := appsModulePrefix + appName + "/"
			selfReplacer := strings.NewReplacer(
				"github.com/hanzhad/delivery-gate/sdk", "<SDK>",
				"github.com/hanzhad/delivery-gate-apps/internal/", "<INTERNAL_PKG>/",
				selfPkg, "<SELF_PKG>/",
				appName, "<SELF>",
				selfUnderscore, "<SELF>",
			)
			type otherCheck struct {
				token         string
				includeHyphen bool
			}
			var checks []otherCheck
			for i, other := range expectedCatalogApps {
				if i == appIdx {
					continue
				}
				checks = append(checks, otherCheck{token: other, includeHyphen: true})
				if underscores[i] != other {
					checks = append(checks, otherCheck{token: underscores[i], includeHyphen: false})
				}
			}
			var targets []string

			err := filepath.WalkDir(appDir, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() {
					if d.Name() == "tests" || d.Name() == "testdata" {
						return filepath.SkipDir
					}
					return nil
				}
				relToApp, _ := filepath.Rel(appDir, path)
				relToApp = filepath.ToSlash(relToApp)
				if strings.HasSuffix(d.Name(), ".go") && !strings.HasSuffix(d.Name(), "_test.go") {
					targets = append(targets, path)
					return nil
				}
				if !strings.Contains(relToApp, "/") {
					switch d.Name() {
					case "app.json", "AGENTS.md", "SKILL.md", "README.md":
						targets = append(targets, path)
					}
					return nil
				}
				if strings.HasPrefix(relToApp, "bundle/") {
					ext := filepath.Ext(d.Name())
					if ext != ".svg" && ext != ".png" && ext != ".pyc" {
						targets = append(targets, path)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("walk apps/%s: %v", appName, err)
			}

			for _, target := range targets {
				raw, err := os.ReadFile(target)
				if err != nil {
					t.Fatalf("read %s: %v", target, err)
				}
				content := string(raw)
				// Fast path: check which forbidden/sibling tokens appear anywhere in the file.
				var activePy []string
				for _, imp := range forbiddenPyImp {
					if strings.Contains(content, imp) {
						activePy = append(activePy, imp)
					}
				}
				var activeChecks []otherCheck
				for _, chk := range checks {
					if strings.Contains(content, chk.token) {
						activeChecks = append(activeChecks, chk)
					}
				}
				if len(activePy) == 0 && len(activeChecks) == 0 {
					continue
				}
				rel, _ := filepath.Rel(root, target)
				relSlash := filepath.ToSlash(rel)
				lines := strings.Split(content, "\n")
				for idx, line := range lines {
					if strings.TrimSpace(line) == "" {
						continue
					}
					cleaned := line
					if strings.Contains(cleaned, "https://github.com/hanzhad/") {
						cleaned = urlRepoRe.ReplaceAllString(cleaned, "")
					}
					if strings.Contains(cleaned, "github.com/hanzhad/delivery-gate/sdk") {
						cleaned = strings.ReplaceAll(cleaned, "github.com/hanzhad/delivery-gate/sdk", "")
					}
					cleaned = selfReplacer.Replace(cleaned)
					switch appName {
					case "shell-harness":
						cleaned = strings.ReplaceAll(cleaned, "github.com/", "<GIT_HOST>/")
					case "linear":
						if strings.Contains(cleaned, "cursor") || strings.Contains(cleaned, "endCursor") {
							cleaned = gqlCursorRe.ReplaceAllString(cleaned, "<GQL_CURSOR>")
						}
					case "test-writer":
						if strings.Contains(cleaned, ".github/**") {
							cleaned = twNonProdRe.ReplaceAllString(cleaned, "<NON_PROD_GLOB>")
						}
					case "auto-review":
						if strings.Contains(cleaned, `"check_run"`) {
							cleaned = arCheckRunModeRe.ReplaceAllString(cleaned, "<CHECK_RUN_MODE>")
						}
					case "ai-config-guard":
						cleaned = aiConfigPathRe.ReplaceAllString(cleaned, "<AI_CONFIG_PATH>")
					case "archive-ingress-guard":
						cleaned = archiveCfgDirRe.ReplaceAllString(cleaned, "<ARCHIVE_CFG_DIR>")
					}
					for _, imp := range activePy {
						if containsToken(cleaned, imp, false) {
							findings = append(findings, fmt.Sprintf("%s:%d: contains %q", relSlash, idx+1, imp))
						}
					}
					for _, chk := range activeChecks {
						// Antigravity Layer A reads the global engine-self-protection kill-switch in-process with zero subprocesses.
						if relSlash == "apps/antigravity/cmd/guard/layer_a.go" && chk.token == "engine-self-protection" {
							continue
						}
						if pureSkillApps[appName] && filepath.Base(target) == "SKILL.md" {
							norm := strings.ReplaceAll(chk.token, "_", "-")
							if pureSkillApps[norm] || norm == "antigravity" {
								continue
							}
						}
						if containsToken(cleaned, chk.token, chk.includeHyphen) {
							findings = append(findings, fmt.Sprintf("%s:%d: mentions sibling app %q", relSlash, idx+1, chk.token))
						}
					}
				}
			}
		}
		if len(findings) > 0 {
			t.Fatalf("cross-app or host references found:\n%s", strings.Join(findings, "\n"))
		}
	})

	t.Run("MinimalDefaultPreset", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(root, "index.json"))
		if err != nil {
			t.Fatalf("read index.json: %v", err)
		}
		var idx struct {
			DefaultPresets []string `json:"default_presets"`
			DefaultApps    []string `json:"default_apps"`
			RequiredApps   []string `json:"required_apps"`
			DefaultHarness string   `json:"default_harness"`
			Presets        map[string]struct {
				RequiresApps []string `json:"requires_apps"`
			} `json:"presets"`
		}
		if err := json.Unmarshal(raw, &idx); err != nil {
			t.Fatalf("parse index.json: %v", err)
		}
		if !slices.Equal(idx.DefaultPresets, []string{"github-default"}) {
			t.Errorf("default_presets = %v, want [github-default]", idx.DefaultPresets)
		}
		wantPresetApps := []string{"github", "git-push-guard", "check-run", "pr-policy"}
		if !slices.Equal(idx.Presets["github-default"].RequiresApps, wantPresetApps) {
			t.Errorf("presets.github-default.requires_apps = %v, want %v", idx.Presets["github-default"].RequiresApps, wantPresetApps)
		}
		wantDefaultApps := []string{"engine-self-protection", "github", "check-run", "pr-policy", "git-push-guard"}
		if !slices.Equal(idx.DefaultApps, wantDefaultApps) {
			t.Errorf("default_apps = %v, want %v", idx.DefaultApps, wantDefaultApps)
		}
		wantRequiredApps := []string{"engine-self-protection"}
		if !slices.Equal(idx.RequiredApps, wantRequiredApps) {
			t.Errorf("required_apps = %v, want %v", idx.RequiredApps, wantRequiredApps)
		}
		if idx.DefaultHarness != "antigravity" {
			t.Errorf("default_harness = %q, want %q", idx.DefaultHarness, "antigravity")
		}
	})

	t.Run("NoUnauthorizedGHExec", func(t *testing.T) {
		ghAllowedApps := map[string]bool{
			"github":        true,
			"github-issues": true,
		}
		var violations []string
		for _, appName := range expectedCatalogApps {
			appDir := filepath.Join(appsDir, appName)
			err := filepath.WalkDir(appDir, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
					return nil
				}
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				relSlash := filepath.ToSlash(rel)
				raw, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				fset := token.NewFileSet()
				file, err := parser.ParseFile(fset, relSlash, raw, 0)
				if err != nil {
					return fmt.Errorf("parse %s: %w", relSlash, err)
				}
				execAliases := map[string]bool{}
				dotImportsExec := false
				for _, imp := range file.Imports {
					importPath, err := strconv.Unquote(imp.Path.Value)
					if err != nil {
						continue
					}
					if importPath == "os/exec" {
						pos := fset.Position(imp.Pos())
						if appName == "staging-workflow" {
							violations = append(violations, fmt.Sprintf(`%s:%d: apps/staging-workflow must not import "os/exec"`, relSlash, pos.Line))
						}
						if imp.Name == nil {
							execAliases["exec"] = true
						} else if imp.Name.Name == "." {
							dotImportsExec = true
						} else if imp.Name.Name != "_" {
							execAliases[imp.Name.Name] = true
						}
					}
				}
				if ghAllowedApps[appName] || (len(execAliases) == 0 && !dotImportsExec) {
					return nil
				}
				ast.Inspect(file, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					fnName := ""
					switch fn := call.Fun.(type) {
					case *ast.SelectorExpr:
						if ident, ok := fn.X.(*ast.Ident); ok && execAliases[ident.Name] {
							fnName = fn.Sel.Name
						}
					case *ast.Ident:
						if dotImportsExec {
							fnName = fn.Name
						}
					}
					var cmdArgIdx int
					switch fnName {
					case "Command":
						cmdArgIdx = 0
					case "CommandContext":
						cmdArgIdx = 1
					default:
						return true
					}
					if len(call.Args) <= cmdArgIdx {
						return true
					}
					lit, ok := call.Args[cmdArgIdx].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						return true
					}
					val, err := strconv.Unquote(lit.Value)
					if err != nil {
						return true
					}
					if strings.EqualFold(filepath.Base(strings.TrimSpace(val)), "gh") {
						pos := fset.Position(call.Pos())
						violations = append(violations, fmt.Sprintf("%s:%d: unauthorized exec.%s(%q) outside github/github-issues", relSlash, pos.Line, fnName, val))
					}
					return true
				})
				return nil
			})
			if err != nil {
				t.Fatalf("walk apps/%s: %v", appName, err)
			}
		}
		if len(violations) > 0 {
			t.Fatalf("unauthorized gh exec or os/exec import violations:\n%s", strings.Join(violations, "\n"))
		}
	})

	t.Run("AuditFalsification", func(t *testing.T) {
		badSrc := `package main
import (
	myos "os"
	_ "github.com/hanzhad/delivery-gate-apps/apps/linear"
)
func bad(k string) {
	_ = myos.Getenv("GH_TOKEN")
	_, _ = myos.LookupEnv("LINEAR_API_KEY")
	_ = myos.Getenv(k)
	_, _ = myos.ReadFile(".env")
}
`
		violations, err := auditGoFile("starter", "apps/starter/bad.go", badSrc, nil, nil, nil, false)
		if err != nil {
			t.Fatalf("auditGoFile badSrc: %v", err)
		}
		if len(violations) != 5 {
			t.Fatalf("expected 5 violations, got %d:\n%s", len(violations), strings.Join(violations, "\n"))
		}

		goodSrc := `package main
import "os"
func good() {
	_ = os.Getenv("PATH")
	_ = os.Getenv("DELIVERY_GATE_HOME")
	_ = os.Getenv("CUSTOM_SECRET")
	_, _ = os.LookupEnv("MYAPP_ENDPOINT")
}
`
		violations, err = auditGoFile("starter", "apps/starter/good.go", goodSrc, []string{"CUSTOM_SECRET"}, []string{"MYAPP_"}, nil, false)
		if err != nil {
			t.Fatalf("auditGoFile goodSrc: %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("expected 0 violations, got:\n%s", strings.Join(violations, "\n"))
		}

		protectedSrc := `package main
import "os"
func protected() {
	_ = os.Getenv("DELIVERY_GATE_GUARDED")
	_, _ = os.LookupEnv("DELIVERY_GATE_BYPASS")
}
`
		violations, err = auditGoFile("starter", "apps/starter/protected.go", protectedSrc, nil, nil, nil, false)
		if err != nil {
			t.Fatalf("auditGoFile protectedSrc: %v", err)
		}
		if len(violations) != 2 {
			t.Fatalf("expected 2 violations for protected env vars in non-harness app, got %d:\n%s", len(violations), strings.Join(violations, "\n"))
		}
		for _, want := range []string{`undeclared env var "DELIVERY_GATE_GUARDED"`, `undeclared env var "DELIVERY_GATE_BYPASS"`} {
			if !strings.Contains(strings.Join(violations, "\n"), want) {
				t.Errorf("expected violation containing %q, got:\n%s", want, strings.Join(violations, "\n"))
			}
		}
	})
}
