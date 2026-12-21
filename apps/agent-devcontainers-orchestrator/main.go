package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adoguard"
	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adostate"
	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adotransport"
	"github.com/hanzhad/delivery-gate/sdk"
)

type adoApp struct {
	client *adotransport.Client
}

var (
	_ sdk.Workspace             = (*adoApp)(nil)
	_ sdk.ProjectCloneWorkspace = (*adoApp)(nil)
	_ sdk.Guard                 = (*adoApp)(nil)
	_ sdk.StopGuard             = (*adoApp)(nil)
	_ sdk.Initializer           = (*adoApp)(nil)
)

func adoMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "agent-devcontainers-orchestrator", Version: "0.9.0"}
}

func newADOApp(runner adotransport.Runner) *adoApp {
	return &adoApp{client: adotransport.New(runner)}
}

func (a *adoApp) Initialize(_ context.Context, params map[string]any) error {
	cfg, _ := params["config"].(map[string]any)
	env := map[string]string{}
	if rawEnv, ok := params["env"].(map[string]any); ok {
		for k, v := range rawEnv {
			env[k] = strVal(v)
		}
	}
	a.client.Repo, a.client.ConfiguredRoot = strVal(cfg["repo"]), strVal(cfg["project_root"])
	opts, _ := cfg["options"].(map[string]any)
	return a.client.Configure(opts, env)
}

func (a *adoApp) extraHandlers() []sdk.ServeOption {
	wrap := func(fn func(map[string]any) (any, error)) sdk.HandlerFunc {
		return func(_ context.Context, p map[string]any) (any, error) { return fn(p) }
	}
	return []sdk.ServeOption{
		sdk.WithExtraHandler("workspace.acquire", wrap(a.acquireRPC)),
		sdk.WithExtraHandler("workspace.resolve_project_root", wrap(a.resolveProjectRoot)),
		sdk.WithExtraHandler("workspace.fs_read", wrap(a.fsRead)),
		sdk.WithExtraHandler("workspace.fs_grep", wrap(a.fsGrep)),
		sdk.WithExtraHandler("workspace.fs_glob", wrap(a.fsGlob)),
		sdk.WithExtraHandler("workspace.fs_write", wrap(a.fsWrite)),
		sdk.WithExtraHandler("workspace.fs_edit", wrap(a.fsEdit)),
		sdk.WithExtraHandler("workspace.fetch", wrap(a.fetch)),
		sdk.WithExtraHandler("workspace.checkout", wrap(a.checkout)),
		sdk.WithExtraHandler("workspace.is_ancestor", wrap(a.isAncestor)),
		sdk.WithExtraHandler("workspace.rebase", wrap(a.rebase)),
		sdk.WithExtraHandler("workspace.push", wrap(a.push)),
	}
}

func (a *adoApp) WritableRoots(_ context.Context, _ map[string]any) ([]string, error) {
	return []string{}, nil
}

func (a *adoApp) Eval(_ context.Context, p map[string]any) (sdk.GuardResult, error) {
	return adoguard.Eval(p, a.client.TokensDir), nil
}

func (a *adoApp) Stop(_ context.Context, p map[string]any) (sdk.GuardResult, error) {
	return a.guardStop(p), nil
}

func (a *adoApp) resolveProjectRoot(p map[string]any) (any, error) {
	r, err := a.client.ResolveRoot(strVal(p["raw_path"]))
	if err != nil {
		return nil, err
	}
	return map[string]any{"project_root": r}, nil
}

func (a *adoApp) ProjectClone(_ context.Context, p map[string]any) (any, error) {
	repo := strings.TrimSpace(firstNonEmpty(strVal(p["repo"]), strVal(p["project"]), strVal(p["project_root"]), a.client.Repo))
	if repo == "" || strings.HasPrefix(repo, "-") || strings.ContainsAny(repo, " \t\n\x00") {
		return nil, sdk.ErrInvalid("invalid repo for project_clone")
	}
	return a.client.IPC("project_clone", map[string]any{"repo": repo}, intVal(p["timeout"]))
}

func (a *adoApp) Acquire(_ context.Context, p map[string]any) (sdk.WorkspaceLease, error) {
	lease, _, _, err := a.acquireWithMeta(p)
	return lease, err
}

func (a *adoApp) acquireRPC(p map[string]any) (any, error) {
	lease, dcSource, dcSHA, err := a.acquireWithMeta(p)
	if err != nil {
		return nil, err
	}
	res := adostate.LeaseDict(lease.WorkspaceID, lease.ProjectRoot, lease.Holder, lease.SessionSHA256, lease.Branch, lease.State, lease.Repo)
	res["devcontainer_source"], res["devcontainer_sha256"] = dcSource, dcSHA
	return res, nil
}

func (a *adoApp) acquireWithMeta(p map[string]any) (sdk.WorkspaceLease, string, string, error) {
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
		return sdk.WorkspaceLease{}, "", "", sdk.ErrInvalid("invalid config_source: "+cs)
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
			return sdk.WorkspaceLease{}, "", "", err
		}
	}
	var dcFiles map[string]string
	if rawDC := opt("devcontainer_files"); rawDC != nil {
		var err error
		if dcFiles, err = adostate.ValidateDCFiles(rawDC); err != nil {
			return sdk.WorkspaceLease{}, "", "", err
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
		return sdk.WorkspaceLease{}, "", "", err
	}
	delete(d, "lease_token")
	sid := strings.TrimSpace(firstNonEmpty(strVal(d["slot_id"]), strVal(d["slot"]), strVal(d["id"])))
	if sid == "" {
		return sdk.WorkspaceLease{}, "", "", sdk.ErrBlockedInfra("ipc acquire returned no slot_id")
	}
	return sdk.WorkspaceLease{
		WorkspaceID: sid, ProjectRoot: firstNonEmpty(root, "."), Holder: firstNonEmpty(strVal(d["holder"]), holder),
		SessionSHA256: adostate.SHA256Hex(sidIn), Branch: adostate.SlotBranch(d), State: adostate.MapState(strVal(d["state"])), Repo: adostate.SlotRepo(d),
	}, strVal(d["devcontainer_source"]), strVal(d["devcontainer_sha256"]), nil
}

func (a *adoApp) Resume(_ context.Context, p map[string]any) (sdk.WorkspaceLease, error) {
	root, err := a.client.ResolveRoot(strVal(p["project_root"]))
	if err != nil {
		return sdk.WorkspaceLease{}, err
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
		return sdk.WorkspaceLease{}, err
	}
	delete(d, "lease_token")
	return sdk.WorkspaceLease{
		WorkspaceID: firstNonEmpty(strVal(d["slot_id"]), wid), ProjectRoot: root, Holder: firstNonEmpty(strVal(d["holder"]), holder),
		SessionSHA256: firstNonEmpty(adostate.SHA256Hex(sidIn), strVal(d["session_sha256"])), Branch: adostate.SlotBranch(d), State: adostate.MapState(strVal(d["state"])), Repo: adostate.SlotRepo(d),
	}, nil
}

func (a *adoApp) Status(_ context.Context, p map[string]any) ([]sdk.WorkspaceLease, error) {
	root, err := a.client.ResolveRoot(strVal(p["project_root"]))
	if err != nil {
		return nil, err
	}
	wid := strVal(p["workspace_id"])
	d, err := a.client.IPC("status", map[string]any{"project": root}, 0)
	if err != nil {
		return nil, err
	}
	raw := adostate.CollectLeases(d, root, wid)
	if len(raw) == 0 && wid != "" {
		if d2, err2 := a.client.IPC("status", map[string]any{}, 0); err2 == nil {
			raw = adostate.CollectLeases(d2, root, wid)
		}
	}
	out := make([]sdk.WorkspaceLease, 0, len(raw))
	for _, m := range raw {
		out = append(out, sdk.WorkspaceLease{
			WorkspaceID: strVal(m["workspace_id"]), ProjectRoot: strVal(m["project_root"]), Holder: strVal(m["holder"]),
			SessionSHA256: strVal(m["session_sha256"]), Branch: strVal(m["branch"]), State: strVal(m["state"]), Repo: strVal(m["repo"]),
		})
	}
	return out, nil
}

func (a *adoApp) VerifySessionLease(_ context.Context, p map[string]any) (bool, error) {
	sid := strings.TrimSpace(strVal(p["session_id"]))
	if sid == "" {
		return false, nil
	}
	root, err := a.client.ResolveRoot(strVal(p["project_root"]))
	if err != nil {
		return false, err
	}
	d, err := a.client.IPC("status", map[string]any{"project": root}, 0)
	if err != nil {
		return false, nil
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
				return true, nil
			}
		}
	}
	return false, nil
}

func (a *adoApp) Exec(_ context.Context, p map[string]any) (sdk.ExecResult, error) {
	if _, err := a.client.ResolveRoot(strVal(p["project_root"])); err != nil {
		return sdk.ExecResult{}, err
	}
	rawCmd, ok := p["command"].([]any)
	if !ok || len(rawCmd) == 0 {
		return sdk.ExecResult{}, sdk.ErrInvalidParams("command must be a non-empty list")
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
		return sdk.ExecResult{}, err
	}
	return sdk.ExecResult{
		ExitCode: intVal(d["exit_code"]),
		Stdout:   adostate.Redact(strVal(d["stdout"])),
		Stderr:   adostate.Redact(strVal(d["stderr"])),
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

func (a *adoApp) FSDiff(_ context.Context, p map[string]any) (map[string]any, error) {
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
		return nil, sdk.ErrInvalidParams("empty edits")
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

func (a *adoApp) CommitLog(_ context.Context, p map[string]any) ([]sdk.CommitInfo, error) {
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
	raw := adostate.NormalizeCommits(d["commits"])
	out := make([]sdk.CommitInfo, 0, len(raw))
	for _, c := range raw {
		out = append(out, sdk.CommitInfo{OID: firstNonEmpty(strVal(c["oid"]), strVal(c["sha"])), Message: strVal(c["message"])})
	}
	return out, nil
}

func (a *adoApp) CompareCommits(_ context.Context, p map[string]any) ([]sdk.ChangedFile, error) {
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
		return nil, sdk.ErrBlockedInfra("compare_commits diff truncated (exceeded max_bytes)")
	}
	raw := adostate.ParseUnifiedDiff(strVal(d["diff"]))
	out := make([]sdk.ChangedFile, 0, len(raw))
	for _, f := range raw {
		cf := sdk.ChangedFile{Path: strVal(f["path"]), Status: strVal(f["status"]), Additions: intVal(f["additions"]), Deletions: intVal(f["deletions"]), Patch: strVal(f["patch"])}
		if prev := strVal(f["previous_path"]); prev != "" {
			cf.PreviousPath = &prev
		}
		out = append(out, cf)
	}
	return out, nil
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
	res, err := a.Exec(context.Background(), map[string]any{"project_root": p["project_root"], "workspace_id": p["workspace_id"], "session_id": p["session_id"], "command": cmd})
	if err != nil {
		return nil, err
	}
	return map[string]any{"exit_code": res.ExitCode, "stdout": res.Stdout, "stderr": res.Stderr}, nil
}

func (a *adoApp) gitOK(p map[string]any, gitArgs []string, label string) error {
	res, err := a.gitExec(p, gitArgs, true)
	if err != nil || intVal(res["exit_code"]) != 0 {
		return firstErr(err, sdk.ErrBlockedInfra(firstNonEmpty(strVal(res["stderr"]), label+" failed")))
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
	return nil, sdk.ErrBlockedInfra(firstNonEmpty(strVal(res["stderr"]), "git merge-base failed"))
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

func (a *adoApp) Park(_ context.Context, p map[string]any) (sdk.WorkspaceLease, error) {
	root, err := a.client.ResolveRoot(strVal(p["project_root"]))
	if err != nil {
		return sdk.WorkspaceLease{}, err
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
		return sdk.WorkspaceLease{}, err
	}
	return sdk.WorkspaceLease{WorkspaceID: firstNonEmpty(strVal(d["slot_id"]), wid), ProjectRoot: root, Holder: holder, State: "parked"}, nil
}

func (a *adoApp) Release(_ context.Context, p map[string]any) error {
	root, err := a.client.ResolveRoot(strVal(p["project_root"]))
	if err != nil {
		return err
	}
	wid, holder, sidIn, discard := strVal(p["workspace_id"]), strVal(p["holder"]), strVal(p["session_id"]), boolVal(p["discard"])
	if !discard {
		repo := firstNonEmpty(strVal(p["repo"]), a.client.Repo)
		ctxMap, _ := p["context"].(map[string]any)
		sd, branch := firstNonEmpty(strVal(p["state_dir"]), strVal(ctxMap["state_dir"]), a.client.StateDir), strVal(p["branch"])
		if cb := adostate.FindCircuitBreaker(sd, repo, wid, branch); cb != nil {
			return sdk.NewError(sdk.ErrCodeFindings, fmt.Sprintf("CIRCUIT_BREAKER: pr=%v", cb["pr"]), nil)
		}
		reqReceipt := true
		if v, ok := p["pr_gate_required"].(bool); ok {
			reqReceipt = v
		}
		if reqReceipt && !boolVal(p["receipt_verified"]) {
			if sd == "" || repo == "" {
				return sdk.NewError(sdk.ErrCodeFindings, "RECEIPT_MISSING", nil)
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
				return sdk.NewError(sdk.ErrCodeFindings, "RECEIPT_MISSING", nil)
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
	_, err = a.client.IPC("release", pl, 0)
	return err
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

func (a *adoApp) guardStop(p map[string]any) sdk.GuardResult {
	ctxMap, _ := p["context"].(map[string]any)
	sd := firstNonEmpty(strVal(p["state_dir"]), strVal(ctxMap["state_dir"]), a.client.StateDir)
	if _, ok := p["events"]; ok {
		return adoguard.EvalStop(p, sd)
	}
	root, err := a.client.ResolveRoot(firstNonEmpty(strVal(p["project_root"]), a.client.ConfiguredRoot))
	if err != nil {
		return sdk.GuardAllowResult("warning: failed to resolve project root: " + err.Error())
	}
	d, err := a.client.IPC("status", map[string]any{"project": root}, 0)
	if err != nil {
		return sdk.GuardAllowResult("warning: daemon status unavailable: " + err.Error())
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
	return adoguard.EvalStop(evalP, sd)
}
func main() {
	a := newADOApp(nil)
	os.Exit(sdk.RunCLI(a, adoMeta(), os.Args[1:], os.Stdin, os.Stdout, a.extraHandlers()...))
}
