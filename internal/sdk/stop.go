package sdk

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var stopTerminalStatuses = map[string]bool{
	"PARKED": true, "RELEASED": true, "MERGED": true, "DISCARDED": true, "CLOSED": true, "STOPPED": true,
}

func stopStr(m map[string]any, k string) string {
	if m == nil || m[k] == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(m[k]))
}

// EvalStopLeases evaluates guard.stop open-lease events with persistent retry counting.
func EvalStopLeases(params map[string]any, stateDir string) GuardResult {
	open := map[string]bool{}
	rawEvents, _ := params["events"].([]any)
	if mapsEv, ok := params["events"].([]map[string]any); ok {
		for _, m := range mapsEv {
			rawEvents = append(rawEvents, m)
		}
	}
	for _, item := range rawEvents {
		m, _ := item.(map[string]any)
		wid := stopStr(m, "workspace_id")
		if wid == "" {
			continue
		}
		if act := strings.ToLower(stopStr(m, "action")); act == "acquire" || act == "resume" {
			open[wid] = true
		} else if act == "release" || act == "park" {
			delete(open, wid)
		}
		if stopTerminalStatuses[strings.ToUpper(stopStr(m, "stop_status"))] {
			delete(open, wid)
		}
	}
	if len(open) == 0 {
		return GuardAllowResult("no open leases")
	}
	openIDs := make([]string, 0, len(open))
	for wid := range open {
		openIDs = append(openIDs, wid)
	}
	slices.Sort(openIDs)
	maxRetries := 2
	if v, err := strconv.Atoi(stopStr(params, "max_retries")); err == nil && v > 0 {
		maxRetries = v
	}
	sid := stopStr(params, "session_id")
	if sid == "" {
		sid = stopStr(params, "root_session_id")
	}
	if strings.TrimSpace(stateDir) == "" {
		ctxMap, _ := params["context"].(map[string]any)
		if stateDir = stopStr(params, "state_dir"); stateDir == "" {
			stateDir = stopStr(ctxMap, "state_dir")
		}
	}
	if strings.TrimSpace(stateDir) == "" {
		return GuardAllowResult("warning: stop retry state_dir unavailable")
	}
	sum := sha256.Sum256([]byte(sid + "\n" + stopStr(params, "head_sha") + "\n" + strings.Join(openIDs, ",")))
	retryPath := filepath.Join(stateDir, "stop-retries", hex.EncodeToString(sum[:16])+".json")
	var st struct {
		Count int `json:"count"`
	}
	if raw, err := os.ReadFile(retryPath); err == nil {
		_ = json.Unmarshal(raw, &st)
	}
	if st.Count >= maxRetries {
		return GuardAllowResult(fmt.Sprintf("stop retry limit reached (%d/%d) for open leases: %s", st.Count, maxRetries, strings.Join(openIDs, ", ")))
	}
	st.Count++
	b, err := json.Marshal(st)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(retryPath), 0o755)
	}
	if err == nil {
		err = os.WriteFile(retryPath, b, 0o600)
	}
	if err != nil {
		return GuardAllowResult("warning: failed to persist stop retry state: " + err.Error())
	}
	return GuardDenyResult(fmt.Sprintf("open workspace leases (%d/%d): %s — park or release before stopping", st.Count, maxRetries, strings.Join(openIDs, ", ")))
}
