package main

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

type guardClient struct {
	enc *json.Encoder
	dec *json.Decoder
}

func callGuardRaw(t *testing.T, c *guardClient, method string, params map[string]any) map[string]any {
	t.Helper()
	if err := c.enc.Encode(map[string]any{
		"api_version": sdk.APIVersion,
		"id":          1,
		"method":      method,
		"params":      params,
	}); err != nil {
		t.Fatalf("encode %s: %v", method, err)
	}
	var resp map[string]any
	if err := c.dec.Decode(&resp); err != nil {
		t.Fatalf("decode %s: %v", method, err)
	}
	return resp
}

func callGuardOK(t *testing.T, c *guardClient, method string, params map[string]any) map[string]any {
	t.Helper()
	resp := callGuardRaw(t, c, method, params)
	if ok, _ := resp["ok"].(bool); !ok {
		t.Fatalf("%s failed: %#v", method, resp)
	}
	res, _ := resp["result"].(map[string]any)
	return res
}

func startGuardClient(t *testing.T) *guardClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- sdk.Serve(context.Background(), newApp(), appMeta(), inR, outW)
		_ = outW.Close()
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		<-done
	})
	return &guardClient{enc: json.NewEncoder(inW), dec: json.NewDecoder(outR)}
}

func initGuardClient(t *testing.T, cfg map[string]any) *guardClient {
	t.Helper()
	c := startGuardClient(t)
	callGuardOK(t, c, "initialize", map[string]any{
		"app":    "git-push-guard",
		"config": cfg,
	})
	return c
}

func decisionAction(res map[string]any) string {
	dec, _ := res["decision"].(map[string]any)
	if dec == nil {
		return ""
	}
	act, _ := dec["action"].(string)
	return act
}

func TestProtectedBranchesRuleMapAndValidation(t *testing.T) {
	t.Run("rule_map_enabled_toggle_disables_single_rule", func(t *testing.T) {
		c := initGuardClient(t, map[string]any{
			"default_branch": "main",
			"options": map[string]any{
				"protected_branches": map[string]any{
					"release": map[string]any{"enabled": false, "globs": []any{"release/*"}},
					"hotfix":  map[string]any{"enabled": true, "globs": []any{"hotfix/**"}},
				},
			},
		})

		relRes := callGuardOK(t, c, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"git", "push", "origin", "release/1.0"},
			"context":   map[string]any{"branch": "feat/1"},
		})
		if act := decisionAction(relRes); act != "" && act != "allow" {
			t.Fatalf("disabled release rule should allow release/1.0, got %#v", relRes)
		}

		hotfixRes := callGuardOK(t, c, "guard.eval", map[string]any{
			"tool_name": "run_command",
			"tokens":    []any{"git", "push", "origin", "hotfix/2026/sec"},
			"context":   map[string]any{"branch": "feat/1"},
		})
		if act := decisionAction(hotfixRes); act != "deny" {
			t.Fatalf("enabled hotfix rule should deny hotfix/2026/sec, got %#v", hotfixRes)
		}
	})

	t.Run("invalid_globs_rejected_in_initialize", func(t *testing.T) {
		badGlobs := []struct {
			name string
			glob string
		}{
			{"leading_slash", "/abs"},
			{"dotdot_prefix", "../escape"},
			{"dotdot_middle", "release/../main"},
			{"backslash", `release\1.0`},
			{"empty", ""},
		}
		for _, tc := range badGlobs {
			t.Run(tc.name, func(t *testing.T) {
				c := startGuardClient(t)
				resp := callGuardRaw(t, c, "initialize", map[string]any{
					"app": "git-push-guard",
					"config": map[string]any{
						"default_branch": "main",
						"options": map[string]any{
							"protected_branches": map[string]any{
								"bad": map[string]any{"enabled": true, "globs": []any{tc.glob}},
							},
						},
					},
				})
				if ok, _ := resp["ok"].(bool); ok {
					t.Fatalf("initialize with invalid glob %q should fail, got %#v", tc.glob, resp)
				}
			})
		}
	})
}

func TestProtectDefaultBranchAllMirrorWildcardAndUnknownBranch(t *testing.T) {
	t.Run("defaults_block_default_branch_all_mirror_and_wildcards", func(t *testing.T) {
		c := initGuardClient(t, map[string]any{
			"default_branch": "main",
		})
		denyCases := []struct {
			name   string
			tokens []any
			branch string
		}{
			{"direct_main", []any{"git", "push", "origin", "main"}, "feat/1"},
			{"repo_flag_main", []any{"git", "push", "--repo", "origin", "main"}, "feat/1"},
			{"repo_eq_main", []any{"git", "push", "--repo=origin", "main"}, "feat/1"},
			{"delete_colon_main", []any{"git", "push", "origin", ":main"}, "feat/1"},
			{"head_to_main", []any{"git", "push", "origin", "HEAD:main"}, "feat/1"},
			{"implicit_on_main", []any{"git", "push"}, "main"},
			{"head_on_main", []any{"git", "push", "origin", "HEAD"}, "main"},
			{"push_all", []any{"git", "push", "--all"}, "feat/1"},
			{"push_branches", []any{"git", "push", "--branches"}, "feat/1"},
			{"push_mirror", []any{"git", "push", "--mirror"}, "feat/1"},
			{"wildcard_refspec", []any{"git", "push", "origin", "refs/heads/*:refs/heads/*"}, "feat/1"},
		}
		for _, tc := range denyCases {
			t.Run(tc.name, func(t *testing.T) {
				res := callGuardOK(t, c, "guard.eval", map[string]any{
					"tool_name": "run_command",
					"tokens":    tc.tokens,
					"context":   map[string]any{"branch": tc.branch},
				})
				if act := decisionAction(res); act != "deny" {
					t.Fatalf("%s: expected deny, got %#v", tc.name, res)
				}
			})
		}

		// Feature branch push and main:feat/x are allowed.
		for _, toks := range [][]any{
			{"git", "push", "origin", "feat/1"},
			{"git", "push", "origin", "main:feat/x"},
			{"git", "push", "--tags"},
		} {
			res := callGuardOK(t, c, "guard.eval", map[string]any{
				"tool_name": "run_command",
				"tokens":    toks,
				"context":   map[string]any{"branch": "feat/1"},
			})
			if act := decisionAction(res); act != "" && act != "allow" {
				t.Fatalf("expected allow for %v, got %#v", toks, res)
			}
		}
	})

	t.Run("disable_toggles_for_default_all_mirror_and_wildcards", func(t *testing.T) {
		c := initGuardClient(t, map[string]any{
			"default_branch": "main",
			"options": map[string]any{
				"protect_default_branch":  false,
				"block_all_mirror":        false,
				"block_wildcard_refspecs": false,
			},
		})
		for _, toks := range [][]any{
			{"git", "push", "origin", "main"},
			{"git", "push", "--all"},
			{"git", "push", "--mirror"},
			{"git", "push", "origin", "refs/heads/*:refs/heads/*"},
		} {
			res := callGuardOK(t, c, "guard.eval", map[string]any{
				"tool_name": "run_command",
				"tokens":    toks,
				"context":   map[string]any{"branch": "feat/1"},
			})
			if act := decisionAction(res); act != "" && act != "allow" {
				t.Fatalf("expected allow when toggles disabled for %v, got %#v", toks, res)
			}
		}
	})

	t.Run("unknown_branch_action_modes", func(t *testing.T) {
		for _, tc := range []struct {
			mode string
			want string
		}{
			{"deny", "deny"},
			{"ask", "ask"},
			{"allow", ""},
		} {
			t.Run(tc.mode, func(t *testing.T) {
				c := initGuardClient(t, map[string]any{
					"default_branch": "main",
					"options": map[string]any{
						"unknown_branch_action": tc.mode,
					},
				})
				res := callGuardOK(t, c, "guard.eval", map[string]any{
					"tool_name": "run_command",
					"tokens":    []any{"git", "push"},
					"context":   map[string]any{"branch": ""},
				})
				got := decisionAction(res)
				if tc.want == "" {
					if got != "" && got != "allow" {
						t.Fatalf("unknown_branch_action=%s: expected allow/nil, got %#v", tc.mode, res)
					}
				} else if got != tc.want {
					t.Fatalf("unknown_branch_action=%s: expected %s, got %#v", tc.mode, tc.want, res)
				}
			})
		}
	})
}

func TestCommandSegmentsMultiSegmentAndContextBranch(t *testing.T) {
	c := initGuardClient(t, map[string]any{
		"default_branch": "main",
	})

	denyRes := callGuardOK(t, c, "guard.eval", map[string]any{
		"tool_name": "run_command",
		"tokens":    []any{"cd", "repo"},
		"command_segments": []any{
			[]any{"cd", "repo"},
			[]any{"git", "push", "origin", "main"},
		},
		"context": map[string]any{"branch": "feat/1"},
	})
	if act := decisionAction(denyRes); act != "deny" {
		t.Fatalf("multi-segment cd repo && git push origin main: expected deny, got %#v", denyRes)
	}

	implicitMain := callGuardOK(t, c, "guard.eval", map[string]any{
		"tool_name": "run_command",
		"tokens":    []any{"cd", "repo"},
		"command_segments": []any{
			[]any{"cd", "repo"},
			[]any{"git", "push"},
		},
		"context": map[string]any{"branch": "main"},
	})
	if act := decisionAction(implicitMain); act != "deny" {
		t.Fatalf("multi-segment implicit push on context.branch=main: expected deny, got %#v", implicitMain)
	}

	allowRes := callGuardOK(t, c, "guard.eval", map[string]any{
		"tool_name": "run_command",
		"tokens":    []any{"cd", "repo"},
		"command_segments": []any{
			[]any{"cd", "repo"},
			[]any{"git", "push", "origin", "feat/1"},
		},
		"context": map[string]any{"branch": "feat/1"},
	})
	if act := decisionAction(allowRes); act != "" && act != "allow" {
		t.Fatalf("multi-segment feature push: expected allow, got %#v", allowRes)
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunContract(t, newApp(), appMeta(), "app.json")
}
