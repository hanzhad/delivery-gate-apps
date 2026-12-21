package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adoguard"
	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adostate"
	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adotransport"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

type adoApp struct {
	client *adotransport.Client
}

func newADOApp(runner adotransport.Runner) (*adoApp, *sdk.App) {
	a := &adoApp{client: adotransport.New(runner)}
	app := sdk.NewApp(sdk.AppMeta{Name: "agent-devcontainers-orchestrator", Version: "0.6.0", Provides: []string{"workspace", "guard"}})
	app.OnInitialize = func(_ map[string]any) error {
		a.client.Repo, a.client.ConfiguredRoot = strVal(app.Config["repo"]), strVal(app.Config["project_root"])
		opts, _ := app.Config["options"].(map[string]any)
		return a.client.Configure(opts, app.Env)
	}
	for name, h := range map[string]sdk.Handler{
		"workspace.resolve_project_root": a.resolveProjectRoot,
		"workspace.writable_roots":       func(map[string]any) (any, error) { return map[string]any{"writable_roots": []string{}}, nil },
		"workspace.project_clone":        a.projectClone,
		"workspace.acquire":              a.acquire,
		"workspace.resume":               a.resume,
		"workspace.status":               a.status,
		"workspace.verify_session_lease": a.verifySessionLease,
		"workspace.exec":                 a.execCmd,
		"workspace.fs_read":              a.fsRead,
		"workspace.fs_grep":              a.fsGrep,
		"workspace.fs_glob":              a.fsGlob,
		"workspace.fs_diff":              a.fsDiff,
		"workspace.fs_write":             a.fsWrite,
		"workspace.fs_edit":              a.fsEdit,
		"workspace.commit_log":           a.commitLog,
		"workspace.compare_commits":      a.compareCommits,
		"workspace.fetch":                a.fetch,
		"workspace.checkout":             a.checkout,
		"workspace.is_ancestor":          a.isAncestor,
		"workspace.rebase":               a.rebase,
		"workspace.push":                 a.push,
		"workspace.park":                 a.park,
		"workspace.release":              a.release,
		"guard.eval":                     func(p map[string]any) (any, error) { return adoguard.Eval(p, a.client.TokensDir), nil },
		"guard.stop":                     a.guardStop,
	} {
		app.Register(name, h)
	}
	return a, app
}

func (a *adoApp) resolveProjectRoot(p map[string]any) (any, error) {
	r, err := a.client.ResolveRoot(strVal(p["raw_path"]))
	if err != nil {
		return nil, err
	}
	return map[string]any{"project_root": r}, nil
}

func (a *adoApp) projectClone(p map[string]any) (any, error) {
	repo := strings.TrimSpace(firstNonEmpty(strVal(p["repo"]), strVal(p["project"]), strVal(p["project_root"]), a.client.Repo))
	if repo == "" || strings.HasPrefix(repo, "-") || strings.ContainsAny(repo, " \t\n\x00") {
		return nil, sdk.InvalidError("invalid repo for project_clone", nil)
	}
	return a.client.IPC("project_clone", map[string]any{"repo": repo}, intVal(p["timeout"]))
}

func (a *adoApp) acquire(p map[string]any) (any, error) {
	holder, sidIn := strVal(p["holder"]), strVal(p["session_id"])
	opts, _ := p["options"].(map[string]any)
	opt := func(k string) any {
		if opts != nil && opts[k] != nil {
			return opts[k]
		}
		return p[k]
	}
	cs := strings.ToLower(strings.TrimSpace(strVal(opt("config_source"))))
	if cs != "" && !slices.Contains([]string{"auto", "local", "remote"}, cs) {
		return nil, sdk.InvalidError("invalid config_source: "+cs, nil)
	}
	ij := strVal(opt("inline_json"))
	if m, ok := opt("inline_json").(map[string]any); ok {
		b, _ := json.Marshal(m)
		ij = string(b)
	}
	rawPR, root := strings.TrimSpace(strVal(p["project_root"])), ""
	if rawPR != "" || strings.TrimSpace(ij) == "" {
		var err error
		if root, err = a.client.ResolveRoot(rawPR); err != nil {
			return nil, err
		}
	}
	var dcFiles map[string]string
	if rawDC := opt("devcontainer_files"); rawDC != nil {
		var err error
		if dcFiles, err = adostate.ValidateDCFiles(rawDC); err != nil {
			return nil, err
		}
	}
	slot, rh := firstNonEmpty(strVal(opt("slot_id")), strVal(opt("slot"))), firstNonEmpty(strVal(opt("project_remote_hint")), strVal(opt("remote_hint")))
	pl := map[string]any{"holder": holder}
	setNonEmpty(pl, [][2]string{
		{"project", root},
		{"session_id", sidIn},
		{"root_session_id", strVal(opt("root_session_id"))},
		{"slot_id", slot},
		{"inline_json", ij},
		{"config_source", cs},
		{"project_remote_hint", rh},
	})
	if len(dcFiles) > 0 {
		pl["devcontainer_files"] = dcFiles
	}
	for _, f := range []string{"ephemeral", "wait", "fresh_db", "refresh"} {
		if boolVal(opt(f)) {
			pl[f] = true
		}
	}
	if t := intVal(opt("timeout_sec")); t > 0 {
		pl["timeout_sec"] = t
	}
	if ah := strSlice(opt("allow_hosts")); len(ah) > 0 {
		pl["allow_hosts"] = ah
	}
	d, err := a.client.IPC("acquire", pl, intVal(opt("cmd_timeout")))
	if err != nil {
		return nil, err
	}
	delete(d, "lease_token")
	sid := strings.TrimSpace(firstNonEmpty(strVal(d["slot_id"]), strVal(d["slot"]), strVal(d["id"])))
	if sid == "" {
		return nil, sdk.BlockedInfraError("ipc acquire returned no slot_id", nil)
	}
	res := adostate.LeaseDict(sid, firstNonEmpty(root, "."), firstNonEmpty(strVal(d["holder"]), holder), adostate.SHA256Hex(sidIn), adostate.SlotBranch(d), adostate.MapState(strVal(d["state"])), adostate.SlotRepo(d))
	res["devcontainer_source"], res["devcontainer_sha256"] = strVal(d["devcontainer_source"]), strVal(d["devcontainer_sha256"])
	return res, nil
}

func (a *adoApp) resume(p map[string]any) (any, error) {
	root, err := a.client.ResolveRoot(strVal(p["project_root"]))
	if err != nil {
		return nil, err
	}
	wid, holder, sidIn := strVal(p["workspace_id"]), strVal(p["holder"]), strVal(p["session_id"])
	pl := map[string]any{}
	setNonEmpty(pl, [][2]string{
		{"target", wid},
		{"slot_id", wid},
		{"project", root},
		{"holder", holder},
		{"session_id", sidIn},
		{"root_session_id", strVal(p["root_session_id"])},
	})
	if boolVal(p["takeover"]) {
		pl["takeover"] = true
	}
	if ah := strSlice(p["allow_hosts"]); len(ah) > 0 {
		pl["allow_hosts"] = ah
	}
	d, err := a.client.IPC("resume", pl, 0)
	if err != nil {
		return nil, err
	}
	delete(d, "lease_token")
	return adostate.LeaseDict(firstNonEmpty(strVal(d["slot_id"]), wid), root, firstNonEmpty(strVal(d["holder"]), holder), firstNonEmpty(adostate.SHA256Hex(sidIn), strVal(d["session_sha256"])), adostate.SlotBranch(d), adostate.MapState(strVal(d["state"])), adostate.SlotRepo(d)), nil
}

func (a *adoApp) status(p map[string]any) (any, error) {
	root, err := a.client.ResolveRoot(strVal(p["project_root"]))
	if err != nil {
		return nil, err
	}
	wid := strVal(p["workspace_id"])
	d, err := a.client.IPC("status", map[string]any{"project": root}, 0)
	if err != nil {
		return nil, err
	}
	leases := adostate.CollectLeases(d, root, wid)
	if len(leases) == 0 && wid != "" {
		if d2, err2 := a.client.IPC("status", map[string]any{}, 0); err2 == nil {
			leases = adostate.CollectLeases(d2, root, wid)
		}
	}
	return map[string]any{"leases": leases}, nil
}

func (a *adoApp) verifySessionLease(p map[string]any) (any, error) {
	sid := strings.TrimSpace(strVal(p["session_id"]))
	if sid == "" {
		return map[string]any{"valid": false}, nil
	}
	root, err := a.client.ResolveRoot(strVal(p["project_root"]))
	if err != nil {
		return nil, err
	}
	d, err := a.client.IPC("status", map[string]any{"project": root}, 0)
	if err != nil {
		return map[string]any{"valid": false}, nil
	}
	want, headRef, wid := adostate.SHA256Hex(sid), strVal(p["head_ref"]), strVal(p["workspace_id"])
	if slots, ok := d["slots"].([]any); ok {
		for _, item := range slots {
			s, ok := item.(map[string]any)
			slotID := firstNonEmpty(strVal(s["slot_id"]), strVal(s["slot"]), strVal(s["id"]))
			if ok && adostate.SlotMatch(slotID, wid) &&
				strings.ToLower(firstNonEmpty(strVal(s["state"]), "active")) == "active" &&
				(headRef == "" || adostate.SlotBranch(s) == "" || adostate.SlotBranch(s) == headRef) &&
				strings.EqualFold(strings.TrimSpace(strVal(s["session_sha256"])), want) {
				return map[string]any{"valid": true}, nil
			}
		}
	}
	return map[string]any{"valid": false}, nil
}

func (a *adoApp) execCmd(p map[string]any) (any, error) {
	if _, err := a.client.ResolveRoot(strVal(p["project_root"])); err != nil {
		return nil, err
	}
	rawCmd, ok := p["command"].([]any)
	if !ok || len(rawCmd) == 0 {
		return nil, sdk.InvalidParamsError("command must be a non-empty list", nil)
	}
	cmd := make([]string, 0, len(rawCmd))
	for _, c := range rawCmd {
		cmd = append(cmd, fmt.Sprint(c))
	}
	pl := map[string]any{
		"slot_id": strVal(p["workspace_id"]),
		"command": cmd,
	}
	setNonEmpty(pl, [][2]string{
		{"session_id", strVal(p["session_id"])},
		{"root_session_id", strVal(p["root_session_id"])},
		{"holder", strVal(p["holder"])},
		{"cwd", strVal(p["cwd"])},
	})
	if t := intVal(p["timeout"]); t > 0 {
		pl["timeout_sec"] = t
	}
	if envMap, ok := p["env"].(map[string]any); ok && len(envMap) > 0 {
		envStr := make(map[string]string, len(envMap))
		for k, v := range envMap {
			envStr[k] = fmt.Sprint(v)
		}
		pl["env"] = envStr
	}
	d, err := a.client.IPC("exec", pl, intVal(p["timeout"]))
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"exit_code": intVal(d["exit_code"]),
		"stdout":    adostate.Redact(strVal(d["stdout"])),
		"stderr":    adostate.Redact(strVal(d["stderr"])),
	}, nil
}

func (a *adoApp) fs(p map[string]any, opName string, payload map[string]any, mut bool) (map[string]any, error) {
	root, err := a.client.ResolveRoot(strVal(p["project_root"]))
	if err != nil {
		return nil, err
	}
	sl, sidIn := strVal(p["workspace_id"]), strVal(p["session_id"])
	if sl == "" || sl == "main" || sl == "@main" {
		if mut {
			return nil, sdk.NewError(sdk.ErrCodePermissionDenied, opName+" read-only @main", nil)
		}
		sl = "@main"
	}
	body := map[string]any{"op": opName, "slot_id": sl, "project": root}
	setNonEmpty(body, [][2]string{
		{"session_id", sidIn},
		{"root_session_id", strVal(p["root_session_id"])},
	})
	for k, v := range payload {
		if k != "lease_token" {
			body[k] = v
		}
	}
	d, err := a.client.IPC("fs", body, 0)
	if err != nil {
		return nil, err
	}
	delete(d, "lease_token")
	return d, nil
}

func (a *adoApp) fsRead(p map[string]any) (any, error) {
	rel, off, lim := strVal(p["path"]), max(1, intVal(p["offset_line"])), intVal(p["limit_lines"])
	if lim == 0 {
		lim = 400
	}
	pl := map[string]any{"path": rel, "start_line": off}
	if lim > 0 {
		pl["end_line"] = off + lim - 1
	}
	d, err := a.fs(p, "read", pl, false)
	if err != nil {
		return nil, err
	}
	content, total := strVal(d["content"]), intVal(d["total_lines"])
	if d["total_lines"] == nil && content != "" {
		total = len(strings.Split(strings.TrimSuffix(content, "\n"), "\n"))
	}
	return map[string]any{"ok": true, "path": firstNonEmpty(strVal(d["path"]), rel), "content": content, "sha256": strVal(d["sha256"]), "total_lines": total}, nil
}

func (a *adoApp) fsGrep(p map[string]any) (any, error) {
	pl := map[string]any{"pattern": strVal(p["pattern"])}
	setNonEmpty(pl, [][2]string{{"path", strVal(p["path"])}, {"subdir", strVal(p["subdir"])}})
	d, err := a.fs(p, "grep", pl, false)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "matches": d["matches"], "truncated": boolVal(d["truncated"])}, nil
}

func (a *adoApp) fsGlob(p map[string]any) (any, error) {
	pl := map[string]any{"pattern": strVal(p["pattern"])}
	setNonEmpty(pl, [][2]string{{"subdir", strVal(p["subdir"])}})
	d, err := a.fs(p, "glob", pl, false)
	if err != nil {
		return nil, err
	}
	raw := d["paths"]
	if raw == nil {
		raw = d["matches"]
	}
	return map[string]any{"ok": true, "paths": raw, "truncated": boolVal(d["truncated"])}, nil
}

func (a *adoApp) fsDiff(p map[string]any) (any, error) {
	pl := map[string]any{}
	setNonEmpty(pl, [][2]string{{"base_ref", strVal(p["base_ref"])}})
	d, err := a.fs(p, "diff", pl, false)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "diff": strVal(d["diff"]), "truncated": boolVal(d["truncated"])}, nil
}

func (a *adoApp) fsWrite(p map[string]any) (any, error) {
	rel, content := strVal(p["path"]), strVal(p["content"])
	pl := map[string]any{"path": rel, "content": content}
	setNonEmpty(pl, [][2]string{{"expected_sha256", strVal(p["expected_sha256"])}})
	d, err := a.fs(p, "write", pl, true)
	if err != nil {
		return nil, err
	}
	nb := len(content)
	if d["bytes"] != nil {
		nb = intVal(d["bytes"])
	} else if d["size_bytes"] != nil {
		nb = intVal(d["size_bytes"])
	}
	return map[string]any{"ok": true, "path": firstNonEmpty(strVal(d["path"]), rel), "sha256": strVal(d["sha256"]), "bytes": nb}, nil
}

func (a *adoApp) fsEdit(p map[string]any) (any, error) {
	edits, ok := p["edits"].([]any)
	if !ok || len(edits) == 0 {
		return nil, sdk.InvalidParamsError("empty edits", nil)
	}
	rel, sha := strVal(p["path"]), strVal(p["expected_sha256"])
	slotEdits := make([]map[string]any, 0, len(edits))
	for _, item := range edits {
		em, _ := item.(map[string]any)
		slotEdits = append(slotEdits, map[string]any{
			"target":      firstKey(em, "old_string", "old", "target"),
			"replacement": firstKey(em, "new_string", "new", "replacement"),
		})
	}
	pl := map[string]any{"path": rel, "edits": slotEdits}
	setNonEmpty(pl, [][2]string{{"expected_sha256", sha}})
	d, err := a.fs(p, "edit", pl, true)
	if err != nil {
		return nil, err
	}
	total := intVal(d["replacements"])
	if total <= 0 {
		total = len(slotEdits)
	}
	return map[string]any{"ok": true, "path": rel, "sha256": strVal(d["sha256"]), "replacements": total}, nil
}

func (a *adoApp) commitLog(p map[string]any) (any, error) {
	pl := map[string]any{}
	if br := strVal(p["base_ref"]); br != "" {
		if err := adostate.ValidateGitArg(br, "base_ref"); err != nil {
			return nil, err
		}
		pl["base_ref"] = br
	}
	d, err := a.fs(p, "log", pl, false)
	if err != nil {
		return nil, err
	}
	return map[string]any{"commits": adostate.NormalizeCommits(d["commits"])}, nil
}

func (a *adoApp) compareCommits(p map[string]any) (any, error) {
	baseOID, headOID := strVal(p["base_oid"]), strVal(p["head_oid"])
	if err := firstErr(adostate.ValidateGitArg(baseOID, "base_oid"), adostate.ValidateGitArg(headOID, "head_oid")); err != nil {
		return nil, err
	}
	mb := intVal(p["max_bytes"])
	if mb <= 0 {
		mb = 4 * 1024 * 1024
	}
	d, err := a.fs(p, "compare", map[string]any{"base_oid": baseOID, "head_oid": headOID, "max_bytes": mb}, false)
	if err != nil {
		return nil, err
	}
	if boolVal(d["truncated"]) {
		return nil, sdk.BlockedInfraError("compare_commits diff truncated (exceeded max_bytes)", nil)
	}
	return map[string]any{"files": adostate.ParseUnifiedDiff(strVal(d["diff"]))}, nil
}

func (a *adoApp) gitExec(p map[string]any, gitArgs []string, mut bool) (map[string]any, error) {
	if mut && (strVal(p["workspace_id"]) == "" || strVal(p["workspace_id"]) == "@main") {
		return nil, sdk.NewError(sdk.ErrCodePermissionDenied, "mutating git on @main", nil)
	}
	cmd := make([]any, 1, len(gitArgs)+1)
	cmd[0] = "git"
	for _, g := range gitArgs {
		cmd = append(cmd, g)
	}
	res, err := a.execCmd(map[string]any{"project_root": p["project_root"], "workspace_id": p["workspace_id"], "session_id": p["session_id"], "command": cmd})
	if err != nil {
		return nil, err
	}
	return res.(map[string]any), nil
}

func (a *adoApp) gitOK(p map[string]any, gitArgs []string, label string) error {
	res, err := a.gitExec(p, gitArgs, true)
	if err != nil || intVal(res["exit_code"]) != 0 {
		return firstErr(err, sdk.BlockedInfraError(firstNonEmpty(strVal(res["stderr"]), label+" failed"), nil))
	}
	return nil
}

func (a *adoApp) fetch(p map[string]any) (any, error) {
	remote, ref := firstNonEmpty(strVal(p["remote"]), "origin"), strVal(p["ref"])
	if err := firstErr(adostate.ValidateGitArg(remote, "remote"), adostate.ValidateGitArg(ref, "ref")); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, a.gitOK(p, []string{"fetch", "--", remote, ref}, "git fetch")
}

func (a *adoApp) checkout(p map[string]any) (any, error) {
	br := strVal(p["branch"])
	if err := adostate.ValidateGitArg(br, "branch"); err != nil {
		return nil, err
	}
	args := []string{"checkout"}
	if boolVal(p["create"]) {
		args = append(args, "-B")
	}
	args = append(args, br)
	if sp := strVal(p["start_point"]); sp != "" {
		if err := adostate.ValidateGitArg(sp, "start_point"); err != nil {
			return nil, err
		}
		args = append(args, sp)
	}
	return map[string]any{"ok": true, "branch": br}, a.gitOK(p, args, "git checkout")
}

func (a *adoApp) isAncestor(p map[string]any) (any, error) {
	anc, desc := strVal(p["ancestor_ref"]), firstNonEmpty(strVal(p["descendant_ref"]), "HEAD")
	if err := firstErr(adostate.ValidateGitArg(anc, "ancestor_ref"), adostate.ValidateGitArg(desc, "descendant_ref")); err != nil {
		return nil, err
	}
	res, err := a.gitExec(p, []string{"merge-base", "--is-ancestor", anc, desc}, false)
	if err != nil {
		return nil, err
	}
	if ec := intVal(res["exit_code"]); ec == 0 || ec == 1 {
		return map[string]any{"is_ancestor": ec == 0}, nil
	}
	return nil, sdk.BlockedInfraError(firstNonEmpty(strVal(res["stderr"]), "git merge-base failed"), nil)
}

func (a *adoApp) rebase(p map[string]any) (any, error) {
	onto := strVal(p["onto_ref"])
	if err := adostate.ValidateGitArg(onto, "onto_ref"); err != nil {
		return nil, err
	}
	return a.gitExec(p, []string{"rebase", onto}, true)
}

func (a *adoApp) push(p map[string]any) (any, error) {
	remote, br := firstNonEmpty(strVal(p["remote"]), "origin"), strVal(p["branch"])
	if err := firstErr(adostate.ValidateGitArg(remote, "remote"), adostate.ValidateGitArg(br, "branch")); err != nil {
		return nil, err
	}
	args := []string{"push"}
	if boolVal(p["force_with_lease"]) {
		args = append(args, "--force-with-lease")
	}
	return map[string]any{"ok": true}, a.gitOK(p, append(args, "--", remote, br), "git push")
}

func (a *adoApp) park(p map[string]any) (any, error) {
	root, err := a.client.ResolveRoot(strVal(p["project_root"]))
	if err != nil {
		return nil, err
	}
	wid, holder := strVal(p["workspace_id"]), strVal(p["holder"])
	pl := map[string]any{"slot_id": wid}
	setNonEmpty(pl, [][2]string{
		{"holder", holder},
		{"session_id", strVal(p["session_id"])},
		{"root_session_id", strVal(p["root_session_id"])},
		{"reason", strVal(p["reason"])},
	})
	if boolVal(p["takeover"]) {
		pl["takeover"] = true
	}
	d, err := a.client.IPC("park", pl, 0)
	if err != nil {
		return nil, err
	}
	return adostate.LeaseDict(firstNonEmpty(strVal(d["slot_id"]), wid), root, holder, "", "", "parked", ""), nil
}

func (a *adoApp) release(p map[string]any) (any, error) {
	root, err := a.client.ResolveRoot(strVal(p["project_root"]))
	if err != nil {
		return nil, err
	}
	wid, holder, sidIn, discard := strVal(p["workspace_id"]), strVal(p["holder"]), strVal(p["session_id"]), boolVal(p["discard"])
	if !discard {
		repo := firstNonEmpty(strVal(p["repo"]), a.client.Repo)
		ctxMap, _ := p["context"].(map[string]any)
		sd, branch := firstNonEmpty(strVal(p["state_dir"]), strVal(ctxMap["state_dir"]), a.client.StateDir), strVal(p["branch"])
		if cb := adostate.FindCircuitBreaker(sd, repo, wid, branch); cb != nil {
			return nil, sdk.FindingsError(fmt.Sprintf("CIRCUIT_BREAKER: pr=%v", cb["pr"]), nil)
		}
		reqReceipt := true
		if v, ok := p["pr_gate_required"].(bool); ok {
			reqReceipt = v
		}
		if reqReceipt && !boolVal(p["receipt_verified"]) {
			if sd == "" || repo == "" {
				return nil, sdk.FindingsError("RECEIPT_MISSING", nil)
			}
			headSHA, holderSHA := strings.TrimSpace(strVal(p["head_sha"])), adostate.SHA256Hex(sidIn)
			if !adostate.SHA40Re.MatchString(headSHA) || branch == "" {
				if st, stErr := a.client.IPC("status", map[string]any{"project": root}, 0); stErr == nil {
					slot := adostate.FindSlot(st, wid)
					if slot == nil && wid != "" {
						if st2, stErr2 := a.client.IPC("status", map[string]any{}, 0); stErr2 == nil {
							slot = adostate.FindSlot(st2, wid)
						}
					}
					if slot != nil {
						branch, holderSHA = firstNonEmpty(branch, adostate.SlotBranch(slot)), firstNonEmpty(strVal(slot["session_sha256"]), holderSHA)
						if !adostate.SHA40Re.MatchString(headSHA) {
							headSHA = firstNonEmpty(strVal(slot["head_sha"]), adostate.SlotRepoHead(slot))
						}
					}
				}
			}
			if !adostate.HasValidReceipt(sd, repo, branch, headSHA, holderSHA) {
				return nil, sdk.FindingsError("RECEIPT_MISSING", nil)
			}
		}
	}
	pl := map[string]any{"slot_id": wid}
	setNonEmpty(pl, [][2]string{
		{"holder", holder},
		{"session_id", sidIn},
		{"root_session_id", strVal(p["root_session_id"])},
	})
	if discard {
		pl["discard"] = true
	}
	if boolVal(p["takeover"]) {
		pl["takeover"] = true
	}
	if _, err := a.client.IPC("release", pl, 0); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "workspace_id": wid, "released": true}, nil
}

func setNonEmpty(m map[string]any, kvs [][2]string) {
	for _, kv := range kvs {
		if kv[1] != "" {
			m[kv[0]] = kv[1]
		}
	}
}

func firstErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}
func strVal(v any) string { s, _ := v.(string); return s }
func boolVal(v any) bool  { b, _ := v.(bool); return b }
func strSlice(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, it := range raw {
		if s := strings.TrimSpace(strVal(it)); s != "" {
			out = append(out, s)
		}
	}
	return out
}
func firstKey(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return strVal(v)
		}
	}
	return ""
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
func intVal(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	}
	return 0
}

func (a *adoApp) guardStop(p map[string]any) (any, error) {
	ctxMap, _ := p["context"].(map[string]any)
	sd := firstNonEmpty(strVal(p["state_dir"]), strVal(ctxMap["state_dir"]), a.client.StateDir)
	if _, ok := p["events"]; ok {
		return adoguard.EvalStop(p, sd), nil
	}
	root, err := a.client.ResolveRoot(firstNonEmpty(strVal(p["project_root"]), a.client.ConfiguredRoot))
	if err != nil {
		return sdk.GuardAllowResult("warning: failed to resolve project root: " + err.Error()), nil
	}
	d, err := a.client.IPC("status", map[string]any{"project": root}, 0)
	if err != nil {
		return sdk.GuardAllowResult("warning: daemon status unavailable: " + err.Error()), nil
	}
	sid, rootSID := strings.TrimSpace(strVal(p["session_id"])), strings.TrimSpace(strVal(p["root_session_id"]))
	sidHash, rootHash := adostate.SHA256Hex(sid), adostate.SHA256Hex(rootSID)
	var events []any
	if slots, ok := d["slots"].([]any); ok {
		for _, item := range slots {
			s, _ := item.(map[string]any)
			slotID, holder, ssha := firstNonEmpty(strVal(s["slot_id"]), strVal(s["slot"]), strVal(s["id"])), strings.TrimSpace(strVal(s["holder"])), strings.TrimSpace(strVal(s["session_sha256"]))
			if slotID != "" && strings.ToLower(firstNonEmpty(strVal(s["state"]), "active")) == "active" &&
				((sid == "" && rootSID == "") || (sid != "" && (holder == sid || (ssha != "" && strings.EqualFold(ssha, sidHash)))) || (rootSID != "" && (holder == rootSID || (ssha != "" && strings.EqualFold(ssha, rootHash))))) {
				events = append(events, map[string]any{"workspace_id": slotID, "action": "acquire", "stop_status": ""})
			}
		}
	}
	evalP := map[string]any{"events": events}
	for k, v := range p {
		evalP[k] = v
	}
	return adoguard.EvalStop(evalP, sd), nil
}
func main() {
	_, app := newADOApp(nil)
	os.Exit(sdk.RunCLI(app, os.Args[1:], os.Stdin, os.Stdout))
}
