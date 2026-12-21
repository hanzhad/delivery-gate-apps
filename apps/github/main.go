package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hanzhad/delivery-gate/sdk"
)

var (
	apiMutRe           = regexp.MustCompile(`/(?:reviews|statuses|check-runs)(?:$|[/?])`)
	forgedMarkerRe     = regexp.MustCompile(`(?i)<!--\s*[A-Za-z0-9_-]+\s*:`)
	noReviewLabelRe    = regexp.MustCompile(`(?i)--add-label(?:=|\s+)\S*no-review`)
	graphqlHintRe      = regexp.MustCompile(`(?i)(?:merge|close)PullRequest|enablePullRequestAutoMerge`)
	graphqlMutRe       = regexp.MustCompile(`(?i)\bmutation\b|(?:merge|close)PullRequest|enablePullRequestAutoMerge`)
	mergePathRe        = regexp.MustCompile(`/merge(?:$|\?)`)
	pullMergePathRe    = regexp.MustCompile(`/pulls/\d+/merge(?:$|\?)`)
	ghGuardDefaults    = map[string]string{"pr_create_slot": "allow", "pr_create": "ask", "pr_close": "ask", "pr_reopen": "ask", "pr_review": "ask", "pr_merge_admin": "deny"}
	ghGuardVerdicts    = map[string]bool{"allow": true, "ask": true, "deny": true}
	ghGlobalValueFlags = map[string]bool{"-R": true, "--repo": true, "--hostname": true}
	prMergeValueFlags  = map[string]bool{"-t": true, "--subject": true, "-b": true, "--body": true, "-F": true, "--body-file": true, "--match-head-commit": true, "--author-email": true, "-R": true, "--repo": true}
	prReviewValueFlags = map[string]bool{"-b": true, "--body": true, "-F": true, "--body-file": true, "-R": true, "--repo": true}
	infraErrRe         = regexp.MustCompile(`(?i)\bhttp\s+(?:401|403|500|502|503|504)\b|\b(?:401|403|500|502|503|504)\s+(?:unauthorized|forbidden|bad credentials|internal server error|bad gateway|service unavailable|gateway timeout)|bad credentials|requires authentication|not logged into|gh auth login|to get started with github cli|authentication failed|invalid token|token expired|bad token|unauthorized|forbidden|resource not accessible|rate limit|secondary rate limit|saml|internal server error|bad gateway|service unavailable|gateway timeout|error connecting to|connection refused|connection reset|connection timed out|timed out|\btimeout\b|context deadline exceeded|dial tcp|no such host|could not resolve host|temporary failure in name resolution|network is unreachable|unexpected eof|\btls\b|\bssl\b|command not found|not recognized as an internal or external command|no such file or directory`)
	invalidParamsRe    = regexp.MustCompile(`(?i)(?:\bhttp\s+422\b|unprocessable entity|validation failed)`)
	apiOtherValueFlags = map[string]bool{"-H": true, "--header": true, "-q": true, "--jq": true, "-t": true, "--template": true, "--cache": true, "--hostname": true, "-p": true, "--preview": true}
	gitGlobalValFlags  = map[string]bool{"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true, "--super-prefix": true, "--config-env": true}
	gitPushValFlags    = map[string]bool{"--repo": true, "--receive-pack": true, "--exec": true, "-o": true, "--push-option": true}
	branchTokRe        = regexp.MustCompile(`\*\*/|/\*\*|\*\*|\*|\?|.`)
	branchReCache      sync.Map
)

func resolveGHGuard(raw any) (map[string]string, error) {
	out := maps.Clone(ghGuardDefaults)
	if raw == nil {
		return out, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("forge.gh_guard must be a mapping")
	}
	for k, v := range m {
		if _, ok := ghGuardDefaults[k]; !ok {
			return nil, fmt.Errorf("unknown forge.gh_guard key: %q", k)
		}
		vs, ok := v.(string)
		if !ok || !ghGuardVerdicts[vs] {
			return nil, fmt.Errorf("invalid forge.gh_guard verdict for %q: %v", k, v)
		}
		out[k] = vs
	}
	return out, nil
}

func guardDecision(action, reason string) map[string]any {
	if action == "allow" {
		return nil
	}
	if action != "ask" {
		action = "deny"
	}
	return map[string]any{"action": action, "reason": reason, "rewritten_command": nil, "rewritten_args": nil}
}

func skipGlobalFlags(args []string) int {
	for i := 0; i < len(args); {
		switch {
		case args[i] == "--":
			return i + 1
		case ghGlobalValueFlags[args[i]]:
			i += 2
		case strings.HasPrefix(args[i], "-") && args[i] != "-":
			i++
		default:
			return i
		}
	}
	return len(args)
}

func stripGHFlags(args []string) (string, string, []string) {
	i := skipGlobalFlags(args)
	if i >= len(args) {
		return "", "", nil
	}
	sub, rest, act := strings.ToLower(args[i]), append([]string(nil), args[i+1:]...), ""
	if j := skipGlobalFlags(rest); j < len(rest) {
		act = strings.ToLower(rest[j])
	}
	return sub, act, rest
}

func hasHelpBeforeDdash(rest []string, valueFlags map[string]bool) bool {
	for i := 0; i < len(rest) && rest[i] != "--"; {
		if valueFlags[rest[i]] {
			i += 2
		} else if rest[i] == "-h" || rest[i] == "--help" {
			return true
		} else {
			i++
		}
	}
	return false
}

func evalGHReviewComment(rest []string) string {
	for _, tok := range rest {
		if forgedMarkerRe.MatchString(tok) {
			return "forged"
		}
	}
	var hasComment, hasApproveOrReq, hasBodyFile bool
	for i := 0; i < len(rest) && rest[i] != "--"; {
		tok := rest[i]
		hasBodyFile = hasBodyFile || tok == "-F" || tok == "--body-file" || strings.HasPrefix(tok, "--body-file=") || (strings.HasPrefix(tok, "-F") && len(tok) > 2)
		if prReviewValueFlags[tok] {
			i += 2
		} else {
			hasComment = hasComment || tok == "--comment" || tok == "-c"
			hasApproveOrReq = hasApproveOrReq || tok == "--approve" || tok == "-a" || tok == "--request-changes" || tok == "-r"
			i++
		}
	}
	if hasComment && !hasApproveOrReq && !hasBodyFile {
		return "allow_comment"
	}
	return "policy"
}

func matchOptVal(rest []string, i int, short, long string) (string, int) {
	tok := rest[i]
	if (tok == short || tok == long) && i+1 < len(rest) {
		return rest[i+1], 2
	}
	if strings.HasPrefix(tok, long+"=") {
		return strings.TrimPrefix(tok, long+"="), 1
	}
	if short != "" && strings.HasPrefix(tok, short) && len(tok) > len(short) {
		return tok[len(short):], 1
	}
	return "", 0
}

func evalGHAPIGuard(rest []string, joined string) map[string]any {
	deny := func(r string) map[string]any { return guardDecision("deny", r) }
	var method string
	var hasBody, hasInput, hasAtFile, afterDdash bool
	var fields, pos []string
	for i := 0; i < len(rest); {
		tok := rest[i]
		if !afterDdash && tok == "--" {
			afterDdash, i = true, i+1
			continue
		}
		if !afterDdash {
			if v, st := matchOptVal(rest, i, "-X", "--method"); st > 0 {
				method, i = v, i+st
			} else if _, st := matchOptVal(rest, i, "", "--input"); st > 0 {
				hasInput, hasBody, i = true, true, i+st
			} else if v, st := matchOptVal(rest, i, "-f", "--raw-field"); st > 0 {
				hasBody, fields, i = true, append(fields, v), i+st
			} else if v, st := matchOptVal(rest, i, "-F", "--field"); st > 0 {
				hasBody, fields, hasAtFile, i = true, append(fields, v), hasAtFile || strings.HasPrefix(v, "@") || strings.Contains(v, "=@"), i+st
			} else if apiOtherValueFlags[tok] {
				i += 2
			} else if strings.HasPrefix(tok, "-") && tok != "-" {
				i++
			} else {
				pos, i = append(pos, strings.TrimLeft(tok, "/")), i+1
			}
			continue
		}
		pos, i = append(pos, strings.TrimLeft(tok, "/")), i+1
	}
	isGQL := graphqlHintRe.MatchString(joined)
	for _, p := range pos {
		if b, _, _ := strings.Cut(p, "?"); strings.EqualFold(b, "graphql") {
			isGQL = true
		}
	}
	if isGQL {
		if hasInput || hasAtFile {
			return deny("gh api graphql file/input query is blocked")
		}
		hasQuery := false
		for _, v := range fields {
			if len(v) >= 6 && strings.EqualFold(v[:6], "query=") {
				hasQuery = true
			}
			if graphqlMutRe.MatchString(v) {
				return deny("gh api graphql mutation is blocked")
			}
		}
		if !hasQuery {
			return deny("gh api graphql requires an inline query")
		}
		return nil
	}
	eff := map[bool]string{true: "POST", false: "GET"}[hasBody]
	if method != "" {
		eff = strings.ToUpper(method)
	}
	paths := pos
	if len(paths) == 0 {
		paths = rest
	}
	for _, raw := range paths {
		if p := strings.TrimLeft(raw, "/"); mergePathRe.MatchString(p) && !(eff == "GET" && !hasBody && pullMergePathRe.MatchString(p)) {
			return deny("gh api merge/auto-merge mutation is blocked")
		}
	}
	if eff == "POST" || eff == "PUT" || eff == "PATCH" || eff == "DELETE" {
		for _, a := range rest {
			if apiMutRe.MatchString(strings.TrimLeft(a, "/")) {
				return deny("gh api check/status/review mutation is blocked")
			}
		}
	}
	return nil
}

func cmdBase(raw string) string {
	parts := strings.Split(strings.ReplaceAll(raw, "\\", "/"), "/")
	return strings.TrimSuffix(strings.ToLower(parts[len(parts)-1]), ".exe")
}

func matchBranchGlob(branch, pattern string) bool {
	norm := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(branch), "\\", "/"), "./")
	pat := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(pattern), "\\", "/"), "./")
	if pat == "" {
		return false
	}
	if c, ok := branchReCache.Load(pat); ok {
		return c.(*regexp.Regexp).MatchString(norm)
	}
	toks := map[string]string{"**/": "(?:.+/)?", "/**": "/.+", "**": ".*", "*": "[^/]*", "?": "[^/]"}
	re := regexp.MustCompile("^" + branchTokRe.ReplaceAllStringFunc(pat, func(s string) string {
		if r, ok := toks[s]; ok {
			return r
		}
		return regexp.QuoteMeta(s)
	}) + "$")
	branchReCache.Store(pat, re)
	return re.MatchString(norm)
}

func parseGitSubcommand(tokens []string) (string, []string) {
	for i := 1; i < len(tokens); {
		tok := tokens[i]
		if tok == "--" {
			return "", nil
		}
		if gitGlobalValFlags[tok] {
			i += 2
			continue
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			i++
			continue
		}
		return strings.ToLower(tok), tokens[i+1:]
	}
	return "", nil
}

func evalGitPushGuard(defaultBranch string, protectedGlobs []string, tokens []string, currentBranch string) map[string]any {
	if len(tokens) == 0 || cmdBase(tokens[0]) != "git" {
		return nil
	}
	sub, sargs := parseGitSubcommand(tokens)
	if sub != "push" {
		return nil
	}
	isProtected := func(br string) bool {
		if br == "" {
			return false
		}
		if defaultBranch != "" && br == defaultBranch {
			return true
		}
		for _, g := range protectedGlobs {
			if matchBranchGlob(br, g) {
				return true
			}
		}
		return false
	}
	var pos, dsts []string
	skipNext, hasTags, afterDdash := false, false, false
	for _, x := range sargs {
		if skipNext {
			skipNext = false
			continue
		}
		if !afterDdash && x == "--" {
			afterDdash = true
			continue
		}
		if !afterDdash {
			if x == "--all" || x == "--mirror" {
				return guardDecision("deny", fmt.Sprintf("git push %s is blocked", x))
			}
			if x == "--tags" {
				hasTags = true
				continue
			}
			if gitPushValFlags[x] {
				skipNext = true
				continue
			}
			if strings.HasPrefix(x, "-") {
				continue
			}
		}
		pos = append(pos, x)
	}
	hasHeadRef := false
	for _, r := range pos[min(1, len(pos)):] {
		dst := r
		if idx := strings.LastIndexByte(r, ':'); idx >= 0 {
			dst = r[idx+1:]
		}
		dst = strings.TrimPrefix(strings.TrimLeft(dst, "+"), "refs/heads/")
		if strings.ContainsAny(dst, "*?[") {
			return guardDecision("deny", fmt.Sprintf("git push wildcard refspec '%s' is blocked", r))
		}
		if isProtected(dst) {
			return guardDecision("deny", fmt.Sprintf("git push to protected branch '%s' is blocked", dst))
		}
		if dst == "HEAD" {
			hasHeadRef = true
		}
		dsts = append(dsts, dst)
	}
	if (hasTags && len(dsts) == 0) || (len(dsts) > 0 && !hasHeadRef) {
		return nil
	}
	br := strings.TrimSpace(currentBranch)
	if br != "" && br != "HEAD" && isProtected(br) {
		return guardDecision("deny", fmt.Sprintf("git push to protected branch '%s' is blocked", br))
	}
	return nil
}

func evalGHGuard(policy map[string]string, toolName string, tokens []string) map[string]any {
	if len(tokens) == 0 {
		return nil
	}
	parts := strings.Split(strings.ReplaceAll(tokens[0], "\\", "/"), "/")
	if strings.TrimSuffix(strings.ToLower(parts[len(parts)-1]), ".exe") != "gh" {
		return nil
	}
	sub, act, rest := stripGHFlags(tokens[1:])
	if sub == "" {
		return nil
	}
	joined := strings.Join(rest, " ")
	if sub == "repo" && act == "delete" {
		return guardDecision("deny", "gh repo delete is blocked")
	}
	if sub == "pr" && noReviewLabelRe.MatchString(joined) {
		return guardDecision("deny", "no-review label is blocked")
	}
	if sub == "pr" {
		switch act {
		case "create":
			tn, key := strings.TrimSpace(toolName), "pr_create"
			if tn == "slot_exec" || (strings.HasPrefix(tn, "mcp_") && strings.HasSuffix(tn, "_slot_exec")) {
				key = "pr_create_slot"
			}
			return guardDecision(policy[key], fmt.Sprintf("gh pr create (%s)", key))
		case "review":
			if v := evalGHReviewComment(rest); v == "forged" {
				return guardDecision("deny", "forged review/gate marker is blocked")
			} else if v != "allow_comment" {
				return guardDecision(policy["pr_review"], "gh pr review")
			}
			return nil
		case "close", "reopen":
			return guardDecision(policy["pr_"+act], "gh pr "+act)
		case "merge":
			if hasHelpBeforeDdash(rest, prMergeValueFlags) {
				return nil
			}
			return guardDecision("deny", "gh pr merge is blocked; use gate_merge or delivery-gate <PR> --merge")
		}
	}
	if sub == "api" {
		return evalGHAPIGuard(rest, joined)
	}
	return nil
}

type (
	ExecResult struct {
		ExitCode       int
		Stdout, Stderr string
	}
	Runner func(cmd []string, input *string) (ExecResult, error)
)

func runCmd(cmd []string, input *string) (ExecResult, error) {
	c := exec.Command(cmd[0], cmd[1:]...)
	if input != nil {
		c.Stdin = strings.NewReader(*input)
	}
	var outBuf, errBuf bytes.Buffer
	c.Stdout, c.Stderr = &outBuf, &errBuf
	exitCode := 0
	if err := c.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return ExecResult{}, err
		}
		exitCode = exitErr.ExitCode()
	}
	return ExecResult{ExitCode: exitCode, Stdout: outBuf.String(), Stderr: errBuf.String()}, nil
}

func isInfraError(msg string, exitCode int) bool {
	return exitCode == 127 || infraErrRe.MatchString(msg)
}
func is404(msg string) bool {
	l := strings.ToLower(msg)
	return strings.Contains(l, "404") || strings.Contains(l, "not found")
}

func raiseGHError(res ExecResult, defaultMsg string) error {
	msg := strings.TrimSpace(res.Stderr)
	if msg == "" {
		msg = strings.TrimSpace(res.Stdout)
	}
	if msg == "" {
		msg = fmt.Sprintf("%s (exit %d)", defaultMsg, res.ExitCode)
	}
	switch {
	case isInfraError(msg, res.ExitCode):
		return sdk.ErrBlockedInfra(msg)
	case is404(msg):
		return sdk.NewError("NOT_FOUND", msg, nil)
	case invalidParamsRe.MatchString(msg):
		return sdk.ErrInvalidParams(msg)
	default:
		return sdk.NewError("FORGE_ERROR", msg, nil)
	}
}

func isBlockedInfra(err error) bool {
	var se *sdk.Error
	return errors.As(err, &se) && se.Code == sdk.ErrCodeBlockedInfra
}

func invokeRunner(runner Runner, cmd []string, input *string) (ExecResult, error) {
	res, err := runner(cmd, input)
	if err != nil {
		return ExecResult{}, sdk.ErrBlockedInfra(fmt.Sprintf("gh CLI unavailable: %v", err))
	}
	return res, nil
}

func ghAPI(runner Runner, endpoint string, paginate bool, method string, payload any) (any, error) {
	cmd := []string{"gh", "api"}
	if paginate {
		cmd = append(cmd, "--paginate", "--slurp")
	}
	if method != "" && method != "GET" {
		cmd = append(cmd, "-X", method)
	}
	var inp *string
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, sdk.ErrInvalidParams(err.Error())
		}
		s := string(b)
		inp, cmd = &s, append(cmd, "--input", "-")
	}
	res, err := invokeRunner(runner, append(cmd, endpoint), inp)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, raiseGHError(res, "gh command failed")
	}
	if trimmed := strings.TrimSpace(res.Stdout); trimmed != "" {
		var data any
		if err := json.Unmarshal([]byte(trimmed), &data); err != nil {
			return nil, sdk.NewError("FORGE_ERROR", fmt.Sprintf("invalid gh json: %v", err), nil)
		}
		return data, nil
	}
	return nil, nil
}

func ghList(runner Runner, endpoint, key string) ([]any, error) {
	if !strings.Contains(endpoint, "per_page=") {
		endpoint += map[bool]string{true: "&", false: "?"}[strings.Contains(endpoint, "?")] + "per_page=100"
	}
	data, err := ghAPI(runner, endpoint, true, "GET", nil)
	if err != nil {
		return nil, err
	}
	if m, ok := data.(map[string]any); ok {
		if key == "" {
			return []any{m}, nil
		}
		items, _ := m[key].([]any)
		return items, nil
	}
	list, _ := data.([]any)
	var out []any
	for _, page := range list {
		if key != "" {
			if pm, ok := page.(map[string]any); ok {
				if raw, ok := pm[key]; ok {
					arr, _ := raw.([]any)
					out = append(out, arr...)
				} else {
					out = append(out, pm)
				}
			}
		} else if arr, ok := page.([]any); ok {
			out = append(out, arr...)
		} else {
			return list, nil
		}
	}
	return out, nil
}

func mapStr(m any, key, def string) string {
	mm, _ := m.(map[string]any)
	switch x := mm[key].(type) {
	case nil:
		return def
	case string:
		if x != "" {
			return x
		}
	case float64:
		return strconv.FormatInt(int64(x), 10)
	default:
		if s := fmt.Sprint(x); s != "" {
			return s
		}
	}
	return def
}

func mapInt(m map[string]any, key string) int {
	if f, ok := m[key].(float64); ok {
		return int(f)
	}
	n, _ := m[key].(int)
	return n
}

func patchBytes(patch string) int {
	_, after, ok := strings.Cut("\n"+patch, "\n@@ ")
	if !ok {
		return 0
	}
	total := 0
	for _, line := range strings.Split(after, "\n") {
		if line = strings.TrimSuffix(line, "\r"); strings.HasPrefix(line, "+") {
			total += len(line) - 1
		}
	}
	return total
}

func changedFile(item map[string]any) map[string]any {
	patch := mapStr(item, "patch", "")
	return map[string]any{
		"path": mapStr(item, "filename", ""), "additions": mapInt(item, "additions"),
		"deletions": mapInt(item, "deletions"), "added_bytes": patchBytes(patch),
		"status": mapStr(item, "status", "modified"), "previous_path": item["previous_filename"], "patch": patch,
	}
}

func mergeableState(pr map[string]any) string {
	if u := strings.ToUpper(mapStr(pr, "mergeable", "")); u == "MERGEABLE" || u == "CONFLICTING" || u == "UNKNOWN" {
		return u
	}
	if b, ok := pr["mergeable"].(bool); ok {
		return map[bool]string{true: "MERGEABLE", false: "CONFLICTING"}[b]
	}
	return map[bool]string{true: "CONFLICTING", false: "UNKNOWN"}[strings.EqualFold(mapStr(pr, "mergeable_state", ""), "dirty")]
}

func prSnapshot(repo string, pr, extra map[string]any) map[string]any {
	head, base, labels := pr["head"], pr["base"], []string{}
	if rawLabels, ok := pr["labels"].([]any); ok {
		for _, l := range rawLabels {
			if nm := mapStr(l, "name", ""); nm != "" {
				labels = append(labels, nm)
			}
		}
	}
	draft, _ := pr["draft"].(bool)
	out := map[string]any{
		"repo": repo, "number": mapInt(pr, "number"), "state": strings.ToUpper(mapStr(pr, "state", "open")),
		"is_draft": draft, "mergeable": mergeableState(pr),
		"head_ref": mapStr(head, "ref", ""), "head_sha": mapStr(head, "sha", ""),
		"base_ref": mapStr(base, "ref", ""), "base_sha": mapStr(base, "sha", ""),
		"title": mapStr(pr, "title", ""), "body": mapStr(pr, "body", ""),
		"author": mapStr(pr["user"], "login", ""), "labels": labels,
		"files_status": "ok", "changed_files": []any{}, "commits": []any{},
		"checks": []any{}, "reviews": []any{}, "comments": []any{}, "review_decision": "",
	}
	maps.Copy(out, extra)
	return out
}

type githubApp struct {
	Meta                 sdk.AppMeta
	runner               Runner
	sleepFn              func(time.Duration)
	actor                *string
	ghGuard              map[string]string
	defaultRepo          string
	defaultBranch        string
	approveOnMerge       bool
	protectedBranchGlobs []string
}

var (
	_ sdk.Forge       = (*githubApp)(nil)
	_ sdk.Guard       = (*githubApp)(nil)
	_ sdk.Initializer = (*githubApp)(nil)
)

func newGitHubApp(runner Runner) *githubApp {
	if runner == nil {
		runner = runCmd
	}
	return &githubApp{
		Meta:    sdk.AppMeta{Name: "github", Version: "0.9.0", ProtectedPathGlobs: []string{}},
		runner:  runner,
		sleepFn: time.Sleep,
		ghGuard: maps.Clone(ghGuardDefaults),
	}
}

func (g *githubApp) serveOptions() []sdk.ServeOption {
	return []sdk.ServeOption{
		sdk.WithExtraHandler("forge.find_open_prs_by_head", g.findOpenPRsByHead),
		sdk.WithExtraHandler("forge.get_commit_tree", g.getCommitTree),
		sdk.WithExtraHandler("forge.get_merge_base", g.getMergeBase),
		sdk.WithExtraHandler("forge.ensure_remote_branch", g.ensureRemoteBranch),
		sdk.WithExtraHandler("forge.current_actor", g.currentActor),
		sdk.WithExtraHandler("forge.approve_pr", g.approvePR),
		sdk.WithExtraHandler("forge.squash_merge", g.squashMergeRPC),
	}
}

func parseStringSlice(raw any) []string {
	var out []string
	switch v := raw.(type) {
	case []string:
		for _, s := range v {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				if t := strings.TrimSpace(s); t != "" {
					out = append(out, t)
				}
			}
		}
	}
	return out
}

func (g *githubApp) Initialize(_ context.Context, params map[string]any) error {
	cfg, _ := params["config"].(map[string]any)
	g.defaultRepo = mapStr(cfg, "repo", "")
	g.defaultBranch = strings.TrimSpace(mapStr(cfg, "default_branch", "main"))
	if g.defaultBranch == "" {
		g.defaultBranch = "main"
	}
	opts, _ := cfg["options"].(map[string]any)
	g.Meta.ProtectedPathGlobs = []string{}
	if raw, ok := opts["protect_workflows"].(bool); ok && raw {
		g.Meta.ProtectedPathGlobs = []string{".github/workflows/**"}
	}
	g.approveOnMerge, _ = opts["approve_on_merge"].(bool)
	g.protectedBranchGlobs = parseStringSlice(opts["protected_branch_globs"])
	pol, err := resolveGHGuard(opts["gh_guard"])
	if err != nil {
		return sdk.ErrInvalidParams(err.Error())
	}
	g.ghGuard = pol
	return nil
}

func (g *githubApp) requireRepo(params map[string]any) (string, error) {
	if r := strings.TrimSpace(mapStr(params, "repo", g.defaultRepo)); r != "" {
		return r, nil
	}
	return "", sdk.ErrInvalidParams("missing repo")
}

func (g *githubApp) findOpenPRsByHead(_ context.Context, params map[string]any) (any, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return nil, err
	}
	qh := strings.TrimSpace(mapStr(params, "head_ref", ""))
	if qh == "" {
		return nil, sdk.ErrInvalidParams("missing head_ref")
	}
	if !strings.Contains(qh, ":") {
		owner, _, _ := strings.Cut(repo, "/")
		qh = owner + ":" + qh
	}
	prs, err := ghList(g.runner, fmt.Sprintf("repos/%s/pulls?state=open&head=%s", repo, url.QueryEscape(qh)), "")
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(prs))
	for _, p := range prs {
		if pm, ok := p.(map[string]any); ok {
			out = append(out, prSnapshot(repo, pm, nil))
		}
	}
	return map[string]any{"prs": out}, nil
}

func (g *githubApp) CompareCommits(_ context.Context, params map[string]any) ([]sdk.ChangedFile, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return nil, err
	}
	baseOID, headOID := strings.TrimSpace(mapStr(params, "base_oid", "")), strings.TrimSpace(mapStr(params, "head_oid", ""))
	if baseOID == "" || headOID == "" {
		return nil, sdk.ErrInvalidParams("missing base_oid or head_oid")
	}
	raw, err := ghAPI(g.runner, fmt.Sprintf("repos/%s/compare/%s...%s", repo, baseOID, headOID), false, "GET", nil)
	if err != nil {
		return nil, err
	}
	m, _ := raw.(map[string]any)
	rawFiles, _ := m["files"].([]any)
	files := make([]sdk.ChangedFile, 0, len(rawFiles))
	for _, f := range rawFiles {
		if fm, ok := f.(map[string]any); ok {
			cf := sdk.ChangedFile{
				Path:      mapStr(fm, "filename", ""),
				Status:    mapStr(fm, "status", "modified"),
				Additions: mapInt(fm, "additions"),
				Deletions: mapInt(fm, "deletions"),
				Patch:     mapStr(fm, "patch", ""),
			}
			if prev := mapStr(fm, "previous_filename", ""); prev != "" {
				cf.PreviousPath = &prev
			}
			files = append(files, cf)
		}
	}
	return files, nil
}

func toSDKGuardResult(dec map[string]any) sdk.GuardResult {
	if dec == nil {
		return sdk.GuardResult{}
	}
	return sdk.GuardResult{Decision: &sdk.GuardDecision{
		Action: mapStr(dec, "action", ""),
		Reason: mapStr(dec, "reason", ""),
	}}
}

func (g *githubApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	rawTokens, _ := params["tokens"].([]any)
	if rawTokens == nil {
		rawTokens, _ = params["args"].([]any)
	}
	tokens := make([]string, 0, len(rawTokens))
	for _, t := range rawTokens {
		tokens = append(tokens, fmt.Sprint(t))
	}
	if dec := evalGitPushGuard(g.defaultBranch, g.protectedBranchGlobs, tokens, mapStr(params, "branch", "")); dec != nil {
		return toSDKGuardResult(dec), nil
	}
	return toSDKGuardResult(evalGHGuard(g.ghGuard, mapStr(params, "tool_name", ""), tokens)), nil
}

func main() {
	app := newGitHubApp(nil)
	os.Exit(sdk.RunCLI(app, app.Meta, os.Args[1:], os.Stdin, os.Stdout, app.serveOptions()...))
}
