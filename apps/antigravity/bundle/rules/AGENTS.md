# Delivery Gate Workspace & Delivery Boundaries

- **Isolated workspaces:** Treat host git checkouts as read-only. Edit files, run tests, commit, and push only inside your configured isolated workspace.
- **MCP surfaces:** Use `delivery-gate-ro` (`pr_gate_status`, `gate_config_get`) to inspect gates. Use `delivery-gate-rw` (`gate_merge`, `gate_config_set`, `gate_override_set`) to mutate configs or merge.
- **Two-layer guard:** The compiled `guard` hook runs Layer A for generic secrets, `~/.gemini/config/plugins/delivery-gate/**`, `$DELIVERY_GATE_HOME/**` writes (exempting `state/worktrees/**`), trust-mutating `delivery-gate` CLI commands, and `swarm` `inherit`. Adding `.delivery-gate/config.json` enables Layer B via `delivery-gate guard check`.
- **`Stop` hook:** Park or release active workspaces before stopping. The `Stop` hook delegates to `delivery-gate guard stop` and returns `decision: "continue"` while a session workspace stays open.
- **Coordinator barrier:** A `USER_EXPLICIT` coordinator session cannot edit repository files directly when `gates.pr_gate_required` is true. Delegate implementation to `run_workflow` or `swarm` workers with `workspace: "inherit"`.
- **Config, presets, and hooks:** Use `.delivery-gate/config.json` (`version: 1 | 2`). Inspect resolved `presets[]` with `delivery-gate config get --resolved` and list apps with `delivery-gate app list`. Configure typed `hooks[]` (`before`/`after`, `sync`/`async`) without shell commands.
- **Vertical slices & diff budget:** Keep each slice within `gates.size` (`prod <= 600` lines / `24576` bytes, `test <= 1500` lines / `61440` bytes). Verify size with `delivery-gate diff-check`.
- **Merge gate & local sync:** Check status with `pr_gate_status` or `delivery-gate <PR> --repo <owner>/<repo>`. Merge only via `gate_merge` (with `confirm_owner: true` after owner confirmation on `NEEDS_OWNER`) or `delivery-gate <PR> --merge`. Successful merges fast-forward clean local default-branch checkouts automatically.
- **Protected perimeter:** Never edit `.delivery-gate/**`, `$DELIVERY_GATE_HOME/**`, `$PR_GATE_STATE_DIR/**`, `~/.ssh/**`, or `~/.gemini/config/plugins/delivery-gate/**` directly.
- **Controlled prose:** Write all chat replies, docs, comments, commit messages, and tickets in ASD-STE100 style. State one idea per sentence, use active voice, and keep steps `<= 20` words.
