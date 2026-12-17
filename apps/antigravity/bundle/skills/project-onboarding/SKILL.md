---
name: project-onboarding
description: >-
  Onboard a repository onto `delivery-gate` using catalog discovery,
  `.delivery-gate/config.json`, `presets[]`, `apps`, and `roles`.
  Use when a repository lacks `.delivery-gate/config.json` or fails
  `gate_config_get`.
---

# Project Onboarding

Follow these steps to onboard a repository onto `delivery-gate`.

## 1. Discover Apps and Presets

Find workspace, forge, tracker, reviewer, and hook apps through catalog discovery instead of crawling directories.

1. Run `delivery-gate app list` to inspect installed apps and preset providers.
2. Run `delivery-gate catalog search [query] [--kind ...] [--tag ...] --json` to select candidates.
3. Run `delivery-gate catalog show <name> --json` to inspect `README.md` and install instructions.
4. Recommend `delivery-gate catalog browse` for interactive registry browsing.

## 2. Configure Credentials and Workspace

**Warning:** Never request secrets in chat and never write secrets to tracked files.

1. Complete the prerequisites listed by your chosen workspace, forge, and tracker apps.
2. Verify workspace readiness with `delivery-gate workspace status` when required.

## 3. Write and Verify `.delivery-gate/config.json`

1. Confirm `version: 3`, `presets[]`, `pr_gate_required`, `apps`, `roles`, and `path_rules` with the owner.
2. Run `delivery-gate init --project-root <dir> --repo <owner/repo>` or write `.delivery-gate/config.json` via `gate_config_set`.
3. Verify the resolved config on demand with `gate_config_get` or `delivery-gate config get --resolved`.

## 4. Configure Reviewers and Policy Apps

1. Add any project-specific lint or architectural checks before enabling reviewer apps that require them.
2. Ask the owner before enabling reviewer or policy apps in `apps` or configuring `path_rules` and `roles`.
