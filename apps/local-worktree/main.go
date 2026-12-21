// Command local-worktree implements the api_version 1 git-worktree WorkspacePort and guard app.
package main

import (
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
	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

type localWorktreeApp struct {
	sdkApp                                        *sdk.App
	state                                         *lwstate.LocalState
	worktreesDir, defaultBranch, repo, configRoot string
}

func newApp() *sdk.App {
	app := sdk.NewApp(sdk.AppMeta{Name: "local-worktree", Version: "0.3.0", Provides: []string{"workspace", "guard"}})
	lw := &localWorktreeApp{sdkApp: app, state: lwstate.NewLocalState(lwstate.DefaultStateDir(nil)), defaultBranch: "main"}
	app.OnInitialize = lw.onInitialize
	for method, handler := range map[string]sdk.Handler{
		"workspace.resolve_project_root": lw.resolveProjectRoot,
		"workspace.writable_roots":       lw.writableRoots,
		"workspace.acquire":              lw.acquire,
		"workspace.resume":               lw.resume,
		"workspace.status":               lw.status,
		"workspace.verify_session_lease": lw.verifySessionLease,
		"workspace.exec":                 lw.execCmd,
		"workspace.fs_read":              lw.fsRead,
		"workspace.fs_grep":              lw.fsGrep,
		"workspace.fs_glob":              lw.fsGlob,
		"workspace.fs_diff":              lw.fsDiff,
		"workspace.fs_write":             lw.fsWrite,
		"workspace.fs_edit":              lw.fsEdit,
		"workspace.commit_log": func(p map[string]any) (any, error) {
			return lw.gitOp(p, false, "commit_log", func(cwd string) (map[string]any, error) { return lwops.CommitLog(cwd, optStrPtr(p, "base_ref")) })
		},
		"workspace.compare_commits": func(p map[string]any) (any, error) {
			return lw.gitOp(p, false, "compare_commits", func(cwd string) (map[string]any, error) {
				return lwops.CompareCommits(cwd, strVal(p["base_oid"]), strVal(p["head_oid"]))
			})
		},
		"workspace.fetch": func(p map[string]any) (any, error) {
			return lw.gitOp(p, true, "fetch", func(cwd string) (map[string]any, error) {
				return lwops.Fetch(cwd, optStrPtr(p, "remote"), strVal(p["ref"]))
			})
		},
		"workspace.checkout": lw.checkout,
		"workspace.is_ancestor": func(p map[string]any) (any, error) {
			return lw.gitOp(p, false, "is_ancestor", func(cwd string) (map[string]any, error) {
				return lwops.IsAncestor(cwd, strVal(p["ancestor_ref"]), optStrPtr(p, "descendant_ref"))
			})
		},
		"workspace.rebase": func(p map[string]any) (any, error) {
			return lw.gitOp(p, true, "rebase", func(cwd string) (map[string]any, error) { return lwops.Rebase(cwd, strVal(p["onto_ref"])) })
		},
		"workspace.push": func(p map[string]any) (any, error) {
			return lw.gitOp(p, true, "push", func(cwd string) (map[string]any, error) {
				return lwops.Push(cwd, optStrPtr(p, "remote"), strVal(p["branch"]), boolParam(p, "force_with_lease", false))
			})
		},
		"workspace.park":    lw.park,
		"workspace.release": lw.release,
		"guard.eval":        lw.guardEval,
		"guard.stop":        lw.guardStop,
	} {
		app.Register(method, handler)
	}
	return app
}

func (a *localWorktreeApp) onInitialize(_ map[string]any) error {
	a.state = lwstate.NewLocalState(lwstate.DefaultStateDir(a.sdkApp.Env))
	opts, _ := a.sdkApp.Config["options"].(map[string]any)
	a.defaultBranch = firstNonEmpty(strVal(a.sdkApp.Config["default_branch"]), "main")
	a.repo = strVal(a.sdkApp.Config["repo"])
	a.configRoot = strVal(a.sdkApp.Config["project_root"])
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

func (a *localWorktreeApp) writableRoots(params map[string]any) (any, error) {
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
	return map[string]any{"writable_roots": []string{resolved}}, nil
}

func (a *localWorktreeApp) acquire(params map[string]any) (any, error) {
	root, err := a.resolveRoot(strVal(params["project_root"]))
	if err != nil {
		return nil, err
	}
	holder := strVal(params["holder"])
	if holder == "" {
		return nil, sdk.InvalidParamsError("missing holder", nil)
	}
	var rb [4]byte
	if _, err := rand.Read(rb[:]); err != nil {
		return nil, err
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
			return nil, err
		}
		wt = filepath.Join(baseWt, slug, wid)
	} else if wt, err = a.state.WorktreePath(repoKey, wid); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		return nil, err
	}
	defaultBr := firstNonEmpty(strVal(params["default_branch"]), a.defaultBranch)
	if _, err := lwstate.Git(root, true, "worktree", "add", "--detach", wt, lwstate.BaseRef(root, defaultBr)); err != nil {
		return nil, err
	}
	ss := lwstate.SHA256Str(strVal(params["session_id"]))
	if _, err := a.state.SaveLocalLease(wid, map[string]any{
		"workspace_id": wid, "holder": holder, "session_sha256": ss,
		"project_root": root, "worktree_path": wt, "default_branch": defaultBr,
		"repo": repoKey, "lease_branches": []string{}, "state": "active",
	}); err != nil {
		return nil, err
	}
	return lwstate.LeaseDict(wid, root, holder, ss, "", "active", &wt), nil
}

func (a *localWorktreeApp) resume(params map[string]any) (any, error) {
	wid, holder := strVal(params["workspace_id"]), strVal(params["holder"])
	root, lease, wt, err := a.loadLease(strVal(params["project_root"]), wid, false, nil)
	if err != nil {
		return nil, err
	}
	ss := firstNonEmpty(lwstate.SHA256Str(strVal(params["session_id"])), strVal(lease["session_sha256"]))
	lease["holder"], lease["session_sha256"], lease["state"] = holder, ss, "active"
	if _, err := a.state.SaveLocalLease(wid, lease); err != nil {
		return nil, err
	}
	return lwstate.LeaseDict(wid, root, holder, ss, lwstate.Branch(wt), "active", &wt), nil
}

func (a *localWorktreeApp) status(params map[string]any) (any, error) {
	root, err := a.resolveRoot(strVal(params["project_root"]))
	if err != nil {
		return nil, err
	}
	targetWid, out := strVal(params["workspace_id"]), []map[string]any{}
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
			out = append(out, lwstate.LeaseDict(lwid, root, strVal(lease["holder"]), strVal(lease["session_sha256"]), br, firstNonEmpty(strVal(lease["state"]), "active"), &wt))
		}
	}
	return map[string]any{"leases": out}, nil
}

func (a *localWorktreeApp) verifySessionLease(params map[string]any) (any, error) {
	sessionID := strVal(params["session_id"])
	if sessionID == "" {
		return map[string]any{"valid": false}, nil
	}
	stRes, err := a.status(map[string]any{"project_root": params["project_root"]})
	if err != nil {
		return nil, err
	}
	ss, headRef := lwstate.SHA256Str(sessionID), strVal(params["head_ref"])
	valid := slices.ContainsFunc(stRes.(map[string]any)["leases"].([]map[string]any), func(l map[string]any) bool {
		return l["state"] == "active" && l["session_sha256"] == ss && l["branch"] == headRef
	})
	return map[string]any{"valid": valid}, nil
}

func (a *localWorktreeApp) execCmd(params map[string]any) (any, error) {
	wid := strVal(params["workspace_id"])
	_, lease, wt, err := a.loadLease(strVal(params["project_root"]), wid, true, nil)
	if err != nil {
		return nil, err
	}
	cmd := strSlice(params["command"])
	if len(cmd) == 0 {
		return nil, sdk.InvalidError("command must be a non-empty list", nil)
	}
	runCwd := wt
	if cwd := strVal(params["cwd"]); cwd != "" {
		if runCwd, err = lwstate.SafePath(wt, cwd, true); err != nil {
			return nil, err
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
		return nil, err
	}
	if err := a.recordBranch(wid, lease, lwstate.Branch(wt)); err != nil {
		return nil, err
	}
	return map[string]any{"exit_code": res.ExitCode, "stdout": res.Stdout, "stderr": res.Stderr}, nil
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

func (a *localWorktreeApp) fsDiff(params map[string]any) (any, error) {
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

func (a *localWorktreeApp) park(params map[string]any) (any, error) {
	wid, holder := strVal(params["workspace_id"]), strVal(params["holder"])
	var holderPtr *string
	if holder != "" {
		holderPtr = &holder
	}
	root, lease, wt, err := a.loadLease(strVal(params["project_root"]), wid, false, holderPtr)
	if err != nil {
		return nil, err
	}
	lease["state"] = "parked"
	if params["reason"] != nil {
		lease["park_reason"] = strVal(params["reason"])
	}
	if _, err := a.state.SaveLocalLease(wid, lease); err != nil {
		return nil, err
	}
	return lwstate.LeaseDict(wid, root, firstNonEmpty(holder, strVal(lease["holder"])), strVal(lease["session_sha256"]), lwstate.Branch(wt), "parked", &wt), nil
}

func (a *localWorktreeApp) release(params map[string]any) (any, error) {
	wid, holder := strVal(params["workspace_id"]), strVal(params["holder"])
	root, lease, wt, err := a.loadLease(strVal(params["project_root"]), wid, false, &holder)
	if err != nil {
		return nil, err
	}
	if !boolParam(params, "discard", false) {
		if st, err := lwstate.Git(wt, true, "status", "--porcelain"); err != nil {
			return nil, err
		} else if strings.TrimSpace(st.Stdout) != "" {
			return nil, errors.New("dirty worktree")
		}
		repo, hsha := firstNonEmpty(strVal(params["repo"]), a.repo, strVal(lease["repo"])), strVal(lease["session_sha256"])
		if cb, err := a.state.FindCircuitBreaker(repo, "", wid); err != nil {
			return nil, err
		} else if cb != nil {
			return nil, fmt.Errorf("CIRCUIT_BREAKER: pr=%v", cb["pr"])
		}
		df := firstNonEmpty(strVal(lease["default_branch"]), a.defaultBranch)
		base := lwstate.BaseRef(root, df)
		headRes, err := lwstate.Git(wt, true, "rev-parse", "HEAD")
		if err != nil {
			return nil, err
		}
		headSHA, curBranch := strings.TrimSpace(headRes.Stdout), lwstate.Branch(wt)
		if boolParam(params, "pr_gate_required", true) && !boolParam(params, "receipt_verified", false) {
			if !lwstate.IsAncestor(wt, headSHA, base) || (curBranch != "" && curBranch != df) {
				if ok, err := a.state.HasValidReceipt(repo, firstNonEmpty(curBranch, "HEAD"), headSHA, hsha); err != nil {
					return nil, err
				} else if !ok {
					return nil, errors.New("RECEIPT_MISSING")
				}
			}
			for _, br := range strSlice(lease["lease_branches"]) {
				if br == "" || br == curBranch || br == df {
					continue
				}
				if res, err := lwstate.Git(root, false, "rev-parse", "--verify", "--quiet", br); err == nil && res.ExitCode == 0 {
					if bsha := strings.TrimSpace(res.Stdout); !lwstate.IsAncestor(root, bsha, base) {
						if ok, err := a.state.HasValidReceipt(repo, br, bsha, hsha); err != nil {
							return nil, err
						} else if !ok {
							return nil, fmt.Errorf("RECEIPT_MISSING: %s", br)
						}
					}
				}
			}
		}
		if _, err := lwstate.Git(root, true, "worktree", "remove", wt); err != nil {
			return nil, err
		}
	} else if rm, err := lwstate.Git(root, false, "worktree", "remove", "--force", wt); err != nil || rm.ExitCode != 0 {
		_ = os.RemoveAll(wt)
	}
	_, _ = lwstate.Git(root, false, "worktree", "prune")
	if _, err := a.state.DeleteLocalLease(wid); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "workspace_id": wid, "released": true}, nil
}

func (a *localWorktreeApp) guardEval(params map[string]any) (any, error) {
	return lwguard.Eval(lwguard.Config{DefaultStateDir: a.state.StateDir, ConfiguredRoot: a.configRoot, WorktreesDir: a.worktreesDir}, params), nil
}

func (a *localWorktreeApp) guardStop(params map[string]any) (any, error) {
	cfg := lwguard.Config{DefaultStateDir: a.state.StateDir, ConfiguredRoot: a.configRoot, WorktreesDir: a.worktreesDir}
	if _, ok := params["events"]; ok {
		return lwguard.EvalStop(cfg, params), nil
	}
	stRes, err := a.status(map[string]any{"project_root": firstNonEmpty(strVal(params["project_root"]), a.configRoot)})
	if err != nil {
		return sdk.GuardAllowResult("warning: failed to inspect local worktree leases: " + err.Error()), nil
	}
	sid, rootSID := strings.TrimSpace(strVal(params["session_id"])), strings.TrimSpace(strVal(params["root_session_id"]))
	sidHash, rootHash := lwstate.SHA256Str(sid), lwstate.SHA256Str(rootSID)
	var events []any
	for _, l := range stRes.(map[string]any)["leases"].([]map[string]any) {
		lsha, lholder := strVal(l["session_sha256"]), strings.TrimSpace(strVal(l["holder"]))
		if strVal(l["state"]) == "active" && ((sid == "" && rootSID == "") || (sid != "" && (lsha == sidHash || lholder == sid)) || (rootSID != "" && (lsha == rootHash || lholder == rootSID))) {
			events = append(events, map[string]any{"workspace_id": strVal(l["workspace_id"]), "action": "acquire", "stop_status": ""})
		}
	}
	evalP := map[string]any{"events": events}
	for k, v := range params {
		evalP[k] = v
	}
	return lwguard.EvalStop(cfg, evalP), nil
}
func main() { os.Exit(sdk.RunCLI(newApp(), os.Args[1:], os.Stdin, os.Stdout)) }
