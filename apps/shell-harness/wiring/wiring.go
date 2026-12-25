package wiring

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/argv"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/dispatch"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/install"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/ux"
)

var (
	malwareIDPattern   = regexp.MustCompile(`\bMAL-\d[A-Za-z0-9-]*\b`)
	defaultPathStoreFn = defaultPathStore
)

type trustSuggestionMeta struct {
	ConfigKey    string `json:"config_key"`
	Op           string `json:"op"`
	Value        string `json:"value"`
	DisplayLabel string `json:"display_label"`
}

type guardMetadata struct {
	RuleID             string               `json:"rule_id,omitempty"`
	ThreatIDs          []string             `json:"threat_ids,omitempty"`
	Echelon            string               `json:"echelon,omitempty"`
	AllowOverride      *bool                `json:"allow_override,omitempty"`
	AllowTrustPersist  *bool                `json:"allow_trust_persist,omitempty"`
	SupportsQuarantine bool                 `json:"supports_quarantine,omitempty"`
	QuarantineTarget   string               `json:"quarantine_target,omitempty"`
	TrustSuggestion    *trustSuggestionMeta `json:"trust_suggestion,omitempty"`
	RemediationHint    string               `json:"remediation_hint,omitempty"`
}

type guardCheckResponse struct {
	Action      string                   `json:"action"`
	Decision    string                   `json:"decision"`
	Reason      string                   `json:"reason"`
	MatchedApps []string                 `json:"matched_apps"`
	AppMeta     map[string]guardMetadata `json:"app_meta"`
}

func resolveHomeDir() string {
	if v := strings.TrimSpace(os.Getenv("DELIVERY_GATE_HOME")); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".delivery-gate")
}

func resolveDeliveryGateBin(homeDir string) string {
	if explicit := strings.TrimSpace(os.Getenv("DELIVERY_GATE_BIN")); explicit != "" {
		return explicit
	}
	if homeDir != "" {
		name := "delivery-gate"
		if goruntime.GOOS == "windows" {
			name = "delivery-gate.exe"
		}
		cand := filepath.Join(homeDir, "bin", name)
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return "delivery-gate"
}

func evaluateGuardCLI(ctx context.Context, homeDir string, cls argv.Classification, cwd string, env []string) ux.GuardVerdict {
	dgBin := resolveDeliveryGateBin(homeDir)
	reqPayload := map[string]any{
		"argv":           cls.RawArgv,
		"normalized_cmd": cls.NormalizedCmd,
		"cwd":            cwd,
	}
	body, err := json.Marshal(reqPayload)
	if err != nil {
		return ux.GuardVerdict{Action: ux.GuardActionDeny, Reason: "marshal guard check request failed", InfraError: err}
	}
	cmd := exec.CommandContext(ctx, dgBin, "guard", "check", "--scope", "global", "--stdin-json")
	cmd.Dir = cwd
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return ux.GuardVerdict{
			Action:     ux.GuardActionDeny,
			Reason:     "global guard check failed: " + detail,
			InfraError: fmt.Errorf("guard check failed: %s", detail),
		}
	}
	var resp guardCheckResponse
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return ux.GuardVerdict{
			Action:     ux.GuardActionDeny,
			Reason:     "invalid guard check JSON response",
			InfraError: err,
		}
	}
	return VerdictFromGuardCheckResponse(resp)
}

// VerdictFromGuardCheckResponse maps a CLI guard check JSON response into a ux.GuardVerdict
// using only Seam 2 GuardMetadata fields.
func VerdictFromGuardCheckResponse(resp guardCheckResponse) ux.GuardVerdict {
	action := ux.GuardAction(strings.ToLower(strings.TrimSpace(resp.Action)))
	if action == "" {
		action = ux.GuardAction(strings.ToLower(strings.TrimSpace(resp.Decision)))
	}
	if action == "" {
		return ux.GuardVerdict{
			Action:     ux.GuardActionDeny,
			Reason:     "guard check response missing action",
			InfraError: errors.New("guard check response missing action"),
		}
	}
	v := ux.GuardVerdict{
		Action: action,
		Reason: resp.Reason,
	}
	if len(resp.MatchedApps) > 0 {
		v.GuardApp = resp.MatchedApps[0]
	}
	if ids := malwareIDPattern.FindAllString(resp.Reason, -1); len(ids) > 0 {
		v.AdvisoryIDs = ids
		v.HardBlock = true
	}
	if strings.Contains(resp.Reason, "TAMPER_DETECTED") || strings.Contains(resp.Reason, "engine_perimeter") {
		v.HardBlock = true
	}
	if resp.AppMeta == nil {
		return v
	}
	orderedApps := slices.Clone(resp.MatchedApps)
	for appName := range resp.AppMeta {
		if !slices.Contains(orderedApps, appName) {
			orderedApps = append(orderedApps, appName)
		}
	}
	for _, appName := range orderedApps {
		meta, ok := resp.AppMeta[appName]
		if !ok {
			continue
		}
		if v.GuardApp == "" {
			v.GuardApp = appName
		}
		if meta.RuleID != "" && v.Code == "" {
			v.Code = meta.RuleID
		}
		if len(meta.ThreatIDs) > 0 {
			for _, id := range meta.ThreatIDs {
				if !slices.Contains(v.AdvisoryIDs, id) {
					v.AdvisoryIDs = append(v.AdvisoryIDs, id)
				}
				if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(id)), "MAL-") {
					v.HardBlock = true
				}
			}
		}
		if meta.AllowOverride != nil {
			allowOverride := *meta.AllowOverride
			if v.AllowOverride == nil || !allowOverride {
				v.AllowOverride = &allowOverride
			}
			if !allowOverride {
				v.HardBlock = true
			}
		}
		if meta.AllowTrustPersist != nil {
			allowTrust := *meta.AllowTrustPersist
			if v.AllowTrustPersist == nil || !allowTrust {
				v.AllowTrustPersist = &allowTrust
			}
		}
		if meta.SupportsQuarantine && !v.SupportsQuarantine {
			v.SupportsQuarantine = true
			v.QuarantineTarget = strings.TrimSpace(meta.QuarantineTarget)
			v.QuarantineApp = appName
		}
		if meta.TrustSuggestion != nil &&
			strings.TrimSpace(meta.TrustSuggestion.Op) == "append" &&
			strings.TrimSpace(meta.TrustSuggestion.ConfigKey) != "" &&
			strings.TrimSpace(meta.TrustSuggestion.Value) != "" &&
			v.TrustTarget == nil {
			v.TrustTarget = &ux.TrustTarget{
				App:          appName,
				Option:       strings.TrimSpace(meta.TrustSuggestion.ConfigKey),
				Entries:      []string{strings.TrimSpace(meta.TrustSuggestion.Value)},
				DisplayLabel: strings.TrimSpace(meta.TrustSuggestion.DisplayLabel),
			}
		}
	}
	if v.AllowTrustPersist != nil && !*v.AllowTrustPersist {
		v.TrustTarget = nil
	}
	return v
}

// NormalizeQuarantineURL converts owner/repo shorthand into an HTTPS clone URL.
func NormalizeQuarantineURL(cls argv.Classification) string {
	raw := strings.TrimSpace(cls.CloneURL)
	if cls.ActionKind == argv.ActionGHRepoClone && raw != "" && !strings.Contains(raw, "://") && !strings.Contains(raw, "@") && !strings.Contains(raw, ":") {
		if p := strings.Split(strings.TrimSuffix(strings.Trim(raw, "/"), ".git"), "/"); len(p) == 2 && p[0] != "" && p[1] != "" {
			return "https://github.com/" + p[0] + "/" + p[1] + ".git"
		}
	}
	return raw
}

func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// ParseQuarantineResult maps an app action result map into ux.QuarantineResult.
func ParseQuarantineResult(exitCode int, raw map[string]any) ux.QuarantineResult {
	res := ux.QuarantineResult{ExitCode: exitCode}
	if raw == nil {
		return res
	}
	res.ScanStatus = firstStr(raw, "scan_status", "status", "verdict")
	res.TargetPath = firstStr(raw, "quarantine_path", "target_path", "dest", "path", "clone_dir")
	res.Summary = firstStr(raw, "summary", "message", "reason")
	if q, ok := raw["quarantined"].(bool); ok {
		res.Quarantined = q
	} else if up := strings.ToUpper(res.ScanStatus); up == "SUSPICIOUS" || up == "QUARANTINED" {
		res.Quarantined = true
	}
	return res
}

type cliTrustMutator struct {
	homeDir string
	env     []string
}

func (m cliTrustMutator) AddTrust(ctx context.Context, req ux.TrustMutation) (ux.TrustMutationResult, error) {
	dgBin := resolveDeliveryGateBin(m.homeDir)
	added := make([]string, 0, len(req.Entries))
	for _, val := range req.Entries {
		cmd := exec.CommandContext(ctx, dgBin, "config", "trust-append", "--global", "--app", req.App, "--key", req.Option, "--value", val)
		cmd.Env = m.env
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			detail := strings.TrimSpace(stderr.String())
			if detail == "" {
				detail = err.Error()
			}
			return ux.TrustMutationResult{}, fmt.Errorf("config trust-append failed: %s", detail)
		}
		added = append(added, val)
	}
	return ux.TrustMutationResult{
		Added:      added,
		ConfigPath: filepath.Join(m.homeDir, "config.json"),
	}, nil
}

type cliQuarantineRunner struct {
	homeDir string
	env     []string
	cls     argv.Classification
}

func (r cliQuarantineRunner) RunQuarantineClone(ctx context.Context, req ux.QuarantineRequest) (ux.QuarantineResult, error) {
	app := strings.TrimSpace(req.App)
	action := strings.TrimSpace(req.Action)
	if app == "" || action == "" {
		return ux.QuarantineResult{}, errors.New("quarantine target app and action are required")
	}
	url := strings.TrimSpace(req.RepoURL)
	if url == "" {
		url = NormalizeQuarantineURL(r.cls)
	}
	args := []string{"app", "run", "--global", app, action, url}
	if strings.TrimSpace(req.DestDir) != "" {
		args = append(args, req.DestDir)
	}
	dgBin := resolveDeliveryGateBin(r.homeDir)
	cmd := exec.CommandContext(ctx, dgBin, args...)
	cmd.Dir = req.Cwd
	cmd.Env = r.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			return ux.QuarantineResult{}, err
		}
	}
	var raw map[string]any
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if uerr := json.Unmarshal(stdout.Bytes(), &raw); uerr != nil {
			return ux.QuarantineResult{}, fmt.Errorf("invalid quarantine JSON response: %w", uerr)
		}
	}
	return ParseQuarantineResult(exitCode, raw), nil
}

func discoverProfiles(userHome string) (profiles, gitBash []string) {
	if userHome == "" {
		return nil, nil
	}
	if goruntime.GOOS == "windows" {
		psProfiles := install.DefaultWindowsPowerShellProfiles(userHome)
		for _, n := range []string{".profile", ".bashrc", ".bash_profile"} {
			if p := filepath.Join(userHome, n); fileExists(p) {
				gitBash = append(gitBash, p)
			}
		}
		return psProfiles, gitBash
	}
	for _, n := range []string{".profile", ".bashrc", ".zshrc"} {
		if p := filepath.Join(userHome, n); fileExists(p) {
			profiles = append(profiles, p)
		}
	}
	if len(profiles) == 0 {
		profiles = []string{filepath.Join(userHome, ".profile")}
	}
	return profiles, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// BuildManager constructs the canonical install.Manager with platform profiles and PathStore.
func BuildManager(homeDir string) (install.Manager, error) {
	userHome, _ := os.UserHomeDir()
	binPath, _ := os.Executable()
	ps, err := defaultPathStoreFn()
	if err != nil {
		return install.Manager{}, err
	}
	profiles, gitBash := discoverProfiles(userHome)
	return install.Manager{
		HomeDir:    homeDir,
		UserHome:   userHome,
		BinaryPath: binPath,
		EnvPath:    os.Getenv("PATH"),
		Profiles:   profiles,
		GitBash:    gitBash,
		PathStore:  ps,
	}, nil
}

func isInstalledExtraShim(homeDir, base string) bool {
	if base == "" || homeDir == "" {
		return false
	}
	mgr := install.Manager{HomeDir: homeDir}
	st, err := mgr.Status()
	return err == nil && slices.Contains(st.Shims, base)
}

func runDispatch(ctx context.Context, tool string, args []string, homeDir, cwd string, stdin io.Reader, stdout, stderr io.Writer, forceGuard bool) int {
	selfPath, _ := os.Executable()
	env := os.Environ()
	return dispatch.Dispatch(ctx, tool, args, dispatch.Options{
		ShimDir:    filepath.Join(homeDir, "shims"),
		SelfPath:   selfPath,
		PathEnv:    os.Getenv("PATH"),
		Cwd:        cwd,
		Env:        env,
		Stdin:      stdin,
		Stdout:     stdout,
		Stderr:     stderr,
		ForceGuard: forceGuard,
		Guard: func(gCtx context.Context, cls argv.Classification, gCwd string, childEnv []string) ux.GuardVerdict {
			return evaluateGuardCLI(gCtx, homeDir, cls, gCwd, childEnv)
		},
		Ports: ux.ActionPorts{
			Trust:      cliTrustMutator{homeDir: homeDir, env: env},
			Quarantine: cliQuarantineRunner{homeDir: homeDir, env: env, cls: argv.Classify(tool, args)},
		},
	})
}

// TryMulticall dispatches argv0 when it matches a managed or installed shim name.
func TryMulticall(argv0 string, args []string) (int, bool) {
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(argv0)), ".exe")
	homeDir := resolveHomeDir()
	if _, ok := argv.ShimSpec(base); ok {
		cwd, _ := os.Getwd()
		return runDispatch(context.Background(), base, args, homeDir, cwd, os.Stdin, os.Stdout, os.Stderr, false), true
	}
	if isInstalledExtraShim(homeDir, base) {
		cwd, _ := os.Getwd()
		return runDispatch(context.Background(), base, args, homeDir, cwd, os.Stdin, os.Stdout, os.Stderr, true), true
	}
	return 0, false
}

func writeJSON(w io.Writer, v any) { _ = json.NewEncoder(w).Encode(v) }

func writeErr(stdout, stderr io.Writer, asJSON bool, code, msg string) int {
	if asJSON {
		writeJSON(stdout, map[string]any{"ok": false, "code": code, "error": msg})
	} else {
		_, _ = fmt.Fprintf(stderr, "error: %s: %s\n", code, msg)
	}
	if code == install.ErrOwnerConfirmRequired || code == "INVALID_ARGS" {
		return 2
	}
	return 1
}

func writeInstallErr(stdout, stderr io.Writer, asJSON bool, fallback string, err error) int {
	var ie *install.Error
	if errors.As(err, &ie) {
		return writeErr(stdout, stderr, asJSON, ie.Code, ie.Message)
	}
	return writeErr(stdout, stderr, asJSON, fallback, err.Error())
}

// RunShellHarnessCLI executes `shell-harness <install|uninstall|status|exec>`.
func RunShellHarnessCLI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cwd, _ := os.Getwd()
	homeDir := resolveHomeDir()
	if len(args) == 0 {
		return writeErr(stdout, stderr, false, "INVALID_ARGS", "usage: shell-harness <install|uninstall|status|exec>")
	}
	sub, rest := args[0], args[1:]
	if sub == "--help" || sub == "-h" {
		_, _ = fmt.Fprintln(stdout, "usage: shell-harness <install|uninstall|status|exec> [flags]")
		return 0
	}
	if sub == "exec" {
		if len(rest) == 0 {
			return writeErr(stdout, stderr, false, "INVALID_ARGS", "usage: shell-harness exec <tool> -- <args...>")
		}
		tool, toolArgs := rest[0], rest[1:]
		if len(toolArgs) > 0 && toolArgs[0] == "--" {
			toolArgs = toolArgs[1:]
		}
		_, isMVP := argv.ShimSpec(strings.ToLower(strings.TrimSuffix(filepath.Base(tool), ".exe")))
		return runDispatch(ctx, tool, toolArgs, homeDir, cwd, stdin, stdout, stderr, !isMVP)
	}
	if sub != "install" && sub != "uninstall" && sub != "status" {
		return writeErr(stdout, stderr, false, "INVALID_ARGS", fmt.Sprintf("unknown shell-harness subcommand %q", sub))
	}
	fs := flag.NewFlagSet("shell-harness "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON output")
	var confirm, sysPath, elevatedPath, elevateSysPath, noProfile, noUserPath *bool
	if sub == "install" {
		confirm = fs.Bool("confirm-owner", false, "confirm owner opt-in")
		sysPath = fs.Bool("system-path", false, "prepend shims to Windows HKLM PATH")
		elevatedPath = fs.Bool("elevated-path", false, "prepend shims to Windows HKLM PATH (requires elevation)")
		elevateSysPath = fs.Bool("elevate-system-path", false, "request UAC elevation for Windows HKLM PATH")
		noProfile = fs.Bool("no-profile", false, "skip shell profile edits")
		noUserPath = fs.Bool("no-user-path", false, "skip Windows HKCU PATH edit")
	} else if sub == "uninstall" {
		confirm = fs.Bool("confirm-owner", false, "confirm owner opt-in")
		elevatedPath = fs.Bool("elevated-path", false, "restore Windows HKLM PATH (requires elevation)")
		elevateSysPath = fs.Bool("elevate-system-path", false, "request UAC elevation for Windows HKLM PATH restore")
	}
	if err := fs.Parse(rest); err != nil {
		return 2
	}
	mgr, err := BuildManager(homeDir)
	if err != nil {
		return writeInstallErr(stdout, stderr, *asJSON, "INSTALL_FAILED", err)
	}
	switch sub {
	case "install":
		mf, err := mgr.Install(install.InstallOptions{
			ConfirmOwner:      *confirm,
			SystemPath:        *sysPath,
			ElevatedPath:      *elevatedPath,
			ElevateSystemPath: *elevateSysPath,
			NoProfile:         *noProfile,
			NoUserPath:        *noUserPath,
		})
		if err != nil {
			return writeInstallErr(stdout, stderr, *asJSON, "INSTALL_FAILED", err)
		}
		if *asJSON {
			writeJSON(stdout, map[string]any{"ok": true, "manifest": mf})
		} else {
			_, _ = fmt.Fprintf(stdout, "installed shell harness shims in %s\n", mf.ShimsDir)
		}
	case "uninstall":
		if err := mgr.UninstallWithOptions(install.UninstallOptions{
			ConfirmOwner:      *confirm,
			ElevatedPath:      *elevatedPath,
			ElevateSystemPath: *elevateSysPath,
		}); err != nil {
			return writeInstallErr(stdout, stderr, *asJSON, "UNINSTALL_FAILED", err)
		}
		if *asJSON {
			writeJSON(stdout, map[string]any{"ok": true})
		} else {
			_, _ = fmt.Fprintln(stdout, "uninstalled shell harness")
		}
	case "status":
		st, err := mgr.Status()
		if err != nil {
			return writeErr(stdout, stderr, *asJSON, "STATUS_FAILED", err.Error())
		}
		if *asJSON {
			writeJSON(stdout, st)
		} else {
			_, _ = fmt.Fprintf(stdout, "state: %s\n", st.State)
		}
	}
	return 0
}
