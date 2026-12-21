// Package main implements the delivery-gate starter reference hook app.
package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

var starterActions = map[string]any{
	"echo": map[string]any{
		"read_only":   true,
		"mutating":    false,
		"description": "Echo hook stage and event metadata without modifying files.",
	},
	"check": map[string]any{
		"read_only":   true,
		"mutating":    false,
		"description": "Scan added diff lines for configured forbidden substrings.",
	},
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func asStr(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func mergeMaps(ms ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, m := range ms {
		maps.Copy(out, m)
	}
	return out
}

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	norm = strings.TrimSuffix(norm, "\n")
	if norm == "" {
		return nil
	}
	return strings.Split(norm, "\n")
}

func extractDiffText(params, event map[string]any) string {
	if rawDiff, exists := params["diff_text"]; exists && rawDiff != nil {
		return asStr(rawDiff)
	}
	pr := asMap(event["pr"])
	changed, ok := pr["changed_files"].([]any)
	if !ok {
		return ""
	}
	var patches []string
	for _, item := range changed {
		cf, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if p := asStr(cf["patch"]); p != "" {
			patches = append(patches, p)
		}
	}
	return strings.Join(patches, "\n")
}

func extractForbidden(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range arr {
		if s := asStr(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type starterApp struct {
	defaultOpts map[string]any
}

var (
	_ sdk.Hooks       = (*starterApp)(nil)
	_ sdk.Initializer = (*starterApp)(nil)
)

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "starter", Version: "0.3.0", Actions: starterActions}
}

func newApp() *starterApp { return &starterApp{defaultOpts: map[string]any{}} }

func (a *starterApp) Initialize(_ context.Context, params map[string]any) error {
	a.defaultOpts = mergeMaps(asMap(asMap(params["config"])["options"]))
	return nil
}

func (a *starterApp) RunAction(_ context.Context, action string, params map[string]any) (sdk.HookOutcome, error) {
	action = strings.TrimSpace(action)
	if _, ok := starterActions[action]; !ok {
		return sdk.HookOutcome{}, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
	}

	event := asMap(params["event"])
	opts := mergeMaps(a.defaultOpts, asMap(event["options"]), asMap(params["options"]))

	if action == "echo" {
		stage := asStr(event["stage"])
		when := asStr(event["when"])
		return sdk.HookOutcome{
			Decision: "continue",
			Reason:   strings.TrimSpace(fmt.Sprintf("starter:echo stage=%s when=%s", stage, when)),
			Extra: map[string]any{
				"echo": map[string]any{
					"stage":   stage,
					"when":    when,
					"repo":    asStr(event["repo"]),
					"options": opts,
				},
			},
		}, nil
	}

	text := extractDiffText(params, event)
	forbidden := extractForbidden(opts["forbidden_substrings"])
	requireClean, _ := opts["require_clean"].(bool)

	findings := []string{}
	for idx, line := range splitLines(text) {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			content := line[1:]
			for _, token := range forbidden {
				if strings.Contains(content, token) {
					findings = append(findings, fmt.Sprintf("line %d: matched %q", idx+1, token))
				}
			}
		}
	}

	reason := "clean"
	if len(findings) > 0 {
		limit := min(len(findings), 5)
		reason = strings.Join(findings[:limit], "; ")
	}

	if len(findings) > 0 && requireClean {
		return sdk.HookOutcome{
			Decision: "tighten",
			Reason:   reason,
			Verdict: map[string]any{
				"exit_code":   3,
				"status":      "FIX_FINDINGS",
				"allow_admin": false,
				"reason":      reason,
				"details":     map[string]any{"starter_findings": findings},
			},
		}, nil
	}

	return sdk.HookOutcome{
		Decision: "continue",
		Reason:   reason,
		Extra:    map[string]any{"findings": findings},
	}, nil
}

func main() {
	os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout))
}
