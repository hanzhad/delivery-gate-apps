package install

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func mustPerm(t *testing.T, p string) os.FileMode {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat %s: %v", p, err)
	}
	return st.Mode().Perm()
}

func runBinaryPermLifecycle(t *testing.T, mode os.FileMode) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "dg")
	userHome := filepath.Join(root, "user")
	binA := writeFakeBinary(t, root, "harness-a", "BIN_A_PERM")
	binB := writeFakeBinary(t, root, "harness-b", "BIN_B_PERM")
	if err := os.Chmod(binA, mode); err != nil {
		t.Fatalf("chmod binA %o: %v", mode, err)
	}
	if err := os.Chmod(binB, mode); err != nil {
		t.Fatalf("chmod binB %o: %v", mode, err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(binA, 0o755)
		_ = os.Chmod(binB, 0o755)
	})

	wantA := mustPerm(t, binA)
	wantB := mustPerm(t, binB)
	if runtime.GOOS != "windows" && (wantA != mode || wantB != mode) {
		t.Fatalf("initial perms = (%o, %o), want (%o, %o)", wantA, wantB, mode, mode)
	}

	assertPerms := func(stage string) {
		t.Helper()
		if got := mustPerm(t, binA); got != wantA {
			t.Fatalf("%s: binA perm = %o, want %o", stage, got, wantA)
		}
		if got := mustPerm(t, binB); got != wantB {
			t.Fatalf("%s: binB perm = %o, want %o", stage, got, wantB)
		}
	}

	m := &Manager{
		HomeDir:    home,
		UserHome:   userHome,
		BinaryPath: binA,
		GOOS:       "windows",
		IsElevated: func() bool { return false },
	}

	if _, err := m.Install(InstallOptions{
		ConfirmOwner: true,
		ExtraTools:   []string{"permtool"},
	}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	assertPerms("after Install")

	// Rolled-back reinstall with distinct binB must not alter binA or binB perms.
	m.BinaryPath = binB
	if _, err := m.Install(InstallOptions{
		ConfirmOwner: true,
		ExtraTools:   []string{"permtool"},
		FailStep:     "manifest",
	}); err == nil {
		t.Fatalf("expected FailStep=manifest reinstall to fail")
	}
	assertPerms("after rolled-back reinstall")

	// RefreshShims to binB must not alter binA or binB perms.
	if err := m.RefreshShims([]string{"permtool"}); err != nil {
		t.Fatalf("RefreshShims failed: %v", err)
	}
	assertPerms("after RefreshShims")

	// Uninstall with empty BinaryPath must not alter binA or binB perms.
	m.BinaryPath = ""
	if err := m.Uninstall(); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	assertPerms("after Uninstall")
}

func TestShimLifecyclePreservesWritableBinaryPermissions(t *testing.T) {
	runBinaryPermLifecycle(t, 0o755)
}

func TestShimLifecyclePreservesReadOnlyBinaryPermissions(t *testing.T) {
	runBinaryPermLifecycle(t, 0o555)
}

func TestShimLifecyclePreservesBinaryMarkedReadOnlyAfterInstall(t *testing.T) {
	t.Run("uninstall", func(t *testing.T) {
		root := t.TempDir()
		binA := writeFakeBinary(t, root, "harness-a", "BIN_A_RO")
		t.Cleanup(func() { _ = os.Chmod(binA, 0o755) })

		m := &Manager{
			HomeDir:    filepath.Join(root, "dg"),
			UserHome:   filepath.Join(root, "user"),
			BinaryPath: binA,
			GOOS:       "windows",
			IsElevated: func() bool { return false },
		}
		if _, err := m.Install(InstallOptions{
			ConfirmOwner: true,
			ExtraTools:   []string{"permtool"},
		}); err != nil {
			t.Fatalf("Install failed: %v", err)
		}
		if err := os.Chmod(binA, 0o555); err != nil {
			t.Fatalf("chmod binA 0555: %v", err)
		}
		if err := m.Uninstall(); err != nil {
			t.Fatalf("Uninstall failed: %v", err)
		}
		if got := mustPerm(t, binA); got&0o200 != 0 {
			t.Fatalf("binA became writable after Uninstall: perm=%o", got)
		}
	})

	t.Run("refresh", func(t *testing.T) {
		root := t.TempDir()
		binA := writeFakeBinary(t, root, "harness-a", "BIN_A_RO")
		binB := writeFakeBinary(t, root, "harness-b", "BIN_B_RW")
		t.Cleanup(func() { _ = os.Chmod(binA, 0o755) })
		wantB := mustPerm(t, binB)

		m := &Manager{
			HomeDir:    filepath.Join(root, "dg"),
			UserHome:   filepath.Join(root, "user"),
			BinaryPath: binA,
			GOOS:       "windows",
			IsElevated: func() bool { return false },
		}
		if _, err := m.Install(InstallOptions{
			ConfirmOwner: true,
			ExtraTools:   []string{"permtool"},
		}); err != nil {
			t.Fatalf("Install failed: %v", err)
		}
		if err := os.Chmod(binA, 0o555); err != nil {
			t.Fatalf("chmod binA 0555: %v", err)
		}
		m.BinaryPath = binB
		if err := m.RefreshShims([]string{"permtool"}); err != nil {
			t.Fatalf("RefreshShims failed: %v", err)
		}
		if got := mustPerm(t, binA); got&0o200 != 0 {
			t.Fatalf("binA became writable after RefreshShims: perm=%o", got)
		}
		if got := mustPerm(t, binB); got != wantB {
			t.Fatalf("binB perm after RefreshShims = %o, want %o", got, wantB)
		}
	})
}
