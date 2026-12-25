package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type fakePathStore struct {
	values   map[string]string
	types    map[string]string
	writes   []string
	writeErr error
	failOn   string
}

func newFakePathStore(userVal, sysVal string) *fakePathStore {
	return &fakePathStore{
		values: map[string]string{
			"hkcu": userVal,
			"hklm": sysVal,
		},
		types: map[string]string{
			"hkcu": "REG_EXPAND_SZ",
			"hklm": "REG_EXPAND_SZ",
		},
	}
}

func (f *fakePathStore) Read(scope string) (string, string, error) {
	vt := f.types[scope]
	if vt == "" {
		vt = "REG_EXPAND_SZ"
	}
	return f.values[scope], vt, nil
}

func (f *fakePathStore) Write(scope, value, valueType string) error {
	f.writes = append(f.writes, scope+"="+value)
	if f.writeErr != nil && (f.failOn == "" || f.failOn == scope) {
		return f.writeErr
	}
	f.values[scope] = value
	if valueType != "" {
		f.types[scope] = valueType
	}
	return nil
}

func requireErrorCode(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error code %q, got nil", wantCode)
	}
	var ie *Error
	if !errors.As(err, &ie) {
		t.Fatalf("expected *Error with code %q, got %T: %v", wantCode, err, err)
	}
	if ie.Code != wantCode {
		t.Fatalf("error code = %q, want %q (err=%v)", ie.Code, wantCode, err)
	}
}

func writeFakeBinary(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake binary %s: %v", name, err)
	}
	return p
}

func writeFakeSystemTool(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir sys dir: %v", err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("sys"), 0o755); err != nil {
		t.Fatalf("write system tool %s: %v", name, err)
	}
}

func readManifestFile(t *testing.T, homeDir string) (Manifest, []byte) {
	t.Helper()
	p := filepath.Join(homeDir, ManifestName)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read manifest %s: %v", p, err)
	}
	var mf Manifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal manifest: %v\nraw=%s", err, string(raw))
	}
	return mf, raw
}

func assertNoExecutionPolicy(t *testing.T, content, tempRoot, label string) {
	t.Helper()
	sanitized := strings.ReplaceAll(content, tempRoot, "<TMP>")
	if strings.Contains(strings.ToLower(sanitized), "executionpolicy") {
		t.Fatalf("%s must not reference ExecutionPolicy:\n%s", label, sanitized)
	}
}

func containsString(items []string, want string) bool {
	for _, it := range items {
		if it == want {
			return true
		}
	}
	return false
}

func TestInstallRequiresOwnerConfirmation(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "dg")
	binA := writeFakeBinary(t, root, "harness-a", "BIN_A")

	m := &Manager{
		HomeDir:    home,
		UserHome:   filepath.Join(root, "user"),
		BinaryPath: binA,
		GOOS:       runtime.GOOS,
	}

	_, err := m.Install(InstallOptions{ConfirmOwner: false})
	requireErrorCode(t, err, ErrOwnerConfirmRequired)

	if _, statErr := os.Stat(filepath.Join(home, ShimsDirName)); !os.IsNotExist(statErr) {
		t.Fatalf("shims dir should not be created without owner confirmation")
	}
	if _, statErr := os.Stat(filepath.Join(home, ManifestName)); !os.IsNotExist(statErr) {
		t.Fatalf("manifest should not be created without owner confirmation")
	}
}

func TestInstallUninstallStatusLifecycle(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "dg")
	userHome := filepath.Join(root, "user")
	sysDir := filepath.Join(root, "sysbin")
	binA := writeFakeBinary(t, root, "harness-a", "BIN_A_CONTENT")
	writeFakeSystemTool(t, sysDir, "mytool")

	profile := filepath.Join(userHome, ".bashrc")
	if err := os.MkdirAll(userHome, 0o700); err != nil {
		t.Fatalf("mkdir userHome: %v", err)
	}
	initialProfile := "# user rc\nalias ll='ls -la'\n"
	if err := os.WriteFile(profile, []byte(initialProfile), 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}

	ps := newFakePathStore(sysDir, sysDir)
	m := &Manager{
		HomeDir:    home,
		UserHome:   userHome,
		BinaryPath: binA,
		GOOS:       "windows",
		EnvPath:    sysDir,
		Profiles:   []string{profile},
		PathStore:  ps,
		IsElevated: func() bool { return false },
	}

	st0, err := m.Status()
	if err != nil {
		t.Fatalf("Status before install: %v", err)
	}
	if st0.Installed || st0.State != StateNotInstalled {
		t.Fatalf("Status before install = %+v, want installed=false state=%q", st0, StateNotInstalled)
	}

	res, err := m.Install(InstallOptions{
		ConfirmOwner: true,
		ExtraTools:   []string{"mytool"},
		Scope:        "hkcu",
	})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if !res.OK || res.State != StateInstalled {
		t.Fatalf("Install result = %+v, want ok=true state=%q", res, StateInstalled)
	}
	if !containsString(res.Warnings, WarnShadowedBySystemPath) {
		t.Fatalf("expected %q warning in Install result, got %v", WarnShadowedBySystemPath, res.Warnings)
	}
	if !containsString(res.Shadowed, "mytool") {
		t.Fatalf("expected mytool in Shadowed, got %v", res.Shadowed)
	}

	shimsDir := filepath.Join(home, ShimsDirName)
	shimPath := filepath.Join(shimsDir, "mytool")
	if _, err := os.Lstat(shimPath); err != nil {
		t.Fatalf("expected shim %s to exist: %v", shimPath, err)
	}

	profAfter, err := os.ReadFile(profile)
	if err != nil {
		t.Fatalf("read profile after install: %v", err)
	}
	profText := string(profAfter)
	if !strings.Contains(profText, MarkerBegin) || !strings.Contains(profText, MarkerEnd) {
		t.Fatalf("profile missing markers:\n%s", profText)
	}
	assertNoExecutionPolicy(t, profText, root, "profile")

	mf, mfRaw := readManifestFile(t, home)
	assertNoExecutionPolicy(t, string(mfRaw), root, "manifest")
	if mf.WindowsUserPath == nil || mf.WindowsUserPath.Value != sysDir {
		t.Fatalf("manifest WindowsUserPath backup = %+v, want value %q", mf.WindowsUserPath, sysDir)
	}

	st1, err := m.Status()
	if err != nil {
		t.Fatalf("Status after install: %v", err)
	}
	if !st1.Installed || st1.State != StateInstalled || st1.Stale {
		t.Fatalf("Status after install = %+v, want installed=true state=%q stale=false", st1, StateInstalled)
	}
	if !containsString(st1.Warnings, WarnShadowedBySystemPath) {
		t.Fatalf("expected %q warning in Status, got %v", WarnShadowedBySystemPath, st1.Warnings)
	}

	if err := m.Uninstall(); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ManifestName)); !os.IsNotExist(err) {
		t.Fatalf("manifest should be removed after uninstall")
	}
	if _, err := os.Lstat(shimPath); !os.IsNotExist(err) {
		t.Fatalf("shim should be removed after uninstall")
	}
	profRestored, err := os.ReadFile(profile)
	if err != nil {
		t.Fatalf("read profile after uninstall: %v", err)
	}
	if string(profRestored) != initialProfile {
		t.Fatalf("profile after uninstall = %q, want %q", string(profRestored), initialProfile)
	}
	if got := ps.values["hkcu"]; got != sysDir {
		t.Fatalf("PathStore hkcu after uninstall = %q, want %q", got, sysDir)
	}

	st2, err := m.Status()
	if err != nil {
		t.Fatalf("Status after uninstall: %v", err)
	}
	if st2.Installed || st2.State != StateNotInstalled {
		t.Fatalf("Status after uninstall = %+v, want installed=false state=%q", st2, StateNotInstalled)
	}
}

func TestInstallRejectsInvalidExtraToolsAndCorruptProfile(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "dg")
	userHome := filepath.Join(root, "user")
	binA := writeFakeBinary(t, root, "harness-a", "BIN_A")

	for _, bad := range []string{"", "../escape", "bad/name", "has space"} {
		m := &Manager{
			HomeDir:    home,
			UserHome:   userHome,
			BinaryPath: binA,
			GOOS:       runtime.GOOS,
		}
		_, err := m.Install(InstallOptions{
			ConfirmOwner: true,
			ExtraTools:   []string{bad},
		})
		requireErrorCode(t, err, ErrInvalidToolName)
	}

	if err := os.MkdirAll(userHome, 0o700); err != nil {
		t.Fatalf("mkdir userHome: %v", err)
	}
	corruptProfile := filepath.Join(userHome, ".bashrc")
	corruptBody := MarkerBegin + "\nexport PATH=/opt/shims:$PATH\n"
	if err := os.WriteFile(corruptProfile, []byte(corruptBody), 0o600); err != nil {
		t.Fatalf("write corrupt profile: %v", err)
	}

	m := &Manager{
		HomeDir:    home,
		UserHome:   userHome,
		BinaryPath: binA,
		GOOS:       runtime.GOOS,
		Profiles:   []string{corruptProfile},
	}
	_, err := m.Install(InstallOptions{ConfirmOwner: true})
	requireErrorCode(t, err, ErrProfileMarkerCorrupt)

	after, err := os.ReadFile(corruptProfile)
	if err != nil {
		t.Fatalf("read corrupt profile: %v", err)
	}
	if string(after) != corruptBody {
		t.Fatalf("corrupt profile was mutated on rejected install")
	}
	if _, err := os.Stat(filepath.Join(home, ManifestName)); !os.IsNotExist(err) {
		t.Fatalf("manifest should not be created when profile marker is corrupt")
	}
}

func TestStatusDetectsStaleShims(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "dg")
	binA := writeFakeBinary(t, root, "harness-a", "BIN_A")

	m := &Manager{
		HomeDir:    home,
		UserHome:   filepath.Join(root, "user"),
		BinaryPath: binA,
		GOOS:       runtime.GOOS,
	}
	if _, err := m.Install(InstallOptions{
		ConfirmOwner: true,
		ExtraTools:   []string{"toolone"},
	}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	shimPath := filepath.Join(home, ShimsDirName, "toolone")
	if err := os.Remove(shimPath); err != nil {
		t.Fatalf("remove shim: %v", err)
	}

	st, err := m.Status()
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if !st.Installed || !st.Stale {
		t.Fatalf("Status = %+v, want installed=true stale=true", st)
	}
	if !containsString(st.Warnings, WarnShimsStale) {
		t.Fatalf("expected %q warning, got %v", WarnShimsStale, st.Warnings)
	}
}

func TestInstallWindowsHKLMRequiresElevation(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "dg")
	binA := writeFakeBinary(t, root, "harness-a", "BIN_A")
	ps := newFakePathStore("user-orig", "sys-orig")

	m := &Manager{
		HomeDir:    home,
		UserHome:   filepath.Join(root, "user"),
		BinaryPath: binA,
		GOOS:       "windows",
		PathStore:  ps,
		IsElevated: func() bool { return false },
	}

	_, err := m.Install(InstallOptions{
		ConfirmOwner: true,
		Scope:        "hklm",
	})
	requireErrorCode(t, err, ErrElevationRequired)

	if len(ps.writes) != 0 {
		t.Fatalf("PathStore must not be mutated without elevation, writes=%v", ps.writes)
	}
	if _, err := os.Stat(filepath.Join(home, ManifestName)); !os.IsNotExist(err) {
		t.Fatalf("manifest should not be created when elevation is required")
	}
}

func TestUninstallWithOptionsPartialRollback(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "dg")
	binA := writeFakeBinary(t, root, "harness-a", "BIN_A")
	ps := newFakePathStore("orig-user", "orig-sys")

	m := &Manager{
		HomeDir:    home,
		UserHome:   filepath.Join(root, "user"),
		BinaryPath: binA,
		GOOS:       "windows",
		PathStore:  ps,
		IsElevated: func() bool { return false },
	}
	if _, err := m.Install(InstallOptions{
		ConfirmOwner: true,
		Scope:        "hkcu",
	}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	ps.writeErr = errors.New("registry write denied")
	ps.failOn = "hkcu"
	err := m.UninstallWithOptions(UninstallOptions{ConfirmOwner: true})
	requireErrorCode(t, err, ErrRollbackPartial)

	st, statusErr := m.Status()
	if statusErr != nil {
		t.Fatalf("Status after partial rollback: %v", statusErr)
	}
	if st.State != StatePartialRollback {
		t.Fatalf("Status.State = %q, want %q", st.State, StatePartialRollback)
	}
}

func TestPartialReinstallPreservesPriorManifestEntries(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "dg")
	userHome := filepath.Join(root, "user")
	binA := writeFakeBinary(t, root, "harness-a", "BIN_A")

	if err := os.MkdirAll(userHome, 0o700); err != nil {
		t.Fatalf("mkdir userHome: %v", err)
	}
	profA := filepath.Join(userHome, ".bashrc")
	profB := filepath.Join(userHome, ".zshrc")
	gitBashA := filepath.Join(userHome, ".bash_profile")
	for _, p := range []string{profA, profB, gitBashA} {
		if err := os.WriteFile(p, []byte("# init\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	ps := newFakePathStore("user-bk", "sys-bk")
	m1 := &Manager{
		HomeDir:    home,
		UserHome:   userHome,
		BinaryPath: binA,
		GOOS:       "windows",
		Profiles:   []string{profA},
		GitBash:    []string{gitBashA},
		PathStore:  ps,
		IsElevated: func() bool { return true },
	}
	if _, err := m1.Install(InstallOptions{ConfirmOwner: true, Scope: "hklm"}); err != nil {
		t.Fatalf("initial hklm install failed: %v", err)
	}
	if _, err := m1.Install(InstallOptions{ConfirmOwner: true, Scope: "hkcu"}); err != nil {
		t.Fatalf("initial hkcu install failed: %v", err)
	}

	// Partial reinstall adds profB and omits GitBash and hklm scope.
	m2 := &Manager{
		HomeDir:    home,
		UserHome:   userHome,
		BinaryPath: binA,
		GOOS:       "windows",
		Profiles:   []string{profB},
		PathStore:  ps,
		IsElevated: func() bool { return false },
	}
	if _, err := m2.Install(InstallOptions{ConfirmOwner: true, Scope: "hkcu"}); err != nil {
		t.Fatalf("partial reinstall failed: %v", err)
	}

	mf, _ := readManifestFile(t, home)
	if !containsString(mf.Profiles, profA) || !containsString(mf.Profiles, profB) {
		t.Fatalf("manifest Profiles = %v, want both %s and %s", mf.Profiles, profA, profB)
	}
	if !containsString(mf.GitBashProfiles, gitBashA) {
		t.Fatalf("manifest GitBashProfiles = %v, want preserved %s", mf.GitBashProfiles, gitBashA)
	}
	if mf.WindowsUserPath == nil || mf.WindowsUserPath.Value != "user-bk" {
		t.Fatalf("manifest WindowsUserPath = %+v, want preserved backup %q", mf.WindowsUserPath, "user-bk")
	}
	if mf.WindowsSystemPath == nil || mf.WindowsSystemPath.Value != "sys-bk" {
		t.Fatalf("manifest WindowsSystemPath = %+v, want preserved backup %q", mf.WindowsSystemPath, "sys-bk")
	}
}

func TestReinstallCorruptManifestFailsCleanly(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "dg")
	userHome := filepath.Join(root, "user")
	binA := writeFakeBinary(t, root, "harness-a", "BIN_A")

	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	corruptRaw := []byte("{corrupt-json")
	mfPath := filepath.Join(home, ManifestName)
	if err := os.WriteFile(mfPath, corruptRaw, 0o600); err != nil {
		t.Fatalf("write corrupt manifest: %v", err)
	}

	m := &Manager{
		HomeDir:    home,
		UserHome:   userHome,
		BinaryPath: binA,
		GOOS:       runtime.GOOS,
	}
	_, err := m.Install(InstallOptions{ConfirmOwner: true})
	requireErrorCode(t, err, ErrManifestCorrupt)

	afterRaw, err := os.ReadFile(mfPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if !bytes.Equal(afterRaw, corruptRaw) {
		t.Fatalf("corrupt manifest bytes were altered: got %q, want %q", string(afterRaw), string(corruptRaw))
	}
}

func TestAtomicRollbackOnManifestFailure(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "dg")
	userHome := filepath.Join(root, "user")
	binABytes := "BIN_A_UNIQUE_BYTES_V1"
	binBBytes := "BIN_B_UNIQUE_BYTES_V2"
	binA := writeFakeBinary(t, root, "harness-a", binABytes)
	binB := writeFakeBinary(t, root, "harness-b", binBBytes)

	if err := os.MkdirAll(userHome, 0o700); err != nil {
		t.Fatalf("mkdir userHome: %v", err)
	}
	profA := filepath.Join(userHome, ".bashrc")
	if err := os.WriteFile(profA, []byte("# original profile\n"), 0o600); err != nil {
		t.Fatalf("write profA: %v", err)
	}
	profNew := filepath.Join(userHome, ".new_profile")

	bkPath := "orig-bk-path"
	curPath := "pre-attempt-cur-path"
	ps := newFakePathStore(bkPath, "")

	// Initial install with binA.
	m1 := &Manager{
		HomeDir:    home,
		UserHome:   userHome,
		BinaryPath: binA,
		GOOS:       "windows",
		Profiles:   []string{profA},
		PathStore:  ps,
		IsElevated: func() bool { return false },
	}
	if _, err := m1.Install(InstallOptions{
		ConfirmOwner: true,
		ExtraTools:   []string{"toolx"},
		Scope:        "hkcu",
	}); err != nil {
		t.Fatalf("initial install failed: %v", err)
	}

	// Capture pre-attempt state and simulate live PATH drift to curPath.
	ps.values["hkcu"] = curPath
	priorManifestBytes, err := os.ReadFile(filepath.Join(home, ManifestName))
	if err != nil {
		t.Fatalf("read prior manifest: %v", err)
	}
	preProfA, err := os.ReadFile(profA)
	if err != nil {
		t.Fatalf("read pre-attempt profA: %v", err)
	}
	shimPath := filepath.Join(home, ShimsDirName, "toolx")
	preShimBytes, err := os.ReadFile(shimPath)
	if err != nil {
		t.Fatalf("read pre-attempt shim: %v", err)
	}
	if !bytes.Equal(preShimBytes, []byte(binABytes)) {
		t.Fatalf("expected pre-attempt shim to match binA bytes")
	}

	// Attempt reinstall with distinct binB and injected manifest save failure.
	m2 := &Manager{
		HomeDir:    home,
		UserHome:   userHome,
		BinaryPath: binB,
		GOOS:       "windows",
		Profiles:   []string{profA, profNew},
		PathStore:  ps,
		IsElevated: func() bool { return false },
	}
	_, err = m2.Install(InstallOptions{
		ConfirmOwner: true,
		ExtraTools:   []string{"toolx"},
		Scope:        "hkcu",
		FailStep:     "manifest",
	})
	if err == nil {
		t.Fatalf("expected Install with FailStep=manifest to fail")
	}

	// 1. Prior manifest bytes restored verbatim.
	afterManifestBytes, err := os.ReadFile(filepath.Join(home, ManifestName))
	if err != nil {
		t.Fatalf("read manifest after rollback: %v", err)
	}
	if !bytes.Equal(afterManifestBytes, priorManifestBytes) {
		t.Fatalf("manifest bytes not restored:\ngot:  %s\nwant: %s", string(afterManifestBytes), string(priorManifestBytes))
	}

	// 2. Pre-existing shim restored to binA bytes.
	afterShimBytes, err := os.ReadFile(shimPath)
	if err != nil {
		t.Fatalf("read shim after rollback: %v", err)
	}
	if !bytes.Equal(afterShimBytes, []byte(binABytes)) {
		t.Fatalf("shim bytes after rollback = %q, want %q", string(afterShimBytes), binABytes)
	}

	// 3. binB bytes left untouched (no write-through via hardlink/symlink).
	afterBinB, err := os.ReadFile(binB)
	if err != nil {
		t.Fatalf("read binB after rollback: %v", err)
	}
	if !bytes.Equal(afterBinB, []byte(binBBytes)) {
		t.Fatalf("binB was overwritten during rollback: got %q, want %q", string(afterBinB), binBBytes)
	}

	// 4. Existing profile restored to pre-attempt bytes.
	afterProfA, err := os.ReadFile(profA)
	if err != nil {
		t.Fatalf("read profA after rollback: %v", err)
	}
	if !bytes.Equal(afterProfA, preProfA) {
		t.Fatalf("profA not restored:\ngot:  %q\nwant: %q", string(afterProfA), string(preProfA))
	}

	// 5. Newly created profile removed.
	if _, err := os.Stat(profNew); !os.IsNotExist(err) {
		t.Fatalf("newly created profile %s should be removed on rollback", profNew)
	}

	// 6. Windows PATH restored to pre-attempt cur value while keeping original bk backup in manifest.
	if got := ps.values["hkcu"]; got != curPath {
		t.Fatalf("PathStore hkcu after rollback = %q, want pre-attempt cur %q", got, curPath)
	}
	mfRestored, _ := readManifestFile(t, home)
	if mfRestored.WindowsUserPath == nil || mfRestored.WindowsUserPath.Value != bkPath {
		t.Fatalf("restored manifest WindowsUserPath = %+v, want original backup %q", mfRestored.WindowsUserPath, bkPath)
	}
}

func TestRefreshShimsUpdatesRemovesObsoleteAndPropagatesSaveError(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "dg")
	binA := writeFakeBinary(t, root, "harness-a", "BIN_A")
	binB := writeFakeBinary(t, root, "harness-b", "BIN_B")

	m := &Manager{
		HomeDir:    home,
		UserHome:   filepath.Join(root, "user"),
		BinaryPath: binA,
		GOOS:       runtime.GOOS,
	}
	if _, err := m.Install(InstallOptions{
		ConfirmOwner: true,
		ExtraTools:   []string{"oldtool"},
	}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	shimsDir := filepath.Join(home, ShimsDirName)
	oldShim := filepath.Join(shimsDir, "oldtool")
	newShim := filepath.Join(shimsDir, "newtool")

	m.BinaryPath = binB
	if err := m.RefreshShims([]string{"newtool"}); err != nil {
		t.Fatalf("RefreshShims failed: %v", err)
	}
	if _, err := os.Lstat(oldShim); !os.IsNotExist(err) {
		t.Fatalf("obsolete shim %s should be removed", oldShim)
	}
	gotNew, err := os.ReadFile(newShim)
	if err != nil {
		t.Fatalf("read new shim: %v", err)
	}
	if string(gotNew) != "BIN_B" {
		t.Fatalf("new shim bytes = %q, want %q", string(gotNew), "BIN_B")
	}

	// Propagate save error from saveMF.
	saveErr := errors.New("save manifest failed")
	m.SaveManifest = func(_ string, _ []byte) error {
		return saveErr
	}
	err = m.RefreshShims([]string{"newtool"})
	if !errors.Is(err, saveErr) {
		t.Fatalf("RefreshShims save error = %v, want %v", err, saveErr)
	}

	// Replacement failure marks Stale: true with SHIMS_STALE warning.
	m.SaveManifest = nil
	m.CreateShim = func(_, _ string) error {
		return errors.New("shim replace failed")
	}
	if err := m.RefreshShims([]string{"newtool"}); err == nil {
		t.Fatalf("expected RefreshShims to return replacement error")
	}
	st, err := m.Status()
	if err != nil {
		t.Fatalf("Status after failed refresh: %v", err)
	}
	if !st.Stale || !containsString(st.Warnings, WarnShimsStale) {
		t.Fatalf("Status after failed refresh = %+v, want stale=true and %q", st, WarnShimsStale)
	}
}
