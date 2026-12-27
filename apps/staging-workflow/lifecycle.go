package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/hanzhad/delivery-gate/sdk"
)

type commitRef struct {
	SHA     string
	Parents []string
}

func mapHostErr(err error) error {
	var pe *sdk.Error
	if errors.As(err, &pe) {
		switch pe.Code {
		case sdk.ErrCodeUnsupportedOperation, "FORBIDDEN_CALLBACK", sdk.ErrCodeBlockedInfra, sdk.ErrCodeNotFound, sdk.ErrCodeConflict, sdk.ErrCodePermissionDenied, sdk.ErrCodeInvalidParams:
			return pe
		}
		return sdk.ErrBlockedInfra(firstNonEmpty(pe.Message, pe.Error()))
	}
	return sdk.ErrBlockedInfra(err.Error())
}

func validateStagingBranch(branch, defaultBranch string) error {
	if strings.TrimSpace(branch) == "" {
		return errors.New("staging branch must not be empty")
	}
	for _, r := range branch {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return fmt.Errorf("staging branch %q contains invalid whitespace or control characters", branch)
		}
	}
	switch strings.ToLower(branch) {
	case "main", "master", "staging", "development":
		return fmt.Errorf("staging branch %q is a protected branch name", branch)
	}
	if defaultBranch != "" && strings.EqualFold(branch, defaultBranch) {
		return fmt.Errorf("staging branch %q must not match default branch %q", branch, defaultBranch)
	}
	if strings.HasPrefix(branch, "/") || strings.HasPrefix(branch, "-") || strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") || strings.HasSuffix(branch, ".lock") {
		return fmt.Errorf("staging branch %q has invalid prefix or suffix", branch)
	}
	for _, bad := range []string{"..", "//", "@{", "\\", "~", "^", ":", "?", "*", "["} {
		if strings.Contains(branch, bad) {
			return fmt.Errorf("staging branch %q contains forbidden sequence %q", branch, bad)
		}
	}
	return nil
}

func findUnverifiedCommits(rec *stagingRecord, baseSHA, mergeBaseSHA string, commits []commitRef) []string {
	verified, ancestors := map[string]bool{}, map[string]bool{rec.BaseOID: rec.BaseOID != "", baseSHA: baseSHA != "", mergeBaseSHA: mergeBaseSHA != ""}
	for _, c := range rec.VerifiedCommits {
		verified[c], ancestors[c] = true, true
	}
	var unverified []string
	for _, cm := range commits {
		if cm.SHA == "" {
			continue
		}
		p := cm.Parents
		isBaseMerge := len(p) == 2 && baseSHA != "" && ((p[0] == baseSHA && ancestors[p[1]]) || (p[1] == baseSHA && ancestors[p[0]]))
		if verified[cm.SHA] || isBaseMerge {
			ancestors[cm.SHA] = true
			continue
		}
		unverified = append(unverified, cm.SHA)
	}
	return unverified
}

func (a *stagingApp) loadRegistered(src map[string]any) (string, string, *stagingRecord, error) {
	repo, br := firstNonEmpty(strVal(src["repo"]), a.repo), strVal(src["branch"])
	if repo == "" || br == "" {
		return "", "", nil, sdk.ErrInvalidParams("repo and branch are required")
	}
	rec, err := a.loadRecord(repo, br)
	if err != nil {
		return "", "", nil, sdk.ErrBlockedInfra(err.Error())
	}
	if rec == nil {
		return "", "", nil, sdk.ErrInvalidParams("staging branch is not registered")
	}
	return repo, br, rec, nil
}

func (a *stagingApp) handleStart(ctx context.Context, src map[string]any) (sdk.HookOutcome, error) {
	repo, def, br := firstNonEmpty(strVal(src["repo"]), a.repo), firstNonEmpty(strVal(src["default_branch"]), a.defaultBranch, "main"), rawStrVal(src["branch"])
	if repo == "" {
		return sdk.HookOutcome{}, sdk.ErrInvalidParams("repo is required")
	}
	if err := validateStagingBranch(br, def); err != nil {
		return sdk.HookOutcome{}, sdk.ErrInvalidParams(err.Error())
	}
	createRemote, baseOID := boolVal(src["create_remote"], true), strVal(src["base_oid"])
	remoteCreated := false
	if createRemote {
		ref, err := sdk.CallForgeEnsureRemoteBranch(ctx, repo, br, def, baseOID, true)
		if err != nil {
			return sdk.HookOutcome{}, mapHostErr(err)
		}
		baseOID = firstNonEmpty(baseOID, strings.TrimSpace(ref.SHA))
		if baseOID == "" {
			return sdk.HookOutcome{}, sdk.ErrBlockedInfra("failed to resolve default branch SHA")
		}
		remoteCreated = ref.Created
	}
	rec := &stagingRecord{Repo: repo, StagingBranch: br, DefaultBranch: def, BaseOID: baseOID, VerifiedCommits: []string{}}
	if err := a.saveRecord(rec); err != nil {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
	}
	return sdk.HookOutcome{Extra: map[string]any{"ok": true, "repo": repo, "staging_branch": br, "default_branch": def, "base_oid": baseOID, "remote_created": remoteCreated}}, nil
}

func (a *stagingApp) handleStatus(ctx context.Context, src map[string]any) (sdk.HookOutcome, error) {
	repo, br := firstNonEmpty(strVal(src["repo"]), a.repo), strVal(src["branch"])
	if br == "" {
		recs := a.listRecords(repo)
		branches := make([]map[string]any, 0, len(recs))
		for _, rec := range recs {
			branches = append(branches, map[string]any{"repo": rec.Repo, "staging_branch": rec.StagingBranch, "default_branch": rec.DefaultBranch, "base_oid": rec.BaseOID, "verified_commits": len(rec.VerifiedCommits), "verified_commit_shas": rec.VerifiedCommits})
		}
		return sdk.HookOutcome{Extra: map[string]any{"repo": repo, "branches": branches, "count": len(branches)}}, nil
	}
	rec, err := a.loadRecord(repo, br)
	if err != nil {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
	}
	if rec == nil {
		return sdk.HookOutcome{Reason: "staging branch is not registered", Extra: map[string]any{"registered": false, "repo": repo, "staging_branch": br}}, nil
	}
	extra := map[string]any{"registered": true, "repo": rec.Repo, "staging_branch": rec.StagingBranch, "default_branch": rec.DefaultBranch, "base_oid": rec.BaseOID, "verified_commits": len(rec.VerifiedCommits), "verified_commit_shas": rec.VerifiedCommits}
	if boolVal(src["include_compare"], false) {
		def := firstNonEmpty(rec.DefaultBranch, a.defaultBranch, "main")
		cmp, err := sdk.CallForgeCompareRefs(ctx, rec.Repo, def, rec.StagingBranch)
		if err != nil {
			return sdk.HookOutcome{}, mapHostErr(err)
		}
		extra["compare"] = map[string]any{"status": cmp.Status, "ahead_by": cmp.AheadBy, "behind_by": cmp.BehindBy, "total_commits": cmp.TotalCommits}
	}
	return sdk.HookOutcome{Extra: extra}, nil
}

func (a *stagingApp) handleSync(ctx context.Context, src map[string]any) (sdk.HookOutcome, error) {
	repo, br, rec, err := a.loadRegistered(src)
	if err != nil {
		return sdk.HookOutcome{}, err
	}
	def := firstNonEmpty(rec.DefaultBranch, a.defaultBranch, "main")
	msg := strVal(src["commit_message"])
	res, err := sdk.CallForgeMergeBranch(ctx, repo, br, def, msg)
	if err != nil {
		var pe *sdk.Error
		if errors.As(err, &pe) && pe.Code == sdk.ErrCodeConflict {
			return sdk.HookOutcome{
				Reason: fmt.Sprintf("merge conflict syncing %s into %s", def, br),
				Extra:  map[string]any{"ok": false, "status": "conflict", "conflict": true, "repo": repo, "staging_branch": br, "default_branch": def, "details": strings.TrimSpace(pe.Message)},
			}, nil
		}
		return sdk.HookOutcome{}, mapHostErr(err)
	}
	if res.Conflict || strings.EqualFold(strings.TrimSpace(res.Status), "conflict") {
		return sdk.HookOutcome{
			Reason: fmt.Sprintf("merge conflict syncing %s into %s", def, br),
			Extra:  map[string]any{"ok": false, "status": "conflict", "conflict": true, "repo": repo, "staging_branch": br, "default_branch": def, "details": strings.TrimSpace(res.Details)},
		}, nil
	}
	mergeSHA := strings.TrimSpace(res.MergeCommitSHA)
	if mergeSHA != "" && !slices.Contains(rec.VerifiedCommits, mergeSHA) {
		rec.VerifiedCommits = append(rec.VerifiedCommits, mergeSHA)
		if err := a.saveRecord(rec); err != nil {
			return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
		}
	}
	status := "synced"
	if mergeSHA == "" || strings.EqualFold(strings.TrimSpace(res.Status), "up_to_date") {
		status = "up_to_date"
	}
	return sdk.HookOutcome{Extra: map[string]any{"ok": true, "status": status, "conflict": false, "repo": repo, "staging_branch": br, "default_branch": def, "merge_commit_sha": mergeSHA}}, nil
}

func (a *stagingApp) handlePromote(ctx context.Context, src map[string]any) (sdk.HookOutcome, error) {
	repo, br, rec, err := a.loadRegistered(src)
	if err != nil {
		return sdk.HookOutcome{}, err
	}
	def := firstNonEmpty(rec.DefaultBranch, a.defaultBranch, "main")
	cmp, err := sdk.CallForgeCompareRefs(ctx, repo, def, br)
	if err != nil {
		return sdk.HookOutcome{}, mapHostErr(err)
	}
	if cmp.Truncated || cmp.TotalCommits > len(cmp.Commits) {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(fmt.Sprintf("compare response truncated for %s...%s: received %d of %d commits", def, br, len(cmp.Commits), cmp.TotalCommits))
	}
	commits := make([]commitRef, 0, len(cmp.Commits))
	for _, c := range cmp.Commits {
		commits = append(commits, commitRef{SHA: c.SHA, Parents: c.Parents})
	}
	if unverified := findUnverifiedCommits(rec, cmp.BaseCommitSHA, cmp.MergeBaseSHA, commits); len(unverified) > 0 {
		return sdk.HookOutcome{}, sdk.NewError("UNVERIFIED_COMMITS", fmt.Sprintf("unverified commits on staging branch %s: %s", br, strings.Join(unverified, ", ")), map[string]any{"staging_branch": br, "unverified_commits": unverified})
	}
	title := firstNonEmpty(strVal(src["title"]), fmt.Sprintf("Rollup %s into %s", br, def))
	body := firstNonEmpty(strVal(src["body"]), fmt.Sprintf("Verified staging rollup from `%s` into `%s` (%d verified commits).", br, def, len(rec.VerifiedCommits)))
	prRes, err := sdk.CallForgeCreatePR(ctx, repo, br, def, title, body, boolVal(src["draft"], false))
	if err != nil {
		return sdk.HookOutcome{}, mapHostErr(err)
	}
	return sdk.HookOutcome{Extra: map[string]any{"ok": true, "repo": repo, "staging_branch": br, "default_branch": def, "pr_number": prRes.Number, "number": prRes.Number, "pr_url": prRes.URL, "url": prRes.URL}}, nil
}

func (a *stagingApp) handleClose(ctx context.Context, src map[string]any) (sdk.HookOutcome, error) {
	rawBranch := rawStrVal(src["branch"])
	if err := validateStagingBranch(rawBranch, firstNonEmpty(strVal(src["default_branch"]), a.defaultBranch, "main")); err != nil {
		return sdk.HookOutcome{}, sdk.ErrInvalidParams(err.Error())
	}
	repo, br, rec, err := a.loadRegistered(src)
	if err != nil {
		return sdk.HookOutcome{}, err
	}
	if err := validateStagingBranch(br, firstNonEmpty(rec.DefaultBranch, a.defaultBranch, "main")); err != nil {
		return sdk.HookOutcome{}, sdk.ErrInvalidParams(err.Error())
	}
	deleteRemote := boolVal(src["delete_remote"], false)
	remoteDeleted := false
	alreadyAbsent := false
	if deleteRemote {
		delRes, err := sdk.CallForgeDeleteBranch(ctx, repo, br)
		if err != nil {
			return sdk.HookOutcome{}, mapHostErr(err)
		}
		remoteDeleted = delRes.Deleted
		alreadyAbsent = delRes.AlreadyAbsent
	}
	if err := a.deleteRecord(repo, br); err != nil {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
	}
	return sdk.HookOutcome{Extra: map[string]any{"ok": true, "closed": true, "repo": repo, "staging_branch": br, "remote_deleted": remoteDeleted, "already_absent": alreadyAbsent}}, nil
}
