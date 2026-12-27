package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hanzhad/delivery-gate/sdk"
)

var (
	apiMutRe         = regexp.MustCompile(`/(?:reviews|statuses|check-runs)(?:$|[/?])`)
	graphqlHintRe    = regexp.MustCompile(`(?i)(?:merge|close)PullRequest|enablePullRequestAutoMerge`)
	graphqlMutRe     = regexp.MustCompile(`(?i)\bmutation\b|(?:merge|close)PullRequest|enablePullRequestAutoMerge`)
	mergePathRe      = regexp.MustCompile(`/merge(?:$|\?)`)
	pullMergePathRe  = regexp.MustCompile(`/pulls/\d+/merge(?:$|\?)`)
	cliGuardDefaults = map[string]string{
		"pr_create_slot": "allow",
		"pr_create":      "ask",
		"pr_close":       "ask",
		"pr_reopen":      "ask",
		"pr_review":      "ask",
	}
	cliGuardVerdicts   = map[string]bool{"allow": true, "ask": true, "deny": true}
	ghGlobalValueFlags = map[string]bool{"-R": true, "--repo": true, "--hostname": true}
	prMergeValueFlags  = map[string]bool{"-t": true, "--subject": true, "-b": true, "--body": true, "-F": true, "--body-file": true, "--match-head-commit": true, "--author-email": true, "-R": true, "--repo": true}
	prCreateEditVFlags = map[string]bool{
		"-t": true, "--title": true,
		"-b": true, "--body": true,
		"-F": true, "--body-file": true,
		"-R": true, "--repo": true,
		"-B": true, "--base": true,
		"-H": true, "--head": true,
		"-a": true, "--assignee": true,
		"-r": true, "--reviewer": true,
		"-m": true, "--milestone": true,
		"-p": true, "--project": true,
		"--add-assignee": true, "--remove-assignee": true,
		"--remove-label": true,
		"--add-project": true, "--remove-project": true,
		"--recover": true, "--template": true,
	}
	infraErrRe         = regexp.MustCompile(`(?i)\bhttp\s+(?:401|403|500|502|503|504)\b|\b(?:401|403|500|502|503|504)\s+(?:unauthorized|forbidden|bad credentials|internal server error|bad gateway|service unavailable|gateway timeout)|bad credentials|requires authentication|not logged into|gh auth login|to get started with github cli|authentication failed|invalid token|token expired|bad token|unauthorized|forbidden|resource not accessible|rate limit|secondary rate limit|saml|internal server error|bad gateway|service unavailable|gateway timeout|error connecting to|connection refused|connection reset|connection timed out|timed out|\btimeout\b|context deadline exceeded|dial tcp|no such host|could not resolve host|temporary failure in name resolution|network is unreachable|unexpected eof|\btls\b|\bssl\b|command not found|not recognized as an internal or external command|no such file or directory`)
	invalidParamsRe    = regexp.MustCompile(`(?i)(?:\bhttp\s+422\b|unprocessable entity|validation failed)`)
	apiOtherValueFlags = map[string]bool{"-H": true, "--header": true, "-q": true, "--jq": true, "-t": true, "--template": true, "--cache": true, "--hostname": true, "-p": true, "--preview": true}
)

type cliGuardPolicy struct {
	verdicts                     map[string]string
	blockedPRLabels              map[string]bool
	blockedReviewCommentPatterns []*regexp.Regexp
}

func defaultCLIGuardPolicy() cliGuardPolicy {
	return cliGuardPolicy{
		verdicts: maps.Clone(cliGuardDefaults),
	}
}

func parseStrictStringSlice(raw any, field string) ([]string, error) {
	switch v := raw.(type) {
	case nil:
		return nil, nil
	case []string:
		return append([]string(nil), v...), nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("cli_guard.%s entries must be strings", field)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("cli_guard.%s must be a list of strings", field)
	}
}

func resolveCLIGuard(raw any) (cliGuardPolicy, error) {
	pol := defaultCLIGuardPolicy()
	if raw == nil {
		return pol, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return cliGuardPolicy{}, fmt.Errorf("cli_guard must be a mapping")
	}
	for k, v := range m {
		switch k {
		case "blocked_pr_labels":
			items, err := parseStrictStringSlice(v, k)
			if err != nil {
				return cliGuardPolicy{}, err
			}
			if len(items) > 0 {
				pol.blockedPRLabels = make(map[string]bool, len(items))
				for _, item := range items {
					if lbl := strings.ToLower(strings.TrimSpace(item)); lbl != "" {
						pol.blockedPRLabels[lbl] = true
					}
				}
			}
		case "blocked_review_comment_patterns":
			items, err := parseStrictStringSlice(v, k)
			if err != nil {
				return cliGuardPolicy{}, err
			}
			for _, pat := range items {
				if strings.TrimSpace(pat) == "" {
					continue
				}
				re, err := regexp.Compile(pat)
				if err != nil {
					return cliGuardPolicy{}, fmt.Errorf("invalid cli_guard.blocked_review_comment_patterns regex %q: %w", pat, err)
				}
				pol.blockedReviewCommentPatterns = append(pol.blockedReviewCommentPatterns, re)
			}
		default:
			if _, ok := cliGuardDefaults[k]; !ok {
				return cliGuardPolicy{}, fmt.Errorf("unknown cli_guard key: %q", k)
			}
			vs, ok := v.(string)
			if !ok || !cliGuardVerdicts[vs] {
				return cliGuardPolicy{}, fmt.Errorf("invalid cli_guard verdict for %q: %v", k, v)
			}
			pol.verdicts[k] = vs
		}
	}
	return pol, nil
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

func hasBlockedPRLabel(rest []string, blocked map[string]bool) string {
	if len(blocked) == 0 {
		return ""
	}
	for i := 0; i < len(rest) && rest[i] != "--"; {
		tok := rest[i]
		val, step := matchOptVal(rest, i, "", "--add-label")
		if step == 0 {
			val, step = matchOptVal(rest, i, "-l", "--label")
		}
		if step > 0 {
			for _, part := range strings.Split(val, ",") {
				lbl := strings.ToLower(strings.TrimSpace(part))
				if lbl != "" && blocked[lbl] {
					return lbl
				}
			}
			i += step
			continue
		}
		if prCreateEditVFlags[tok] {
			i += 2
			continue
		}
		i++
	}
	return ""
}

func evalGHReview(rest []string, policy cliGuardPolicy) map[string]any {
	if len(policy.blockedReviewCommentPatterns) > 0 {
		for _, tok := range rest {
			for _, re := range policy.blockedReviewCommentPatterns {
				if re.MatchString(tok) {
					return guardDecision("deny", "blocked review comment pattern is not allowed")
				}
			}
		}
	}
	var hasComment, hasApproveOrReq, hasBodyFile bool
	for i := 0; i < len(rest) && rest[i] != "--"; {
		tok := rest[i]
		if strings.HasPrefix(tok, "--") {
			switch {
			case tok == "--comment":
				hasComment = true
				i++
			case tok == "--approve" || tok == "--request-changes":
				hasApproveOrReq = true
				i++
			case tok == "--body-file":
				hasBodyFile = true
				i += 2
			case strings.HasPrefix(tok, "--body-file="):
				hasBodyFile = true
				i++
			case tok == "--body" || tok == "--repo":
				i += 2
			default:
				i++
			}
			continue
		}
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			consumeNext := false
			for j := 1; j < len(tok); j++ {
				switch tok[j] {
				case 'c':
					hasComment = true
				case 'a', 'r':
					hasApproveOrReq = true
				case 'F':
					hasBodyFile = true
					if j == len(tok)-1 {
						consumeNext = true
					}
					j = len(tok)
				case 'b', 'R':
					if j == len(tok)-1 {
						consumeNext = true
					}
					j = len(tok)
				}
			}
			if consumeNext {
				i += 2
			} else {
				i++
			}
			continue
		}
		i++
	}
	if hasBodyFile && len(policy.blockedReviewCommentPatterns) > 0 {
		if policy.verdicts["pr_review"] == "deny" {
			return guardDecision("deny", "gh pr review")
		}
		return guardDecision("ask", "gh pr review body file cannot be inspected against blocked patterns")
	}
	if hasComment && !hasApproveOrReq && !hasBodyFile {
		return nil
	}
	return guardDecision(policy.verdicts["pr_review"], "gh pr review")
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

func evalGHGuard(policy cliGuardPolicy, toolName string, tokens []string) map[string]any {
	if len(tokens) == 0 || cmdBase(tokens[0]) != "gh" {
		return nil
	}
	sub, act, rest := stripGHFlags(tokens[1:])
	if sub == "" {
		return nil
	}
	if sub == "repo" && act == "delete" {
		return guardDecision("deny", "gh repo delete is blocked")
	}
	if sub == "pr" {
		if act == "create" || act == "edit" {
			if lbl := hasBlockedPRLabel(rest, policy.blockedPRLabels); lbl != "" {
				return guardDecision("deny", fmt.Sprintf("blocked PR label %q is not allowed", lbl))
			}
		}
		switch act {
		case "create":
			tn, key := strings.TrimSpace(toolName), "pr_create"
			if tn == "slot_exec" || (strings.HasPrefix(tn, "mcp_") && strings.HasSuffix(tn, "_slot_exec")) {
				key = "pr_create_slot"
			}
			return guardDecision(policy.verdicts[key], fmt.Sprintf("gh pr create (%s)", key))
		case "review":
			return evalGHReview(rest, policy)
		case "close", "reopen":
			return guardDecision(policy.verdicts["pr_"+act], "gh pr "+act)
		case "merge":
			if hasHelpBeforeDdash(rest, prMergeValueFlags) {
				return nil
			}
			return guardDecision("deny", "gh pr merge is blocked; use gate_merge or delivery-gate <PR> --merge")
		}
	}
	if sub == "api" {
		return evalGHAPIGuard(rest, strings.Join(rest, " "))
	}
	return nil
}

type (
	ExecResult struct {
		ExitCode       int
		Stdout, Stderr string
	}
	Runner func(ctx context.Context, cmd []string, input *string) (ExecResult, error)
)

func runCmd(ctx context.Context, cmd []string, input *string) (ExecResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ExecResult{}, err
	}
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	if input != nil {
		c.Stdin = strings.NewReader(*input)
	}
	var outBuf, errBuf bytes.Buffer
	c.Stdout, c.Stderr = &outBuf, &errBuf
	exitCode := 0
	if err := c.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ExecResult{}, ctxErr
		}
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
		return sdk.ErrNotFound(msg)
	case invalidParamsRe.MatchString(msg):
		return sdk.ErrInvalidParams(msg)
	default:
		return sdk.NewError(sdk.ErrCodeForgeError, msg, nil)
	}
}

func isBlockedInfra(err error) bool {
	var se *sdk.Error
	return errors.As(err, &se) && se.Code == sdk.ErrCodeBlockedInfra
}

func invokeRunner(ctx context.Context, runner Runner, cmd []string, input *string) (ExecResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := runner(ctx, cmd, input)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return ExecResult{}, sdk.ErrBlockedInfra(fmt.Sprintf("gh CLI canceled: %v", err))
		}
		return ExecResult{}, sdk.ErrBlockedInfra(fmt.Sprintf("gh CLI unavailable: %v", err))
	}
	return res, nil
}

func ghAPI(ctx context.Context, runner Runner, endpoint string, paginate bool, method string, payload any) (any, error) {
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
	res, err := invokeRunner(ctx, runner, append(cmd, endpoint), inp)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, raiseGHError(res, "gh command failed")
	}
	if trimmed := strings.TrimSpace(res.Stdout); trimmed != "" {
		var data any
		if err := json.Unmarshal([]byte(trimmed), &data); err != nil {
			return nil, sdk.NewError(sdk.ErrCodeForgeError, fmt.Sprintf("invalid gh json: %v", err), nil)
		}
		return data, nil
	}
	return nil, nil
}

func ghList(ctx context.Context, runner Runner, endpoint, key string) ([]any, error) {
	if !strings.Contains(endpoint, "per_page=") {
		endpoint += map[bool]string{true: "&", false: "?"}[strings.Contains(endpoint, "?")] + "per_page=100"
	}
	data, err := ghAPI(ctx, runner, endpoint, true, "GET", nil)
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
	Meta           sdk.AppMeta
	runner         Runner
	sleepFn        func(time.Duration)
	actor          *string
	cliGuard       cliGuardPolicy
	defaultRepo    string
	defaultBranch  string
	approveOnMerge bool
}

var (
	_ sdk.Forge            = (*githubApp)(nil)
	_ sdk.CommitGraphForge = (*githubApp)(nil)
	_ sdk.BranchForge      = (*githubApp)(nil)
	_ sdk.Guard            = (*githubApp)(nil)
	_ sdk.Initializer      = (*githubApp)(nil)
)

func newGitHubApp(runner Runner) *githubApp {
	if runner == nil {
		runner = runCmd
	}
	return &githubApp{
		Meta:     sdk.AppMeta{Name: "github", Version: "2.1.0"},
		runner:   runner,
		sleepFn:  time.Sleep,
		cliGuard: defaultCLIGuardPolicy(),
	}
}

func (g *githubApp) Initialize(_ context.Context, params map[string]any) error {
	cfg, _ := params["config"].(map[string]any)
	g.defaultRepo = mapStr(cfg, "repo", "")
	g.defaultBranch = strings.TrimSpace(mapStr(cfg, "default_branch", "main"))
	if g.defaultBranch == "" {
		g.defaultBranch = "main"
	}
	opts, _ := cfg["options"].(map[string]any)
	g.approveOnMerge, _ = opts["approve_on_merge"].(bool)
	pol, err := resolveCLIGuard(opts["cli_guard"])
	if err != nil {
		return sdk.ErrInvalidParams(err.Error())
	}
	g.cliGuard = pol
	return nil
}

func (g *githubApp) requireRepo(params map[string]any) (string, error) {
	if r := strings.TrimSpace(mapStr(params, "repo", g.defaultRepo)); r != "" {
		return r, nil
	}
	return "", sdk.ErrInvalidParams("missing repo")
}

func (g *githubApp) CompareCommits(ctx context.Context, params map[string]any) ([]sdk.ChangedFile, error) {
	repo, err := g.requireRepo(params)
	if err != nil {
		return nil, err
	}
	baseOID, headOID := strings.TrimSpace(mapStr(params, "base_oid", "")), strings.TrimSpace(mapStr(params, "head_oid", ""))
	if baseOID == "" || headOID == "" {
		return nil, sdk.ErrInvalidParams("missing base_oid or head_oid")
	}
	raw, err := ghAPI(ctx, g.runner, fmt.Sprintf("repos/%s/compare/%s...%s", repo, baseOID, headOID), false, "GET", nil)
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

func toStringSlice(raw any) []string {
	switch v := raw.(type) {
	case []string:
		if len(v) == 0 {
			return nil
		}
		out := make([]string, len(v))
		copy(out, v)
		return out
	case []any:
		if len(v) == 0 {
			return nil
		}
		out := make([]string, 0, len(v))
		for _, item := range v {
			out = append(out, fmt.Sprint(item))
		}
		return out
	default:
		return nil
	}
}

func extractCommandSegments(params map[string]any) [][]string {
	if rawSegs, ok := params["command_segments"].([]any); ok && len(rawSegs) > 0 {
		var segs [][]string
		for _, item := range rawSegs {
			switch s := item.(type) {
			case []any, []string:
				if toks := toStringSlice(s); len(toks) > 0 {
					segs = append(segs, toks)
				}
			case map[string]any:
				if toks := toStringSlice(s["tokens"]); len(toks) > 0 {
					segs = append(segs, toks)
				}
			}
		}
		if len(segs) > 0 {
			return segs
		}
	}
	if evalCtx := sdk.ParseGuardEvalContext(params); len(evalCtx.CommandSegments) > 0 {
		segs := make([][]string, 0, len(evalCtx.CommandSegments))
		for _, seg := range evalCtx.CommandSegments {
			if len(seg.Tokens) > 0 {
				segs = append(segs, seg.Tokens)
			}
		}
		if len(segs) > 0 {
			return segs
		}
	}
	rawTokens := params["tokens"]
	if rawTokens == nil {
		rawTokens = params["args"]
	}
	if toks := toStringSlice(rawTokens); len(toks) > 0 {
		return [][]string{toks}
	}
	return nil
}

func (g *githubApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	toolName := mapStr(params, "tool_name", "")
	var askDec map[string]any
	for _, seg := range extractCommandSegments(params) {
		dec := evalGHGuard(g.cliGuard, toolName, seg)
		if dec == nil {
			continue
		}
		if dec["action"] == "deny" {
			return toSDKGuardResult(dec), nil
		}
		if dec["action"] == "ask" && askDec == nil {
			askDec = dec
		}
	}
	return toSDKGuardResult(askDec), nil
}

func main() {
	app := newGitHubApp(nil)
	os.Exit(sdk.RunCLI(app, app.Meta, os.Args[1:], os.Stdin, os.Stdout))
}
