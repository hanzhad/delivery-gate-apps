// Package main implements the delivery-gate release-receipt-gate hook app.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

var verifyReceiptActions = map[string]map[string]any{
	"verify_receipt": {
		"read_only":   true,
		"mutating":    false,
		"description": "Verify a merge or gate receipt before workspace release.",
	},
}

type receiptRecord struct {
	Schema       int    `json:"schema"`
	AllowRelease bool   `json:"allow_release"`
	Repo         string `json:"repo"`
	HeadSHA      string `json:"head_sha"`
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

func tightenReceipt(status, reason string, details map[string]any) map[string]any {
	return map[string]any{
		"decision": "tighten",
		"reason":   reason,
		"verdict": map[string]any{
			"exit_code": 3, "status": status, "allow_admin": false, "reason": reason, "details": details,
		},
	}
}

func resolveStateDir(event map[string]any) string {
	if dir := strings.TrimSpace(asStr(event["state_dir"])); dir != "" {
		return dir
	}
	if dir := strings.TrimSpace(os.Getenv("PR_GATE_STATE_DIR")); dir != "" {
		return dir
	}
	if dgHome := strings.TrimSpace(os.Getenv("DELIVERY_GATE_HOME")); dgHome != "" {
		return filepath.Join(dgHome, "state")
	}
	return ""
}

func readReceiptCandidate(stateDir, repo, headSHA string) ([]byte, string, error) {
	sum := sha256.Sum256([]byte(repo + "\n" + headSHA))
	filename := hex.EncodeToString(sum[:]) + ".json"
	for _, sub := range []string{"receipts", "gate-receipts"} {
		path := filepath.Join(stateDir, sub, filename)
		raw, err := os.ReadFile(path)
		if err == nil {
			return raw, path, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, path, err
		}
	}
	return nil, "", os.ErrNotExist
}

func newApp() *sdk.App {
	app := sdk.NewApp(sdk.AppMeta{Name: "release-receipt-gate", Version: "0.1.0", Provides: []string{"hooks"}, Actions: verifyReceiptActions})
	app.Register("action.describe", func(_ map[string]any) (any, error) {
		return map[string]any{"actions": verifyReceiptActions}, nil
	})
	app.Register("action.run", func(params map[string]any) (any, error) {
		action := strings.TrimSpace(asStr(params["action"]))
		if _, ok := verifyReceiptActions[action]; !ok {
			return nil, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
		}
		event := asMap(params["event"])
		repo := strings.TrimSpace(asStr(event["repo"]))
		headSHA := strings.TrimSpace(asStr(event["head_sha"]))
		stateDir := resolveStateDir(event)
		details := map[string]any{"repo": repo, "head_sha": headSHA}
		if repo == "" || headSHA == "" || stateDir == "" {
			return tightenReceipt("RECEIPT_MISSING", "missing receipt lookup parameters", details), nil
		}
		raw, path, err := readReceiptCandidate(stateDir, repo, headSHA)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return tightenReceipt("RECEIPT_MISSING", "no release receipt found", details), nil
			}
			details["path"] = path
			return tightenReceipt("RECEIPT_INVALID", fmt.Sprintf("read receipt failed: %v", err), details), nil
		}
		details["path"] = path
		var rec receiptRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return tightenReceipt("RECEIPT_INVALID", fmt.Sprintf("invalid receipt JSON: %v", err), details), nil
		}
		if rec.Schema != 1 || !rec.AllowRelease || rec.Repo != repo || rec.HeadSHA != headSHA {
			return tightenReceipt("RECEIPT_INVALID", "receipt does not authorize release for this repository and commit", details), nil
		}
		return map[string]any{"decision": "continue", "reason": "receipt verified", "verdict": nil}, nil
	})
	return app
}

func main() { os.Exit(sdk.RunCLI(newApp(), os.Args[1:], os.Stdin, os.Stdout)) }
