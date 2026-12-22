package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"unicode"

	"github.com/hanzhad/delivery-gate/sdk"
)

type commitRef struct {
	SHA     string
	Parents []string
}

type shaRef struct {
	SHA string `json:"sha"`
}

type ghCompareResponse struct {
	Status          string `json:"status"`
	AheadBy         int    `json:"ahead_by"`
	BehindBy        int    `json:"behind_by"`
	TotalCommits    int    `json:"total_commits"`
	BaseCommit      shaRef `json:"base_commit"`
	MergeBaseCommit shaRef `json:"merge_base_commit"`
	Commits         []struct {
		SHA     string   `json:"sha"`
		Parents []shaRef `json:"parents"`
	} `json:"commits"`
}

func defaultRunGH(ctx context.Context, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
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
	if createRemote {
		if baseOID == "" {
			stdout, stderr, err := a.runGH(ctx, "api", fmt.Sprintf("repos/%s/git/ref/heads/%s", repo, def), "--jq", ".object.sha")
			if err != nil {
				return sdk.HookOutcome{}, sdk.ErrBlockedInfra(firstNonEmpty(strings.TrimSpace(stderr), err.Error()))
			}
			if baseOID = parseRefSHA(stdout); baseOID == "" {
				return sdk.HookOutcome{}, sdk.ErrBlockedInfra("failed to resolve default branch SHA")
			}
		}
		if _, stderr, err := a.runGH(ctx, "api", "-X", "POST", fmt.Sprintf("repos/%s/git/refs", repo), "-f", "ref=refs/heads/"+br, "-f", "sha="+baseOID); err != nil {
			return sdk.HookOutcome{}, sdk.ErrBlockedInfra(firstNonEmpty(strings.TrimSpace(stderr), err.Error()))
		}
	}
	rec := &stagingRecord{Repo: repo, StagingBranch: br, DefaultBranch: def, BaseOID: baseOID, VerifiedCommits: []string{}}
	if err := a.saveRecord(rec); err != nil {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
	}
	return sdk.HookOutcome{Extra: map[string]any{"ok": true, "repo": repo, "staging_branch": br, "default_branch": def, "base_oid": baseOID, "remote_created": createRemote}}, nil
}

func parseRefSHA(stdout string) string {
	trimmed := strings.TrimSpace(stdout)
	if strings.HasPrefix(trimmed, "{") {
		var p struct {
			Object shaRef `json:"object"`
			Commit shaRef `json:"commit"`
		}
		if json.Unmarshal([]byte(trimmed), &p) == nil {
			return firstNonEmpty(p.Object.SHA, p.Commit.SHA)
		}
	}
	return strings.Trim(trimmed, "\"")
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
		stdout, stderr, err := a.runGH(ctx, "api", fmt.Sprintf("repos/%s/compare/%s...%s", rec.Repo, def, rec.StagingBranch))
		if err != nil {
			return sdk.HookOutcome{}, sdk.ErrBlockedInfra(firstNonEmpty(strings.TrimSpace(stderr), err.Error()))
		}
		var cmp ghCompareResponse
		if json.Unmarshal([]byte(stdout), &cmp) == nil {
			extra["compare"] = map[string]any{"status": cmp.Status, "ahead_by": cmp.AheadBy, "behind_by": cmp.BehindBy, "total_commits": cmp.TotalCommits}
		}
	}
	return sdk.HookOutcome{Extra: extra}, nil
}

func isMergeConflictError(stdout, stderr string, err error) bool {
	if trimmed := strings.TrimSpace(stdout); strings.HasPrefix(trimmed, "{") {
		var payload struct {
			Status any `json:"status"`
		}
		if json.Unmarshal([]byte(trimmed), &payload) == nil {
			switch v := payload.Status.(type) {
			case string:
				if strings.TrimSpace(v) == "409" {
					return true
				}
			case float64:
				if int(v) == 409 {
					return true
				}
			}
		}
	}
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	combined := strings.ToLower(stderr + "\n" + stdout + "\n" + errMsg)
	return strings.Contains(combined, "http 409") ||
		strings.Contains(combined, "http/1.1 409") ||
		strings.Contains(combined, "http/2 409") ||
		strings.Contains(combined, "http/2.0 409")
}

func (a *stagingApp) handleSync(ctx context.Context, src map[string]any) (sdk.HookOutcome, error) {
	repo, br, rec, err := a.loadRegistered(src)
	if err != nil {
		return sdk.HookOutcome{}, err
	}
	def := firstNonEmpty(rec.DefaultBranch, a.defaultBranch, "main")
	args := []string{"api", "-X", "POST", fmt.Sprintf("repos/%s/merges", repo), "-f", "base=" + br, "-f", "head=" + def}
	if msg := strVal(src["commit_message"]); msg != "" {
		args = append(args, "-f", "commit_message="+msg)
	}
	stdout, stderr, err := a.runGH(ctx, args...)
	if err != nil {
		if isMergeConflictError(stdout, stderr, err) {
			return sdk.HookOutcome{Reason: fmt.Sprintf("merge conflict syncing %s into %s", def, br), Extra: map[string]any{"ok": false, "status": "conflict", "conflict": true, "repo": repo, "staging_branch": br, "default_branch": def, "details": strings.TrimSpace(stderr)}}, nil
		}
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(firstNonEmpty(strings.TrimSpace(stderr), err.Error()))
	}
	mergeSHA := ""
	var p shaRef
	if trimmed := strings.TrimSpace(stdout); trimmed != "" && json.Unmarshal([]byte(trimmed), &p) == nil {
		mergeSHA = strings.TrimSpace(p.SHA)
	}
	if mergeSHA != "" && !slices.Contains(rec.VerifiedCommits, mergeSHA) {
		rec.VerifiedCommits = append(rec.VerifiedCommits, mergeSHA)
		if err := a.saveRecord(rec); err != nil {
			return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
		}
	}
	return sdk.HookOutcome{Extra: map[string]any{"ok": true, "status": "synced", "conflict": false, "repo": repo, "staging_branch": br, "default_branch": def, "merge_commit_sha": mergeSHA}}, nil
}

func (a *stagingApp) handlePromote(ctx context.Context, src map[string]any) (sdk.HookOutcome, error) {
	repo, br, rec, err := a.loadRegistered(src)
	if err != nil {
		return sdk.HookOutcome{}, err
	}
	def := firstNonEmpty(rec.DefaultBranch, a.defaultBranch, "main")
	stdout, stderr, err := a.runGH(ctx, "api", fmt.Sprintf("repos/%s/compare/%s...%s", repo, def, br))
	if err != nil {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(firstNonEmpty(strings.TrimSpace(stderr), err.Error()))
	}
	var cmp ghCompareResponse
	if err := json.Unmarshal([]byte(stdout), &cmp); err != nil {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra("parse compare response: " + err.Error())
	}
	if cmp.TotalCommits > len(cmp.Commits) {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(fmt.Sprintf("compare response truncated for %s...%s: received %d of %d commits", def, br, len(cmp.Commits), cmp.TotalCommits))
	}
	commits := make([]commitRef, 0, len(cmp.Commits))
	for _, c := range cmp.Commits {
		parents := make([]string, 0, len(c.Parents))
		for _, p := range c.Parents {
			if p.SHA != "" {
				parents = append(parents, p.SHA)
			}
		}
		commits = append(commits, commitRef{SHA: c.SHA, Parents: parents})
	}
	if unverified := findUnverifiedCommits(rec, cmp.BaseCommit.SHA, cmp.MergeBaseCommit.SHA, commits); len(unverified) > 0 {
		return sdk.HookOutcome{}, sdk.NewError("UNVERIFIED_COMMITS", fmt.Sprintf("unverified commits on staging branch %s: %s", br, strings.Join(unverified, ", ")), map[string]any{"staging_branch": br, "unverified_commits": unverified})
	}
	title := firstNonEmpty(strVal(src["title"]), fmt.Sprintf("Rollup %s into %s", br, def))
	body := firstNonEmpty(strVal(src["body"]), fmt.Sprintf("Verified staging rollup from `%s` into `%s` (%d verified commits).", br, def, len(rec.VerifiedCommits)))
	prArgs := []string{"api", "-X", "POST", fmt.Sprintf("repos/%s/pulls", repo), "-f", "head=" + br, "-f", "base=" + def, "-f", "title=" + title, "-f", "body=" + body}
	if boolVal(src["draft"], false) {
		prArgs = append(prArgs, "-F", "draft=true")
	}
	prStdout, prStderr, err := a.runGH(ctx, prArgs...)
	if err != nil {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(firstNonEmpty(strings.TrimSpace(prStderr), err.Error()))
	}
	var prNum int
	var prURL string
	if trimmed := strings.TrimSpace(prStdout); strings.HasPrefix(trimmed, "{") {
		var prResp struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
			URL     string `json:"url"`
		}
		if json.Unmarshal([]byte(trimmed), &prResp) == nil {
			prNum, prURL = prResp.Number, firstNonEmpty(prResp.HTMLURL, prResp.URL)
		}
	} else {
		prURL = trimmed
	}
	return sdk.HookOutcome{Extra: map[string]any{"ok": true, "repo": repo, "staging_branch": br, "default_branch": def, "pr_number": prNum, "number": prNum, "pr_url": prURL, "url": prURL}}, nil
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
	if deleteRemote {
		if _, stderr, err := a.runGH(ctx, "api", "-X", "DELETE", fmt.Sprintf("repos/%s/git/refs/heads/%s", repo, br)); err != nil {
			return sdk.HookOutcome{}, sdk.ErrBlockedInfra(firstNonEmpty(strings.TrimSpace(stderr), err.Error()))
		}
	}
	if err := a.deleteRecord(repo, br); err != nil {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
	}
	return sdk.HookOutcome{Extra: map[string]any{"ok": true, "closed": true, "repo": repo, "staging_branch": br, "remote_deleted": deleteRemote}}, nil
}
