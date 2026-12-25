package dispatch_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/argv"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/dispatch"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/ux"
)

func envValue(env []string, key string) (string, bool) {
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if runtime.GOOS == "windows" {
			if strings.EqualFold(k, key) {
				return v, true
			}
		} else if k == key {
			return v, true
		}
	}
	return "", false
}

func makeExecutable(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
		name += ".cmd"
	}
	p := filepath.Join(dir, name)
	content := "#!/bin/sh\nexit 0\n"
	if runtime.GOOS == "windows" {
		content = "@exit /b 0\r\n"
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

// TestExecNativeHelper is invoked as a subprocess by TestExecNativeSubprocess.
func TestExecNativeHelper(t *testing.T) {
	if os.Getenv("DG_DISPATCH_TEST_HELPER") != "1" {
		return
	}
	if _, hasBypass := os.LookupEnv(dispatch.EnvBypass); hasBypass {
		fmt.Fprintln(os.Stdout, "BYPASS_PRESENT")
	} else {
		fmt.Fprintln(os.Stdout, "BYPASS_STRIPPED")
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "getwd: %v\n", err)
		os.Exit(2)
	}
	fmt.Fprintf(os.Stdout, "CWD=%s\n", cwd)
	if v := os.Getenv("DG_DISPATCH_EXIT_CODE"); v == "42" {
		os.Exit(42)
	}
	os.Exit(0)
}

func TestStripBypassEnv(t *testing.T) {
	input := []string{
		"PATH=/bin",
		dispatch.EnvBypass + "=1",
		dispatch.EnvGuarded + "=1",
		"NO_EQUALS_ENTRY",
		dispatch.EnvBypass + "=0",
	}
	orig := slices.Clone(input)

	got := dispatch.StripBypassEnv(input)

	if !slices.Equal(input, orig) {
		t.Fatalf("StripBypassEnv mutated input: got %v, want %v", input, orig)
	}
	want := []string{
		"PATH=/bin",
		dispatch.EnvGuarded + "=1",
		"NO_EQUALS_ENTRY",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("StripBypassEnv() = %v, want %v", got, want)
	}
	if empty := dispatch.StripBypassEnv(nil); len(empty) != 0 {
		t.Fatalf("StripBypassEnv(nil) = %v, want empty", empty)
	}
}

func TestResolveNativeBinaryRejectsInvalidTools(t *testing.T) {
	dir := t.TempDir()
	makeExecutable(t, dir, "git", 0o755)

	invalid := []string{"", ".", "..", "sub/git", `sub\git`, "git\x00bad"}
	for _, tool := range invalid {
		t.Run("invalid="+fmt.Sprintf("%q", tool), func(t *testing.T) {
			got, err := dispatch.ResolveNativeBinary(tool, dispatch.ResolveOptions{PathEnv: dir})
			if !errors.Is(err, dispatch.ErrNativeNotFound) {
				t.Fatalf("ResolveNativeBinary(%q) err = %v, want ErrNativeNotFound", tool, err)
			}
			if got != "" {
				t.Fatalf("ResolveNativeBinary(%q) path = %q, want empty", tool, got)
			}
		})
	}
}

func TestResolveNativeBinarySkipsShimSelfDuplicatesAndDirs(t *testing.T) {
	shimDir := t.TempDir()
	selfDir := t.TempDir()
	dirOnlyDir := t.TempDir()
	nonExecDir := t.TempDir()
	realDir := t.TempDir()

	makeExecutable(t, shimDir, "git", 0o755)
	selfPath := makeExecutable(t, selfDir, "git", 0o755)
	if err := os.Mkdir(filepath.Join(dirOnlyDir, "git"), 0o755); err != nil {
		t.Fatalf("mkdir git: %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(filepath.Join(nonExecDir, "git"), []byte("#!/bin/sh\n"), 0o644); err != nil {
			t.Fatalf("write non-exec git: %v", err)
		}
	}
	want := makeExecutable(t, realDir, "git", 0o755)

	sep := string(os.PathListSeparator)
	pathParts := []string{shimDir, shimDir, selfDir, dirOnlyDir}
	if runtime.GOOS != "windows" {
		pathParts = append(pathParts, nonExecDir)
	}
	pathParts = append(pathParts, realDir)

	got, err := dispatch.ResolveNativeBinary("git", dispatch.ResolveOptions{
		ShimDir:  shimDir,
		SelfPath: selfPath,
		PathEnv:  strings.Join(pathParts, sep),
	})
	if err != nil {
		t.Fatalf("ResolveNativeBinary() unexpected err = %v", err)
	}
	if got != want {
		t.Fatalf("ResolveNativeBinary() = %q, want %q", got, want)
	}
}

func TestResolveNativeBinaryNotFound(t *testing.T) {
	emptyDir := t.TempDir()
	got, err := dispatch.ResolveNativeBinary("git", dispatch.ResolveOptions{PathEnv: emptyDir})
	if !errors.Is(err, dispatch.ErrNativeNotFound) {
		t.Fatalf("ResolveNativeBinary() err = %v, want ErrNativeNotFound", err)
	}
	if got != "" {
		t.Fatalf("ResolveNativeBinary() = %q, want empty", got)
	}
}

func TestExecNativeRejectsNULBytesAndMissingBinary(t *testing.T) {
	var stderr bytes.Buffer
	if code := dispatch.ExecNative(dispatch.ExecOptions{Binary: "bin\x00x", Stderr: &stderr}); code != 1 {
		t.Fatalf("ExecNative NUL binary exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "NUL") {
		t.Fatalf("ExecNative NUL binary stderr = %q, want NUL message", stderr.String())
	}

	stderr.Reset()
	if code := dispatch.ExecNative(dispatch.ExecOptions{Binary: "echo", Argv: []string{"ok", "bad\x00arg"}, Stderr: &stderr}); code != 1 {
		t.Fatalf("ExecNative NUL arg exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "NUL") {
		t.Fatalf("ExecNative NUL arg stderr = %q, want NUL message", stderr.String())
	}

	stderr.Reset()
	missing := filepath.Join(t.TempDir(), "does-not-exist-bin")
	if code := dispatch.ExecNative(dispatch.ExecOptions{Binary: missing, Stderr: &stderr}); code != dispatch.ExitNotFound {
		t.Fatalf("ExecNative missing binary exit = %d, want %d", code, dispatch.ExitNotFound)
	}
}

func TestExecNativeSubprocessStripsBypassAndPropagatesExitCode(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	workDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	baseEnv := append(os.Environ(),
		"DG_DISPATCH_TEST_HELPER=1",
		dispatch.EnvBypass+"=1",
	)

	code := dispatch.ExecNative(dispatch.ExecOptions{
		Binary: exe,
		Argv:   []string{"-test.run=^TestExecNativeHelper$"},
		Cwd:    workDir,
		Env:    baseEnv,
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if code != 0 {
		t.Fatalf("ExecNative success exit = %d, want 0 (stderr=%s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "BYPASS_STRIPPED") {
		t.Fatalf("ExecNative stdout = %q, want BYPASS_STRIPPED", stdout.String())
	}
	if !strings.Contains(stdout.String(), "CWD="+workDir) {
		t.Fatalf("ExecNative stdout = %q, want CWD=%s", stdout.String(), workDir)
	}

	stdout.Reset()
	stderr.Reset()
	code = dispatch.ExecNative(dispatch.ExecOptions{
		Binary: exe,
		Argv:   []string{"-test.run=^TestExecNativeHelper$"},
		Cwd:    workDir,
		Env:    append(baseEnv, "DG_DISPATCH_EXIT_CODE=42"),
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if code != 42 {
		t.Fatalf("ExecNative exit code = %d, want 42 (stderr=%s)", code, stderr.String())
	}
}

func TestDispatchMissingNativeBinary(t *testing.T) {
	var stderr bytes.Buffer
	guardCalled := false
	execCalled := false

	code := dispatch.Dispatch(context.Background(), "git", []string{"status"}, dispatch.Options{
		PathEnv: t.TempDir(),
		Stderr:  &stderr,
		Guard: func(_ context.Context, _ argv.Classification, _ string, _ []string) ux.GuardVerdict {
			guardCalled = true
			return ux.GuardVerdict{Action: ux.GuardActionAllow}
		},
		Exec: func(_ dispatch.ExecOptions) int {
			execCalled = true
			return 0
		},
	})
	if code != dispatch.ExitNotFound {
		t.Fatalf("Dispatch() exit = %d, want %d", code, dispatch.ExitNotFound)
	}
	if guardCalled || execCalled {
		t.Fatalf("Dispatch() called guard=%v exec=%v on missing binary", guardCalled, execCalled)
	}
	if stderr.Len() == 0 {
		t.Fatalf("Dispatch() wrote empty stderr on missing binary")
	}
}

func TestDispatchFastPathUnguardedPassthrough(t *testing.T) {
	binDir := t.TempDir()
	wantBin := makeExecutable(t, binDir, "git", 0o755)

	cases := [][]string{
		{"status"},
		{"--version"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			guardCalled := false
			var gotExec dispatch.ExecOptions
			execCalled := false

			code := dispatch.Dispatch(context.Background(), "git", args, dispatch.Options{
				PathEnv: binDir,
				Cwd:     binDir,
				Env:     []string{"PATH=" + binDir, dispatch.EnvBypass + "=1"},
				Guard: func(_ context.Context, _ argv.Classification, _ string, _ []string) ux.GuardVerdict {
					guardCalled = true
					return ux.GuardVerdict{Action: ux.GuardActionDeny}
				},
				Exec: func(opts dispatch.ExecOptions) int {
					execCalled = true
					gotExec = opts
					return 0
				},
			})
			if code != 0 {
				t.Fatalf("Dispatch() exit = %d, want 0", code)
			}
			if guardCalled {
				t.Fatalf("Dispatch() unexpectedly called Guard for unguarded args %v", args)
			}
			if !execCalled {
				t.Fatalf("Dispatch() did not call Exec for unguarded args %v", args)
			}
			if gotExec.Binary != wantBin {
				t.Fatalf("Exec Binary = %q, want %q", gotExec.Binary, wantBin)
			}
			if !slices.Equal(gotExec.Argv, args) {
				t.Fatalf("Exec Argv = %v, want %v", gotExec.Argv, args)
			}
			if _, ok := envValue(gotExec.Env, dispatch.EnvBypass); ok {
				t.Fatalf("Exec Env still contains %s", dispatch.EnvBypass)
			}
		})
	}
}

func TestDispatchBypassAndRecursionGuards(t *testing.T) {
	binDir := t.TempDir()
	makeExecutable(t, binDir, "git", 0o755)

	cases := []struct {
		name        string
		env         []string
		wantGuarded bool
	}{
		{
			name:        "guarded_marker_skips_guard",
			env:         []string{"PATH=" + binDir, dispatch.EnvGuarded + "=1"},
			wantGuarded: true,
		},
		{
			name:        "bypass_marker_skips_guard_and_strips_bypass",
			env:         []string{"PATH=" + binDir, dispatch.EnvBypass + "=1"},
			wantGuarded: false,
		},
		{
			name:        "both_markers_strip_bypass_and_keep_guarded",
			env:         []string{"PATH=" + binDir, dispatch.EnvGuarded + "=1", dispatch.EnvBypass + "=1"},
			wantGuarded: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			guardCalled := false
			execCalled := false
			var gotEnv []string

			code := dispatch.Dispatch(context.Background(), "git", []string{"clone", "https://example.com/org/repo.git"}, dispatch.Options{
				PathEnv: binDir,
				Env:     tc.env,
				Guard: func(_ context.Context, _ argv.Classification, _ string, _ []string) ux.GuardVerdict {
					guardCalled = true
					return ux.GuardVerdict{Action: ux.GuardActionDeny}
				},
				Exec: func(opts dispatch.ExecOptions) int {
					execCalled = true
					gotEnv = opts.Env
					return 0
				},
			})
			if code != 0 {
				t.Fatalf("Dispatch() exit = %d, want 0", code)
			}
			if guardCalled {
				t.Fatalf("Dispatch() called Guard when marker was set")
			}
			if !execCalled {
				t.Fatalf("Dispatch() did not call Exec")
			}
			if _, ok := envValue(gotEnv, dispatch.EnvBypass); ok {
				t.Fatalf("child Env still contains %s", dispatch.EnvBypass)
			}
			val, hasGuarded := envValue(gotEnv, dispatch.EnvGuarded)
			if tc.wantGuarded && (!hasGuarded || val != "1") {
				t.Fatalf("child Env %s = %q (present=%v), want 1", dispatch.EnvGuarded, val, hasGuarded)
			}
		})
	}
}

func TestDispatchGuardedCommandRouting(t *testing.T) {
	binDir := t.TempDir()
	makeExecutable(t, binDir, "git", 0o755)
	makeExecutable(t, binDir, "npm", 0o755)
	makeExecutable(t, binDir, "npx", 0o755)

	t.Run("allow_executes_native", func(t *testing.T) {
		var gotCls argv.Classification
		var guardEnv []string
		execCalled := false

		code := dispatch.Dispatch(context.Background(), "git", []string{"clone", "https://example.com/org/repo.git"}, dispatch.Options{
			PathEnv: binDir,
			Env:     []string{"PATH=" + binDir, dispatch.EnvBypass + "=0"},
			Guard: func(_ context.Context, cls argv.Classification, _ string, env []string) ux.GuardVerdict {
				gotCls = cls
				guardEnv = env
				return ux.GuardVerdict{Action: ux.GuardActionAllow}
			},
			Exec: func(_ dispatch.ExecOptions) int {
				execCalled = true
				return 0
			},
		})
		if code != 0 {
			t.Fatalf("Dispatch() exit = %d, want 0", code)
		}
		if gotCls.ActionKind != argv.ActionClone {
			t.Fatalf("Guard ActionKind = %q, want %q", gotCls.ActionKind, argv.ActionClone)
		}
		if _, ok := envValue(guardEnv, dispatch.EnvBypass); ok {
			t.Fatalf("Guard env still contains %s", dispatch.EnvBypass)
		}
		if !execCalled {
			t.Fatalf("Dispatch() did not call Exec on allow verdict")
		}
	})

	t.Run("deny_blocks_exec_non_interactive", func(t *testing.T) {
		var gotCls argv.Classification
		execCalled := false

		code := dispatch.Dispatch(context.Background(), "npm", []string{"install", "pkg"}, dispatch.Options{
			PathEnv:             binDir,
			ForceNonInteractive: true,
			Env:                 []string{"PATH=" + binDir},
			Guard: func(_ context.Context, cls argv.Classification, _ string, _ []string) ux.GuardVerdict {
				gotCls = cls
				return ux.GuardVerdict{Action: ux.GuardActionDeny, Reason: "blocked by policy"}
			},
			Exec: func(_ dispatch.ExecOptions) int {
				execCalled = true
				return 0
			},
		})
		if code != ux.ExitGuardDeny {
			t.Fatalf("Dispatch() exit = %d, want %d", code, ux.ExitGuardDeny)
		}
		if gotCls.ActionKind != argv.ActionInstall {
			t.Fatalf("Guard ActionKind = %q, want %q", gotCls.ActionKind, argv.ActionInstall)
		}
		if execCalled {
			t.Fatalf("Dispatch() unexpectedly called Exec on deny verdict")
		}
	})

	t.Run("ask_blocks_exec_non_interactive", func(t *testing.T) {
		var gotCls argv.Classification
		execCalled := false

		code := dispatch.Dispatch(context.Background(), "npx", []string{"some-cli"}, dispatch.Options{
			PathEnv:             binDir,
			ForceNonInteractive: true,
			Env:                 []string{"PATH=" + binDir},
			Guard: func(_ context.Context, cls argv.Classification, _ string, _ []string) ux.GuardVerdict {
				gotCls = cls
				return ux.GuardVerdict{Action: ux.GuardActionAsk, Reason: "needs approval"}
			},
			Exec: func(_ dispatch.ExecOptions) int {
				execCalled = true
				return 0
			},
		})
		if code != ux.ExitGuardAskNonTTY {
			t.Fatalf("Dispatch() exit = %d, want %d", code, ux.ExitGuardAskNonTTY)
		}
		if gotCls.ActionKind != argv.ActionExec {
			t.Fatalf("Guard ActionKind = %q, want %q", gotCls.ActionKind, argv.ActionExec)
		}
		if execCalled {
			t.Fatalf("Dispatch() unexpectedly called Exec on ask non-TTY verdict")
		}
	})

	t.Run("force_guard_routes_unguarded_command", func(t *testing.T) {
		var gotCls argv.Classification
		guardCalled := false
		execCalled := false

		code := dispatch.Dispatch(context.Background(), "git", []string{"status"}, dispatch.Options{
			PathEnv:    binDir,
			ForceGuard: true,
			Env:        []string{"PATH=" + binDir},
			Guard: func(_ context.Context, cls argv.Classification, _ string, _ []string) ux.GuardVerdict {
				guardCalled = true
				gotCls = cls
				return ux.GuardVerdict{Action: ux.GuardActionAllow}
			},
			Exec: func(_ dispatch.ExecOptions) int {
				execCalled = true
				return 0
			},
		})
		if code != 0 {
			t.Fatalf("Dispatch() exit = %d, want 0", code)
		}
		if !guardCalled || !gotCls.Guarded || gotCls.ActionKind != argv.ActionExec {
			t.Fatalf("ForceGuard cls = %+v (guardCalled=%v), want guarded ActionExec", gotCls, guardCalled)
		}
		if len(gotCls.NormalizedCmd) == 0 {
			t.Fatalf("ForceGuard NormalizedCmd is empty")
		}
		if !execCalled {
			t.Fatalf("ForceGuard did not call Exec on allow")
		}
	})

	t.Run("nil_guard_returns_blocked_infra", func(t *testing.T) {
		var stderr bytes.Buffer
		execCalled := false

		code := dispatch.Dispatch(context.Background(), "git", []string{"clone", "https://example.com/org/repo.git"}, dispatch.Options{
			PathEnv: binDir,
			Env:     []string{"PATH=" + binDir},
			Stderr:  &stderr,
			Exec: func(_ dispatch.ExecOptions) int {
				execCalled = true
				return 0
			},
		})
		if code != ux.ExitBlockedInfra {
			t.Fatalf("Dispatch() exit = %d, want %d", code, ux.ExitBlockedInfra)
		}
		if execCalled {
			t.Fatalf("Dispatch() called Exec when Guard was nil")
		}
		if !strings.Contains(stderr.String(), "guard evaluator unavailable") {
			t.Fatalf("stderr = %q, want guard evaluator unavailable", stderr.String())
		}
	})

	t.Run("infra_error_returns_blocked_infra", func(t *testing.T) {
		execCalled := false

		code := dispatch.Dispatch(context.Background(), "git", []string{"clone", "https://example.com/org/repo.git"}, dispatch.Options{
			PathEnv: binDir,
			Env:     []string{"PATH=" + binDir},
			Guard: func(_ context.Context, _ argv.Classification, _ string, _ []string) ux.GuardVerdict {
				return ux.GuardVerdict{Action: ux.GuardActionDeny, InfraError: errors.New("backend unreachable")}
			},
			Exec: func(_ dispatch.ExecOptions) int {
				execCalled = true
				return 0
			},
		})
		if code != ux.ExitBlockedInfra {
			t.Fatalf("Dispatch() exit = %d, want %d", code, ux.ExitBlockedInfra)
		}
		if execCalled {
			t.Fatalf("Dispatch() called Exec on InfraError")
		}
	})
}
