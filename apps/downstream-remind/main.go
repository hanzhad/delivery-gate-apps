// Package main implements the delivery-gate downstream-remind hook app.
package main

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

var (
	globTokRe     = regexp.MustCompile(`\*\*/|\*\*|\*|\?|.`)
	globCache     sync.Map
	remindActions = map[string]map[string]any{
		"remind": {
			"read_only":   true,
			"mutating":    false,
			"description": "Emit an advisory reminder when changed files match configured globs.",
		},
	}
)

func normPath(p string) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	for strings.HasPrefix(s, "./") {
		s = s[2:]
	}
	return strings.TrimLeft(s, "/")
}

func matchGlob(p, pattern string) bool {
	norm, pat := normPath(p), normPath(pattern)
	if norm == "" || pat == "" {
		return false
	}
	if !strings.Contains(pat, "/") {
		norm = norm[strings.LastIndex(norm, "/")+1:]
	}
	if c, ok := globCache.Load(pat); ok {
		return c.(*regexp.Regexp).MatchString(norm)
	}
	toks := map[string]string{"**/": "(?:.+/)?", "**": ".*", "*": "[^/]*", "?": "[^/]"}
	re := regexp.MustCompile("^" + globTokRe.ReplaceAllStringFunc(pat, func(s string) string {
		if r, ok := toks[s]; ok {
			return r
		}
		return regexp.QuoteMeta(s)
	}) + "$")
	globCache.Store(pat, re)
	return re.MatchString(norm)
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func asStr(v any) string { s, _ := v.(string); return s }

func asStrSlice(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func mergeMaps(ms ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, m := range ms {
		maps.Copy(out, m)
	}
	return out
}

func collectPathsFromItems(raw any, seen map[string]bool) {
	arr, _ := raw.([]any)
	for _, item := range arr {
		switch v := item.(type) {
		case string:
			if n := normPath(v); n != "" {
				seen[n] = true
			}
		case map[string]any:
			for _, key := range []string{"path", "previous_path"} {
				if n := normPath(asStr(v[key])); n != "" {
					seen[n] = true
				}
			}
		}
	}
}

func collectPathsFromDiff(diffText string, seen map[string]bool) {
	for _, line := range strings.Split(diffText, "\n") {
		var raw string
		switch {
		case strings.HasPrefix(line, "+++ b/"):
			raw = line[6:]
		case strings.HasPrefix(line, "--- a/"):
			raw = line[6:]
		default:
			continue
		}
		raw = strings.TrimSpace(raw)
		if raw == "" || raw == "/dev/null" {
			continue
		}
		if n := normPath(raw); n != "" {
			seen[n] = true
		}
	}
}

func collectChangedPaths(params, event map[string]any) []string {
	seen := map[string]bool{}
	collectPathsFromItems(event["changed_files"], seen)
	collectPathsFromItems(event["files"], seen)
	if pr := asMap(event["pr"]); len(pr) > 0 {
		collectPathsFromItems(pr["changed_files"], seen)
		collectPathsFromItems(pr["files"], seen)
	}
	if diff := asStr(params["diff_text"]); diff != "" {
		collectPathsFromDiff(diff, seen)
	}
	if diff := asStr(event["diff_text"]); diff != "" {
		collectPathsFromDiff(diff, seen)
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func newApp() *sdk.App {
	app := sdk.NewApp(sdk.AppMeta{
		Name:     "downstream-remind",
		Version:  "0.1.0",
		Provides: []string{"hooks"},
		Actions:  remindActions,
	})
	defaultOpts := map[string]any{}
	app.OnInitialize = func(_ map[string]any) error {
		defaultOpts = mergeMaps(asMap(app.Config["options"]))
		return nil
	}
	app.Register("action.describe", func(_ map[string]any) (any, error) {
		return map[string]any{"actions": remindActions}, nil
	})
	app.Register("action.run", func(params map[string]any) (any, error) {
		action := strings.TrimSpace(asStr(params["action"]))
		if action == "" {
			action = "remind"
		}
		if action != "remind" {
			return nil, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
		}
		event := asMap(params["event"])
		opts := mergeMaps(defaultOpts, asMap(event["options"]), asMap(params["options"]))
		patterns := asStrSlice(opts["when_any_files_match"])
		message := strings.TrimSpace(asStr(opts["message"]))
		if len(patterns) == 0 || message == "" {
			return map[string]any{
				"decision":      "continue",
				"reason":        "skipped",
				"verdict":       nil,
				"reminder":      "",
				"matched_files": []string{},
			}, nil
		}
		matched := []string{}
		for _, p := range collectChangedPaths(params, event) {
			for _, pat := range patterns {
				if matchGlob(p, pat) {
					matched = append(matched, p)
					break
				}
			}
		}
		if len(matched) == 0 {
			return map[string]any{
				"decision":      "continue",
				"reason":        "no_match",
				"verdict":       nil,
				"reminder":      "",
				"matched_files": []string{},
			}, nil
		}
		return map[string]any{
			"decision":      "continue",
			"reason":        "reminder",
			"verdict":       nil,
			"reminder":      message,
			"matched_files": matched,
		}, nil
	})
	return app
}

func main() {
	os.Exit(sdk.RunCLI(newApp(), os.Args[1:], os.Stdin, os.Stdout))
}
