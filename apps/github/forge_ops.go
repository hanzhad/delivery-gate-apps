package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hanzhad/delivery-gate/sdk"
)

var (
	sha40Re     = regexp.MustCompile(`\b([0-9a-fA-F]{40})\b`)
	fullSHA40Re = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	http409Re   = regexp.MustCompile(`(?i)\bhttp\s+409\b|"status"\s*:\s*"?409"?|merge conflict`)
	driftHints  = []string{"409", "422", "match-head", "mismatch", "modified", "expected head"}
)

func requirePRNumber(params map[string]any) (int, error) {
	raw, ok := params["pr_number"]
	if !ok {
		return 0, sdk.ErrInvalidParams("missing pr_number")
	}
	if _, isBool := raw.(bool); isBool {
		return 0, sdk.ErrInvalidParams("pr_number must be an integer")
	}
	n := mapInt(params, "pr_number")
	if n <= 0 {
		return 0, sdk.ErrInvalidParams("pr_number must be positive")
	}
	return n, nil
}

func (g *githubApp) reviewDecision(ctx context.Context, repo string, prNum int, pr map[string]any) (string, error) {
	for _, k := range []string{"reviewDecision", "review_decision"} {
		if _, ok := pr[k]; ok {
			return strings.ToUpper(strings.TrimSpace(mapStr(pr, k, ""))), nil
		}
	}
	res, err := invokeRunner(ctx, g.runner, []string{"gh", "pr", "view", strconv.Itoa(prNum), "--repo", repo, "--json", "reviewDecision"}, nil)
	if err != nil {
		if isBlockedInfra(err) {
			return "", err
		}
		return "ERROR", nil
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Stdout)
		}
		if isInfraError(msg, res.ExitCode) {
			if msg == "" {
				msg = "gh pr view failed"
			}
			return "", sdk.ErrBlockedInfra(msg)
		}
		return "ERROR", nil
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &data); err != nil {
		return "ERROR", nil
	}
	if _, ok := data["reviewDecision"]; !ok {
		return "ERROR", nil
	}
	return strings.ToUpper(strings.TrimSpace(mapStr(data, "reviewDecision", ""))), nil
}

func (g *githubApp) collectChecks(ctx context.Context, repo, sha string) ([]any, error) {
	if sha == "" {
		return []any{}, nil
	}
	listFn := func(sub, key string) ([]any, error) { return ghList(ctx, g.runner, "repos/"+repo+"/"+sub, key) }
	rawRuns, err := listFn("commits/"+sha+"/check-runs", "check_runs")
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, item := range rawRuns {
		c, _ := item.(map[string]any)
		out = append(out, map[string]any{"name": mapStr(c, "name", ""), "app_slug": mapStr(c["app"], "slug", ""), "status": mapStr(c, "status", ""), "conclusion": c["conclusion"], "steps": []any{}, "is_commit_status": false})
	}
	wfRuns, err := listFn("actions/runs?head_sha="+sha, "workflow_runs")
	if err != nil {
		return nil, err
	}
	for _, rItem := range wfRuns {
		run, _ := rItem.(map[string]any)
		rid := mapStr(run, "id", "")
		if rid == "" {
			continue
		}
		jobs, err := listFn("actions/runs/"+rid+"/jobs", "jobs")
		if err != nil {
			return nil, err
		}
		for _, jItem := range jobs {
			job, _ := jItem.(map[string]any)
			steps := []any{}
			if rawSteps, ok := job["steps"].([]any); ok {
				for _, sItem := range rawSteps {
					sm, _ := sItem.(map[string]any)
					steps = append(steps, map[string]any{"name": mapStr(sm, "name", ""), "status": mapStr(sm, "status", ""), "conclusion": sm["conclusion"]})
				}
			}
			cr := map[string]any{"name": mapStr(job, "name", mapStr(run, "name", "")), "app_slug": "", "status": mapStr(job, "status", ""), "conclusion": job["conclusion"], "steps": steps, "is_commit_status": false}
			replaced := false
			for i, ex := range out {
				if ex["is_commit_status"] == false && ex["name"] == cr["name"] && len(ex["steps"].([]any)) == 0 {
					if slug := mapStr(ex, "app_slug", ""); slug != "" {
						cr["app_slug"] = slug
					}
					out[i], replaced = cr, true
					break
				}
			}
			if !replaced {
				out = append(out, cr)
			}
		}
	}
	statuses, err := listFn("commits/"+sha+"/statuses", "")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, sItem := range statuses {
		st, _ := sItem.(map[string]any)
		ctx := mapStr(st, "context", "")
		if seen[ctx] {
			continue
		}
		seen[ctx] = true
		rawState := strings.ToLower(mapStr(st, "state", ""))
		status, concl := "completed", any("failure")
		if rawState == "pending" {
			status, concl = "in_progress", nil
		} else if rawState == "success" {
			concl = "success"
		}
		out = append(out, map[string]any{"name": ctx, "app_slug": "", "status": status, "conclusion": concl, "steps": []any{}, "is_commit_status": true})
	}
	res := make([]any, len(out))
	for i, item := range out {
		res[i] = item
	}
	return res, nil
}

func (g *githubApp) FetchPRSnapshot(ctx context.Context, params map[string]any) (any, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return nil, err
	}
	prNum, err := requirePRNumber(params)
	if err != nil {
		return nil, err
	}
	base := fmt.Sprintf("pulls/%d", prNum)
	rawPR, err := ghAPI(ctx, g.runner, "repos/"+repo+"/"+base, false, "GET", nil)
	if err != nil {
		return nil, err
	}
	pr, _ := rawPR.(map[string]any)
	sha := mapStr(pr["head"], "sha", "")
	files, filesStatus := []any{}, "ok"
	if rawFiles, fErr := ghList(ctx, g.runner, "repos/"+repo+"/"+base+"/files", ""); fErr != nil {
		if isBlockedInfra(fErr) {
			return nil, fErr
		}
		filesStatus = "error"
	} else {
		for _, f := range rawFiles {
			if fm, ok := f.(map[string]any); ok {
				files = append(files, changedFile(fm))
			}
		}
	}
	rawCommits, err := ghList(ctx, g.runner, "repos/"+repo+"/"+base+"/commits", "")
	if err != nil {
		return nil, err
	}
	commits := make([]any, 0, len(rawCommits))
	for _, c := range rawCommits {
		cm, _ := c.(map[string]any)
		parents := []string{}
		if rawP, ok := cm["parents"].([]any); ok {
			for _, p := range rawP {
				if ps := mapStr(p, "sha", ""); ps != "" {
					parents = append(parents, ps)
				}
			}
		}
		commitObj, _ := cm["commit"].(map[string]any)
		verObj, _ := commitObj["verification"].(map[string]any)
		verified, _ := verObj["verified"].(bool)
		verReason := mapStr(verObj, "reason", "")
		commits = append(commits, map[string]any{
			"sha":                 mapStr(cm, "sha", ""),
			"message":             mapStr(commitObj, "message", ""),
			"parents":             parents,
			"verified":            verified,
			"verification_reason": verReason,
		})
	}
	rawReviews, err := ghList(ctx, g.runner, "repos/"+repo+"/"+base+"/reviews", "")
	if err != nil {
		return nil, err
	}
	reviews := make([]any, 0, len(rawReviews))
	for _, rv := range rawReviews {
		rm, _ := rv.(map[string]any)
		u, _ := rm["user"].(map[string]any)
		login := mapStr(u, "login", "")
		reviews = append(reviews, map[string]any{
			"author": login, "state": strings.ToUpper(mapStr(rm, "state", "")), "commit_oid": mapStr(rm, "commit_id", ""),
			"is_bot": mapStr(u, "type", "") == "Bot" || strings.HasSuffix(login, "[bot]"),
			"body":   mapStr(rm, "body", ""), "submitted_at": mapStr(rm, "submitted_at", mapStr(rm, "submittedAt", "")),
		})
	}
	rawComments, err := ghList(ctx, g.runner, fmt.Sprintf("repos/%s/issues/%d/comments", repo, prNum), "")
	if err != nil {
		return nil, err
	}
	comments := make([]any, 0, len(rawComments))
	for _, cm := range rawComments {
		c, _ := cm.(map[string]any)
		comments = append(comments, map[string]any{"id": mapStr(c, "id", ""), "author": mapStr(c["user"], "login", ""), "body": mapStr(c, "body", ""), "created_at": mapStr(c, "created_at", "")})
	}
	checks, err := g.collectChecks(ctx, repo, sha)
	if err != nil {
		return nil, err
	}
	rd, err := g.reviewDecision(ctx, repo, prNum, pr)
	if err != nil {
		return nil, err
	}
	return prSnapshot(repo, pr, map[string]any{
		"files_status": filesStatus, "changed_files": files, "commits": commits,
		"checks": checks, "reviews": reviews, "comments": comments, "review_decision": rd,
	}), nil
}

func escapeGitRef(ref string) string {
	parts := strings.Split(ref, "/")
	for i, seg := range parts {
		parts[i] = url.PathEscape(seg)
	}
	return strings.Join(parts, "/")
}

func (g *githubApp) GetCommitTree(ctx context.Context, params map[string]any) (string, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(mapStr(params, "sha", ""))
	if sha == "" {
		return "", sdk.ErrInvalidParams("missing sha")
	}
	raw, err := ghAPI(ctx, g.runner, fmt.Sprintf("repos/%s/git/commits/%s", repo, escapeGitRef(sha)), false, "GET", nil)
	if err != nil {
		return "", err
	}
	m, _ := raw.(map[string]any)
	treeSHA := strings.TrimSpace(mapStr(m["tree"], "sha", ""))
	if treeSHA == "" {
		return "", sdk.NewError(sdk.ErrCodeForgeError, "missing tree sha", nil)
	}
	return treeSHA, nil
}

func (g *githubApp) GetMergeBase(ctx context.Context, params map[string]any) (string, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return "", err
	}
	base := strings.TrimSpace(mapStr(params, "base", mapStr(params, "base_oid", "")))
	head := strings.TrimSpace(mapStr(params, "head", mapStr(params, "head_oid", "")))
	if base == "" || head == "" {
		return "", sdk.ErrInvalidParams("missing base or head")
	}
	raw, err := ghAPI(ctx, g.runner, fmt.Sprintf("repos/%s/compare/%s...%s", repo, escapeGitRef(base), escapeGitRef(head)), false, "GET", nil)
	if err != nil {
		return "", err
	}
	m, _ := raw.(map[string]any)
	mbSHA := strings.TrimSpace(mapStr(m["merge_base_commit"], "sha", ""))
	if mbSHA == "" {
		return "", sdk.NewError(sdk.ErrCodeForgeError, "missing merge_base_commit sha", nil)
	}
	return mbSHA, nil
}

func errText(res ExecResult) string {
	if msg := strings.TrimSpace(res.Stderr); msg != "" {
		return msg
	}
	return strings.TrimSpace(res.Stdout)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func (g *githubApp) getHeadRefSHA(ctx context.Context, repo, branch string) (string, bool, error) {
	ep := fmt.Sprintf("repos/%s/git/ref/heads/%s", repo, escapeGitRef(branch))
	res, err := invokeRunner(ctx, g.runner, []string{"gh", "api", ep}, nil)
	if err != nil {
		return "", false, err
	}
	if res.ExitCode != 0 {
		msg := errText(res)
		if isInfraError(msg, res.ExitCode) {
			return "", false, raiseGHError(res, "get remote branch failed")
		}
		if is404(msg) {
			return "", false, nil
		}
		return "", false, raiseGHError(res, "get remote branch failed")
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &data); err != nil {
		return "", false, sdk.NewError(sdk.ErrCodeForgeError, fmt.Sprintf("invalid gh json: %v", err), nil)
	}
	return strings.TrimSpace(mapStr(data["object"], "sha", "")), true, nil
}

func (g *githubApp) EnsureRemoteBranch(ctx context.Context, params map[string]any) (sdk.BranchRefResult, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return sdk.BranchRefResult{}, err
	}
	branch := strings.TrimSpace(mapStr(params, "branch", ""))
	if branch == "" {
		return sdk.BranchRefResult{}, sdk.ErrInvalidParams("missing branch")
	}
	failIfExists, _ := params["fail_if_exists"].(bool)
	existingSHA, exists, err := g.getHeadRefSHA(ctx, repo, branch)
	if err != nil {
		return sdk.BranchRefResult{}, err
	}
	if exists {
		if failIfExists {
			return sdk.BranchRefResult{}, sdk.ErrConflict(fmt.Sprintf("branch %q already exists", branch))
		}
		return sdk.BranchRefResult{Branch: branch, SHA: existingSHA, Created: false}, nil
	}
	sha := strings.TrimSpace(mapStr(params, "base_oid", ""))
	if sha == "" {
		fromRef := strings.TrimSpace(mapStr(params, "from_ref", g.defaultBranch))
		if fromRef == "" {
			return sdk.BranchRefResult{}, sdk.ErrInvalidParams("missing from_ref or base_oid")
		}
		rawFrom, err := ghAPI(ctx, g.runner, fmt.Sprintf("repos/%s/git/ref/heads/%s", repo, escapeGitRef(fromRef)), false, "GET", nil)
		if err != nil {
			return sdk.BranchRefResult{}, err
		}
		fromMap, _ := rawFrom.(map[string]any)
		sha = strings.TrimSpace(mapStr(fromMap["object"], "sha", ""))
		if sha == "" {
			return sdk.BranchRefResult{}, sdk.ErrForgeError("missing source ref sha")
		}
	}
	bodyBytes, err := json.Marshal(map[string]any{"ref": "refs/heads/" + branch, "sha": sha})
	if err != nil {
		return sdk.BranchRefResult{}, sdk.ErrInvalidParams(err.Error())
	}
	bodyStr := string(bodyBytes)
	res, err := invokeRunner(ctx, g.runner, []string{"gh", "api", "-X", "POST", "--input", "-", fmt.Sprintf("repos/%s/git/refs", repo)}, &bodyStr)
	if err != nil {
		return sdk.BranchRefResult{}, err
	}
	if res.ExitCode != 0 {
		msg := errText(res)
		if isInfraError(msg, res.ExitCode) {
			return sdk.BranchRefResult{}, raiseGHError(res, "create remote branch failed")
		}
		if strings.Contains(strings.ToLower(msg), "reference already exists") {
			if failIfExists {
				return sdk.BranchRefResult{}, sdk.ErrConflict(msg)
			}
			curSHA, _, rErr := g.getHeadRefSHA(ctx, repo, branch)
			if rErr != nil {
				return sdk.BranchRefResult{}, rErr
			}
			return sdk.BranchRefResult{Branch: branch, SHA: firstNonEmpty(curSHA, sha), Created: false}, nil
		}
		return sdk.BranchRefResult{}, raiseGHError(res, "create remote branch failed")
	}
	createdSHA := sha
	if trimmed := strings.TrimSpace(res.Stdout); trimmed != "" {
		var data map[string]any
		if err := json.Unmarshal([]byte(trimmed), &data); err == nil {
			createdSHA = firstNonEmpty(mapStr(data["object"], "sha", ""), sha)
		}
	}
	return sdk.BranchRefResult{Branch: branch, SHA: createdSHA, Created: true}, nil
}

func (g *githubApp) CompareRefs(ctx context.Context, params map[string]any) (sdk.RefCompareResult, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return sdk.RefCompareResult{}, err
	}
	baseRef := strings.TrimSpace(mapStr(params, "base_ref", mapStr(params, "base", "")))
	headRef := strings.TrimSpace(mapStr(params, "head_ref", mapStr(params, "head", "")))
	if baseRef == "" || headRef == "" {
		return sdk.RefCompareResult{}, sdk.ErrInvalidParams("missing base_ref or head_ref")
	}
	raw, err := ghAPI(ctx, g.runner, fmt.Sprintf("repos/%s/compare/%s...%s", repo, escapeGitRef(baseRef), escapeGitRef(headRef)), false, "GET", nil)
	if err != nil {
		return sdk.RefCompareResult{}, err
	}
	m, _ := raw.(map[string]any)
	rawCommits, _ := m["commits"].([]any)
	commits := make([]sdk.RefCompareCommit, 0, len(rawCommits))
	for _, item := range rawCommits {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		var parents []string
		if rawP, ok := cm["parents"].([]any); ok {
			for _, p := range rawP {
				if ps := mapStr(p, "sha", ""); ps != "" {
					parents = append(parents, ps)
				}
			}
		}
		commitObj, _ := cm["commit"].(map[string]any)
		verObj, _ := commitObj["verification"].(map[string]any)
		var verified *bool
		if verObj != nil {
			if v, ok := verObj["verified"].(bool); ok {
				verified = &v
			}
		}
		commits = append(commits, sdk.RefCompareCommit{
			SHA:                mapStr(cm, "sha", ""),
			Parents:            parents,
			Verified:           verified,
			VerificationReason: mapStr(verObj, "reason", ""),
		})
	}
	totalCommits := mapInt(m, "total_commits")
	return sdk.RefCompareResult{
		Status:        mapStr(m, "status", ""),
		AheadBy:       mapInt(m, "ahead_by"),
		BehindBy:      mapInt(m, "behind_by"),
		TotalCommits:  totalCommits,
		BaseCommitSHA: strings.TrimSpace(mapStr(m["base_commit"], "sha", "")),
		MergeBaseSHA:  strings.TrimSpace(mapStr(m["merge_base_commit"], "sha", "")),
		Truncated:     totalCommits > len(commits),
		Commits:       commits,
	}, nil
}

func (g *githubApp) MergeBranch(ctx context.Context, params map[string]any) (sdk.BranchMergeResult, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return sdk.BranchMergeResult{}, err
	}
	base := strings.TrimSpace(mapStr(params, "base", ""))
	head := strings.TrimSpace(mapStr(params, "head", ""))
	if base == "" || head == "" {
		return sdk.BranchMergeResult{}, sdk.ErrInvalidParams("missing base or head")
	}
	payload := map[string]any{"base": base, "head": head}
	if msg := strings.TrimSpace(mapStr(params, "commit_message", "")); msg != "" {
		payload["commit_message"] = msg
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return sdk.BranchMergeResult{}, sdk.ErrInvalidParams(err.Error())
	}
	bodyStr := string(bodyBytes)
	res, err := invokeRunner(ctx, g.runner, []string{"gh", "api", "-X", "POST", "--input", "-", fmt.Sprintf("repos/%s/merges", repo)}, &bodyStr)
	if err != nil {
		return sdk.BranchMergeResult{}, err
	}
	if res.ExitCode != 0 {
		msg := errText(res)
		if isInfraError(msg, res.ExitCode) {
			return sdk.BranchMergeResult{}, raiseGHError(res, "merge branch failed")
		}
		if http409Re.MatchString(msg) {
			return sdk.BranchMergeResult{Status: "conflict", Conflict: true, Details: msg}, nil
		}
		return sdk.BranchMergeResult{}, raiseGHError(res, "merge branch failed")
	}
	trimmed := strings.TrimSpace(res.Stdout)
	if trimmed == "" {
		return sdk.BranchMergeResult{Status: "up_to_date"}, nil
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(trimmed), &data); err != nil {
		return sdk.BranchMergeResult{}, sdk.NewError(sdk.ErrCodeForgeError, fmt.Sprintf("invalid gh json: %v", err), nil)
	}
	return sdk.BranchMergeResult{Status: "synced", MergeCommitSHA: strings.TrimSpace(mapStr(data, "sha", ""))}, nil
}

func (g *githubApp) DeleteBranch(ctx context.Context, params map[string]any) (sdk.BranchDeleteResult, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return sdk.BranchDeleteResult{}, err
	}
	branch := strings.TrimSpace(mapStr(params, "branch", ""))
	if branch == "" {
		return sdk.BranchDeleteResult{}, sdk.ErrInvalidParams("missing branch")
	}
	ep := fmt.Sprintf("repos/%s/git/refs/heads/%s", repo, escapeGitRef(branch))
	res, err := invokeRunner(ctx, g.runner, []string{"gh", "api", "-X", "DELETE", ep}, nil)
	if err != nil {
		return sdk.BranchDeleteResult{}, err
	}
	if res.ExitCode == 0 {
		return sdk.BranchDeleteResult{Deleted: true, AlreadyAbsent: false}, nil
	}
	msg := errText(res)
	if isInfraError(msg, res.ExitCode) {
		return sdk.BranchDeleteResult{}, raiseGHError(res, "delete branch failed")
	}
	if is404(msg) || strings.Contains(strings.ToLower(msg), "reference does not exist") {
		return sdk.BranchDeleteResult{Deleted: false, AlreadyAbsent: true}, nil
	}
	return sdk.BranchDeleteResult{}, raiseGHError(res, "delete branch failed")
}

func (g *githubApp) CreatePR(ctx context.Context, params map[string]any) (any, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return nil, err
	}
	title, head, base := strings.TrimSpace(mapStr(params, "title", "")), strings.TrimSpace(mapStr(params, "head", "")), strings.TrimSpace(mapStr(params, "base", ""))
	if title == "" || head == "" || base == "" {
		return nil, sdk.ErrInvalidParams("missing title, head, or base")
	}
	payload := map[string]any{"title": title, "head": head, "base": base, "body": mapStr(params, "body", "")}
	if draft, ok := params["draft"].(bool); ok {
		payload["draft"] = draft
	}
	raw, err := ghAPI(ctx, g.runner, "repos/"+repo+"/pulls", false, "POST", payload)
	if err != nil {
		return nil, err
	}
	m, _ := raw.(map[string]any)
	num := mapInt(m, "number")
	if num <= 0 {
		return nil, sdk.NewError(sdk.ErrCodeForgeError, "missing pull request number", nil)
	}
	prURL := firstNonEmpty(mapStr(m, "html_url", ""), mapStr(m, "url", ""))
	return map[string]any{"number": num, "url": prURL}, nil
}

func (g *githubApp) AssignPR(ctx context.Context, params map[string]any) error {
	repo, err := g.requireRepo(params)
	if err != nil {
		return err
	}
	prNum, err := requirePRNumber(params)
	if err != nil {
		return err
	}
	rawList, ok := params["assignees"].([]any)
	if !ok {
		return sdk.ErrInvalidParams("assignees must be a sequence of logins")
	}
	assignees, seen := []string{}, map[string]bool{}
	for _, item := range rawList {
		if item == nil {
			continue
		}
		if _, isBool := item.(bool); isBool {
			continue
		}
		if login := strings.TrimSpace(fmt.Sprint(item)); login != "" && !seen[login] {
			seen[login] = true
			assignees = append(assignees, login)
		}
	}
	if len(assignees) == 0 {
		return nil
	}
	res, err := invokeRunner(ctx, g.runner, []string{"gh", "pr", "edit", strconv.Itoa(prNum), "--repo", repo, "--add-assignee", strings.Join(assignees, ",")}, nil)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return raiseGHError(res, "assign_pr failed")
	}
	return nil
}

func (g *githubApp) PostComment(ctx context.Context, params map[string]any) error {
	repo, err := g.requireRepo(params)
	if err != nil {
		return err
	}
	prNum, err := requirePRNumber(params)
	if err != nil {
		return err
	}
	if _, err := ghAPI(ctx, g.runner, fmt.Sprintf("repos/%s/issues/%d/comments", repo, prNum), false, "POST", map[string]any{"body": mapStr(params, "body", "")}); err != nil {
		return err
	}
	return nil
}

func (g *githubApp) approvePR(ctx context.Context, params map[string]any) error {
	repo, err := g.requireRepo(params)
	if err != nil {
		return err
	}
	prNum, err := requirePRNumber(params)
	if err != nil {
		return err
	}
	headSHA := strings.TrimSpace(mapStr(params, "head_sha", ""))
	if headSHA == "" {
		return sdk.ErrInvalidParams("missing head_sha")
	}
	msg := mapStr(params, "body", "")
	if msg == "" {
		short := headSHA
		if len(short) > 12 {
			short = short[:12]
		}
		msg = "delivery-gate: approved verified head " + short
	}
	res, err := invokeRunner(ctx, g.runner, []string{"gh", "api", fmt.Sprintf("repos/%s/pulls/%d/reviews", repo, prNum), "-X", "POST", "-f", "event=APPROVE", "-f", "commit_id=" + headSHA, "-f", "body=" + msg}, nil)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return raiseGHError(res, "approve_pr failed")
	}
	return nil
}

func (g *githubApp) squashMergeRaw(ctx context.Context, params map[string]any) (bool, string, bool, string, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return false, "", false, "", err
	}
	prNum, err := requirePRNumber(params)
	if err != nil {
		return false, "", false, "", err
	}
	expSHA := strings.TrimSpace(mapStr(params, "expected_head_sha", ""))
	if expSHA == "" {
		return false, "", false, "", sdk.ErrInvalidParams("missing expected_head_sha")
	}
	if g.approveOnMerge {
		actor := ""
		if g.actor != nil {
			actor = strings.TrimSpace(*g.actor)
		}
		if actor == "" {
			actorRes, err := invokeRunner(ctx, g.runner, []string{"gh", "api", "user", "--jq", ".login"}, nil)
			if err != nil {
				return false, "", false, "", err
			}
			if actorRes.ExitCode != 0 {
				return false, "", false, "", raiseGHError(actorRes, "current_actor failed")
			}
			actor = strings.TrimSpace(actorRes.Stdout)
			if actor == "" {
				return false, "", false, "", sdk.ErrBlockedInfra("failed to resolve current actor for approve_on_merge")
			}
			g.actor = &actor
		}
		prRaw, err := ghAPI(ctx, g.runner, fmt.Sprintf("repos/%s/pulls/%d", repo, prNum), false, "GET", nil)
		if err != nil {
			return false, "", false, "", err
		}
		prMap, _ := prRaw.(map[string]any)
		author := strings.TrimSpace(mapStr(prMap["user"], "login", ""))
		if author == "" {
			return false, "", false, "", sdk.NewError(sdk.ErrCodeForgeError, "failed to resolve PR author for approve_on_merge", nil)
		}
		if !strings.EqualFold(actor, author) {
			if err := g.approvePR(ctx, map[string]any{"repo": repo, "pr_number": prNum, "head_sha": expSHA}); err != nil {
				return false, "", false, "", err
			}
		}
	}
	res, err := invokeRunner(ctx, g.runner, []string{"gh", "pr", "merge", strconv.Itoa(prNum), "--repo", repo, "--squash", "--match-head-commit", expSHA}, nil)
	if err != nil {
		return false, "", false, "", err
	}
	if res.ExitCode == 0 {
		if m := sha40Re.FindStringSubmatch(res.Stdout); len(m) > 1 {
			return true, m[1], false, "", nil
		}
		lastErr := ""
		for idx := 0; idx < 3; idx++ {
			if raw, pErr := ghAPI(ctx, g.runner, fmt.Sprintf("repos/%s/pulls/%d", repo, prNum), false, "GET", nil); pErr != nil {
				lastErr = pErr.Error()
			} else if oid := mapStr(raw, "merge_commit_sha", ""); fullSHA40Re.MatchString(oid) {
				return true, oid, false, "", nil
			} else if oid != "" {
				lastErr = "invalid merge_commit_sha: " + oid
			} else {
				lastErr = "missing merge_commit_sha"
			}
			if idx < 2 {
				g.sleepFn(500 * time.Millisecond)
			}
		}
		if lastErr == "" {
			lastErr = "missing merge_commit_sha"
		}
		return true, "", false, lastErr, nil
	}
	msg := strings.TrimSpace(res.Stderr)
	if msg == "" {
		msg = strings.TrimSpace(res.Stdout)
	}
	if isInfraError(msg, res.ExitCode) {
		if msg == "" {
			msg = fmt.Sprintf("squash_merge failed (exit %d)", res.ExitCode)
		}
		return false, "", false, "", sdk.ErrBlockedInfra(msg)
	}
	drifted, low := false, strings.ToLower(msg)
	for _, kw := range driftHints {
		if strings.Contains(low, kw) {
			drifted = true
			break
		}
	}
	if msg == "" {
		msg = strconv.Itoa(res.ExitCode)
	}
	return false, "", drifted, msg, nil
}

func (g *githubApp) SquashMerge(ctx context.Context, params map[string]any) (sdk.MergeOutcome, error) {
	merged, oid, drifted, errMsg, err := g.squashMergeRaw(ctx, params)
	if err != nil {
		return sdk.MergeOutcome{}, err
	}
	var errPtr *string
	if errMsg != "" {
		errPtr = &errMsg
	}
	return sdk.MergeOutcome{
		Merged:         merged,
		MergeCommitOID: oid,
		Drifted:        drifted,
		Error:          errPtr,
	}, nil
}
