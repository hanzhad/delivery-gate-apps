---
name: project-onboarding
description: >-
  Onboard a repository onto `delivery-gate` using catalog discovery,
  `.delivery-gate/config.json`, `presets[]`, `hooks[]`, and diff budgets.
  Use when a repository lacks `.delivery-gate/config.json` or fails
  `gate_config_get`.
---

# Project Onboarding

Follow these steps in order to onboard a repository onto `delivery-gate` (`delivery-gate-ro` / `delivery-gate-rw`).

## 1. Discover Apps and Presets

Adding `.delivery-gate/config.json` enables Layer B guard enforcement on top of always-on Layer A host protections. Find workspace, forge, tracker, reviewer, and hook apps with two-step catalog discovery instead of crawling directories. Catalog commands search `official` and connected private `sources.json` registries together.

1. Run `delivery-gate app list` to inspect installed apps and preset providers.
2. Run `delivery-gate catalog search [query] [--kind ...] [--tag ...] --json` to select 1-3 candidates.
3. Run `delivery-gate catalog show <name> --json` to inspect `README.md` and `install_command` for selected candidates.
4. Recommend `delivery-gate catalog browse` for visual browsing of combined public and private registries.

## 2. Configure Credentials and Workspace

**Warning:** Never ask for tokens in chat and never write secrets to tracked files.

1. Follow the `prerequisites` from your chosen workspace, forge, and tracker app manifests.
2. Verify workspace readiness with `delivery-gate workspace status` when required by the selected workspace app.

## 3. Write and Verify `.delivery-gate/config.json`

1. Confirm `version: 2`, `presets[]`, workspace kind, forge configuration, reviewer policy, and `hooks[]` with the owner.
2. Run `delivery-gate init --project-root <dir> --repo <owner/repo>` or write `.delivery-gate/config.json` via `gate_config_set`.
3. Verify the resolved config with `gate_config_get` (`delivery-gate-ro`) or `delivery-gate config get --resolved`.
4. Verify diff budget defaults with `delivery-gate diff-check`.

## 4. Configure Architectural Boundary and Reviewers

Before enabling `"linter_required": true` in `gates`:

1. Add a native linter rule enforcing your architectural boundaries.
2. Add a negative canary test verifying that the boundary check catches violations.
3. Ask the owner before enabling reviewers in `gates.reviewers` or setting `gates.merge_policy`.
