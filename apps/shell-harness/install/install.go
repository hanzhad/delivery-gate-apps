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
	ManifestName, ShimsDirName                              = "shell-harness.json", "shims"
	StateInstalled, StateNotInstalled, StatePartialRollback = "installed", "not_installed", "partial_rollback"
	ErrOwnerConfirmRequired, ErrInvalidToolName             = "OWNER_CONFIRMATION_REQUIRED", "INVALID_TOOL_NAME"
	ErrManifestCorrupt, ErrElevationRequired                = "MANIFEST_CORRUPT", "ELEVATION_REQUIRED"
	ErrRollbackPartial, ErrShimInUse                        = "ROLLBACK_PARTIAL", "SHIM_IN_USE"
	WarnShimsStale, WarnShadowedBySystemPath                = "SHIMS_STALE", "SHADOWED_BY_SYSTEM_PATH"
	elevatedRemediationMsg                                  = "elevated privileges required for system PATH; re-run from an elevated Administrator prompt"
)

var interceptToolRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

type (
	PathStore interface {
		Read(scope string) (value, valueType string, err error)
		Write(scope, value, valueType string) error
	}
	PathBackup struct {
		Value     string `json:"value"`
		ValueType string `json:"value_type"`
	}
	Manifest struct {
		State             string      `json:"state"`
		BinaryPath        string      `json:"binary_path"`
		ShimsDir          string      `json:"shims_dir"`
		Shims             []string    `json:"shims,omitempty"`
		Profiles          []string    `json:"profiles,omitempty"`
		GitBashProfiles   []string    `json:"git_bash_profiles,omitempty"`
		WindowsUserPath   *PathBackup `json:"windows_user_path,omitempty"`
		WindowsSystemPath *PathBackup `json:"windows_system_path,omitempty"`
		Stale             bool        `json:"stale,omitempty"`
		Shadowed          []string    `json:"shadowed,omitempty"`
		Warnings          []string    `json:"warnings,omitempty"`
	}
	InstallOptions struct {
		ConfirmOwner, SystemPath, ElevatedPath, ElevateSystemPath, NoProfile, NoUserPath bool
		ExtraTools                                                                       []string
		Scope, FailStep                                                                  string
	}
	InstallResult struct {
		OK       bool     `json:"ok"`
		State    string   `json:"state"`
		ShimsDir string   `json:"shims_dir,omitempty"`
		Shims    []string `json:"shims,omitempty"`
		Shadowed []string `json:"shadowed,omitempty"`
		Warnings []string `json:"warnings,omitempty"`
	}
	UninstallOptions struct {
		ConfirmOwner, ElevatedPath, ElevateSystemPath bool
	}
	StatusResult struct {
		Installed bool     `json:"installed"`
		State     string   `json:"state"`
		ShimsDir  string   `json:"shims_dir,omitempty"`
		Shims     []string `json:"shims,omitempty"`
		Stale     bool     `json:"stale,omitempty"`
		Shadowed  []string `json:"shadowed,omitempty"`
		Warnings  []string `json:"warnings,omitempty"`
	}
	Manager struct {
		HomeDir, UserHome, BinaryPath, GOOS, EnvPath string
		Profiles, GitBash                            []string
		PathStore                                    PathStore
		IsElevated                                   func() bool
		ElevateSelf                                  func(binPath string, args []string) error
		SaveManifest                                 func(path string, data []byte) error
		CreateShim                                   func(target, bin string) error
	}
	shimSnapshot struct {
		existed, isSymlink bool
		linkTarget         string
		data               []byte
		perm               os.FileMode
	}
)

func (m *Manager) isWin() bool {
	return m.GOOS == "windows" || (m.GOOS == "" && goruntime.GOOS == "windows")
}
func (m *Manager) isElevated() bool {
	if m.IsElevated != nil {
		return m.IsElevated()
	}
	return defaultIsElevated()
}
func elevationError(cause error) error {
	return &Error{Code: ErrElevationRequired, Message: elevatedRemediationMsg, Err: cause}
}
func addUnique(list []string, val string) []string {
	if slices.Contains(list, val) {
		return list
	}
	return append(list, val)
}
func clonePathBackup(bk *PathBackup) *PathBackup {
	if bk == nil {
		return nil
	}
	cp := *bk
	return &cp
}
func rmIgnoreNotExist(p string) error {
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
func (m *Manager) manifestPath() string { return filepath.Join(m.HomeDir, ManifestName) }
func (m *Manager) managedTools(extraTools []string) ([]string, error) {
	seen, out := map[string]bool{}, argv.ManagedTools()
	for _, t := range out {
		seen[strings.ToLower(t)] = true
	}
	for _, raw := range extraTools {
		if raw == "" || raw == "." || raw == ".." || !interceptToolRe.MatchString(raw) {
			return nil, &Error{Code: ErrInvalidToolName, Message: fmt.Sprintf("invalid harness intercept tool name %q", raw)}
		}
		if k := strings.ToLower(raw); !seen[k] {
			seen[k], out = true, append(out, k)
		}
	}
	slices.Sort(out)
	return out, nil
}
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	} else if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Chmod(path, perm)
}
func (m *Manager) loadMF() (Manifest, []byte, bool, error) {
	raw, err := os.ReadFile(m.manifestPath())
	if os.IsNotExist(err) {
		return Manifest{}, nil, false, nil
	} else if err != nil {
		return Manifest{}, nil, false, err
	}
	var mf Manifest
	if uerr := json.Unmarshal(raw, &mf); uerr != nil {
		return Manifest{}, raw, true, &Error{Code: ErrManifestCorrupt, Message: "corrupt manifest JSON", Err: uerr}
	}
	return mf, raw, true, nil
}
func (m *Manager) saveMF(mf Manifest) error {
	if err := os.MkdirAll(m.HomeDir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		return err
	} else if m.SaveManifest != nil {
		return m.SaveManifest(m.manifestPath(), b)
	}
	return writeFileAtomic(m.manifestPath(), b, 0o600)
}
func (m *Manager) chmodShim(p string) {
	if m.isWin() {
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.Mode().Perm()&0o200 == 0 {
			if binSt, berr := os.Stat(m.BinaryPath); berr != nil || !os.SameFile(fi, binSt) {
				_ = os.Chmod(p, fi.Mode().Perm()|0o200)
			}
		}
	}
}
func snapshotShim(p string) (shimSnapshot, error) {
	fi, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return shimSnapshot{}, nil
	} else if err != nil {
		return shimSnapshot{}, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		link, lerr := os.Readlink(p)
		return shimSnapshot{existed: true, isSymlink: true, linkTarget: link}, lerr
	}
	data, rerr := os.ReadFile(p)
	return shimSnapshot{existed: true, data: data, perm: fi.Mode().Perm()}, rerr
}
func (m *Manager) restoreShim(p string, snap shimSnapshot) error {
	m.chmodShim(p)
	if err := rmIgnoreNotExist(p); err != nil || !snap.existed {
		return err
	}
	if snap.isSymlink {
		return os.Symlink(snap.linkTarget, p)
	}
	if snap.perm == 0 {
		snap.perm = 0o755
	}
	return os.WriteFile(p, snap.data, snap.perm)
}
func (m *Manager) createShim(target, bin string) error {
	if m.CreateShim != nil {
		return m.CreateShim(target, bin)
	}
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
	if b, err := os.ReadFile(bin); err != nil {
		return err
	} else {
		return os.WriteFile(target, b, 0o755)
	}
}
func (m *Manager) removeShim(dir, tool string) error {
	sp := filepath.Join(dir, tool)
	m.chmodShim(sp)
	return rmIgnoreNotExist(sp)
}
func (m *Manager) restoreScope(scope string, bk *PathBackup) error {
	if m.PathStore == nil || bk == nil {
		return nil
	}
	return m.PathStore.Write(scope, bk.Value, bk.ValueType)
}
func restoreProfile(path, home string, orig []byte, existed bool) error {
	if t, err := resolveProfile(path, home); err != nil {
		return err
	} else if !existed {
		return rmIgnoreNotExist(t)
	} else {
		return writeProf(t, orig)
	}
}
func (m *Manager) probeShadowed(shimsDir string, tools []string) []string {
	if strings.TrimSpace(m.EnvPath) == "" {
		return nil
	}
	entries := filepath.SplitList(m.EnvPath)
	if m.isWin() && goruntime.GOOS != "windows" && strings.Contains(m.EnvPath, ";") {
		entries = strings.Split(m.EnvPath, ";")
	}
	normShims, seen, shadowed := strings.ToLower(strings.TrimRight(shimsDir, `\/`)), map[string]bool{}, []string(nil)
	for _, rawDir := range entries {
		if d := strings.TrimSpace(rawDir); d == "" {
			continue
		} else if strings.ToLower(strings.TrimRight(d, `\/`)) == normShims {
			break
		} else {
			for _, tool := range tools {
				if _, e1 := os.Stat(filepath.Join(d, tool)); !seen[tool] && e1 == nil {
					seen[tool], shadowed = true, append(shadowed, tool)
				} else if _, e2 := os.Stat(filepath.Join(d, tool+".exe")); !seen[tool] && m.isWin() && e2 == nil {
					seen[tool], shadowed = true, append(shadowed, tool)
				}
			}
		}
	}
	slices.Sort(shadowed)
	return shadowed
}
func (m *Manager) resolvePathScopes(opts InstallOptions) (bool, bool) {
	if !m.isWin() || m.PathStore == nil {
		return false, false
	}
	s := strings.ToLower(strings.TrimSpace(opts.Scope))
	if s == "hklm" {
		return false, true
	}
	return s == "hkcu" || s == "both" || !opts.NoUserPath, s == "both" || opts.SystemPath || opts.ElevatedPath
}
func (m *Manager) validateProfiles(skip bool) error {
	if skip {
		return nil
	}
	targets := slices.Clone(m.Profiles)
	if m.isWin() {
		targets = append(targets, m.GitBash...)
	}
	for _, p := range targets {
		t, err := resolveProfile(p, m.UserHome)
		if err != nil {
			return err
		}
		if raw, re := os.ReadFile(t); re == nil {
			if _, _, _, merr := findMarkers(bytes.TrimPrefix(raw, utf8BOM)); merr != nil {
				return merr
			}
		}
	}
	return nil
}

func (m *Manager) checkElevation(elevateSelf, need bool, args []string) (bool, error) {
	if elevateSelf && m.isWin() && !m.isElevated() {
		fn := defaultElevateSelf
		if m.ElevateSelf != nil {
			fn = m.ElevateSelf
		}
		if err := fn(m.BinaryPath, args); err != nil {
			return false, elevationError(err)
		}
		return true, nil
	}
	if need && !m.isElevated() {
		return false, elevationError(nil)
	}
	return false, nil
}

// Install atomically installs shims, profile blocks, Windows PATH entries, and manifest.
func (m *Manager) Install(opts InstallOptions) (InstallResult, error) {
	if !opts.ConfirmOwner {
		return InstallResult{}, &Error{Code: ErrOwnerConfirmRequired, Message: "owner confirmation is required"}
	}
	wantHKCU, wantHKLM := m.resolvePathScopes(opts)
	if delegated, err := m.checkElevation(opts.ElevateSystemPath, wantHKLM || opts.ElevatedPath, []string{"install", "--confirm-owner", "--elevated-path"}); err != nil || delegated {
		if delegated {
			return InstallResult{OK: true, State: StateInstalled, ShimsDir: filepath.Join(m.HomeDir, ShimsDirName)}, nil
		}
		return InstallResult{}, err
	}
	tools, err := m.managedTools(opts.ExtraTools)
	if err != nil {
		return InstallResult{}, err
	}
	prev, prevRaw, hadPrev, err := m.loadMF()
	if err != nil {
		return InstallResult{}, err
	}
	if err := m.validateProfiles(opts.NoProfile); err != nil {
		return InstallResult{}, err
	}
	shimsDir, mfPath := filepath.Join(m.HomeDir, ShimsDirName), m.manifestPath()
	mf := Manifest{State: StateInstalled, BinaryPath: m.BinaryPath, ShimsDir: shimsDir, Profiles: slices.Clone(prev.Profiles), GitBashProfiles: slices.Clone(prev.GitBashProfiles), WindowsUserPath: clonePathBackup(prev.WindowsUserPath), WindowsSystemPath: clonePathBackup(prev.WindowsSystemPath)}
	var rbs []func() error
	rb := func(cause error) (InstallResult, error) {
		var errs []string
		for i := len(rbs) - 1; i >= 0; i-- {
			if e := rbs[i](); e != nil {
				errs = append(errs, e.Error())
			}
		}
		if len(errs) == 0 && hadPrev {
			if werr := writeFileAtomic(mfPath, prevRaw, 0o600); werr != nil {
				errs = append(errs, werr.Error())
			}
		}
		if len(errs) > 0 {
			mf.State, mf.Warnings = StatePartialRollback, append(mf.Warnings, errs...)
			_ = m.saveMF(mf)
			return InstallResult{State: StatePartialRollback, Warnings: mf.Warnings}, &Error{Code: ErrRollbackPartial, Message: strings.Join(errs, "; "), Err: cause}
		}
		if !hadPrev {
			_ = os.Remove(mfPath)
			_ = os.Remove(shimsDir)
		}
		return InstallResult{}, cause
	}
	if err := os.MkdirAll(shimsDir, 0o700); err != nil {
		return InstallResult{}, err
	}
	if opts.FailStep == "shims" {
		return rb(fmt.Errorf("injected failure: shims"))
	}
	for _, tool := range tools {
		sp := filepath.Join(shimsDir, tool)
		snap, serr := snapshotShim(sp)
		if serr != nil {
			return rb(serr)
		}
		rbs = append(rbs, func() error { return m.restoreShim(sp, snap) })
		if cerr := m.createShim(sp, m.BinaryPath); cerr != nil {
			return rb(cerr)
		}
		mf.Shims = addUnique(mf.Shims, tool)
	}
	if !opts.NoProfile {
		if opts.FailStep == "profile" {
			return rb(fmt.Errorf("injected failure: profile"))
		}
		for _, grp := range []struct {
			paths []string
			dir   string
			dst   *[]string
			win   bool
		}{{m.Profiles, shimsDir, &mf.Profiles, false}, {m.GitBash, ToMSYSPath(shimsDir), &mf.GitBashProfiles, true}} {
			if grp.win && !m.isWin() {
				continue
			}
			for _, p := range grp.paths {
				orig, existed, eerr := editProfile(p, m.UserHome, grp.dir, false)
				if eerr != nil {
					return rb(eerr)
				}
				*grp.dst = addUnique(*grp.dst, p)
				origCopy := slices.Clone(orig)
				rbs = append(rbs, func() error { return restoreProfile(p, m.UserHome, origCopy, existed) })
			}
		}
	}
	for _, sc := range []struct {
		name string
		on   bool
		dst  **PathBackup
		prev *PathBackup
	}{{"hkcu", wantHKCU, &mf.WindowsUserPath, prev.WindowsUserPath}, {"hklm", wantHKLM, &mf.WindowsSystemPath, prev.WindowsSystemPath}} {
		if !sc.on {
			continue
		}
		if opts.FailStep == sc.name {
			return rb(fmt.Errorf("injected failure: %s", sc.name))
		}
		cur, typ, rerr := m.PathStore.Read(sc.name)
		if rerr != nil {
			return rb(rerr)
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
		preAttempt, bk := &PathBackup{Value: cur, ValueType: typ}, &PathBackup{Value: cur, ValueType: typ}
		if sc.prev != nil {
			bk = clonePathBackup(sc.prev)
		}
		if werr := m.PathStore.Write(sc.name, strings.Join(parts, ";"), typ); werr != nil {
			msg := strings.ToLower(werr.Error())
			if sc.name == "hklm" && (os.IsPermission(werr) || strings.Contains(msg, "access is denied") || strings.Contains(msg, "permission denied")) {
				return rb(elevationError(werr))
			}
			return rb(werr)
		}
		*sc.dst = bk
		rbs = append(rbs, func() error { return m.restoreScope(sc.name, preAttempt) })
	}
	if !wantHKLM {
		if shadowed := m.probeShadowed(shimsDir, mf.Shims); len(shadowed) > 0 {
			mf.Shadowed, mf.Warnings = shadowed, addUnique(mf.Warnings, WarnShadowedBySystemPath)
		}
	}
	if opts.FailStep == "manifest" {
		return rb(fmt.Errorf("injected failure: manifest"))
	} else if err := m.saveMF(mf); err != nil {
		return rb(err)
	}
	return InstallResult{OK: true, State: mf.State, ShimsDir: mf.ShimsDir, Shims: slices.Clone(mf.Shims), Shadowed: slices.Clone(mf.Shadowed), Warnings: slices.Clone(mf.Warnings)}, nil
}

// Uninstall removes an installed shell harness using default owner-confirmed options.
func (m *Manager) Uninstall() error {
	return m.UninstallWithOptions(UninstallOptions{ConfirmOwner: true})
}

// UninstallWithOptions removes shims, profile blocks, Windows PATH entries, and manifest.
func (m *Manager) UninstallWithOptions(opts UninstallOptions) error {
	if !opts.ConfirmOwner {
		return &Error{Code: ErrOwnerConfirmRequired, Message: "owner confirmation is required"}
	} else if delegated, err := m.checkElevation(opts.ElevateSystemPath, opts.ElevatedPath, []string{"uninstall", "--elevated-path"}); err != nil || delegated {
		return err
	}
	mf, _, ok, err := m.loadMF()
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
	return rmIgnoreNotExist(m.manifestPath())
}

// Status inspects the installed manifest, shim presence, and PATH shadowing.
func (m *Manager) Status() (StatusResult, error) {
	mf, _, ok, err := m.loadMF()
	if err != nil || !ok {
		return StatusResult{Installed: false, State: StateNotInstalled}, err
	}
	warnings, shadowed, stale := slices.Clone(mf.Warnings), slices.Clone(mf.Shadowed), mf.Stale
	if mf.WindowsSystemPath == nil {
		if live := m.probeShadowed(mf.ShimsDir, mf.Shims); len(live) > 0 {
			shadowed, warnings = live, addUnique(warnings, WarnShadowedBySystemPath)
		}
	}
	for _, tool := range mf.Shims {
		if _, serr := os.Lstat(filepath.Join(mf.ShimsDir, tool)); serr != nil {
			stale = true
			break
		}
	}
	if stale {
		warnings = addUnique(warnings, WarnShimsStale)
	}
	return StatusResult{Installed: mf.State == StateInstalled, State: mf.State, ShimsDir: mf.ShimsDir, Shims: slices.Clone(mf.Shims), Stale: stale, Shadowed: shadowed, Warnings: warnings}, nil
}

// RefreshShims updates active shims to BinaryPath, removes obsolete shims, and persists manifest state.
func (m *Manager) RefreshShims(extraTools []string) error {
	mf, _, ok, err := m.loadMF()
	if err != nil || !ok {
		return err
	}
	tools, err := m.managedTools(extraTools)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(mf.ShimsDir, 0o700); err != nil {
		return err
	}
	var firstErr error
	stale := false
	fail := func(e error) {
		stale = true
		if firstErr == nil {
			firstErr = e
		}
	}
	for _, tool := range tools {
		dst := filepath.Join(mf.ShimsDir, tool)
		tmp, old := dst+".tmp", dst+".old"
		m.chmodShim(dst)
		if cerr := m.createShim(tmp, m.BinaryPath); cerr != nil {
			_ = os.Remove(tmp)
			fail(cerr)
			continue
		}
		if rerr := os.Rename(tmp, dst); rerr != nil {
			m.chmodShim(old)
			_ = os.Remove(old)
			if os.Rename(dst, old) == nil && os.Rename(tmp, dst) == nil {
				_ = os.Remove(old)
				continue
			}
			_ = os.Rename(old, dst)
			_ = os.Remove(tmp)
			fail(rerr)
		}
	}
	kept := slices.Clone(tools)
	for _, prev := range mf.Shims {
		if !slices.Contains(tools, prev) {
			if rerr := m.removeShim(mf.ShimsDir, prev); rerr != nil {
				kept = append(kept, prev)
				fail(rerr)
			}
		}
	}
	slices.Sort(kept)
	mf.Shims, mf.BinaryPath, mf.Stale = kept, m.BinaryPath, stale
	if stale {
		mf.Warnings = addUnique(mf.Warnings, WarnShimsStale)
	} else {
		mf.Warnings = slices.DeleteFunc(mf.Warnings, func(w string) bool { return w == WarnShimsStale })
	}
	if serr := m.saveMF(mf); serr != nil {
		return serr
	}
	return firstErr
}
