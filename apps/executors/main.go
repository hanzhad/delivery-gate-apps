// Package main implements the delivery-gate executors reviewer and hook app.
package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

var (
	execRe        = regexp.MustCompile(`(?s)<!--\s*EXECUTORS:START\s*-->(.+?)<!--\s*EXECUTORS:END\s*-->`)
	htmlCommentRe = regexp.MustCompile(`(?s)<!--.*?-->`)
	execActions   = map[string]map[string]any{
		"validate": {
			"read_only":   true,
			"mutating":    false,
			"description": "Require a non-empty EXECUTORS block.",
		},
	}
)

func hasExecutors(body string) bool {
	m := execRe.FindStringSubmatch(body)
	if len(m) < 2 {
		return false
	}
	cleaned := htmlCommentRe.ReplaceAllString(m[1], "")
	for _, raw := range strings.Split(cleaned, "\n") {
		ln := strings.TrimSpace(raw)
		if ln != "" && !strings.HasPrefix(ln, "#") {
			return true
		}
	}
	return false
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

func healthPayload() map[string]any {
	return map[string]any{
		"executors": map[string]any{
			"registered": true,
			"enabled":    true,
		},
	}
}

func fixContractVerdict(reason string) map[string]any {
	return map[string]any{
		"decision": "tighten",
		"reason":   reason,
		"verdict": map[string]any{
			"exit_code":   3,
			"status":      "FIX_CONTRACT",
			"allow_admin": false,
			"reason":      reason,
			"details":     map[string]any{},
		},
	}
}

func newApp() *sdk.App {
	app := sdk.NewApp(sdk.AppMeta{
		Name:     "executors",
		Version:  "0.3.0",
		Provides: []string{"reviewer", "hooks"},
		Actions:  execActions,
	})

	app.Register("reviewer.health", func(_ map[string]any) (any, error) {
		return healthPayload(), nil
	})

	app.Register("reviewer.evaluate", func(params map[string]any) (any, error) {
		pr, ok := params["pr"].(map[string]any)
		if !ok || pr == nil {
			return nil, sdk.InvalidParamsError("missing pr", nil)
		}
		h := healthPayload()
		if hasExecutors(asStr(pr["body"])) {
			return map[string]any{
				"status":          "CLEAN",
				"reason":          "ok",
				"finding_commits": []any{},
				"health":          h,
			}, nil
		}
		return map[string]any{
			"status":          "FINDINGS",
			"reason":          "no EXECUTORS",
			"finding_commits": []any{},
			"health":          h,
		}, nil
	})

	app.Register("reviewer.format_rollup_bypass_marker", func(_ map[string]any) (any, error) {
		return map[string]any{"marker": nil}, nil
	})

	app.Register("action.describe", func(_ map[string]any) (any, error) {
		return map[string]any{"actions": execActions}, nil
	})

	app.Register("action.run", func(params map[string]any) (any, error) {
		action := strings.TrimSpace(asStr(params["action"]))
		if action == "" {
			action = "validate"
		}
		if _, ok := execActions[action]; !ok {
			return nil, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
		}
		event := asMap(params["event"])
		pr, ok := event["pr"].(map[string]any)
		if !ok || pr == nil {
			return fixContractVerdict("missing pr"), nil
		}
		if !hasExecutors(asStr(pr["body"])) {
			return fixContractVerdict("no EXECUTORS"), nil
		}
		return map[string]any{
			"decision": "continue",
			"reason":   "ok",
			"verdict":  nil,
		}, nil
	})

	return app
}

func main() {
	os.Exit(sdk.RunCLI(newApp(), os.Args[1:], os.Stdin, os.Stdout))
}
