package github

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

func RunCmd(cmd []string, input *string) (ExecResult, error) {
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

func IsInfraError(msg string, exitCode int) bool {
	return exitCode == 127 || infraErrRe.MatchString(msg)
}

func Is404(msg string) bool {
	low := strings.ToLower(msg)
	return strings.Contains(low, "404") || strings.Contains(low, "not found")
}

func RaiseGHError(res ExecResult, defaultMsg string) error {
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
	case IsInfraError(msg, res.ExitCode):
		return sdk.BlockedInfraError(msg, nil)
	case Is404(msg):
		return sdk.NewError("NOT_FOUND", msg, nil)
	case invalidParamsRe.MatchString(msg):
		return sdk.InvalidParamsError(msg, nil)
	default:
		return sdk.NewError("FORGE_ERROR", msg, nil)
	}
}

func InvokeRunner(runner Runner, cmd []string, input *string) (ExecResult, error) {
	res, err := runner(cmd, input)
	if err != nil {
		return ExecResult{}, sdk.BlockedInfraError(fmt.Sprintf("gh CLI unavailable: %v", err), nil)
	}
	return res, nil
}

func GHAPI(runner Runner, endpoint string, paginate bool, method string, payload any) (any, error) {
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
	res, err := InvokeRunner(runner, append(cmd, endpoint), inp)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, RaiseGHError(res, "gh command failed")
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

func GHList(runner Runner, endpoint, key string) ([]any, error) {
	if !strings.Contains(endpoint, "per_page=") {
		sep := "?"
		if strings.Contains(endpoint, "?") {
			sep = "&"
		}
		endpoint += sep + "per_page=100"
	}
	data, err := GHAPI(runner, endpoint, true, "GET", nil)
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

func MapStr(m any, key, def string) string {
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

func MapInt(m map[string]any, key string) int {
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

func PatchBytes(patch string) int {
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

func ChangedFile(item map[string]any) map[string]any {
	patch := MapStr(item, "patch", "")
	return map[string]any{
		"path": MapStr(item, "filename", ""), "additions": MapInt(item, "additions"),
		"deletions": MapInt(item, "deletions"), "added_bytes": PatchBytes(patch),
		"status": MapStr(item, "status", "modified"), "previous_path": item["previous_filename"], "patch": patch,
	}
}

func MergeableState(pr map[string]any) string {
	if upper := strings.ToUpper(MapStr(pr, "mergeable", "")); upper == "MERGEABLE" || upper == "CONFLICTING" || upper == "UNKNOWN" {
		return upper
	}
	if b, ok := pr["mergeable"].(bool); ok {
		if b {
			return "MERGEABLE"
		}
		return "CONFLICTING"
	}
	if strings.EqualFold(MapStr(pr, "mergeable_state", ""), "dirty") {
		return "CONFLICTING"
	}
	return "UNKNOWN"
}

func PRSnapshot(repo string, pr, extra map[string]any) map[string]any {
	head, _ := pr["head"].(map[string]any)
	base, _ := pr["base"].(map[string]any)
	labels := []string{}
	if rawLabels, ok := pr["labels"].([]any); ok {
		for _, l := range rawLabels {
			if nm := MapStr(l, "name", ""); nm != "" {
				labels = append(labels, nm)
			}
		}
	}
	draft, _ := pr["draft"].(bool)
	out := map[string]any{
		"repo": repo, "number": MapInt(pr, "number"), "state": strings.ToUpper(MapStr(pr, "state", "open")),
		"is_draft": draft, "mergeable": MergeableState(pr),
		"head_ref": MapStr(head, "ref", ""), "head_sha": MapStr(head, "sha", ""),
		"base_ref": MapStr(base, "ref", ""), "base_sha": MapStr(base, "sha", ""),
		"title": MapStr(pr, "title", ""), "body": MapStr(pr, "body", ""),
		"author": MapStr(pr["user"], "login", ""), "labels": labels,
		"files_status": "ok", "changed_files": []any{}, "commits": []any{},
		"checks": []any{}, "reviews": []any{}, "comments": []any{}, "review_decision": "",
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}
