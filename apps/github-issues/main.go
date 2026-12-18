package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

var (
	repoIssueRe     = regexp.MustCompile(`([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#(\d+)\b`)
	bareIssueRe     = regexp.MustCompile(`#(\d+)`)
	branchIssueRe   = regexp.MustCompile(`(?i)(?:^|[/\s_-])issue[-_/](\d+)`)
	branchNumSlugRe = regexp.MustCompile(`(?:^|/)(\d+)-([A-Za-z][A-Za-z0-9_-]*)`)
	branchTailNumRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*/(\d+)$`)
	partOfRe        = regexp.MustCompile(`(?i)\bpart\s+of\s+(?:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+))?#(\d+)\b`)
	checklistLineRe = regexp.MustCompile(`^- \[( |x|X)\]\s+([^\s:]+):\s*(.*)$`)
	notFoundRe      = regexp.MustCompile(`(?i)\bHTTP\s+404\b|\b404\s+Not\s+Found\b|\bNot\s+Found\s*\(HTTP\s*404\)|\bHTTP\s+410\b|\bgh:\s*Not\s+Found\b`)
)

type execResult struct {
	ExitCode       int
	Stdout, Stderr string
}

type cmdRunner func(cmd []string, inputText string) (execResult, error)

type trackerError struct {
	notFound bool
	msg      string
}

func (e *trackerError) Error() string { return e.msg }

func runSystemCmd(cmd []string, inputText string) (execResult, error) {
	c := exec.Command(cmd[0], cmd[1:]...)
	if inputText != "" {
		c.Stdin = strings.NewReader(inputText)
	}
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return execResult{ExitCode: exitErr.ExitCode(), Stdout: stdout.String(), Stderr: stderr.String()}, nil
		}
		return execResult{ExitCode: 1, Stderr: err.Error()}, err
	}
	return execResult{Stdout: stdout.String(), Stderr: stderr.String()}, nil
}

func ghAPI(runner cmdRunner, endpoint string, paginate bool, method string, payload any) (any, error) {
	cmd := []string{"gh", "api"}
	if paginate {
		cmd = append(cmd, "--paginate", "--slurp")
	}
	if method != "" && method != "GET" {
		cmd = append(cmd, "-X", method)
	}
	inp := ""
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, &trackerError{msg: err.Error()}
		}
		inp = string(b)
		cmd = append(cmd, "--input", "-")
	}
	cmd = append(cmd, endpoint)
	res, err := runner(cmd, inp)
	if err != nil {
		return nil, &trackerError{msg: err.Error()}
	}
	if res.ExitCode != 0 {
		msg := firstNonEmpty(strings.TrimSpace(res.Stderr), strings.TrimSpace(res.Stdout), fmt.Sprintf("gh exited %d", res.ExitCode))
		return nil, &trackerError{notFound: notFoundRe.MatchString(msg), msg: msg}
	}
	if strings.TrimSpace(res.Stdout) == "" {
		return nil, nil
	}
	var out any
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		return nil, &trackerError{msg: fmt.Sprintf("invalid gh JSON: %v", err)}
	}
	return out, nil
}

func ghList(runner cmdRunner, endpoint string) ([]map[string]any, error) {
	if !strings.Contains(endpoint, "per_page=") {
		if strings.Contains(endpoint, "?") {
			endpoint += "&per_page=100"
		} else {
			endpoint += "?per_page=100"
		}
	}
	data, err := ghAPI(runner, endpoint, true, "GET", nil)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	switch x := data.(type) {
	case map[string]any:
		out = append(out, x)
	case []any:
		for _, item := range x {
			switch it := item.(type) {
			case map[string]any:
				out = append(out, it)
			case []any:
				for _, sub := range it {
					if m, ok := sub.(map[string]any); ok {
						out = append(out, m)
					}
				}
			}
		}
	}
	return out, nil
}

func isWordDotDash(b byte) bool {
	return isWordOrDash(b) || b == '.'
}
func isHexChar(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}
func isWordOrDash(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}
func isBranchSep(b byte) bool { return b == '/' || b == '_' || b == '-' || unicode.IsSpace(rune(b)) }
func strVal(v any) string     { s, _ := v.(string); return s }
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
func normState(raw any) string {
	switch strings.ToUpper(strVal(raw)) {
	case "OPEN":
		return "open"
	case "CLOSED":
		return "closed"
	}
	return "unknown"
}
func trRes(valid bool, status, state string, errMsg any, tickets []map[string]any) map[string]any {
	if tickets == nil {
		tickets = []map[string]any{}
	}
	return map[string]any{"valid": valid, "status": status, "state": state, "error": errMsg, "tickets": tickets}
}

type ghIssuesApp struct {
	sdkApp      *sdk.App
	runner      cmdRunner
	repos       []string
	defaultRepo string
}

func newGHIssuesApp(runner cmdRunner) *ghIssuesApp {
	if runner == nil {
		runner = runSystemCmd
	}
	a := &ghIssuesApp{
		sdkApp: sdk.NewApp(sdk.AppMeta{
			Name: "github-issues", Version: "0.5.3",
			Provides: []string{"tracker", "guard"}, Capabilities: []string{"plan_sync"},
		}),
		runner: runner,
	}
	a.sdkApp.OnInitialize = a.onInitialize
	a.sdkApp.Register("tracker.health", a.health)
	a.sdkApp.Register("tracker.extract_refs", a.extractRefs)
	a.sdkApp.Register("tracker.validate_open", a.validateOpen)
	a.sdkApp.Register("tracker.get_tickets", a.getTickets)
	a.sdkApp.Register("tracker.ensure_plan_tickets", a.ensurePlanTickets)
	a.sdkApp.Register("guard.eval", a.guardEval)
	return a
}

func (a *ghIssuesApp) onInitialize(params map[string]any) error {
	cfg, _ := params["config"].(map[string]any)
	a.defaultRepo, a.repos = strVal(cfg["repo"]), nil
	if rs := a.effectiveRepos(cfg); len(rs) > 0 {
		a.repos = rs
	} else if a.defaultRepo != "" {
		a.repos = []string{a.defaultRepo}
	}
	return nil
}

func (a *ghIssuesApp) effectiveRepos(params map[string]any) []string {
	if opts, ok := params["options"].(map[string]any); ok {
		if rawRepos, ok := opts["repos"].([]any); ok {
			var out []string
			for _, r := range rawRepos {
				if s := strings.TrimSpace(strVal(r)); s != "" {
					out = append(out, s)
				}
			}
			return out
		}
	}
	return a.repos
}

func (a *ghIssuesApp) health(params map[string]any) (any, error) {
	res, err := a.runner([]string{"gh", "auth", "status"}, "")
	if err != nil {
		return map[string]any{"ok": false, "status": "BLOCKED_INFRA", "error": err.Error(), "reason": err.Error()}, nil
	}
	if res.ExitCode != 0 {
		msg := firstNonEmpty(strings.TrimSpace(res.Stderr), strings.TrimSpace(res.Stdout), fmt.Sprintf("gh auth status exited %d", res.ExitCode))
		return map[string]any{"ok": false, "status": "BLOCKED_INFRA", "error": msg, "reason": msg}, nil
	}
	repos := append([]string{}, a.effectiveRepos(params)...)
	return map[string]any{"ok": true, "status": "OK", "repos": repos, "output": firstNonEmpty(strings.TrimSpace(res.Stdout), strings.TrimSpace(res.Stderr))}, nil
}

func (a *ghIssuesApp) extractRefs(params map[string]any) (any, error) {
	text, repos := strVal(params["text"]), a.effectiveRepos(params)
	allowAll, allowed, defRepo := slices.Contains(repos, "*"), map[string]bool{}, ""
	for _, r := range repos {
		allowed[strings.ToLower(r)] = true
		if r != "*" && defRepo == "" {
			defRepo = r
		}
	}
	if defRepo == "" && allowAll {
		defRepo = a.defaultRepo
	}
	seen, out := map[string]bool{}, []map[string]string{}
	add := func(key, raw string) {
		if !seen[key] {
			seen[key] = true
			out = append(out, map[string]string{"tracker_kind": "github-issues", "key": key, "raw": raw})
		}
	}
	for _, loc := range repoIssueRe.FindAllStringSubmatchIndex(text, -1) {
		if loc[0] > 0 && isWordDotDash(text[loc[0]-1]) {
			continue
		}
		repo, num := text[loc[2]:loc[3]], text[loc[4]:loc[5]]
		if allowAll || allowed[strings.ToLower(repo)] {
			add(repo+"#"+num, text[loc[0]:loc[1]])
		}
	}
	if defRepo != "" {
		for _, loc := range bareIssueRe.FindAllStringSubmatchIndex(text, -1) {
			start, end := loc[0], loc[1]
			if start > 0 {
				if prev := text[start-1]; isWordDotDash(prev) || prev == '/' || prev == '&' || prev == '#' {
					continue
				}
			}
			if end < len(text) && isWordOrDash(text[end]) {
				continue
			}
			if after := text[start+1:]; len(after) >= 6 {
				allHex := true
				for i := 0; i < 6; i++ {
					if !isHexChar(after[i]) {
						allHex = false
						break
					}
				}
				if allHex && (len(after) == 6 || !isHexChar(after[6])) {
					continue
				}
			}
			add(defRepo+"#"+text[loc[2]:loc[3]], text[start:end])
		}
		if !strings.Contains(text, "://") {
			for _, loc := range branchIssueRe.FindAllStringSubmatchIndex(text, -1) {
				if loc[1] < len(text) && !isBranchSep(text[loc[1]]) {
					continue
				}
				if num := text[loc[2]:loc[3]]; func() bool { n, _ := strconv.Atoi(num); return n > 0 }() {
					add(defRepo+"#"+num, strings.TrimLeft(text[loc[0]:loc[1]], "/"))
				}
			}
			for _, loc := range branchNumSlugRe.FindAllStringSubmatchIndex(text, -1) {
				if loc[1] < len(text) && text[loc[1]] != '/' {
					continue
				}
				if num := text[loc[2]:loc[3]]; func() bool { n, _ := strconv.Atoi(num); return n > 0 }() {
					add(defRepo+"#"+num, num)
				}
			}
			if !strings.ContainsAny(text, " :.") {
				if m := branchTailNumRe.FindStringSubmatch(text); m != nil {
					if n, _ := strconv.Atoi(m[1]); n > 0 {
						add(defRepo+"#"+m[1], m[0])
					}
				}
			}
		}
	}
	return map[string]any{"refs": out}, nil
}

func (a *ghIssuesApp) parseRef(rawRef any, repos []string) (string, string, string, string) {
	key := strings.TrimSpace(strVal(rawRef))
	if m, ok := rawRef.(map[string]any); ok {
		key = strings.TrimSpace(strVal(m["key"]))
	}
	repo, num, ok := strings.Cut(key, "#")
	if !ok {
		return "", "", "invalid", "missing #"
	}
	if repo == "" {
		for _, r := range repos {
			if r != "*" {
				repo = r
				break
			}
		}
		repo = firstNonEmpty(repo, a.defaultRepo)
	}
	if repo == "" || !strings.Contains(repo, "/") || num == "" {
		return "", "", "invalid", "invalid issue key"
	}
	if _, err := strconv.Atoi(num); err != nil || strings.HasPrefix(num, "-") || strings.HasPrefix(num, "+") {
		return "", "", "invalid", "invalid issue key"
	}
	if !slices.Contains(repos, "*") && !slices.ContainsFunc(repos, func(r string) bool { return strings.EqualFold(r, repo) }) {
		return "", "", "out_of_scope", fmt.Sprintf("repo %s not in allowed repos", repo)
	}
	return repo, num, "", ""
}

func (a *ghIssuesApp) fetchTicket(repo, num string, repos []string, fetchParent bool) (bool, string, any, map[string]any, error) {
	raw, err := ghAPI(a.runner, fmt.Sprintf("repos/%s/issues/%s", repo, num), false, "GET", nil)
	if err != nil {
		return false, "", nil, nil, err
	}
	data, _ := raw.(map[string]any)
	rawState := strVal(data["state"])
	if _, isPR := data["pull_request"]; isPR {
		return false, strings.ToLower(rawState), "closed/pr", nil, nil
	}
	ok, tkey, body := strings.EqualFold(rawState, "OPEN"), repo+"#"+num, strVal(data["body"])
	var parent any
	if fetchParent && body != "" {
		if pm := partOfRe.FindStringSubmatch(body); pm != nil {
			pRepo, pNum := firstNonEmpty(pm[1], repo), pm[2]
			pKey := pRepo + "#" + pNum
			allowed := slices.Contains(repos, "*") || slices.ContainsFunc(repos, func(r string) bool { return strings.EqualFold(r, pRepo) })
			if !strings.EqualFold(pKey, tkey) && allowed {
				pRaw, pErr := ghAPI(a.runner, fmt.Sprintf("repos/%s/issues/%s", pRepo, pNum), false, "GET", nil)
				if pErr != nil {
					var te *trackerError
					if !errors.As(pErr, &te) || !te.notFound {
						return false, "", nil, nil, pErr
					}
				} else if pData, okP := pRaw.(map[string]any); okP {
					if _, isPR := pData["pull_request"]; !isPR {
						parent = map[string]any{"key": pKey, "title": strVal(pData["title"]), "body": strVal(pData["body"]), "state": normState(pData["state"])}
					}
				}
			}
		}
	}
	var errVal any
	if !ok {
		errVal = "closed/pr"
	}
	ticket := map[string]any{"key": tkey, "title": strVal(data["title"]), "body": body, "state": normState(rawState), "parent": parent}
	return ok, strings.ToLower(rawState), errVal, ticket, nil
}

func (a *ghIssuesApp) validateOpen(params map[string]any) (any, error) {
	repos, rawRef := a.effectiveRepos(params), params["ref"]
	if rawRef == nil {
		rawRef = params["key"]
	}
	repo, num, errSt, errMsg := a.parseRef(rawRef, repos)
	if errSt != "" {
		return trRes(false, "INVALID", errSt, errMsg, nil), nil
	}
	ok, st, errVal, ticket, err := a.fetchTicket(repo, num, repos, true)
	if err != nil {
		var te *trackerError
		if errors.As(err, &te) && te.notFound {
			return trRes(false, "INVALID", "not_found", err.Error(), nil), nil
		}
		return trRes(false, "BLOCKED_INFRA", "error", err.Error(), nil), nil
	}
	tkts := []map[string]any{}
	if ticket != nil {
		tkts = []map[string]any{ticket}
	}
	return trRes(ok, map[bool]string{true: "VALID", false: "INVALID"}[ok], st, errVal, tkts), nil
}

func (a *ghIssuesApp) getTickets(params map[string]any) (any, error) {
	repos := a.effectiveRepos(params)
	rawRefs, ok := params["refs"].([]any)
	if !ok {
		return map[string]any{"valid": false, "status": "INVALID", "tickets": []map[string]any{}}, nil
	}
	tickets, anyOpen := []map[string]any{}, false
	for _, rawRef := range rawRefs {
		repo, num, errSt, _ := a.parseRef(rawRef, repos)
		if errSt != "" {
			continue
		}
		_, _, _, ticket, err := a.fetchTicket(repo, num, repos, true)
		if err != nil {
			var te *trackerError
			if errors.As(err, &te) && te.notFound {
				continue
			}
			return trRes(false, "BLOCKED_INFRA", "error", err.Error(), nil), nil
		}
		if ticket != nil {
			tickets = append(tickets, ticket)
			if strVal(ticket["state"]) == "open" {
				anyOpen = true
			}
		}
	}
	return map[string]any{"valid": anyOpen, "status": map[bool]string{true: "VALID", false: "INVALID"}[anyOpen], "tickets": tickets}, nil
}

func trackerHit(issue map[string]any, marker string, par bool, required ...string) bool {
	lines, hasPfx := map[string]bool{}, false
	for _, ln := range strings.Split(strVal(issue["body"]), "\n") {
		s := strings.TrimSpace(ln)
		lines[s] = true
		if strings.HasPrefix(s, "<!-- ") || (par && strings.HasPrefix(s, "Part of ")) {
			hasPfx = true
		}
	}
	if lines[marker] {
		return true
	}
	if hasPfx {
		return false
	}
	for _, req := range required {
		if !lines[req] {
			return false
		}
	}
	return true
}

func mergeChecklistBody(existing, pm, sb, pid string, plan []map[string]any) string {
	checked := map[string]bool{}
	var nonChecklist []string
	if strings.TrimSpace(existing) != "" {
		for _, ln := range strings.Split(existing, "\n") {
			if m := checklistLineRe.FindStringSubmatch(strings.TrimSpace(ln)); m != nil {
				if strings.EqualFold(m[1], "x") {
					checked[m[2]] = true
				}
			} else {
				nonChecklist = append(nonChecklist, ln)
			}
		}
	} else {
		nonChecklist = []string{pm, sb}
	}
	for _, t := range plan {
		tid, mark := strVal(t["task_id"]), " "
		if checked[tid] {
			mark = "x"
		}
		nonChecklist = append(nonChecklist, fmt.Sprintf("- [%s] %s: %s (Part of %s)", mark, tid, strVal(t["title"]), pid))
	}
	return strings.Join(nonChecklist, "\n")
}

func (a *ghIssuesApp) ensurePlanTickets(params map[string]any) (any, error) {
	rawPlan, ok := params["plan"].([]any)
	if !ok || len(rawPlan) == 0 {
		return nil, sdk.InvalidParamsError("empty plan", nil)
	}
	plan := make([]map[string]any, 0, len(rawPlan))
	for _, item := range rawPlan {
		if m, ok := item.(map[string]any); ok {
			plan = append(plan, m)
		}
	}
	repo := ""
	for _, r := range a.effectiveRepos(params) {
		if r != "*" {
			repo = r
			break
		}
	}
	if repo = firstNonEmpty(repo, a.defaultRepo); repo == "" {
		return nil, sdk.InvalidParamsError("repos[0] required", nil)
	}
	sb, ep := strVal(params["staging_branch"]), fmt.Sprintf("repos/%s/issues", repo)
	pm := fmt.Sprintf("<!-- plan:%s -->", sb)
	post := func(title, body string) (map[string]any, error) {
		raw, err := ghAPI(a.runner, ep, false, "POST", map[string]any{"title": title, "body": body})
		if err != nil {
			return nil, sdk.BlockedInfraError(err.Error(), nil)
		}
		m, _ := raw.(map[string]any)
		return m, nil
	}
	allIssues, err := ghList(a.runner, ep+"?state=open")
	if err != nil {
		return nil, sdk.BlockedInfraError(err.Error(), nil)
	}
	var issues []map[string]any
	var parent map[string]any
	for _, it := range allIssues {
		if _, isPR := it["pull_request"]; !isPR {
			issues = append(issues, it)
			if parent == nil && trackerHit(it, pm, true, sb) {
				parent = it
			}
		}
	}
	if parent == nil {
		if parent, err = post(fmt.Sprintf("[%s] Plan", sb), pm+"\n"+sb); err != nil {
			return nil, err
		}
	}
	pnum, err := issueNumber(parent)
	if err != nil {
		return nil, err
	}
	pid, slicesMap := fmt.Sprintf("%s#%d", repo, pnum), map[string]string{}
	if len(plan) <= 3 {
		existing := strVal(parent["body"])
		if newBody := mergeChecklistBody(existing, pm, sb, pid, plan); newBody != existing {
			if _, err := ghAPI(a.runner, fmt.Sprintf("%s/%d", ep, pnum), false, "PATCH", map[string]any{"body": newBody}); err != nil {
				return nil, sdk.BlockedInfraError(err.Error(), nil)
			}
		}
		for _, t := range plan {
			slicesMap[strVal(t["task_id"])] = pid
		}
		return map[string]any{"parent_id": pid, "slice_tickets": slicesMap, "mode": "checklist"}, nil
	}
	for _, task := range plan {
		tid := strVal(task["task_id"])
		cm, legacyCM := fmt.Sprintf("<!-- task:%s:%s -->", pid, tid), fmt.Sprintf("<!-- task:#%d:%s -->", pnum, tid)
		var child map[string]any
		for _, it := range issues {
			if trackerHit(it, cm, false, "Part of "+pid, tid) || trackerHit(it, legacyCM, false, fmt.Sprintf("Part of #%d", pnum), tid) {
				child = it
				break
			}
		}
		if child == nil {
			var deps []string
			if dl, ok := task["depends_on"].([]any); ok {
				for _, d := range dl {
					deps = append(deps, strVal(d))
				}
			}
			depLine := ""
			if len(deps) > 0 {
				depLine = "\nBlocked by: " + strings.Join(deps, ",")
			}
			if child, err = post(fmt.Sprintf("[%s] %s", tid, strVal(task["title"])), fmt.Sprintf("%s\nPart of %s\n%s\n%s%s", cm, pid, tid, strVal(task["branch"]), depLine)); err != nil {
				return nil, err
			}
		}
		cnum, err := issueNumber(child)
		if err != nil {
			return nil, err
		}
		slicesMap[tid] = fmt.Sprintf("%s#%d", repo, cnum)
	}
	return map[string]any{"parent_id": pid, "slice_tickets": slicesMap, "mode": "sub_issues"}, nil
}

func issueNumber(m map[string]any) (int, error) {
	if n, ok := m["number"].(float64); ok && n > 0 && float64(int(n)) == n {
		return int(n), nil
	}
	return 0, sdk.BlockedInfraError("malformed gh issue response: missing number", nil)
}

func main() {
	os.Exit(sdk.RunCLI(newGHIssuesApp(nil).sdkApp, os.Args[1:], os.Stdin, os.Stdout))
}
