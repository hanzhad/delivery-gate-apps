package lwguard

import (
	"strings"

	"github.com/hanzhad/delivery-gate-apps/apps/local-worktree/lwstate"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

// EvalStop evaluates whether a session may stop given its workspace lease events.
func EvalStop(cfg Config, params map[string]any) sdk.GuardResult {
	ctxMap, _ := params["context"].(map[string]any)
	sd := strings.TrimSpace(strParam(params, "state_dir"))
	if sd == "" {
		sd = strings.TrimSpace(strParam(ctxMap, "state_dir"))
	}
	if sd == "" {
		sd = strings.TrimSpace(cfg.DefaultStateDir)
	}
	return sdk.EvalStopLeases(params, lwstate.ExpandUser(sd))
}
