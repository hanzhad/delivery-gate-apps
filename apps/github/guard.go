package github

import (
	"fmt"
	"maps"
	"regexp"
	"strings"
)

var (
	apiMutRe        = regexp.MustCompile(`/(?:reviews|statuses|check-runs)(?:$|[/?])`)
	forgedMarkerRe  = regexp.MustCompile(`(?i)<!--\s*[A-Za-z0-9_-]+\s*:`)
	noReviewLabelRe = regexp.MustCompile(`(?i)--add-label(?:=|\s+)\S*no-review`)
	graphqlHintRe   = regexp.MustCompile(`(?i)(?:merge|close)PullRequest|enablePullRequestAutoMerge`)
	graphqlMutRe    = regexp.MustCompile(`(?i)\bmutation\b|(?:merge|close)PullRequest|enablePullRequestAutoMerge`)
	mergePathRe     = regexp.MustCompile(`/merge(?:$|\?)`)
	pullMergePathRe = regexp.MustCompile(`/pulls/\d+/merge(?:$|\?)`)

	ghGuardDefaults = map[string]string{
		"pr_create_slot": "allow", "pr_create": "ask", "pr_close": "ask",
		"pr_reopen": "ask", "pr_review": "ask", "pr_merge_admin": "deny",
	}
	ghGuardVerdicts    = map[string]bool{"allow": true, "ask": true, "deny": true}
	ghGlobalValueFlags = map[string]bool{"-R": true, "--repo": true, "--hostname": true}
	prMergeValueFlags  = map[string]bool{
		"-t": true, "--subject": true, "-b": true, "--body": true, "-F": true, "--body-file": true,
		"--match-head-commit": true, "--author-email": true, "-R": true, "--repo": true,
	}
	prReviewValueFlags = map[string]bool{"-b": true, "--body": true, "-F": true, "--body-file": true, "-R": true, "--repo": true}
	apiOtherValueFlags = map[string]bool{
		"-H": true, "--header": true, "-q": true, "--jq": true, "-t": true, "--template": true,
		"--cache": true, "--hostname": true, "-p": true, "--preview": true,
	}
)

func ResolveGHGuard(raw any) (map[string]string, error) {
	out := maps.Clone(ghGuardDefaults)
	if raw == nil {
		return out, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("forge.gh_guard must be a mapping")
	}
	for k, v := range m {
		if _, exists := ghGuardDefaults[k]; !exists {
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
		tok := args[i]
		if tok == "--" {
			return i + 1
		}
		if ghGlobalValueFlags[tok] {
			i += 2
		} else if strings.HasPrefix(tok, "-") && tok != "-" {
			i++
		} else {
			return i
		}
	}
	return len(args)
}

func StripGHFlags(args []string) (string, string, []string) {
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
	for i := 0; i < len(rest); {
		tok := rest[i]
		if tok == "--" {
			return false
		}
		if valueFlags[tok] {
			i += 2
			continue
		}
		if tok == "-h" || tok == "--help" {
			return true
		}
		i++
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
	for i := 0; i < len(rest); {
		tok := rest[i]
		if tok == "--" {
			break
		}
		if tok == "-F" || tok == "--body-file" || strings.HasPrefix(tok, "--body-file=") || (strings.HasPrefix(tok, "-F") && len(tok) > 2) {
			hasBodyFile = true
		}
		if prReviewValueFlags[tok] {
			i += 2
			continue
		}
		if tok == "--comment" || tok == "-c" {
			hasComment = true
		} else if tok == "--approve" || tok == "-a" || tok == "--request-changes" || tok == "-r" {
			hasApproveOrReq = true
		}
		i++
	}
	if hasComment && !hasApproveOrReq && !hasBodyFile {
		return "allow_comment"
	}
	return "policy"
}

func parseAPIFlag(rest []string, i int) (kind, val string, typed bool, step int) {
	tok := rest[i]
	switch {
	case (tok == "-X" || tok == "--method") && i+1 < len(rest):
		return "method", rest[i+1], false, 2
	case strings.HasPrefix(tok, "--method="):
		return "method", strings.TrimPrefix(tok, "--method="), false, 1
	case strings.HasPrefix(tok, "-X") && len(tok) > 2:
		return "method", tok[2:], false, 1
	case tok == "--input":
		return "input", "", false, 2
	case strings.HasPrefix(tok, "--input="):
		return "input", "", false, 1
	case (tok == "-f" || tok == "--raw-field" || tok == "-F" || tok == "--field") && i+1 < len(rest):
		return "field", rest[i+1], tok == "-F" || tok == "--field", 2
	case strings.HasPrefix(tok, "--raw-field=") || strings.HasPrefix(tok, "--field="):
		_, v, _ := strings.Cut(tok, "=")
		return "field", v, strings.HasPrefix(tok, "--field="), 1
	case len(tok) > 2 && (strings.HasPrefix(tok, "-f") || strings.HasPrefix(tok, "-F")):
		return "field", tok[2:], strings.HasPrefix(tok, "-F"), 1
	case apiOtherValueFlags[tok]:
		return "skip", "", false, 2
	case strings.HasPrefix(tok, "-") && tok != "-":
		return "skip", "", false, 1
	default:
		return "", "", false, 0
	}
}

func evalGHAPIGuard(rest []string, joined string) map[string]any {
	deny := func(reason string) map[string]any { return guardDecision("deny", reason) }
	var method string
	var hasBodyFlags, hasInputFlag, hasAtFile, afterDdash bool
	var fields, positionals []string

	for i := 0; i < len(rest); {
		if !afterDdash && rest[i] == "--" {
			afterDdash, i = true, i+1
			continue
		}
		if !afterDdash {
			if kind, val, typed, step := parseAPIFlag(rest, i); step > 0 {
				switch kind {
				case "method":
					method = val
				case "input":
					hasInputFlag, hasBodyFlags = true, true
				case "field":
					hasBodyFlags = true
					fields = append(fields, val)
					if typed && (strings.HasPrefix(val, "@") || strings.Contains(val, "=@")) {
						hasAtFile = true
					}
				}
				i += step
				continue
			}
		}
		positionals = append(positionals, strings.TrimLeft(rest[i], "/"))
		i++
	}

	isGraphQL := graphqlHintRe.MatchString(joined)
	for _, p := range positionals {
		if base, _, _ := strings.Cut(p, "?"); strings.EqualFold(base, "graphql") {
			isGraphQL = true
			break
		}
	}
	if isGraphQL {
		if hasInputFlag || hasAtFile {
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

	effMethod := "GET"
	if method != "" {
		effMethod = strings.ToUpper(method)
	} else if hasBodyFlags {
		effMethod = "POST"
	}
	checkPaths := positionals
	if len(checkPaths) == 0 {
		checkPaths = rest
	}
	for _, raw := range checkPaths {
		path := strings.TrimLeft(raw, "/")
		if mergePathRe.MatchString(path) && !(effMethod == "GET" && !hasBodyFlags && pullMergePathRe.MatchString(path)) {
			return deny("gh api merge/auto-merge mutation is blocked")
		}
	}
	if effMethod == "POST" || effMethod == "PUT" || effMethod == "PATCH" || effMethod == "DELETE" {
		for _, a := range rest {
			if apiMutRe.MatchString(strings.TrimLeft(a, "/")) {
				return deny("gh api check/status/review mutation is blocked")
			}
		}
	}
	return nil
}

func EvalGHGuard(policy map[string]string, toolName string, tokens []string) map[string]any {
	if len(tokens) == 0 {
		return nil
	}
	exe := strings.ReplaceAll(tokens[0], "\\", "/")
	if idx := strings.LastIndex(exe, "/"); idx >= 0 {
		exe = exe[idx+1:]
	}
	if strings.TrimSuffix(strings.ToLower(exe), ".exe") != "gh" {
		return nil
	}
	sub, act, rest := StripGHFlags(tokens[1:])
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
			tn := strings.TrimSpace(toolName)
			key := "pr_create"
			if tn == "slot_exec" || (strings.HasPrefix(tn, "mcp_") && strings.HasSuffix(tn, "_slot_exec")) {
				key = "pr_create_slot"
			}
			return guardDecision(policy[key], fmt.Sprintf("gh pr create (%s)", key))
		case "review":
			switch evalGHReviewComment(rest) {
			case "forged":
				return guardDecision("deny", "forged review/gate marker is blocked")
			case "allow_comment":
				return nil
			default:
				return guardDecision(policy["pr_review"], "gh pr review")
			}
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
