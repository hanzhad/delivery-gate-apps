// Package gitpush parses git push commands and matches branch globs for guard apps.
package gitpush

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// ParsedPush describes a parsed git push invocation.
type ParsedPush struct {
	HasExplicitRepo, Implicit, Delete, All, Mirror, Tags, HasWildcard bool
	Targets                                                           []string
}

var (
	branchTokRe   = regexp.MustCompile(`\*\*/|/\*\*|\*\*|\*|\?|.`)
	branchReCache sync.Map
)

// ParseGitPush parses a single command segment and reports whether it invokes git push.
func ParseGitPush(tokens []string) (ParsedPush, bool) {
	pushArgs, ok := gitPushArgs(tokens)
	if !ok {
		return ParsedPush{}, false
	}
	var res ParsedPush
	var pos []string
	afterDD := false
	for i := 0; i < len(pushArgs); i++ {
		tok := pushArgs[i]
		switch {
		case afterDD:
			pos = append(pos, tok)
		case tok == "--":
			afterDD = true
		case strings.HasPrefix(tok, "--repo="):
			res.HasExplicitRepo = true
		case tok == "--all" || tok == "--branches":
			res.All = true
		case tok == "--mirror":
			res.Mirror = true
		case tok == "--tags":
			res.Tags = true
		case tok == "-d" || tok == "--delete":
			res.Delete = true
		case tok == "--repo":
			res.HasExplicitRepo = true
			i++
		case tok == "-o" || tok == "--push-option" || tok == "--receive-pack" || tok == "--exec":
			i++
		case !strings.HasPrefix(tok, "-"):
			pos = append(pos, tok)
		}
	}
	var refspecs []string
	if res.HasExplicitRepo {
		refspecs, res.Implicit = pos, len(pos) == 0
	} else if len(pos) >= 2 {
		refspecs = pos[1:]
	} else {
		res.Implicit = true
	}
	for _, spec := range refspecs {
		clean := strings.TrimPrefix(spec, "+")
		if clean == ":" {
			res.All = true
			continue
		}
		src, dest := clean, clean
		if idx := strings.LastIndex(clean, ":"); idx >= 0 {
			src, dest = clean[:idx], clean[idx+1:]
			if dest == "" {
				dest = src
			}
		}
		dest = strings.TrimPrefix(dest, "refs/heads/")
		if strings.ContainsAny(src+dest, "*?[") {
			res.HasWildcard = true
		}
		if dest != "" {
			res.Targets = append(res.Targets, dest)
		}
	}
	return res, true
}

func gitPushArgs(tokens []string) ([]string, bool) {
	if len(tokens) < 2 || strings.TrimSuffix(strings.ToLower(filepath.Base(strings.ReplaceAll(tokens[0], "\\", "/"))), ".exe") != "git" {
		return nil, false
	}
	for i := 1; i < len(tokens); i++ {
		switch tok := tokens[i]; tok {
		case "--":
			return tokens[min(i+2, len(tokens)):], i+1 < len(tokens) && tokens[i+1] == "push"
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env":
			i++
		default:
			if !strings.HasPrefix(tok, "-") {
				return tokens[i+1:], tok == "push"
			}
		}
	}
	return nil, false
}

// ExtractSegments extracts command segments from guard.eval params, falling back to tokens.
func ExtractSegments(params map[string]any) (out [][]string) {
	switch v := params["command_segments"].(type) {
	case [][]string:
		for _, seg := range v {
			if len(seg) > 0 {
				out = append(out, append([]string(nil), seg...))
			}
		}
	case []any:
		for _, item := range v {
			if seg := toStrSlice(item); len(seg) > 0 {
				out = append(out, seg)
			}
		}
	}
	if len(out) == 0 {
		if toks := toStrSlice(params["tokens"]); len(toks) > 0 {
			return [][]string{toks}
		}
	}
	return out
}

func toStrSlice(raw any) (out []string) {
	switch v := raw.(type) {
	case []string:
		for _, s := range v {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
	case []any:
		for _, item := range v {
			if item != nil {
				if t := strings.TrimSpace(fmt.Sprint(item)); t != "" {
					out = append(out, t)
				}
			}
		}
	}
	return out
}

// MatchBranchGlob matches a branch name against a glob pattern supporting *, **, and ?.
func MatchBranchGlob(branch, pattern string) bool {
	norm, pat := strings.TrimPrefix(strings.ReplaceAll(branch, "\\", "/"), "./"), strings.TrimPrefix(strings.ReplaceAll(pattern, "\\", "/"), "./")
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

// Policy configures shared git push guard evaluation.
type Policy struct {
	BlockAllMirror, BlockWildcard bool
	UnknownAction                 string
	IsProtected                   func(branch string) bool
}

// EvalPush evaluates command segments in params against pol and returns (action, reason).
func EvalPush(params map[string]any, cur string, pol Policy) (string, string) {
	pendingAsk := ""
	onUnknown := func(kind string) (string, string, bool) {
		if pol.UnknownAction == "deny" {
			return "deny", kind + " git push with unknown current branch is blocked", true
		}
		if pol.UnknownAction == "ask" {
			pendingAsk = kind + " git push with unknown current branch requires confirmation"
		}
		return "", "", false
	}
	for _, seg := range ExtractSegments(params) {
		p, ok := ParseGitPush(seg)
		if !ok {
			continue
		}
		if pol.BlockAllMirror && (p.All || p.Mirror) {
			return "deny", "bulk push is blocked"
		}
		if pol.BlockWildcard && p.HasWildcard {
			return "deny", "wildcard refspec push is blocked"
		}
		if !p.Implicit {
			for _, target := range p.Targets {
				if target == "HEAD" || target == "@" {
					if cur == "" {
						if act, r, stop := onUnknown("symbolic"); stop {
							return act, r
						}
						continue
					}
					target = cur
				}
				if pol.IsProtected(target) {
					return "deny", "direct push to protected branch " + target + " is blocked"
				}
			}
		} else if !p.Tags {
			if cur == "" {
				if act, r, stop := onUnknown("implicit"); stop {
					return act, r
				}
			} else if pol.IsProtected(cur) {
				return "deny", "direct push to protected branch " + cur + " is blocked"
			}
		}
	}
	if pendingAsk != "" {
		return "ask", pendingAsk
	}
	return "", ""
}
