package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

var (
	infraErrRe = regexp.MustCompile(`(?i)\bhttp\s+(?:401|403|500|502|503|504)\b` +
		`|\b(?:401|403|500|502|503|504)\s+(?:unauthorized|forbidden|bad credentials|internal server error|bad gateway|service unavailable|gateway timeout)` +
		`|bad credentials|requires authentication|not logged into|gh auth login|to get started with github cli` +
		`|authentication failed|invalid token|token expired|bad token|unauthorized|forbidden|resource not accessible|rate limit|secondary rate limit|saml` +
		`|internal server error|bad gateway|service unavailable|gateway timeout|error connecting to|connection refused|connection reset|connection timed out` +
		`|timed out|\btimeout\b|context deadline exceeded|dial tcp|no such host|could not resolve host|temporary failure in name resolution|network is unreachable|unexpected eof|\btls\b|\bssl\b` +
		`|command not found|not recognized as an internal or external command|no such file or directory`)
	invalidParamsRe = regexp.MustCompile(`(?i)(?:\bhttp\s+422\b|unprocessable entity|validation failed)`)
)

// ExecResult holds the exit code and output streams of a subprocess command.
type ExecResult struct {
	ExitCode       int
	Stdout, Stderr string
}

// Runner executes a gh CLI command with optional stdin content.
type Runner func(cmd []string, input *string) (ExecResult, error)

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
	low := strings.ToLower(msg)
	return strings.Contains(low, "404") || strings.Contains(low, "not found")
}

func raiseGHError(res ExecResult, defaultMsg string) error {
	msg := strings.TrimSpace(res.Stderr)
	if msg == "" {
		msg = strings.TrimSpace(res.Stdout)
	}
	if msg == "" {
		if defaultMsg == "" {
			defaultMsg = "gh command failed"
		}
		msg = fmt.Sprintf("%s (exit %d)", defaultMsg, res.ExitCode)
	}
	switch {
	case isInfraError(msg, res.ExitCode):
		return sdk.BlockedInfraError(msg, nil)
	case is404(msg):
		return sdk.NewError("NOT_FOUND", msg, nil)
	case invalidParamsRe.MatchString(msg):
		return sdk.InvalidParamsError(msg, nil)
	default:
		return sdk.NewError("FORGE_ERROR", msg, nil)
	}
}

func invokeRunner(runner Runner, cmd []string, input *string) (ExecResult, error) {
	res, err := runner(cmd, input)
	if err != nil {
		return ExecResult{}, sdk.BlockedInfraError(fmt.Sprintf("gh CLI unavailable: %v", err), nil)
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
			return nil, sdk.InvalidParamsError(err.Error(), nil)
		}
		s := string(b)
		inp = &s
		cmd = append(cmd, "--input", "-")
	}
	res, err := invokeRunner(runner, append(cmd, endpoint), inp)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, raiseGHError(res, "gh command failed")
	}
	trimmed := strings.TrimSpace(res.Stdout)
	if trimmed == "" {
		return nil, nil
	}
	var data any
	if err := json.Unmarshal([]byte(trimmed), &data); err != nil {
		return nil, sdk.NewError("FORGE_ERROR", fmt.Sprintf("invalid gh json: %v", err), nil)
	}
	return data, nil
}

func ghList(runner Runner, endpoint, key string) ([]any, error) {
	if !strings.Contains(endpoint, "per_page=") {
		sep := "?"
		if strings.Contains(endpoint, "?") {
			sep = "&"
		}
		endpoint += sep + "per_page=100"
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
	if key != "" {
		var out []any
		for _, page := range list {
			if pm, ok := page.(map[string]any); ok {
				if raw, exists := pm[key]; exists {
					if arr, ok := raw.([]any); ok {
						out = append(out, arr...)
					}
				} else {
					out = append(out, pm)
				}
			}
		}
		return out, nil
	}
	var flat []any
	for _, page := range list {
		arr, ok := page.([]any)
		if !ok {
			return list, nil
		}
		flat = append(flat, arr...)
	}
	return flat, nil
}

func mapStr(m any, key, def string) string {
	mm, _ := m.(map[string]any)
	switch x := mm[key].(type) {
	case nil:
	case string:
		if x != "" {
			return x
		}
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int:
		return strconv.Itoa(x)
	case bool:
		return strconv.FormatBool(x)
	default:
		if s := fmt.Sprint(x); s != "" {
			return s
		}
	}
	return def
}

func mapInt(m map[string]any, key string) int {
	switch x := m[key].(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
	}
	return 0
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
	if upper := strings.ToUpper(mapStr(pr, "mergeable", "")); upper == "MERGEABLE" || upper == "CONFLICTING" || upper == "UNKNOWN" {
		return upper
	}
	if b, ok := pr["mergeable"].(bool); ok {
		if b {
			return "MERGEABLE"
		}
		return "CONFLICTING"
	}
	if strings.EqualFold(mapStr(pr, "mergeable_state", ""), "dirty") {
		return "CONFLICTING"
	}
	return "UNKNOWN"
}

func prSnapshot(repo string, pr, extra map[string]any) map[string]any {
	head, _ := pr["head"].(map[string]any)
	base, _ := pr["base"].(map[string]any)
	labels := []string{}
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
	for k, v := range extra {
		out[k] = v
	}
	return out
}
