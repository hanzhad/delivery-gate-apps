// Command local-worktree implements the api_version 1 git-worktree WorkspacePort and guard app.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hanzhad/delivery-gate-apps/apps/local-worktree/lwguard"
	"github.com/hanzhad/delivery-gate-apps/apps/local-worktree/lwops"
	"github.com/hanzhad/delivery-gate-apps/apps/local-worktree/lwstate"
	"github.com/hanzhad/delivery-gate/sdk"
)

type localWorktreeApp struct {
	state                                         *lwstate.LocalState
	worktreesDir, defaultBranch, repo, configRoot string
	extraWritableRoots                            []string
}

var (
	_ sdk.Workspace   = (*localWorktreeApp)(nil)
	_ sdk.Guard       = (*localWorktreeApp)(nil)
	_ sdk.StopGuard   = (*localWorktreeApp)(nil)
	_ sdk.Initializer = (*localWorktreeApp)(nil)
)

func lwMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "local-worktree", Version: "0.9.0"}
}

func newApp() *localWorktreeApp {
	return &localWorktreeApp{state: lwstate.NewLocalState(lwstate.DefaultStateDir(nil)), defaultBranch: "main"}
}

func (a *localWorktreeApp) extraHandlers() []sdk.ServeOption {
	wrap := func(fn func(map[string]any) (any, error)) sdk.HandlerFunc {
		return func(_ context.Context, p map[string]any) (any, error) { return fn(p) }
	}
	return []sdk.ServeOption{
		sdk.WithExtraHandler("workspace.resolve_project_root", wrap(a.resolveProjectRoot)),
		sdk.WithExtraHandler("workspace.fs_read", wrap(a.fsRead)),
		sdk.WithExtraHandler("workspace.fs_grep", wrap(a.fsGrep)),
		sdk.WithExtraHandler("workspace.fs_glob", wrap(a.fsGlob)),
		sdk.WithExtraHandler("workspace.fs_write", wrap(a.fsWrite)),
		sdk.WithExtraHandler("workspace.fs_edit", wrap(a.fsEdit)),
		sdk.WithExtraHandler("workspace.fetch", wrap(func(p map[string]any) (any, error) {
			return a.gitOp(p, true, "fetch", func(cwd string) (map[string]any, error) {
				return lwops.Fetch(cwd, optStrPtr(p, "remote"), strVal(p["ref"]))
			})
		})),
		sdk.WithExtraHandler("workspace.checkout", wrap(a.checkout)),
		sdk.WithExtraHandler("workspace.is_ancestor", wrap(func(p map[string]any) (any, error) {
			return a.gitOp(p, false, "is_ancestor", func(cwd string) (map[string]any, error) {
				return lwops.IsAncestor(cwd, strVal(p["ancestor_ref"]), optStrPtr(p, "descendant_ref"))
			})
		})),
		sdk.WithExtraHandler("workspace.rebase", wrap(func(p map[string]any) (any, error) {
			return a.gitOp(p, true, "rebase", func(cwd string) (map[string]any, error) { return lwops.Rebase(cwd, strVal(p["onto_ref"])) })
		})),
		sdk.WithExtraHandler("workspace.push", wrap(func(p map[string]any) (any, error) {
			return a.gitOp(p, true, "push", func(cwd string) (map[string]any, error) {
				return lwops.Push(cwd, optStrPtr(p, "remote"), strVal(p["branch"]), boolParam(p, "force_with_lease", false))
			})
		})),
	}
}

func (a *localWorktreeApp) Initialize(_ context.Context, params map[string]any) error {
	cfg, _ := params["config"].(map[string]any)
	env := map[string]string{}
	if rawEnv, ok := params["env"].(map[string]any); ok {
		for k, v := range rawEnv {
			env[k] = strVal(v)
		}
	}
	a.state = lwstate.NewLocalState(lwstate.DefaultStateDir(env))
	opts, _ := cfg["options"].(map[string]any)
	a.defaultBranch = firstNonEmpty(strVal(cfg["default_branch"]), "main")
	a.repo = strVal(cfg["repo"])
	a.configRoot = strVal(cfg["project_root"])
	a.extraWritableRoots = strSlice(opts["writable_roots"])
	if wtDir := strings.TrimSpace(strVal(opts["worktrees_dir"])); wtDir != "" {
		rawWt := lwstate.ExpandUser(wtDir)
		if !filepath.IsAbs(rawWt) && strings.TrimSpace(a.configRoot) != "" {
			rawWt = filepath.Join(strings.TrimSpace(a.configRoot), rawWt)
		}
		a.worktreesDir = rawWt
	} else {
		a.worktreesDir = ""
	}
	return nil
}

func (a *localWorktreeApp) CommitLog(_ context.Context, p map[string]any) ([]sdk.CommitInfo, error) {
	cwd, _, _, err := a.gitTarget(p, false, "commit_log")
	if err != nil {
		return nil, err
	}
	res, err := lwops.CommitLog(cwd, optStrPtr(p, "base_ref"))
	if err != nil {
		return nil, err
	}
	raw, _ := res["commits"].([]map[string]any)
	out := make([]sdk.CommitInfo, 0, len(raw))
	for _, c := range raw {
		out = append(out, sdk.CommitInfo{OID: firstNonEmpty(strVal(c["oid"]), strVal(c["sha"])), Message: strVal(c["message"])})
	}
	return out, nil
}

func (a *localWorktreeApp) CompareCommits(_ context.Context, p map[string]any) ([]sdk.ChangedFile, error) {
	cwd, _, _, err := a.gitTarget(p, false, "compare_commits")
	if err != nil {
		return nil, err
	}
	res, err := lwops.CompareCommits(cwd, strVal(p["base_oid"]), strVal(p["head_oid"]))
	if err != nil {
		return nil, err
	}
	raw, _ := res["files"].([]map[string]any)
	out := make([]sdk.ChangedFile, 0, len(raw))
	for _, f := range raw {
		cf := sdk.ChangedFile{Path: strVal(f["path"]), Status: strVal(f["status"]), Additions: intParam(f, "additions", 0), Deletions: intParam(f, "deletions", 0), Patch: strVal(f["patch"])}
		if prev := strVal(f["previous_path"]); prev != "" {
			cf.PreviousPath = &prev
		}
		out = append(out, cf)
	}
	return out, nil
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func optStrPtr(params map[string]any, key string) *string {
	if params[key] == nil {
		return nil
	}
	s := strVal(params[key])
	return &s
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

func intParam(params map[string]any, key string, def int) int {
	switch n := params[key].(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return parsed
		}
	}
	return def
}

func boolParam(params map[string]any, key string, def bool) bool {
	if b, ok := params[key].(bool); ok {
		return b
	}
	return def
}

func strSlice(v any) []string {
	switch s := v.(type) {
	case []string:
		return append([]string{}, s...)
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if item != nil {
				out = append(out, fmt.Sprint(item))
			}
		}
		return out
	}
	return nil
}

func (a *localWorktreeApp) resolveRoot(rawPath string) (string, error) {
	cleaned, err := lwstate.CleanRawRoot(rawPath)
	if err != nil {
		return "", err
	}
	return lwstate.RealPathBestEffort(lwstate.ExpandUser(cleaned))
}

func (a *localWorktreeApp) loadLease(projectRoot, wid string, requireActive bool, holder *string) (string, map[string]any, string, error) {
	root, err := a.resolveRoot(projectRoot)
	if err != nil {
		return "", nil, "", err
	}
	lease, err := a.state.ReadLocalLease(wid)
	if err != nil {
		return "", nil, "", err
	}
	if lease == nil || !lwops.PathsEqual(strVal(lease["project_root"]), root) {
		return "", nil, "", fmt.Errorf("unknown workspace: %s", wid)
	}
	if requireActive && strVal(lease["state"]) != "active" {
		return "", nil, "", fmt.Errorf("inactive workspace: %s", wid)
	}
	if holder != nil && strVal(lease["holder"]) != *holder {
		return "", nil, "", sdk.NewError(sdk.ErrCodePermissionDenied, fmt.Sprintf("holder mismatch: %q", *holder), nil)
	}
	wt := strVal(lease["worktree_path"])
	if fi, err := os.Stat(wt); err != nil || !fi.IsDir() {
		return "", nil, "", fmt.Errorf("missing worktree: %s", wt)
	}
	return root, lease, wt, nil
}

func (a *localWorktreeApp) recordBranch(wid string, lease map[string]any, br string) error {
	df := firstNonEmpty(strVal(lease["default_branch"]), a.defaultBranch)
	branches := strSlice(lease["lease_branches"])
	if br != "" && br != df && !slices.Contains(branches, br) {
		lease["lease_branches"] = append(branches, br)
		_, err := a.state.SaveLocalLease(wid, lease)
		return err
	}
	return nil
}

func (a *localWorktreeApp) gitTarget(params map[string]any, mut bool, op string) (string, string, map[string]any, error) {
	root, err := a.resolveRoot(strVal(params["project_root"]))
	if err != nil {
		return "", "", nil, err
	}
	wid := strVal(params["workspace_id"])
	if lwstate.IsMainWS(wid) {
		if mut {
			return "", "", nil, sdk.NewError(sdk.ErrCodePermissionDenied, op+" read-only @main", nil)
		}
		return root, wid, nil, nil
	}
	_, lease, wt, err := a.loadLease(root, wid, true, nil)
	return wt, wid, lease, err
}

func (a *localWorktreeApp) resolveProjectRoot(params map[string]any) (any, error) {
	root, err := a.resolveRoot(strVal(params["raw_path"]))
	if err != nil {
		return nil, err
	}
	return map[string]any{"project_root": root}, nil
}

func (a *localWorktreeApp) WritableRoots(_ context.Context, params map[string]any) ([]string, error) {
	rawPR, root := strings.TrimSpace(firstNonEmpty(strVal(params["project_root"]), a.configRoot)), ""
	if rawPR != "" {
		var err error
		if root, err = a.resolveRoot(rawPR); err != nil {
			return nil, err
		}
	}
	target := lwstate.ExpandUser(a.state.WorktreesDir)
	if a.worktreesDir != "" {
		target = a.worktreesDir
		if !filepath.IsAbs(target) && root != "" {
			target = filepath.Join(root, target)
		}
	}
	resolved, err := lwstate.RealPathBestEffort(target)
	if err != nil {
		return nil, err
	}
	roots := []string{resolved}
	for _, extra := range a.extraWritableRoots {
		cand := lwstate.ExpandUser(strings.TrimSpace(extra))
		if cand == "" {
			continue
		}
		if !filepath.IsAbs(cand) && root != "" {
			cand = filepath.Join(root, cand)
		}
		if r, err := lwstate.RealPathBestEffort(cand); err == nil && !slices.Contains(roots, r) {
			roots = append(roots, r)
		}
	}
	return roots, nil
}

func (a *localWorktreeApp) Acquire(_ context.Context, params map[string]any) (sdk.WorkspaceLease, error) {
	root, err := a.resolveRoot(strVal(params["project_root"]))
	if err != nil {
		return sdk.WorkspaceLease{}, err
	}
	holder := strVal(params["holder"])
	if holder == "" {
		return sdk.WorkspaceLease{}, sdk.ErrInvalidParams("missing holder")
	}
	var rb [4]byte
	if _, err := rand.Read(rb[:]); err != nil {
		return sdk.WorkspaceLease{}, err
	}
	wid := "wt-" + hex.EncodeToString(rb[:])
	repoKey := firstNonEmpty(a.repo, strVal(params["repo"]), filepath.Base(root))
	var wt string
	if a.worktreesDir != "" {
		baseWt := a.worktreesDir
		if !filepath.IsAbs(baseWt) {
			baseWt = filepath.Join(root, baseWt)
		}
		slug, err := lwstate.Slug(repoKey)
		if err != nil {
			return sdk.WorkspaceLease{}, err
		}
		wt = filepath.Join(baseWt, slug, wid)
	} else if wt, err = a.state.WorktreePath(repoKey, wid); err != nil {
		return sdk.WorkspaceLease{}, err
	}
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		return sdk.WorkspaceLease{}, err
	}
	defaultBr := firstNonEmpty(strVal(params["default_branch"]), a.defaultBranch)
	if _, err := lwstate.Git(root, true, "worktree", "add", "--detach", wt, lwstate.BaseRef(root, defaultBr)); err != nil {
		return sdk.WorkspaceLease{}, err
	}
	ss := lwstate.SHA256Str(strVal(params["session_id"]))
	if _, err := a.state.SaveLocalLease(wid, map[string]any{
		"workspace_id": wid, "holder": holder, "session_sha256": ss,
		"project_root": root, "worktree_path": wt, "default_branch": defaultBr,
		"repo": repoKey, "lease_branches": []string{}, "state": "active",
	}); err != nil {
		return sdk.WorkspaceLease{}, err
	}
	return sdk.WorkspaceLease{WorkspaceID: wid, ProjectRoot: root, Holder: holder, SessionSHA256: ss, State: "active", WorkspacePath: &wt}, nil
}

func (a *localWorktreeApp) Resume(_ context.Context, params map[string]any) (sdk.WorkspaceLease, error) {
	wid, holder := strVal(params["workspace_id"]), strVal(params["holder"])
	root, lease, wt, err := a.loadLease(strVal(params["project_root"]), wid, false, nil)
	if err != nil {
		return sdk.WorkspaceLease{}, err
	}
	ss := firstNonEmpty(lwstate.SHA256Str(strVal(params["session_id"])), strVal(lease["session_sha256"]))
	lease["holder"], lease["session_sha256"], lease["state"] = holder, ss, "active"
	if _, err := a.state.SaveLocalLease(wid, lease); err != nil {
		return sdk.WorkspaceLease{}, err
	}
	return sdk.WorkspaceLease{WorkspaceID: wid, ProjectRoot: root, Holder: holder, SessionSHA256: ss, Branch: lwstate.Branch(wt), State: "active", WorkspacePath: &wt}, nil
}

func (a *localWorktreeApp) Status(_ context.Context, params map[string]any) ([]sdk.WorkspaceLease, error) {
	root, err := a.resolveRoot(strVal(params["project_root"]))
	if err != nil {
		return nil, err
	}
	targetWid, out := strVal(params["workspace_id"]), []sdk.WorkspaceLease{}
	if fi, err := os.Stat(a.state.LocalLeasesDir); err == nil && fi.IsDir() {
		matches, _ := filepath.Glob(filepath.Join(a.state.LocalLeasesDir, "*.json"))
		sort.Strings(matches)
		for _, p := range matches {
			lease, err := a.state.ReadLocalLease(strings.TrimSuffix(filepath.Base(p), ".json"))
			if err != nil || lease == nil || !lwops.PathsEqual(strVal(lease["project_root"]), root) {
				continue
			}
			lwid := strVal(lease["workspace_id"])
			if targetWid != "" && lwid != targetWid {
				continue
			}
			wt, br := strVal(lease["worktree_path"]), ""
			if wfi, err := os.Stat(wt); err == nil && wfi.IsDir() {
				br = lwstate.Branch(wt)
			}
			wtCopy := wt
			out = append(out, sdk.WorkspaceLease{WorkspaceID: lwid, ProjectRoot: root, Holder: strVal(lease["holder"]), SessionSHA256: strVal(lease["session_sha256"]), Branch: br, State: firstNonEmpty(strVal(lease["state"]), "active"), WorkspacePath: &wtCopy})
		}
	}
	return out, nil
}

func (a *localWorktreeApp) VerifySessionLease(ctx context.Context, params map[string]any) (bool, error) {
	sessionID := strVal(params["session_id"])
	if sessionID == "" {
		return false, nil
	}
	leases, err := a.Status(ctx, map[string]any{"project_root": params["project_root"]})
	if err != nil {
		return false, err
	}
	ss, headRef := lwstate.SHA256Str(sessionID), strVal(params["head_ref"])
	return slices.ContainsFunc(leases, func(l sdk.WorkspaceLease) bool {
		return l.State == "active" && l.SessionSHA256 == ss && l.Branch == headRef
	}), nil
}

func (a *localWorktreeApp) Exec(_ context.Context, params map[string]any) (sdk.ExecResult, error) {
	wid := strVal(params["workspace_id"])
	_, lease, wt, err := a.loadLease(strVal(params["project_root"]), wid, true, nil)
	if err != nil {
		return sdk.ExecResult{}, err
	}
	cmd := strSlice(params["command"])
	if len(cmd) == 0 {
		return sdk.ExecResult{}, sdk.ErrInvalid("command must be a non-empty list")
	}
	runCwd := wt
	if cwd := strVal(params["cwd"]); cwd != "" {
		if runCwd, err = lwstate.SafePath(wt, cwd, true); err != nil {
			return sdk.ExecResult{}, err
		}
	}
	var timeout time.Duration
	switch n := params["timeout"].(type) {
	case float64:
		timeout = time.Duration(n * float64(time.Second))
	case int:
		timeout = time.Duration(n) * time.Second
	}
	res, err := lwstate.RunProc(cmd, runCwd, timeout)
	if err != nil {
		return sdk.ExecResult{}, err
	}
	if err := a.recordBranch(wid, lease, lwstate.Branch(wt)); err != nil {
		return sdk.ExecResult{}, err
	}
	return sdk.ExecResult{ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr}, nil
}

func (a *localWorktreeApp) fsReadOnly(params map[string]any, mainFn func(root string) (map[string]any, error), wtFn func(wt string) (map[string]any, error)) (any, error) {
	root, err := a.resolveRoot(strVal(params["project_root"]))
	if err != nil {
		return nil, err
	}
	wid := strVal(params["workspace_id"])
	if lwstate.IsMainWS(wid) {
		return mainFn(root)
	}
	_, _, wt, err := a.loadLease(root, wid, true, nil)
	if err != nil {
		return nil, err
	}
	return wtFn(wt)
}

func (a *localWorktreeApp) fsRead(params map[string]any) (any, error) {
	rel, off, lim := strVal(params["path"]), intParam(params, "offset_line", 1), intParam(params, "limit_lines", 400)
	return a.fsReadOnly(params, func(r string) (map[string]any, error) { return lwops.FSReadMain(r, a.defaultBranch, rel, off, lim) }, func(w string) (map[string]any, error) { return lwops.FSReadWorktree(w, rel, off, lim) })
}

func (a *localWorktreeApp) fsGrep(params map[string]any) (any, error) {
	pat, rel := strVal(params["pattern"]), strVal(params["path"])
	return a.fsReadOnly(params, func(r string) (map[string]any, error) { return lwops.FSGrepMain(r, a.defaultBranch, pat, rel) }, func(w string) (map[string]any, error) { return lwops.FSGrepWorktree(w, pat, rel) })
}

func (a *localWorktreeApp) fsGlob(params map[string]any) (any, error) {
	pat := strVal(params["pattern"])
	return a.fsReadOnly(params, func(r string) (map[string]any, error) { return lwops.FSGlobMain(r, a.defaultBranch, pat) }, func(w string) (map[string]any, error) { return lwops.FSGlobWorktree(w, pat) })
}

func (a *localWorktreeApp) FSDiff(_ context.Context, params map[string]any) (map[string]any, error) {
	root, err := a.resolveRoot(strVal(params["project_root"]))
	if err != nil {
		return nil, err
	}
	wid := strVal(params["workspace_id"])
	if lwstate.IsMainWS(wid) {
		return map[string]any{"ok": true, "diff": "", "truncated": false}, nil
	}
	_, lease, wt, err := a.loadLease(root, wid, true, nil)
	if err != nil {
		return nil, err
	}
	return lwops.FSDiffWorktree(root, wt, strVal(params["base_ref"]), firstNonEmpty(strVal(lease["default_branch"]), a.defaultBranch))
}

func (a *localWorktreeApp) fsWrite(params map[string]any) (any, error) {
	wid := strVal(params["workspace_id"])
	if lwstate.IsMainWS(wid) {
		return nil, sdk.NewError(sdk.ErrCodePermissionDenied, "write read-only @main", nil)
	}
	_, _, wt, err := a.loadLease(strVal(params["project_root"]), wid, true, nil)
	if err != nil {
		return nil, err
	}
	return lwops.FSWriteWorktree(wt, strVal(params["path"]), strVal(params["content"]), strVal(params["expected_sha256"]))
}

func (a *localWorktreeApp) fsEdit(params map[string]any) (any, error) {
	wid := strVal(params["workspace_id"])
	if lwstate.IsMainWS(wid) {
		return nil, sdk.NewError(sdk.ErrCodePermissionDenied, "edit read-only @main", nil)
	}
	var edits []map[string]any
	switch raw := params["edits"].(type) {
	case []map[string]any:
		edits = raw
	case []any:
		for _, item := range raw {
			if m, ok := item.(map[string]any); ok {
				edits = append(edits, m)
			}
		}
	}
	_, _, wt, err := a.loadLease(strVal(params["project_root"]), wid, true, nil)
	if err != nil {
		return nil, err
	}
	return lwops.FSEditWorktree(wt, strVal(params["path"]), edits, strVal(params["expected_sha256"]))
}

func (a *localWorktreeApp) gitOp(params map[string]any, mut bool, op string, fn func(cwd string) (map[string]any, error)) (any, error) {
	cwd, _, _, err := a.gitTarget(params, mut, op)
	if err != nil {
		return nil, err
	}
	return fn(cwd)
}

func (a *localWorktreeApp) checkout(params map[string]any) (any, error) {
	cwd, wid, lease, err := a.gitTarget(params, true, "checkout")
	if err != nil {
		return nil, err
	}
	res, err := lwops.Checkout(cwd, strVal(params["branch"]), optStrPtr(params, "start_point"), boolParam(params, "create", false))
	if err != nil {
		return nil, err
	}
	if lease != nil {
		if err := a.recordBranch(wid, lease, res["branch"].(string)); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func (a *localWorktreeApp) Park(_ context.Context, params map[string]any) (sdk.WorkspaceLease, error) {
	wid, holder := strVal(params["workspace_id"]), strVal(params["holder"])
	var holderPtr *string
	if holder != "" {
		holderPtr = &holder
	}
	root, lease, wt, err := a.loadLease(strVal(params["project_root"]), wid, false, holderPtr)
	if err != nil {
		return sdk.WorkspaceLease{}, err
	}
	lease["state"] = "parked"
	if params["reason"] != nil {
		lease["park_reason"] = strVal(params["reason"])
	}
	if _, err := a.state.SaveLocalLease(wid, lease); err != nil {
		return sdk.WorkspaceLease{}, err
	}
	return sdk.WorkspaceLease{WorkspaceID: wid, ProjectRoot: root, Holder: firstNonEmpty(holder, strVal(lease["holder"])), SessionSHA256: strVal(lease["session_sha256"]), Branch: lwstate.Branch(wt), State: "parked", WorkspacePath: &wt}, nil
}

func (a *localWorktreeApp) Release(_ context.Context, params map[string]any) error {
	wid, holder := strVal(params["workspace_id"]), strVal(params["holder"])
	root, lease, wt, err := a.loadLease(strVal(params["project_root"]), wid, false, &holder)
	if err != nil {
		return err
	}
	if !boolParam(params, "discard", false) {
		if st, err := lwstate.Git(wt, true, "status", "--porcelain"); err != nil {
			return err
		} else if strings.TrimSpace(st.Stdout) != "" {
			return errors.New("dirty worktree")
		}
		repo, hsha := firstNonEmpty(strVal(params["repo"]), a.repo, strVal(lease["repo"])), strVal(lease["session_sha256"])
		if cb, err := a.state.FindCircuitBreaker(repo, "", wid); err != nil {
			return err
		} else if cb != nil {
			return fmt.Errorf("CIRCUIT_BREAKER: pr=%v", cb["pr"])
		}
		df := firstNonEmpty(strVal(lease["default_branch"]), a.defaultBranch)
		base := lwstate.BaseRef(root, df)
		headRes, err := lwstate.Git(wt, true, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		headSHA, curBranch := strings.TrimSpace(headRes.Stdout), lwstate.Branch(wt)
		if boolParam(params, "pr_gate_required", true) && !boolParam(params, "receipt_verified", false) {
			if !lwstate.IsAncestor(wt, headSHA, base) || (curBranch != "" && curBranch != df) {
				if ok, err := a.state.HasValidReceipt(repo, firstNonEmpty(curBranch, "HEAD"), headSHA, hsha); err != nil {
					return err
				} else if !ok {
					return errors.New("RECEIPT_MISSING")
				}
			}
			for _, br := range strSlice(lease["lease_branches"]) {
				if br == "" || br == curBranch || br == df {
					continue
				}
				if res, err := lwstate.Git(root, false, "rev-parse", "--verify", "--quiet", br); err == nil && res.ExitCode == 0 {
					if bsha := strings.TrimSpace(res.Stdout); !lwstate.IsAncestor(root, bsha, base) {
						if ok, err := a.state.HasValidReceipt(repo, br, bsha, hsha); err != nil {
							return err
						} else if !ok {
							return fmt.Errorf("RECEIPT_MISSING: %s", br)
						}
					}
				}
			}
		}
		if _, err := lwstate.Git(root, true, "worktree", "remove", wt); err != nil {
			return err
		}
	} else if rm, err := lwstate.Git(root, false, "worktree", "remove", "--force", wt); err != nil || rm.ExitCode != 0 {
		_ = os.RemoveAll(wt)
	}
	_, _ = lwstate.Git(root, false, "worktree", "prune")
	_, err = a.state.DeleteLocalLease(wid)
	return err
}

func (a *localWorktreeApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	return lwguard.Eval(lwguard.Config{DefaultStateDir: a.state.StateDir, ConfiguredRoot: a.configRoot, WorktreesDir: a.worktreesDir}, params), nil
}

func (a *localWorktreeApp) Stop(ctx context.Context, params map[string]any) (sdk.GuardResult, error) {
	cfg := lwguard.Config{DefaultStateDir: a.state.StateDir, ConfiguredRoot: a.configRoot, WorktreesDir: a.worktreesDir}
	if _, ok := params["events"]; ok {
		return lwguard.EvalStop(cfg, params), nil
	}
	leases, err := a.Status(ctx, map[string]any{"project_root": firstNonEmpty(strVal(params["project_root"]), a.configRoot)})
	if err != nil {
		return sdk.GuardAllowResult("warning: failed to inspect local worktree leases: " + err.Error()), nil
	}
	sid, rootSID := strings.TrimSpace(strVal(params["session_id"])), strings.TrimSpace(strVal(params["root_session_id"]))
	sidHash, rootHash := lwstate.SHA256Str(sid), lwstate.SHA256Str(rootSID)
	var events []any
	for _, l := range leases {
		lsha, lholder := l.SessionSHA256, strings.TrimSpace(l.Holder)
		if l.State == "active" && ((sid == "" && rootSID == "") || (sid != "" && (lsha == sidHash || lholder == sid)) || (rootSID != "" && (lsha == rootHash || lholder == rootSID))) {
			events = append(events, map[string]any{"workspace_id": l.WorkspaceID, "action": "acquire", "stop_status": ""})
		}
	}
	evalP := map[string]any{"events": events}
	for k, v := range params {
		evalP[k] = v
	}
	return lwguard.EvalStop(cfg, evalP), nil
}
func main() {
	lw := newApp()
	os.Exit(sdk.RunCLI(lw, lwMeta(), os.Args[1:], os.Stdin, os.Stdout, lw.extraHandlers()...))
}
