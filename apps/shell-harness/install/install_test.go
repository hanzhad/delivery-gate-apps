package install

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/argv"
)

type fakePathEntry struct {
	value     string
	valueType string
}

type fakePathStore struct {
	entries  map[string]fakePathEntry
	writes   []string
	writeErr map[string]error
}

func newFakePathStore() *fakePathStore {
	return &fakePathStore{
		entries:  map[string]fakePathEntry{},
		writeErr: map[string]error{},
	}
}

func (f *fakePathStore) Read(scope string) (string, string, error) {
	e := f.entries[scope]
	return e.value, e.valueType, nil
}

func (f *fakePathStore) Write(scope, value, valueType string) error {
	f.writes = append(f.writes, scope+"="+value)
	if err := f.writeErr[scope]; err != nil {
		return err
	}
	f.entries[scope] = fakePathEntry{value: value, valueType: valueType}
	return nil
}

func writeFakeBinary(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir bin dir: %v", err)
	}
	bin := filepath.Join(dir, "shell-harness")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	return bin
}

func assertErrorCode(t *testing.T, err error, want string) {
	t.Helper()
	var ie *Error
	if !errors.As(err, &ie) || ie.Code != want {
		t.Fatalf("got err=%v, want Error{%s}", err, want)
	}
}

func TestInstallRequiresConfirmOwner(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "dg-home")
	m := &Manager{
		HomeDir:    home,
		UserHome:   filepath.Join(tmp, "user"),
		BinaryPath: writeFakeBinary(t, filepath.Join(tmp, "bin")),
		GOOS:       "linux",
	}

	_, err := m.Install(InstallOptions{})
	assertErrorCode(t, err, ErrOwnerConfirmationRequired)

	if _, statErr := os.Stat(filepath.Join(home, "shell-harness.json")); !os.IsNotExist(statErr) {
		t.Fatalf("manifest should not exist when ConfirmOwner is false")
	}
	if _, statErr := os.Stat(filepath.Join(home, "shims")); !os.IsNotExist(statErr) {
		t.Fatalf("shims dir should not exist when ConfirmOwner is false")
	}
}

func TestInstallStatusAndUninstallPOSIX(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "dg-home")
	userHome := filepath.Join(tmp, "user")
	profile := filepath.Join(userHome, ".bashrc")
	initial := "# keep-existing-profile\nexport LANG=C\n"
	if err := os.MkdirAll(userHome, 0o700); err != nil {
		t.Fatalf("mkdir userHome: %v", err)
	}
	if err := os.WriteFile(profile, []byte(initial), 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}

	m := &Manager{
		HomeDir:        home,
		UserHome:       userHome,
		BinaryPath:     writeFakeBinary(t, filepath.Join(tmp, "bin")),
		GOOS:           "linux",
		ProfileTargets: []string{profile},
		ExtraTools:     []string{"CustomTool"},
	}

	st, err := m.Status()
	if err != nil {
		t.Fatalf("Status before install: %v", err)
	}
	if st.State != StateNotInstalled {
		t.Fatalf("Status before install = %q, want %q", st.State, StateNotInstalled)
	}

	mf, err := m.Install(InstallOptions{ConfirmOwner: true})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	wantShimsDir := filepath.Join(home, "shims")
	if mf.State != StateInstalled || mf.ShimsDir != wantShimsDir {
		t.Fatalf("unexpected manifest: %+v", mf)
	}
	if mf.Shadowed || mf.Stale {
		t.Fatalf("expected clean install flags, got %+v", mf)
	}

	for _, tool := range append(argv.ManagedTools(), "customtool") {
		if !slices.Contains(mf.Shims, tool) {
			t.Fatalf("manifest missing shim %q: %v", tool, mf.Shims)
		}
		if _, statErr := os.Lstat(filepath.Join(wantShimsDir, tool)); statErr != nil {
			t.Fatalf("shim file missing for %q: %v", tool, statErr)
		}
	}

	rawProfile, err := os.ReadFile(profile)
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	text := string(rawProfile)
	if !strings.HasPrefix(text, initial) {
		t.Fatalf("existing profile content changed:\n%s", text)
	}
	if !strings.Contains(text, MarkerBegin) || !strings.Contains(text, MarkerEnd) || !strings.Contains(text, wantShimsDir) {
		t.Fatalf("profile missing marker or shims dir:\n%s", text)
	}

	st, err = m.Status()
	if err != nil {
		t.Fatalf("Status after install: %v", err)
	}
	if st.State != StateInstalled || st.ShimsDir != wantShimsDir || st.Stale || st.Shadowed {
		t.Fatalf("unexpected status after install: %+v", st)
	}

	if err := m.Uninstall(); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	afterProfile, err := os.ReadFile(profile)
	if err != nil {
		t.Fatalf("read profile after uninstall: %v", err)
	}
	if string(afterProfile) != initial {
		t.Fatalf("profile after uninstall = %q, want %q", string(afterProfile), initial)
	}
	for _, tool := range mf.Shims {
		if _, statErr := os.Lstat(filepath.Join(wantShimsDir, tool)); !os.IsNotExist(statErr) {
			t.Fatalf("shim %q should be removed after uninstall", tool)
		}
	}
	if _, statErr := os.Stat(filepath.Join(home, "shell-harness.json")); !os.IsNotExist(statErr) {
		t.Fatalf("manifest should be deleted after uninstall")
	}

	st, err = m.Status()
	if err != nil {
		t.Fatalf("Status after uninstall: %v", err)
	}
	if st.State != StateNotInstalled {
		t.Fatalf("Status after uninstall = %q, want %q", st.State, StateNotInstalled)
	}
}

func TestInstallRejectsInvalidToolsAndCorruptMarkers(t *testing.T) {
	t.Run("invalid extra tool", func(t *testing.T) {
		tmp := t.TempDir()
		m := &Manager{
			HomeDir:    filepath.Join(tmp, "dg-home"),
			UserHome:   filepath.Join(tmp, "user"),
			BinaryPath: writeFakeBinary(t, filepath.Join(tmp, "bin")),
			GOOS:       "linux",
			ExtraTools: []string{"../escape"},
		}
		_, err := m.Install(InstallOptions{ConfirmOwner: true})
		assertErrorCode(t, err, "INVALID_TOOL_NAME")
	})

	t.Run("corrupt profile marker", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "dg-home")
		userHome := filepath.Join(tmp, "user")
		profile := filepath.Join(userHome, ".zshrc")
		if err := os.MkdirAll(userHome, 0o700); err != nil {
			t.Fatalf("mkdir userHome: %v", err)
		}
		if err := os.WriteFile(profile, []byte(MarkerBegin+"\nexport PATH=/tmp:$PATH\n"), 0o600); err != nil {
			t.Fatalf("write corrupt profile: %v", err)
		}
		m := &Manager{
			HomeDir:        home,
			UserHome:       userHome,
			BinaryPath:     writeFakeBinary(t, filepath.Join(tmp, "bin")),
			GOOS:           "linux",
			ProfileTargets: []string{profile},
		}
		_, err := m.Install(InstallOptions{ConfirmOwner: true})
		assertErrorCode(t, err, ErrProfileMarkerCorrupt)
		if _, statErr := os.Stat(filepath.Join(home, "shims")); !os.IsNotExist(statErr) {
			t.Fatalf("shims dir should not be created when profile marker is corrupt")
		}
	})
}

func TestInstallWindowsPathStoreShadowedAndNoExecutionPolicyMutation(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "dg-home")
	userHome := filepath.Join(tmp, "user")
	psProfile := filepath.Join(userHome, "Documents", "PowerShell", "Microsoft.PowerShell_profile.ps1")
	gitBashProfile := filepath.Join(userHome, ".bash_profile")
	sysDir := filepath.Join(tmp, "sysbin")
	if err := os.MkdirAll(sysDir, 0o700); err != nil {
		t.Fatalf("mkdir sysDir: %v", err)
	}
	managed := argv.ManagedTools()
	if len(managed) == 0 {
		t.Fatalf("expected non-empty managed tools")
	}
	if err := os.WriteFile(filepath.Join(sysDir, managed[0]+".exe"), []byte("stub"), 0o755); err != nil {
		t.Fatalf("write shadowed exe: %v", err)
	}

	store := newFakePathStore()
	origHKCU := filepath.Join(tmp, "existing-user-bin")
	origHKLM := sysDir
	store.entries["hkcu"] = fakePathEntry{value: origHKCU, valueType: "REG_EXPAND_SZ"}
	store.entries["hklm"] = fakePathEntry{value: origHKLM, valueType: "REG_EXPAND_SZ"}

	m := &Manager{
		HomeDir:           home,
		UserHome:          userHome,
		BinaryPath:        writeFakeBinary(t, filepath.Join(tmp, "bin")),
		GOOS:              "windows",
		ProfileTargets:    []string{psProfile},
		GitBashProfiles:   []string{gitBashProfile},
		PathStore:         store,
		SystemPathEntries: func() []string { return []string{sysDir} },
	}

	mf, err := m.Install(InstallOptions{ConfirmOwner: true})
	if err != nil {
		t.Fatalf("Install (windows) failed: %v", err)
	}
	if !mf.Shadowed || !slices.Contains(mf.Warnings, WarnShadowedBySystemPath) {
		t.Fatalf("expected SHADOWED_BY_SYSTEM_PATH warning, got %+v", mf)
	}
	if mf.WindowsUserPath == nil || mf.WindowsUserPath.Value != origHKCU {
		t.Fatalf("expected hkcu backup %q, got %+v", origHKCU, mf.WindowsUserPath)
	}
	if mf.WindowsSystemPath != nil {
		t.Fatalf("expected hklm to remain untouched, got %+v", mf.WindowsSystemPath)
	}
	wantShimsDir := filepath.Join(home, "shims")
	if got := store.entries["hkcu"].value; !strings.HasPrefix(got, wantShimsDir+";") {
		t.Fatalf("expected shims dir prepended to hkcu PATH, got %q", got)
	}
	if store.entries["hklm"].value != origHKLM {
		t.Fatalf("hklm PATH changed unexpectedly: %q", store.entries["hklm"].value)
	}
	for _, w := range store.writes {
		sanitized := strings.ReplaceAll(w, tmp, "")
		if strings.Contains(strings.ToLower(sanitized), "executionpolicy") {
			t.Fatalf("unexpected ExecutionPolicy mutation: %q", w)
		}
	}

	st, err := m.Status()
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if !st.Shadowed || !slices.Contains(st.Warnings, WarnShadowedBySystemPath) {
		t.Fatalf("expected shadowed status, got %+v", st)
	}

	rawGitBash, err := os.ReadFile(gitBashProfile)
	if err != nil {
		t.Fatalf("read git bash profile: %v", err)
	}
	if !strings.Contains(string(rawGitBash), ToMSYSPath(wantShimsDir)) {
		t.Fatalf("git bash profile missing MSYS shims path:\n%s", string(rawGitBash))
	}

	if err := m.Uninstall(); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if got := store.entries["hkcu"].value; got != origHKCU {
		t.Fatalf("hkcu not restored: got %q, want %q", got, origHKCU)
	}
}

func TestInstallAndUninstallElevationAndRollback(t *testing.T) {
	t.Run("elevated path requires elevation", func(t *testing.T) {
		tmp := t.TempDir()
		m := &Manager{
			HomeDir:    filepath.Join(tmp, "dg-home"),
			UserHome:   filepath.Join(tmp, "user"),
			BinaryPath: writeFakeBinary(t, filepath.Join(tmp, "bin")),
			GOOS:       "windows",
			IsElevated: func() bool { return false },
		}
		_, err := m.Install(InstallOptions{ConfirmOwner: true, ElevatedPath: true})
		assertErrorCode(t, err, ErrElevationRequired)

		err = m.UninstallWithOptions(UninstallOptions{ElevatedPath: true})
		assertErrorCode(t, err, ErrElevationRequired)
	})

	t.Run("elevate system path delegates", func(t *testing.T) {
		tmp := t.TempDir()
		var gotArgs [][]string
		m := &Manager{
			HomeDir:    filepath.Join(tmp, "dg-home"),
			UserHome:   filepath.Join(tmp, "user"),
			BinaryPath: writeFakeBinary(t, filepath.Join(tmp, "bin")),
			GOOS:       "windows",
			IsElevated: func() bool { return false },
			ElevateSelf: func(_ string, args []string) error {
				gotArgs = append(gotArgs, slices.Clone(args))
				return nil
			},
		}
		if _, err := m.Install(InstallOptions{ConfirmOwner: true, ElevateSystemPath: true, NoProfile: true}); err != nil {
			t.Fatalf("Install ElevateSystemPath failed: %v", err)
		}
		if err := m.UninstallWithOptions(UninstallOptions{ElevateSystemPath: true}); err != nil {
			t.Fatalf("Uninstall ElevateSystemPath failed: %v", err)
		}
		if len(gotArgs) != 2 || gotArgs[0][0] != "install" || gotArgs[1][0] != "uninstall" {
			t.Fatalf("unexpected ElevateSelf calls: %v", gotArgs)
		}
	})

	t.Run("rollback on manifest failure restores state", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "dg-home")
		userHome := filepath.Join(tmp, "user")
		profile := filepath.Join(userHome, ".bashrc")
		origProfile := "export PATH=/bin\n"
		if err := os.MkdirAll(userHome, 0o700); err != nil {
			t.Fatalf("mkdir userHome: %v", err)
		}
		if err := os.WriteFile(profile, []byte(origProfile), 0o600); err != nil {
			t.Fatalf("write profile: %v", err)
		}
		store := newFakePathStore()
		store.entries["hkcu"] = fakePathEntry{value: "orig-path", valueType: "REG_EXPAND_SZ"}

		m := &Manager{
			HomeDir:        home,
			UserHome:       userHome,
			BinaryPath:     writeFakeBinary(t, filepath.Join(tmp, "bin")),
			GOOS:           "windows",
			ProfileTargets: []string{profile},
			PathStore:      store,
			Faults:         &FaultInjector{FailStep: "manifest"},
		}
		if _, err := m.Install(InstallOptions{ConfirmOwner: true}); err == nil {
			t.Fatalf("expected error from injected manifest failure")
		}
		gotProfile, _ := os.ReadFile(profile)
		if string(gotProfile) != origProfile {
			t.Fatalf("profile not rolled back: got %q, want %q", string(gotProfile), origProfile)
		}
		if store.entries["hkcu"].value != "orig-path" {
			t.Fatalf("hkcu not rolled back: got %q", store.entries["hkcu"].value)
		}
		if _, statErr := os.Stat(filepath.Join(home, "shell-harness.json")); !os.IsNotExist(statErr) {
			t.Fatalf("manifest should not exist after rollback")
		}
	})

	t.Run("hklm permission error reports elevation required", func(t *testing.T) {
		tmp := t.TempDir()
		store := newFakePathStore()
		store.writeErr["hklm"] = os.ErrPermission
		m := &Manager{
			HomeDir:    filepath.Join(tmp, "dg-home"),
			UserHome:   filepath.Join(tmp, "user"),
			BinaryPath: writeFakeBinary(t, filepath.Join(tmp, "bin")),
			GOOS:       "windows",
			PathStore:  store,
		}
		_, err := m.Install(InstallOptions{ConfirmOwner: true, SystemPath: true})
		assertErrorCode(t, err, ErrElevationRequired)
	})
}

func TestUninstallPartialRollback(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "dg-home")
	store := newFakePathStore()
	store.entries["hkcu"] = fakePathEntry{value: "orig", valueType: "REG_EXPAND_SZ"}
	m := &Manager{
		HomeDir:    home,
		UserHome:   filepath.Join(tmp, "user"),
		BinaryPath: writeFakeBinary(t, filepath.Join(tmp, "bin")),
		GOOS:       "windows",
		PathStore:  store,
	}
	if _, err := m.Install(InstallOptions{ConfirmOwner: true, NoProfile: true}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	m.Faults = &FaultInjector{FailRemoveScope: "hkcu"}
	err := m.Uninstall()
	assertErrorCode(t, err, ErrRollbackPartial)

	st, stErr := m.Status()
	if stErr != nil {
		t.Fatalf("Status after partial rollback: %v", stErr)
	}
	if st.State != StatePartialRollback {
		t.Fatalf("Status state = %q, want %q", st.State, StatePartialRollback)
	}
}

func TestRefreshShimsUpdatesRemovesObsoleteAndDetectsStale(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "dg-home")
	bin := writeFakeBinary(t, filepath.Join(tmp, "bin"))
	m := &Manager{
		HomeDir:    home,
		UserHome:   filepath.Join(tmp, "user"),
		BinaryPath: bin,
		GOOS:       "linux",
		ExtraTools: []string{"extratool"},
	}
	if _, err := m.Install(InstallOptions{ConfirmOwner: true, NoProfile: true}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	m.ExtraTools = nil
	res, err := m.RefreshShims()
	if err != nil {
		t.Fatalf("RefreshShims failed: %v", err)
	}
	if len(res.Stale) != 0 || len(res.Updated) == 0 {
		t.Fatalf("unexpected RefreshShims result: %+v", res)
	}
	if _, statErr := os.Lstat(filepath.Join(home, "shims", "extratool")); !os.IsNotExist(statErr) {
		t.Fatalf("obsolete extra tool shim should be removed")
	}

	m.Faults = &FaultInjector{
		ReplaceFn: func(_, _ string) error {
			return errors.New("shim busy")
		},
	}
	res, err = m.RefreshShims()
	if err != nil {
		t.Fatalf("RefreshShims with busy shim returned error: %v", err)
	}
	if len(res.Stale) == 0 {
		t.Fatalf("expected stale shims when ReplaceFn fails")
	}
	st, err := m.Status()
	if err != nil {
		t.Fatalf("Status after stale refresh: %v", err)
	}
	if !st.Stale || !slices.Contains(st.Warnings, WarnShimsStale) {
		t.Fatalf("expected stale status with %s warning, got %+v", WarnShimsStale, st)
	}

	m.Faults = nil
	res, err = m.RefreshShims()
	if err != nil {
		t.Fatalf("RefreshShims recovery failed: %v", err)
	}
	if len(res.Stale) != 0 {
		t.Fatalf("expected no stale shims after recovery, got %+v", res)
	}
	st, err = m.Status()
	if err != nil {
		t.Fatalf("Status after recovery: %v", err)
	}
	if st.Stale || slices.Contains(st.Warnings, WarnShimsStale) {
		t.Fatalf("expected stale warning cleared after recovery, got %+v", st)
	}
}
