// Package install manages opt-in shell harness installation, profiles, PATH, and rollback.
package install

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/argv"
)

const (
	StateInstalled, StateNotInstalled, StatePartialRollback = "installed", "not_installed", "partial_rollback"
	ErrOwnerConfirmationRequired                            = "OWNER_CONFIRMATION_REQUIRED"
	ErrShimInUse, ErrRollbackPartial, ErrElevationRequired  = "SHIM_IN_USE", "ROLLBACK_PARTIAL", "ELEVATION_REQUIRED"
	WarnShimsStale, WarnShadowedBySystemPath                = "SHIMS_STALE", "SHADOWED_BY_SYSTEM_PATH"
	elevatedRemediationMsg                                  = "elevated privileges required for --elevated-path; re-run from an elevated Administrator prompt (or pass --elevate-system-path for UAC)"
)

var interceptToolRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// PathStore reads and writes platform PATH scopes.
type PathStore interface {
	Read(scope string) (string, string, error)
	Write(scope, value, valueType string) error
}

// FaultInjector injects deterministic failures for rollback and stale-shim tests.
type FaultInjector struct {
	FailStep, FailRemoveShim, FailRemoveScope string
	ReplaceFn                                 func(oldPath, newPath string) error
}

// InstallOptions configures Manager.Install.
type InstallOptions struct {
	ConfirmOwner, SystemPath, ElevatedPath, ElevateSystemPath, NoProfile, NoUserPath bool
}

// UninstallOptions configures Manager.UninstallWithOptions.
type UninstallOptions struct {
	ElevatedPath, ElevateSystemPath bool
}

// PathBackup stores the original PATH value and registry type for rollback.
type PathBackup struct{ Value, ValueType string }

// Manifest records the installed harness state and backups.
type Manifest struct {
	State, BinaryPath, ShimsDir        string
	Shims, Profiles, GitBashProfiles   []string
	WindowsUserPath, WindowsSystemPath *PathBackup
	Stale, Shadowed                    bool
	Warnings                           []string
}

// StatusResult summarizes the current harness installation state.
type StatusResult struct {
	State, ShimsDir string
	Shims, Warnings []string
	Stale, Shadowed bool
}

// RefreshResult summarizes the outcome of Manager.RefreshShims.
type RefreshResult struct{ Updated, Stale, Warnings []string }

// Manager manages shell harness shims, profiles, PATH entries, and manifests.
type Manager struct {
	HomeDir, UserHome, BinaryPath, GOOS string
	ProfileTargets, GitBashProfiles     []string
	PathStore                           PathStore
	ExtraTools                          []string
	IsElevated                          func() bool
	ElevateSelf                         func(binPath string, args []string) error
	SystemPathEntries                   func() []string
	Faults                              *FaultInjector
}

func (m *Manager) isWin() bool {
	return m.GOOS == "windows" || (m.GOOS == "" && goruntime.GOOS == "windows")
}

func (m *Manager) isElevated() bool {
	if m.IsElevated != nil {
		return m.IsElevated()
	}
	return defaultIsElevated()
}

func (m *Manager) elevate(args []string) error {
	if m.ElevateSelf != nil {
		return m.ElevateSelf(m.BinaryPath, args)
	}
	return defaultElevateSelf(m.BinaryPath, args)
}

func elevationError(cause error) error {
	return &Error{Code: ErrElevationRequired, Message: elevatedRemediationMsg, Err: cause}
}

func isPermissionErr(err error) bool {
	if err == nil {
		return false
	}
	if os.IsPermission(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "access is denied") || strings.Contains(msg, "permission denied")
}

func (m *Manager) managedTools() ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, t := range argv.ManagedTools() {
		key := strings.ToLower(t)
		if !seen[key] {
			seen[key] = true
			out = append(out, t)
		}
	}
	for _, raw := range m.ExtraTools {
		if raw == "" || raw == "." || raw == ".." || !interceptToolRe.MatchString(raw) {
			return nil, &Error{Code: "INVALID_TOOL_NAME", Message: fmt.Sprintf("invalid harness intercept tool name %q", raw)}
		}
		key := strings.ToLower(raw)
		if !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (m *Manager) shimPath(dir, tool string) string {
	if m.isWin() {
		return filepath.Join(dir, tool+".exe")
	}
	return filepath.Join(dir, tool)
}

func addWarn(l []string, v string) []string {
	if slices.Contains(l, v) {
		return l
	}
	return append(l, v)
}

func (m *Manager) loadMF() (Manifest, bool, error) {
	raw, err := os.ReadFile(filepath.Join(m.HomeDir, "shell-harness.json"))
	if os.IsNotExist(err) {
		return Manifest{}, false, nil
	}
	var mf Manifest
	if err != nil {
		return mf, false, err
	}
	return mf, true, json.Unmarshal(raw, &mf)
}

func (m *Manager) saveMF(mf Manifest) error {
	_ = os.MkdirAll(m.HomeDir, 0o700)
	b, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(m.HomeDir, "shell-harness.json")
	if err = os.WriteFile(p+".tmp", b, 0o600); err == nil {
		if err = os.Rename(p+".tmp", p); err == nil {
			return os.Chmod(p, 0o600)
		}
		_ = os.Remove(p + ".tmp")
	}
	return err
}

func (m *Manager) chmodShim(p string) {
	if !m.isWin() {
		return
	}
	if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink == 0 {
		_ = os.Chmod(p, 0o600)
	}
}

func (m *Manager) createShim(target, bin string) error {
	m.chmodShim(target)
	_ = os.Remove(target)
	if !m.isWin() {
		if os.Symlink(bin, target) == nil {
			return nil
		}
		return os.WriteFile(target, []byte(fmt.Sprintf("#!/bin/sh\nexec %q \"$@\"\n", bin)), 0o555)
	}
	if os.Link(bin, target) == nil {
		return nil
	}
	b, err := os.ReadFile(bin)
	if err != nil {
		return err
	}
	return os.WriteFile(target, b, 0o755)
}

func (m *Manager) snapshotShim(sp string) (func() error, error) {
	fi, err := os.Lstat(sp)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		tgt, err := os.Readlink(sp)
		if err != nil {
			return nil, err
		}
		return func() error { _ = os.Remove(sp); return os.Symlink(tgt, sp) }, nil
	}
	oldBytes, err := os.ReadFile(sp)
	if err != nil {
		return nil, err
	}
	perm := fi.Mode().Perm()
	return func() error { m.chmodShim(sp); return os.WriteFile(sp, oldBytes, perm) }, nil
}
func (m *Manager) removeShim(dir, tool string) error {
	if m.Faults != nil && m.Faults.FailRemoveShim == tool {
		return fmt.Errorf("cannot remove shim %s", tool)
	}
	sp := m.shimPath(dir, tool)
	m.chmodShim(sp)
	if err := os.Remove(sp); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (m *Manager) restoreScope(scope string, bk *PathBackup) error {
	if m.PathStore == nil || bk == nil {
		return nil
	}
	if m.Faults != nil && m.Faults.FailRemoveScope == scope {
		return fmt.Errorf("cannot restore %s PATH", scope)
	}
	return m.PathStore.Write(scope, bk.Value, bk.ValueType)
}

func (m *Manager) probeShadowed() bool {
	if !m.isWin() || m.SystemPathEntries == nil {
		return false
	}
	tools, err := m.managedTools()
	if err != nil {
		tools = argv.ManagedTools()
	}
	for _, d := range m.SystemPathEntries() {
		for _, tool := range tools {
			if _, err := os.Stat(filepath.Join(d, tool+".exe")); err == nil {
				return true
			}
		}
	}
	return false
}

// Install installs harness shims, edits shell profiles, updates PATH, and writes the manifest.
func (m *Manager) Install(opts InstallOptions) (Manifest, error) {
	if !opts.ConfirmOwner {
		return Manifest{}, &Error{Code: ErrOwnerConfirmationRequired, Message: "pass --confirm-owner"}
	}
	if opts.ElevateSystemPath && m.isWin() && !m.isElevated() {
		args := []string{"install", "--confirm-owner", "--elevated-path"}
		if opts.NoProfile {
			args = append(args, "--no-profile")
		}
		if opts.NoUserPath {
			args = append(args, "--no-user-path")
		}
		if err := m.elevate(args); err != nil {
			return Manifest{}, elevationError(err)
		}
		return Manifest{State: StateInstalled, BinaryPath: m.BinaryPath, ShimsDir: filepath.Join(m.HomeDir, "shims")}, nil
	}
	if opts.ElevatedPath && !m.isElevated() {
		return Manifest{}, elevationError(nil)
	}
	tools, err := m.managedTools()
	if err != nil {
		return Manifest{}, err
	}
	shimsDir, mfPath := filepath.Join(m.HomeDir, "shims"), filepath.Join(m.HomeDir, "shell-harness.json")
	prev, hasPrev, err := m.loadMF()
	if err != nil {
		return Manifest{}, err
	}
	var prevRaw []byte
	if hasPrev {
		if prevRaw, err = os.ReadFile(mfPath); err != nil {
			return Manifest{}, err
		}
	}
	mf := Manifest{
		State:             StateInstalled,
		BinaryPath:        m.BinaryPath,
		ShimsDir:          shimsDir,
		Profiles:          slices.Clone(prev.Profiles),
		GitBashProfiles:   slices.Clone(prev.GitBashProfiles),
		WindowsUserPath:   prev.WindowsUserPath,
		WindowsSystemPath: prev.WindowsSystemPath,
	}
	if !opts.NoProfile {
		targets := m.ProfileTargets
		if m.isWin() {
			targets = append(slices.Clone(targets), m.GitBashProfiles...)
		}
		for _, p := range targets {
			t, err := resolveProfile(p, m.UserHome)
			if err != nil {
				return Manifest{}, err
			}
			if raw, re := os.ReadFile(t); re == nil {
				if _, _, _, err = findMarkers(bytes.TrimPrefix(raw, utf8BOM)); err != nil {
					return Manifest{}, err
				}
			}
		}
	}
	var rbs []func() error
	rb := func(cause error) (Manifest, error) {
		var errs []string
		for i := len(rbs) - 1; i >= 0; i-- {
			if e := rbs[i](); e != nil {
				errs = append(errs, e.Error())
			}
		}
		if len(errs) > 0 {
			mf.State, mf.Warnings = StatePartialRollback, append(mf.Warnings, errs...)
			_ = m.saveMF(mf)
			return mf, &Error{Code: ErrRollbackPartial, Message: strings.Join(errs, "; "), Err: cause}
		}
		if hasPrev {
			if e := os.WriteFile(mfPath, prevRaw, 0o600); e != nil {
				return mf, &Error{Code: ErrRollbackPartial, Message: e.Error(), Err: cause}
			}
		} else {
			_ = os.Remove(mfPath)
		}
		return Manifest{}, cause
	}
	fail := func(step string) error {
		if m.Faults != nil && m.Faults.FailStep == step {
			return fmt.Errorf("injected failure: %s", step)
		}
		return nil
	}
	if err := os.MkdirAll(shimsDir, 0o700); err != nil {
		return Manifest{}, err
	}
	if err := fail("shims"); err != nil {
		return rb(err)
	}
	for _, tool := range tools {
		sp, t := m.shimPath(shimsDir, tool), tool
		restore, err := m.snapshotShim(sp)
		if err != nil {
			return rb(err)
		}
		if restore != nil {
			rbs = append(rbs, restore)
		} else {
			rbs = append(rbs, func() error { return m.removeShim(shimsDir, t) })
		}
		if err := m.createShim(sp, m.BinaryPath); err != nil {
			return rb(err)
		}
		mf.Shims = addWarn(mf.Shims, t)
	}
	if !opts.NoProfile {
		if err := fail("profile"); err != nil {
			return rb(err)
		}
		for _, grp := range []struct {
			ps  []string
			dir string
			dst *[]string
		}{{m.ProfileTargets, shimsDir, &mf.Profiles}, {m.GitBashProfiles, ToMSYSPath(shimsDir), &mf.GitBashProfiles}} {
			if grp.dst == &mf.GitBashProfiles && !m.isWin() {
				continue
			}
			for _, p := range grp.ps {
				orig, ex, err := editProfile(p, m.UserHome, grp.dir, false)
				if err != nil {
					return rb(err)
				}
				*grp.dst = addWarn(*grp.dst, p)
				pc := p
				rbs = append(rbs, func() error {
					t, e := resolveProfile(pc, m.UserHome)
					if e != nil || !ex {
						if e == nil {
							if e = os.Remove(t); os.IsNotExist(e) {
								return nil
							}
						}
						return e
					}
					return writeProf(t, orig)
				})
			}
		}
	}
	for _, sc := range []struct {
		n  string
		on bool
		d  **PathBackup
	}{{"hkcu", !opts.NoUserPath, &mf.WindowsUserPath}, {"hklm", opts.SystemPath || opts.ElevatedPath, &mf.WindowsSystemPath}} {
		if !m.isWin() || m.PathStore == nil || !sc.on {
			continue
		}
		if err := fail(sc.n); err != nil {
			return rb(err)
		}
		cur, typ, err := m.PathStore.Read(sc.n)
		if err != nil {
			return rb(err)
		}
		if typ == "" {
			typ = "REG_EXPAND_SZ"
		}
		norm, parts := strings.ToLower(strings.TrimRight(shimsDir, `\/`)), []string{shimsDir}
		for _, p := range strings.Split(cur, ";") {
			if t := strings.TrimSpace(p); t != "" && strings.ToLower(strings.TrimRight(t, `\/`)) != norm {
				parts = append(parts, t)
			}
		}
		bk, preAttempt, n := &PathBackup{Value: cur, ValueType: typ}, &PathBackup{Value: cur, ValueType: typ}, sc.n
		if n == "hkcu" && prev.WindowsUserPath != nil {
			bk = prev.WindowsUserPath
		} else if n == "hklm" && prev.WindowsSystemPath != nil {
			bk = prev.WindowsSystemPath
		}
		if err = m.PathStore.Write(n, strings.Join(parts, ";"), typ); err != nil {
			if n == "hklm" && isPermissionErr(err) {
				return rb(elevationError(err))
			}
			return rb(err)
		}
		*sc.d, rbs = bk, append(rbs, func() error { return m.restoreScope(n, preAttempt) })
	}
	if m.probeShadowed() && !(opts.SystemPath || opts.ElevatedPath) {
		mf.Shadowed, mf.Warnings = true, addWarn(mf.Warnings, WarnShadowedBySystemPath)
	}
	if err := fail("manifest"); err != nil {
		return rb(err)
	}
	if err := m.saveMF(mf); err != nil {
		return rb(err)
	}
	return mf, nil
}

// Uninstall removes installed shims, profile blocks, PATH updates, and the manifest.
func (m *Manager) Uninstall() error { return m.UninstallWithOptions(UninstallOptions{}) }

// UninstallWithOptions removes the harness installation with optional elevation settings.
func (m *Manager) UninstallWithOptions(opts UninstallOptions) error {
	if opts.ElevateSystemPath && m.isWin() && !m.isElevated() {
		if err := m.elevate([]string{"uninstall", "--elevated-path"}); err != nil {
			return elevationError(err)
		}
		return nil
	}
	if opts.ElevatedPath && !m.isElevated() {
		return elevationError(nil)
	}
	mf, ok, err := m.loadMF()
	if err != nil || !ok {
		return err
	}
	var errs []string
	rec := func(e error) {
		if e != nil {
			errs = append(errs, e.Error())
		}
	}
	rec(m.restoreScope("hklm", mf.WindowsSystemPath))
	rec(m.restoreScope("hkcu", mf.WindowsUserPath))
	for _, p := range append(slices.Clone(mf.Profiles), mf.GitBashProfiles...) {
		_, _, e := editProfile(p, m.UserHome, "", true)
		rec(e)
	}
	for _, tool := range mf.Shims {
		rec(m.removeShim(mf.ShimsDir, tool))
	}
	_ = os.Remove(mf.ShimsDir)
	if len(errs) > 0 {
		mf.State, mf.Warnings = StatePartialRollback, append(mf.Warnings, errs...)
		_ = m.saveMF(mf)
		return &Error{Code: ErrRollbackPartial, Message: strings.Join(errs, "; ")}
	}
	if err = os.Remove(filepath.Join(m.HomeDir, "shell-harness.json")); os.IsNotExist(err) {
		return nil
	}
	return err
}

// Status reports the current harness installation state and warnings.
func (m *Manager) Status() (StatusResult, error) {
	mf, ok, err := m.loadMF()
	if err != nil || !ok {
		return StatusResult{State: StateNotInstalled}, err
	}
	w, sh := slices.Clone(mf.Warnings), mf.Shadowed
	if m.probeShadowed() && mf.WindowsSystemPath == nil {
		sh, w = true, addWarn(w, WarnShadowedBySystemPath)
	}
	if mf.Stale {
		w = addWarn(w, WarnShimsStale)
	}
	return StatusResult{State: mf.State, ShimsDir: mf.ShimsDir, Shims: mf.Shims, Stale: mf.Stale, Shadowed: sh, Warnings: w}, nil
}

// RefreshShims updates active shims, removes obsolete shims, and marks busy shims stale.
func (m *Manager) RefreshShims() (RefreshResult, error) {
	mf, ok, err := m.loadMF()
	if err != nil || !ok {
		return RefreshResult{}, err
	}
	rep := os.Rename
	if m.Faults != nil && m.Faults.ReplaceFn != nil {
		rep = m.Faults.ReplaceFn
	}
	tools, err := m.managedTools()
	if err != nil {
		return RefreshResult{}, err
	}
	var res RefreshResult
	for _, tool := range tools {
		dst := m.shimPath(mf.ShimsDir, tool)
		tmp, old := dst+".tmp", dst+".old"
		m.chmodShim(dst)
		if err = m.createShim(tmp, m.BinaryPath); err != nil {
			res.Stale, res.Warnings = append(res.Stale, tool), append(res.Warnings, fmt.Sprintf("%s: %s: %v", ErrShimInUse, tool, err))
			continue
		}
		if err = rep(tmp, dst); err != nil {
			m.chmodShim(old)
			_ = os.Remove(old)
			if rep(dst, old) == nil {
				if rep(tmp, dst) == nil {
					res.Updated = append(res.Updated, tool)
					continue
				}
				if rerr := rep(old, dst); rerr != nil {
					w := fmt.Sprintf("SHIM_RESTORE_FAILED:%s: %v", tool, rerr)
					res.Warnings, mf.Warnings = addWarn(res.Warnings, w), addWarn(mf.Warnings, w)
				}
			}
			_ = os.Remove(tmp)
			res.Stale, res.Warnings = append(res.Stale, tool), append(res.Warnings, fmt.Sprintf("%s: %s: %v", ErrShimInUse, tool, err))
			continue
		}
		res.Updated = append(res.Updated, tool)
	}
	kept := slices.Clone(tools)
	for _, prev := range mf.Shims {
		if slices.Contains(tools, prev) {
			continue
		}
		if rerr := m.removeShim(mf.ShimsDir, prev); rerr != nil {
			kept, res.Stale = append(kept, prev), append(res.Stale, prev)
			res.Warnings = addWarn(res.Warnings, fmt.Sprintf("%s: %s: %v", ErrShimInUse, prev, rerr))
		}
	}
	slices.Sort(kept)
	mf.Shims = kept
	if mf.Stale = len(res.Stale) > 0; mf.Stale {
		mf.Warnings = addWarn(mf.Warnings, WarnShimsStale)
	} else {
		mf.Warnings = slices.DeleteFunc(mf.Warnings, func(w string) bool { return w == WarnShimsStale })
	}
	if err := m.saveMF(mf); err != nil {
		return res, err
	}
	return res, nil
}
