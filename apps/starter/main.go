// Package main implements the delivery-gate starter reference hook app.
package main

import (
	"fmt"
	"maps"
	"os"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

var starterActions = map[string]map[string]any{
	"echo": {
		"read_only":   true,
		"mutating":    false,
		"description": "Echo hook stage and event metadata without modifying files.",
	},
	"check": {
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

func newApp() *sdk.App {
	app := sdk.NewApp(sdk.AppMeta{
		Name:     "starter",
		Version:  "0.3.0",
		Provides: []string{"hooks"},
		Actions:  starterActions,
	})

	defaultOpts := map[string]any{}
	app.OnInitialize = func(_ map[string]any) error {
		defaultOpts = mergeMaps(asMap(app.Config["options"]))
		return nil
	}

	app.Register("action.describe", func(_ map[string]any) (any, error) {
		return map[string]any{"actions": starterActions}, nil
	})

	app.Register("action.run", func(params map[string]any) (any, error) {
		action := strings.TrimSpace(asStr(params["action"]))
		if _, ok := starterActions[action]; !ok {
			return nil, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
		}

		event := asMap(params["event"])
		opts := mergeMaps(defaultOpts, asMap(event["options"]), asMap(params["options"]))

		if action == "echo" {
			stage := asStr(event["stage"])
			when := asStr(event["when"])
			return map[string]any{
				"decision": "continue",
				"reason":   strings.TrimSpace(fmt.Sprintf("starter:echo stage=%s when=%s", stage, when)),
				"verdict":  nil,
				"echo": map[string]any{
					"stage":   stage,
					"when":    when,
					"repo":    asStr(event["repo"]),
					"options": opts,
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
			return map[string]any{
				"decision": "tighten",
				"reason":   reason,
				"verdict": map[string]any{
					"exit_code":   3,
					"status":      "FIX_FINDINGS",
					"allow_admin": false,
					"reason":      reason,
					"details":     map[string]any{"starter_findings": findings},
				},
			}, nil
		}

		return map[string]any{
			"decision": "continue",
			"reason":   reason,
			"verdict":  nil,
			"findings": findings,
		}, nil
	})

	return app
}

func main() {
	os.Exit(sdk.RunCLI(newApp(), os.Args[1:], os.Stdin, os.Stdout))
}
