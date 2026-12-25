package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

const shellHarnessAppName = "shell-harness"

func TestShellHarnessManifestContract(t *testing.T) {
	root := repoRootDir(t)
	manifestPath := filepath.Join(root, "apps", shellHarnessAppName, "app.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read %s: %v", manifestPath, err)
	}

	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", manifestPath, err)
	}

	if got, _ := doc["name"].(string); got != shellHarnessAppName {
		t.Errorf("name = %q, want %q", got, shellHarnessAppName)
	}
	if got, _ := doc["kind"].(string); got != "harness" {
		t.Errorf("kind = %q, want %q", got, "harness")
	}
	if got := toStringSlice(doc["provides"]); !slices.Equal(got, []string{"harness"}) {
		t.Errorf("provides = %v, want [harness]", got)
	}
	if got := toStringSlice(doc["scopes"]); !slices.Equal(got, []string{"global"}) {
		t.Errorf("scopes = %v, want [global]", got)
	}
	if got, _ := doc["min_engine_version"].(string); got != "6.1.0" {
		t.Errorf("min_engine_version = %q, want %q", got, "6.1.0")
	}
	if got, ok := doc["api_version"].(float64); !ok || int(got) != sdk.APIVersion {
		t.Errorf("api_version = %v, want %d", doc["api_version"], sdk.APIVersion)
	}

	envAllow := toStringSlice(doc["env_allowlist"])
	for _, want := range []string{
		"DELIVERY_GATE_NON_INTERACTIVE",
	} {
		if !slices.Contains(envAllow, want) {
			t.Errorf("env_allowlist = %v, want to contain %q", envAllow, want)
		}
	}
	for _, forbidden := range []string{
		"DELIVERY_GATE_GUARDED",
		"DELIVERY_GATE_BYPASS",
	} {
		if slices.Contains(envAllow, forbidden) {
			t.Errorf("env_allowlist = %v, must not contain forbidden key %q", envAllow, forbidden)
		}
	}

	for _, forbidden := range forbiddenManifestKeys {
		if _, exists := doc[forbidden]; exists {
			t.Errorf("app.json must not declare %q", forbidden)
		}
	}
}

func TestShellHarnessStdioRPCContract(t *testing.T) {
	root := repoRootDir(t)
	manifestPath := filepath.Join(root, "apps", shellHarnessAppName, "app.json")
	binRoot := t.TempDir()
	binPath := buildAppBinary(t, root, shellHarnessAppName, binRoot)

	sdktest.RunBinaryContract(t, binPath, manifestPath)

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "with_stdio_flag", args: []string{"--stdio"}},
		{name: "with_no_args", args: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isoHome := t.TempDir()
			dgHome := filepath.Join(isoHome, ".delivery-gate")
			cmd := exec.Command(binPath, tc.args...)
			cmd.Env = append(os.Environ(),
				"HOME="+isoHome,
				"USERPROFILE="+isoHome,
				"DELIVERY_GATE_HOME="+dgHome,
			)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatalf("stdin pipe: %v", err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatalf("stdout pipe: %v", err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatalf("start %s %v: %v", binPath, tc.args, err)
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
				t.Fatalf("initialize failed: %v", initResp)
			}
			res, _ := initResp["result"].(map[string]any)
			if got := toStringSlice(res["provides"]); !slices.Equal(got, []string{"harness"}) {
				t.Errorf("provides = %v, want [harness]", got)
			}

			nextID := 2
			for _, method := range []string{
				"harness.status",
				"harness.sync_rules",
				"harness.install",
				"harness.uninstall",
			} {
				params := map[string]any{}
				if method == "harness.install" || method == "harness.uninstall" {
					params["no_user_path"] = true
				}
				resp := callJSONRPC(t, enc, dec, map[string]any{
					"api_version": sdk.APIVersion,
					"id":          nextID,
					"method":      method,
					"params":      params,
				})
				nextID++
				if errObj, _ := resp["error"].(map[string]any); errObj["code"] == sdk.ErrCodeMethodNotFound {
					t.Errorf("%s returned %s; expected sdk.Harness handler", method, sdk.ErrCodeMethodNotFound)
				}
			}

			shutResp := callJSONRPC(t, enc, dec, map[string]any{
				"api_version": sdk.APIVersion,
				"id":          nextID,
				"method":      "shutdown",
				"params":      map[string]any{},
			})
			if shutResp["ok"] != true {
				t.Errorf("shutdown failed: %v", shutResp)
			}

			_ = stdin.Close()
			_, _ = io.Copy(io.Discard, stdout)
			if err := cmd.Wait(); err != nil {
				t.Fatalf("wait %s %v: %v", binPath, tc.args, err)
			}
		})
	}
}

func TestShellHarnessDispatchFastPathAndGuardRouting(t *testing.T) {
	root := repoRootDir(t)
	binRoot := t.TempDir()
	binPath := buildAppBinary(t, root, shellHarnessAppName, binRoot)

	tmp := t.TempDir()
	fakeBinDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(fakeBinDir, 0o755); err != nil {
		t.Fatalf("mkdir fakeBinDir: %v", err)
	}
	dgHome := filepath.Join(tmp, "dg-home")
	if err := os.MkdirAll(dgHome, 0o755); err != nil {
		t.Fatalf("mkdir dgHome: %v", err)
	}
	guardLog := filepath.Join(tmp, "guard-invocations.log")
	writeFakeTool(t, fakeBinDir, "git", fmt.Sprintf("echo native-git %%*\n"))
	writeFakeDeliveryGate(t, fakeBinDir, guardLog, `{"action":"allow","reason":"ok"}`)

	baseEnv := append(os.Environ(),
		"PATH="+fakeBinDir,
		"DELIVERY_GATE_HOME="+dgHome,
		"DELIVERY_GATE_BIN="+filepath.Join(fakeBinDir, fakeExecName("delivery-gate")),
		"DELIVERY_GATE_NON_INTERACTIVE=1",
	)

	t.Run("unguarded_fast_path_skips_delivery_gate", func(t *testing.T) {
		_ = os.Remove(guardLog)
		cmd := exec.Command(binPath, "exec", "git", "--", "status")
		cmd.Dir = tmp
		cmd.Env = baseEnv
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("exec git status failed: %v (stdout=%q stderr=%q)", err, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "status") {
			t.Errorf("expected native git output containing status, got %q", stdout.String())
		}
		if data, err := os.ReadFile(guardLog); err == nil && len(bytes.TrimSpace(data)) > 0 {
			t.Errorf("fast-path unguarded command must not invoke delivery-gate, got log:\n%s", string(data))
		}
	})

	t.Run("guarded_command_routes_through_guard_check_scope_global_stdin_json", func(t *testing.T) {
		_ = os.Remove(guardLog)
		cmd := exec.Command(binPath, "exec", "git", "--", "clone", "https://example.com/acme/demo.git")
		cmd.Dir = tmp
		cmd.Env = baseEnv
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("exec git clone failed: %v (stdout=%q stderr=%q)", err, stdout.String(), stderr.String())
		}
		logBytes, err := os.ReadFile(guardLog)
		if err != nil {
			t.Fatalf("expected delivery-gate guard check invocation log at %s: %v", guardLog, err)
		}
		logText := string(logBytes)
		for _, want := range []string{"guard", "check", "--scope", "global", "--stdin-json"} {
			if !strings.Contains(logText, want) {
				t.Errorf("guard invocation log missing %q:\n%s", want, logText)
			}
		}
	})
}

func TestShellHarnessSeam2GuardMetadataAndZeroSiblingNames(t *testing.T) {
	root := repoRootDir(t)
	appDir := filepath.Join(root, "apps", shellHarnessAppName)
	manifestPath := filepath.Join(appDir, "app.json")
	mf, _ := loadSegregationManifest(t, filepath.Join(root, "apps"), shellHarnessAppName)

	usesPublic, usesInternal := detectHarnessAllGoSDKImports(t, appDir)
	if !usesPublic {
		t.Errorf("%s must import %s", shellHarnessAppName, publicSDKImport)
	}
	if usesInternal {
		t.Errorf("%s must not import %s", shellHarnessAppName, internalSDKImport)
	}

	var goViolations []string
	var sourceText strings.Builder
	err := filepath.WalkDir(appDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		relSlash := filepath.ToSlash(rel)
		v, err := auditGoFile(shellHarnessAppName, relSlash, raw, mf.EnvAllowlist, mf.EnvPrefixes, nil, false)
		if err != nil {
			return fmt.Errorf("parse %s: %w", relSlash, err)
		}
		goViolations = append(goViolations, v...)
		sourceText.Write(raw)
		sourceText.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", appDir, err)
	}
	if len(goViolations) > 0 {
		t.Errorf("AST segregation / env_allowlist violations:\n%s", strings.Join(goViolations, "\n"))
	}

	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read %s: %v", manifestPath, err)
	}
	combined := sourceText.String() + "\n" + string(rawManifest)
	selfPkg := appsModulePrefix + shellHarnessAppName + "/"
	selfReplacer := strings.NewReplacer(
		"github.com/hanzhad/delivery-gate/sdk", "<SDK>",
		selfPkg, "<SELF_PKG>/",
		shellHarnessAppName, "<SELF>",
		strings.ReplaceAll(shellHarnessAppName, "-", "_"), "<SELF>",
	)
	cleanedLines := make([]string, 0)
	for _, line := range strings.Split(combined, "\n") {
		cleaned := urlRepoRe.ReplaceAllString(line, "")
		cleaned = selfReplacer.Replace(cleaned)
		cleaned = strings.ReplaceAll(cleaned, "github.com/", "<GH_HOST>/")
		cleanedLines = append(cleanedLines, cleaned)
	}
	cleanedCombined := strings.Join(cleanedLines, "\n")

	for _, other := range expectedCatalogApps {
		if other == shellHarnessAppName {
			continue
		}
		if containsToken(cleanedCombined, other, true) {
			t.Errorf("%s must not mention sibling app %q", shellHarnessAppName, other)
		}
	}

	// Seam 2 metadata keys must drive interactive prompt decisions.
	for _, key := range []string{
		"supports_quarantine",
		"allow_override",
		"allow_trust_persist",
		"trust_suggestion",
	} {
		if !strings.Contains(sourceText.String(), key) {
			t.Errorf("%s production Go source must consume Seam 2 GuardMetadata key %q", shellHarnessAppName, key)
		}
	}

	// Interactive prompt labels from the shell harness UX contract.
	for _, label := range []string{
		"Quarantine + Scan",
		"Continue once",
		"Trust & Continue",
	} {
		if !strings.Contains(sourceText.String(), label) {
			t.Errorf("%s production Go source must include prompt option label %q", shellHarnessAppName, label)
		}
	}
}

func TestShellHarnessWindowsPowerShellProfileContract(t *testing.T) {
	root := repoRootDir(t)
	appDir := filepath.Join(root, "apps", shellHarnessAppName)

	var combined strings.Builder
	err := filepath.WalkDir(appDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		combined.Write(raw)
		combined.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", appDir, err)
	}
	src := combined.String()

	for _, want := range []string{
		"WindowsPowerShell",
		"PowerShell",
		"Microsoft.PowerShell_profile.ps1",
		"$env:PATH",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("%s must handle Windows profile contract element %q", shellHarnessAppName, want)
		}
	}

	for _, forbidden := range []string{
		"Set-ExecutionPolicy",
		"ExecutionPolicy",
	} {
		if strings.Contains(src, forbidden) {
			t.Errorf("%s must not mutate or reference %q", shellHarnessAppName, forbidden)
		}
	}
}

func fakeExecName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".bat"
	}
	return base
}

func writeFakeTool(t *testing.T, dir, name, winEchoBody string) string {
	t.Helper()
	path := filepath.Join(dir, fakeExecName(name))
	body := "#!/bin/sh\necho native-" + name + " \"$@\"\n"
	if runtime.GOOS == "windows" {
		body = "@echo off\r\n" + strings.ReplaceAll(winEchoBody, "\n", "\r\n")
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
	return path
}

func writeFakeDeliveryGate(t *testing.T, dir, logPath, responseJSON string) string {
	t.Helper()
	path := filepath.Join(dir, fakeExecName("delivery-gate"))
	var body string
	if runtime.GOOS == "windows" {
		body = "@echo off\r\necho %*>>\"" + logPath + "\"\r\necho " + responseJSON + "\r\n"
	} else {
		body = "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + logPath + "'\nprintf '%s\\n' '" + responseJSON + "'\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake delivery-gate: %v", err)
	}
	return path
}
