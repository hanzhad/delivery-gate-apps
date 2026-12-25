package install

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReinstallPreservesPriorManifestEntries(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "dg-home")
	userHome := filepath.Join(tmp, "user")
	psProfile := filepath.Join(userHome, "Documents", "PowerShell", "Microsoft.PowerShell_profile.ps1")
	gitBashProfile := filepath.Join(userHome, ".bash_profile")
	store := newFakePathStore()
	store.entries["hkcu"] = fakePathEntry{value: "orig-user", valueType: "REG_EXPAND_SZ"}
	store.entries["hklm"] = fakePathEntry{value: "orig-sys", valueType: "REG_EXPAND_SZ"}

	m := &Manager{
		HomeDir:         home,
		UserHome:        userHome,
		BinaryPath:      writeFakeBinary(t, filepath.Join(tmp, "bin")),
		GOOS:            "windows",
		ProfileTargets:  []string{psProfile},
		GitBashProfiles: []string{gitBashProfile},
		PathStore:       store,
	}
	if _, err := m.Install(InstallOptions{ConfirmOwner: true, SystemPath: true}); err != nil {
		t.Fatalf("initial Install failed: %v", err)
	}

	mf, err := m.Install(InstallOptions{ConfirmOwner: true, NoProfile: true, NoUserPath: true})
	if err != nil {
		t.Fatalf("partial reinstall failed: %v", err)
	}
	if !slices.Contains(mf.Profiles, psProfile) {
		t.Fatalf("expected prior profile %q preserved, got %v", psProfile, mf.Profiles)
	}
	if !slices.Contains(mf.GitBashProfiles, gitBashProfile) {
		t.Fatalf("expected prior git bash profile %q preserved, got %v", gitBashProfile, mf.GitBashProfiles)
	}
	if mf.WindowsUserPath == nil || mf.WindowsUserPath.Value != "orig-user" {
		t.Fatalf("expected prior hkcu backup preserved, got %+v", mf.WindowsUserPath)
	}
	if mf.WindowsSystemPath == nil || mf.WindowsSystemPath.Value != "orig-sys" {
		t.Fatalf("expected prior hklm backup preserved, got %+v", mf.WindowsSystemPath)
	}
}

func TestReinstallRollbackRestoresPriorManifest(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "dg-home")
	store := newFakePathStore()
	store.entries["hkcu"] = fakePathEntry{value: "orig-user", valueType: "REG_EXPAND_SZ"}
	binA := writeFakeBinary(t, filepath.Join(tmp, "binA"))
	binBDir := filepath.Join(tmp, "binB")
	if err := os.MkdirAll(binBDir, 0o700); err != nil {
		t.Fatalf("mkdir binB: %v", err)
	}
	binB := filepath.Join(binBDir, "shell-harness")
	if err := os.WriteFile(binB, []byte("#!/bin/sh\necho new\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write binB: %v", err)
	}
	wantBinA, err := os.ReadFile(binA)
	if err != nil {
		t.Fatalf("read binA: %v", err)
	}
	m := &Manager{
		HomeDir:    home,
		UserHome:   filepath.Join(tmp, "user"),
		BinaryPath: binA,
		GOOS:       "windows",
		PathStore:  store,
	}
	initialMF, err := m.Install(InstallOptions{ConfirmOwner: true, NoProfile: true})
	if err != nil {
		t.Fatalf("initial Install failed: %v", err)
	}
	mfPath := filepath.Join(home, "shell-harness.json")
	before, err := os.ReadFile(mfPath)
	if err != nil {
		t.Fatalf("read initial manifest: %v", err)
	}
	wantShimsDir := filepath.Join(home, "shims")

	m.BinaryPath = binB
	m.Faults = &FaultInjector{FailStep: "manifest"}
	if _, err := m.Install(InstallOptions{ConfirmOwner: true, NoProfile: true}); err == nil {
		t.Fatalf("expected reinstall failure")
	}
	after, err := os.ReadFile(mfPath)
	if err != nil {
		t.Fatalf("prior manifest should be restored on rollback: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("manifest changed after rollback:\ngot:  %s\nwant: %s", string(after), string(before))
	}
	var restored Manifest
	if err := json.Unmarshal(after, &restored); err != nil {
		t.Fatalf("unmarshal restored manifest: %v", err)
	}
	if restored.WindowsUserPath == nil || restored.WindowsUserPath.Value != "orig-user" {
		t.Fatalf("expected restored WindowsUserPath backup orig-user, got %+v", restored.WindowsUserPath)
	}
	if got := store.entries["hkcu"].value; !strings.Contains(got, wantShimsDir) {
		t.Fatalf("expected hkcu PATH to retain %q after failed reinstall, got %q", wantShimsDir, got)
	}
	for _, tool := range initialMF.Shims {
		gotBytes, readErr := os.ReadFile(m.shimPath(wantShimsDir, tool))
		if readErr != nil {
			t.Fatalf("expected pre-existing shim %q to remain intact after failed reinstall: %v", tool, readErr)
		}
		if !bytes.Equal(gotBytes, wantBinA) {
			t.Fatalf("shim %q was not restored to binary A after failed reinstall", tool)
		}
	}
}

func TestInstallRejectsCorruptManifest(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "dg-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "shell-harness.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("write corrupt manifest: %v", err)
	}
	m := &Manager{
		HomeDir:    home,
		UserHome:   filepath.Join(tmp, "user"),
		BinaryPath: writeFakeBinary(t, filepath.Join(tmp, "bin")),
		GOOS:       "linux",
	}
	if _, err := m.Install(InstallOptions{ConfirmOwner: true, NoProfile: true}); err == nil {
		t.Fatalf("expected error on corrupt existing manifest")
	}
}

func TestRefreshShimsReturnsManifestSaveError(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "dg-home")
	m := &Manager{
		HomeDir:    home,
		UserHome:   filepath.Join(tmp, "user"),
		BinaryPath: writeFakeBinary(t, filepath.Join(tmp, "bin")),
		GOOS:       "linux",
	}
	if _, err := m.Install(InstallOptions{ConfirmOwner: true, NoProfile: true}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	// Replace shell-harness.json.tmp with a directory so saveMF rename/write fails reliably even as root.
	tmpPath := filepath.Join(home, "shell-harness.json.tmp")
	if err := os.Mkdir(tmpPath, 0o700); err != nil {
		t.Fatalf("mkdir blocking tmp manifest: %v", err)
	}
	if _, err := m.RefreshShims(); err == nil {
		t.Fatalf("expected RefreshShims to return saveMF error")
	}
}
