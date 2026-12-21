package adoguard

import "github.com/hanzhad/delivery-gate-apps/internal/sdk"

// EvalStop evaluates whether a session may stop given its workspace lease events.
func EvalStop(params map[string]any, stateDir string) sdk.GuardResult {
	return sdk.EvalStopLeases(params, stateDir)
}
