// Package main implements the delivery-gate pr-auto-assign hook app.
package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

var assignActions = map[string]map[string]any{
	"assign": {
		"read_only":   false,
		"mutating":    true,
		"description": "Assign configured pull request assignees.",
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

func extractAssignees(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if item == nil {
			continue
		}
		if _, isBool := item.(bool); isBool {
			continue
		}
		if s := strings.TrimSpace(asStr(item)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func parsePRNumber(v any) (any, bool) {
	if v == nil {
		return nil, false
	}
	if _, isBool := v.(bool); isBool {
		return nil, false
	}
	switch n := v.(type) {
	case float64:
		if n == float64(int64(n)) && n >= 0 {
			return int64(n), true
		}
		return strings.TrimSpace(strconv.FormatFloat(n, 'f', -1, 64)), true
	case int:
		return n, true
	case int64:
		return n, true
	case string:
		text := strings.TrimSpace(n)
		if text == "" {
			return nil, false
		}
		if isAllDigits(text) {
			if parsed, err := strconv.ParseInt(text, 10, 64); err == nil {
				return parsed, true
			}
		}
		return text, true
	default:
		text := strings.TrimSpace(fmt.Sprint(v))
		if text == "" {
			return nil, false
		}
		if isAllDigits(text) {
			if parsed, err := strconv.ParseInt(text, 10, 64); err == nil {
				return parsed, true
			}
		}
		return text, true
	}
}

func errorMessage(err error) string {
	var pe *sdk.ProtoError
	if errors.As(err, &pe) {
		return strings.TrimSpace(pe.Message)
	}
	return strings.TrimSpace(err.Error())
}

func newApp() *sdk.App {
	app := sdk.NewApp(sdk.AppMeta{
		Name:     "pr-auto-assign",
		Version:  "0.3.0",
		Provides: []string{"hooks"},
		Actions:  assignActions,
	})

	defaultOpts := map[string]any{}
	app.OnInitialize = func(_ map[string]any) error {
		defaultOpts = mergeMaps(asMap(app.Config["options"]))
		return nil
	}

	app.Register("action.describe", func(_ map[string]any) (any, error) {
		return map[string]any{"actions": assignActions}, nil
	})

	app.Register("action.run", func(params map[string]any) (any, error) {
		action := strings.TrimSpace(asStr(params["action"]))
		if _, ok := assignActions[action]; !ok {
			return nil, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
		}

		event := asMap(params["event"])
		opts := mergeMaps(defaultOpts, asMap(event["options"]), asMap(params["options"]))

		repo := strings.TrimSpace(asStr(event["repo"]))
		if repo == "" {
			repo = strings.TrimSpace(asStr(app.Config["repo"]))
		}
		readOnly, _ := event["read_only"].(bool)
		assignees := extractAssignees(opts["assignees"])
		prArg, prOK := parsePRNumber(event["pr_number"])

		if readOnly || len(assignees) == 0 || repo == "" || !prOK {
			return map[string]any{
				"decision": "continue",
				"reason":   "skipped",
				"verdict":  nil,
			}, nil
		}

		_, err := app.CallHost("host.forge_assign", map[string]any{
			"repo":      repo,
			"pr_number": prArg,
			"assignees": assignees,
		})
		if err != nil {
			msg := errorMessage(err)
			if msg == "" {
				msg = "host.forge_assign failed"
			}
			return sdk.BlockedInfraVerdict(msg, nil), nil
		}

		return map[string]any{
			"decision": "continue",
			"reason":   "assigned",
			"verdict":  nil,
		}, nil
	})

	return app
}

func main() {
	os.Exit(sdk.RunCLI(newApp(), os.Args[1:], os.Stdin, os.Stdout))
}
