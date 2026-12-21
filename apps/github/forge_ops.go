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

func (g *githubApp) reviewDecision(repo string, prNum int, pr map[string]any) (string, error) {
	for _, k := range []string{"reviewDecision", "review_decision"} {
		if _, ok := pr[k]; ok {
			return strings.ToUpper(strings.TrimSpace(mapStr(pr, k, ""))), nil
		}
	}
	res, err := invokeRunner(g.runner, []string{"gh", "pr", "view", strconv.Itoa(prNum), "--repo", repo, "--json", "reviewDecision"}, nil)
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

func (g *githubApp) collectChecks(repo, sha string) ([]any, error) {
	if sha == "" {
		return []any{}, nil
	}
	listFn := func(sub, key string) ([]any, error) { return ghList(g.runner, "repos/"+repo+"/"+sub, key) }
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

func (g *githubApp) FetchPRSnapshot(_ context.Context, params map[string]any) (any, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return nil, err
	}
	prNum, err := requirePRNumber(params)
	if err != nil {
		return nil, err
	}
	base := fmt.Sprintf("pulls/%d", prNum)
	rawPR, err := ghAPI(g.runner, "repos/"+repo+"/"+base, false, "GET", nil)
	if err != nil {
		return nil, err
	}
	pr, _ := rawPR.(map[string]any)
	sha := mapStr(pr["head"], "sha", "")
	files, filesStatus := []any{}, "ok"
	if rawFiles, fErr := ghList(g.runner, "repos/"+repo+"/"+base+"/files", ""); fErr != nil {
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
	rawCommits, err := ghList(g.runner, "repos/"+repo+"/"+base+"/commits", "")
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
	rawReviews, err := ghList(g.runner, "repos/"+repo+"/"+base+"/reviews", "")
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
	rawComments, err := ghList(g.runner, fmt.Sprintf("repos/%s/issues/%d/comments", repo, prNum), "")
	if err != nil {
		return nil, err
	}
	comments := make([]any, 0, len(rawComments))
	for _, cm := range rawComments {
		c, _ := cm.(map[string]any)
		comments = append(comments, map[string]any{"id": mapStr(c, "id", ""), "author": mapStr(c["user"], "login", ""), "body": mapStr(c, "body", ""), "created_at": mapStr(c, "created_at", "")})
	}
	checks, err := g.collectChecks(repo, sha)
	if err != nil {
		return nil, err
	}
	rd, err := g.reviewDecision(repo, prNum, pr)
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

func (g *githubApp) getCommitTree(_ context.Context, params map[string]any) (any, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return nil, err
	}
	sha := strings.TrimSpace(mapStr(params, "sha", ""))
	if sha == "" {
		return nil, sdk.ErrInvalidParams("missing sha")
	}
	raw, err := ghAPI(g.runner, fmt.Sprintf("repos/%s/git/commits/%s", repo, escapeGitRef(sha)), false, "GET", nil)
	if err != nil {
		return nil, err
	}
	m, _ := raw.(map[string]any)
	treeSHA := strings.TrimSpace(mapStr(m["tree"], "sha", ""))
	if treeSHA == "" {
		return nil, sdk.NewError("FORGE_ERROR", "missing tree sha", nil)
	}
	return map[string]any{"tree_sha": treeSHA}, nil
}

func (g *githubApp) getMergeBase(_ context.Context, params map[string]any) (any, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return nil, err
	}
	base := strings.TrimSpace(mapStr(params, "base", mapStr(params, "base_oid", "")))
	head := strings.TrimSpace(mapStr(params, "head", mapStr(params, "head_oid", "")))
	if base == "" || head == "" {
		return nil, sdk.ErrInvalidParams("missing base or head")
	}
	raw, err := ghAPI(g.runner, fmt.Sprintf("repos/%s/compare/%s...%s", repo, escapeGitRef(base), escapeGitRef(head)), false, "GET", nil)
	if err != nil {
		return nil, err
	}
	m, _ := raw.(map[string]any)
	mbSHA := strings.TrimSpace(mapStr(m["merge_base_commit"], "sha", ""))
	if mbSHA == "" {
		return nil, sdk.NewError("FORGE_ERROR", "missing merge_base_commit sha", nil)
	}
	return map[string]any{"merge_base_sha": mbSHA}, nil
}

func (g *githubApp) ensureRemoteBranch(_ context.Context, params map[string]any) (any, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return nil, err
	}
	branch, fromRef := strings.TrimSpace(mapStr(params, "branch", "")), strings.TrimSpace(mapStr(params, "from_ref", ""))
	if branch == "" || fromRef == "" {
		return nil, sdk.ErrInvalidParams("missing branch or from_ref")
	}
	rp := "repos/" + repo
	lookup := func(ref string) (ExecResult, error) {
		return invokeRunner(g.runner, []string{"gh", "api", rp + "/git/ref/heads/" + escapeGitRef(ref)}, nil)
	}
	res, err := lookup(branch)
	if err != nil {
		return nil, err
	}
	if res.ExitCode == 0 {
		var d map[string]any
		if err := json.Unmarshal([]byte(res.Stdout), &d); err == nil {
			return map[string]any{"sha": mapStr(d["object"], "sha", "")}, nil
		}
	}
	errMsg := strings.TrimSpace(res.Stderr)
	if errMsg == "" {
		errMsg = strings.TrimSpace(res.Stdout)
	}
	if isInfraError(errMsg, res.ExitCode) || !is404(errMsg) {
		return nil, raiseGHError(res, "branch lookup failed")
	}
	fromRes, err := lookup(fromRef)
	if err != nil {
		return nil, err
	}
	var oid string
	if fromRes.ExitCode == 0 {
		var d map[string]any
		_ = json.Unmarshal([]byte(fromRes.Stdout), &d)
		oid = mapStr(d["object"], "sha", "")
	} else {
		fErr := strings.TrimSpace(fromRes.Stderr)
		if fErr == "" {
			fErr = strings.TrimSpace(fromRes.Stdout)
		}
		if isInfraError(fErr, fromRes.ExitCode) || !is404(fErr) {
			return nil, raiseGHError(fromRes, "base branch lookup failed")
		}
		cRaw, err := ghAPI(g.runner, rp+"/commits/"+escapeGitRef(fromRef), false, "GET", nil)
		if err != nil {
			return nil, err
		}
		oid = mapStr(cRaw, "sha", "")
	}
	if _, err := ghAPI(g.runner, rp+"/git/refs", false, "POST", map[string]any{"ref": "refs/heads/" + branch, "sha": oid}); err != nil {
		return nil, err
	}
	return map[string]any{"sha": oid}, nil
}

func (g *githubApp) CreatePR(_ context.Context, params map[string]any) (any, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return nil, err
	}
	title, head, base := strings.TrimSpace(mapStr(params, "title", "")), strings.TrimSpace(mapStr(params, "head", "")), strings.TrimSpace(mapStr(params, "base", ""))
	if title == "" || head == "" || base == "" {
		return nil, sdk.ErrInvalidParams("missing title, head, or base")
	}
	raw, err := ghAPI(g.runner, "repos/"+repo+"/pulls", false, "POST", map[string]any{"title": title, "head": head, "base": base, "body": mapStr(params, "body", "")})
	if err != nil {
		return nil, err
	}
	m, _ := raw.(map[string]any)
	num := mapInt(m, "number")
	if num <= 0 {
		return nil, sdk.NewError("FORGE_ERROR", "missing pull request number", nil)
	}
	return map[string]any{"number": num}, nil
}

func (g *githubApp) AssignPR(_ context.Context, params map[string]any) error {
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
	res, err := invokeRunner(g.runner, []string{"gh", "pr", "edit", strconv.Itoa(prNum), "--repo", repo, "--add-assignee", strings.Join(assignees, ",")}, nil)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return raiseGHError(res, "assign_pr failed")
	}
	return nil
}

func (g *githubApp) PostComment(_ context.Context, params map[string]any) error {
	repo, err := g.requireRepo(params)
	if err != nil {
		return err
	}
	prNum, err := requirePRNumber(params)
	if err != nil {
		return err
	}
	if _, err := ghAPI(g.runner, fmt.Sprintf("repos/%s/issues/%d/comments", repo, prNum), false, "POST", map[string]any{"body": mapStr(params, "body", "")}); err != nil {
		return err
	}
	return nil
}

func (g *githubApp) currentActor(_ context.Context, _ map[string]any) (any, error) {
	if g.actor != nil {
		return map[string]any{"actor": *g.actor}, nil
	}
	if res, err := invokeRunner(g.runner, []string{"gh", "api", "user", "--jq", ".login"}, nil); err == nil && res.ExitCode == 0 {
		if login := strings.TrimSpace(res.Stdout); login != "" {
			g.actor = &login
			return map[string]any{"actor": login}, nil
		}
	}
	return map[string]any{"actor": ""}, nil
}

func (g *githubApp) approvePR(_ context.Context, params map[string]any) (any, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return nil, err
	}
	prNum, err := requirePRNumber(params)
	if err != nil {
		return nil, err
	}
	headSHA := strings.TrimSpace(mapStr(params, "head_sha", ""))
	if headSHA == "" {
		return nil, sdk.ErrInvalidParams("missing head_sha")
	}
	msg := mapStr(params, "body", "")
	if msg == "" {
		short := headSHA
		if len(short) > 12 {
			short = short[:12]
		}
		msg = "delivery-gate: approved verified head " + short
	}
	res, err := invokeRunner(g.runner, []string{"gh", "api", fmt.Sprintf("repos/%s/pulls/%d/reviews", repo, prNum), "-X", "POST", "-f", "event=APPROVE", "-f", "commit_id=" + headSHA, "-f", "body=" + msg}, nil)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, raiseGHError(res, "approve_pr failed")
	}
	return map[string]any{"ok": true}, nil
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
			actorRes, err := invokeRunner(g.runner, []string{"gh", "api", "user", "--jq", ".login"}, nil)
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
		prRaw, err := ghAPI(g.runner, fmt.Sprintf("repos/%s/pulls/%d", repo, prNum), false, "GET", nil)
		if err != nil {
			return false, "", false, "", err
		}
		prMap, _ := prRaw.(map[string]any)
		author := strings.TrimSpace(mapStr(prMap["user"], "login", ""))
		if author == "" {
			return false, "", false, "", sdk.NewError("FORGE_ERROR", "failed to resolve PR author for approve_on_merge", nil)
		}
		if !strings.EqualFold(actor, author) {
			if _, err := g.approvePR(ctx, map[string]any{"repo": repo, "pr_number": prNum, "head_sha": expSHA}); err != nil {
				return false, "", false, "", err
			}
		}
	}
	res, err := invokeRunner(g.runner, []string{"gh", "pr", "merge", strconv.Itoa(prNum), "--repo", repo, "--squash", "--match-head-commit", expSHA}, nil)
	if err != nil {
		return false, "", false, "", err
	}
	if res.ExitCode == 0 {
		if m := sha40Re.FindStringSubmatch(res.Stdout); len(m) > 1 {
			return true, m[1], false, "", nil
		}
		lastErr := ""
		for idx := 0; idx < 3; idx++ {
			if raw, pErr := ghAPI(g.runner, fmt.Sprintf("repos/%s/pulls/%d", repo, prNum), false, "GET", nil); pErr != nil {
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
	merged, oid, _, errMsg, err := g.squashMergeRaw(ctx, params)
	if err != nil {
		return sdk.MergeOutcome{}, err
	}
	var oidPtr *string
	if oid != "" {
		oidPtr = &oid
	}
	return sdk.MergeOutcome{Merged: merged, MergeCommitOID: oidPtr, Reason: errMsg}, nil
}

func (g *githubApp) squashMergeRPC(ctx context.Context, params map[string]any) (any, error) {
	merged, oid, drifted, errMsg, err := g.squashMergeRaw(ctx, params)
	if err != nil {
		return nil, err
	}
	var errVal any
	if errMsg != "" {
		errVal = errMsg
	}
	return map[string]any{"merged": merged, "merge_commit_oid": oid, "drifted": drifted, "error": errVal}, nil
}
