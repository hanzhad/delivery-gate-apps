---
name: ui-architecture
description: >-
  Enforces a three-zone compositional UI primitive DAG and DESIGN.md token locks
  in under 50 ms across TypeScript, PHP, Go, and Rust. Use when scaffolding or
  refactoring a UI component kit, composing form or overlay primitives, or
  configuring static Zone A0, A1, and B boundaries. Don't use for end-to-end
  Stitch or /swarm UI redesigns (use ui-delivery) or < 5 ms test harnesses (use
  fast-tests). Don't use for non-UI test audits (use test-audit) or Antigravity
  IDE color themes (use theme).
---

# UI Architecture: Three-Zone DAG and Token Locks

Lock UI primitive composition and `DESIGN.md` tokens with static AST and compiler checks in `< 50 ms`. Reject raw host tags, ad-hoc widgets, inline styles, and `1px solid` layout splitters before building screens.

## Three-Zone Compositional DAG

Warning: Two-zone splits (`ui/` versus `screens/`) let authors duplicate raw `<input>` controls inside `Select`, `Autocomplete`, and `Search`. Enforce a three-zone directed acyclic graph (`Zone A0 -> Zone A1 -> Zone B`):

- **`Zone A0: ui/tokens + ui/atoms`:** Maps `DESIGN.md` tokens and wraps host controls (`BaseInput`, `BaseButton`, `PopoverSurface`, `Icon`, `Box`, `Stack`, `Text`). Only `Zone A0` instantiates raw interactive tags, widgets, or color constructors.
- **`Zone A1: ui/composites`:** Composes `Zone A0` atoms and lower-rank `Zone A1` controls in strict DAG order. Static checks reject raw controls, inline styles, and `#hex` or `px` literals.
- **`Zone B: screens`:** Composes views exclusively from `Zone A0` layout or text atoms and `Zone A1` composites. Static checks reject raw tags, widgets, inline styles, color literals, retired helpers, and test imports.

Enforce progressive control composition inside `Zone A1`:

1. **Form selection (`BaseInput -> Select -> Autocomplete -> Search`):** `Select` wraps `BaseInput`, `Autocomplete` wraps `Select`, and `Search` wraps `Autocomplete`. Forbid skipping tiers or importing higher-rank controls downward.
2. **Overlays (`BaseButton + PopoverSurface -> Modal / Drawer`):** `Modal` and `Drawer` compose `PopoverSurface` and `BaseButton` for scrim and focus. Ban panel splitters and raw floating windows outside `Zone A0`.

## `DESIGN.md` Token, Surface, Font, and Icon Locks

1. **`DESIGN.md` Tokens:** Declare palette, spacing, radii, and elevation shadows exclusively in `Zone A0` token modules. Reject raw `#hex`, `rgb()`, arbitrary brackets (`[...]`), and inline `style` attributes in `Zone A1` and `Zone B`.
2. **Tonal Surface Hierarchy:** Separate regions with tonal surface fills and soft Light-mode elevation shadows from `DESIGN.md`. Ban default `1px solid` layout splitters, box-in-box borders, and framework panel lines (`SidePanel`, `TopBottomPanel`).
3. **Bundled Fonts:** Bundle `Regular 400`, `Medium 500`, and `Monospace 400` fonts (`TTF`, `WOFF2`) unless size limits forbid embedding. Warning: Never rely on OS fallback fonts that substitute wide `Bold 700` for `Medium 500`. Verify `glyph_id != 0` across target scripts to prevent `.notdef` tofu boxes.
4. **Vector and SVG Icons:** Render every icon and brand emblem from vector paths (`SVG`, `SDF`) in `Zone A0` `Icon`. Ban Unicode dingbats (`U+2190..U+2BFF`), emoji substitutes, and `1–3` letter icon boxes in `Zone A1` and `Zone B`.

## Four-Stack Zone and Token Enforcement (`< 50 ms`)

Read [references/stack-zone-linters.md](references/stack-zone-linters.md) for copy-paste linter and compiler configs.

| Stack | Targets | `Zone A1` & `Zone B` Tag / Widget Lock | Progressive DAG Lock | `DESIGN.md` Token & Surface Lock |
| :--- | :--- | :--- | :--- | :--- |
| **TypeScript** | React, Preact, Solid, Vue, Svelte | ESLint (`JSXOpeningElement`, `vue/no-restricted-html-elements`, `SvelteElement`) bans raw tags in `Zone B` and controls in `Zone A1`. | `eslint-plugin-boundaries` ranks `tokens(0) -> atoms(1) -> select(2) -> autocomplete(3) -> search(4) -> screens(5)` and blocks tests. | ESLint rejects `style`, `#hex`, `[...]`, and dingbats; `Stylelint` bans hex and `1px solid` outside `ui/tokens`. |
| **PHP** | Blade, Twig, Livewire | `stillat/blade-parser` AST check and Twig `NodeVisitorInterface` reject raw tags, `{!! !!}`, and `\|raw` outside `atoms`. | `deptrac` and `PHPStan` lock `Atoms -> Select -> Autocomplete -> Search -> Screens` and block `Tests\*` imports. | Template AST visitor and `Stylelint` reject `style`, `<style>`, `#hex`, `border-[...]`, `1px solid`, and `U+2190..U+2BFF`. |
| **Go** | `a-h/templ`, `html/template` | `templ/parser/v2` walker, `x/net/html` scanner, and `go/analysis` ban raw tags, `templ.Raw`, and `template.HTML`. | `.golangci.yml` `depguard` locks `tokens -> atoms -> selectctl -> autocomplete -> search -> screens` and blocks `testutil`. | `templ/parser/v2` attribute visitor and `go/analysis` reject `style`, `#hex`, `[...]`, `1px solid`, and `U+2190..U+2BFF`. |
| **Rust** | `egui`, `ratatui`, `askama`, `maud` | `clippy.toml` bans raw widgets; `Zone A0` sets `#![allow(...)]` while `Zone A1` and `Zone B` set `#![forbid(...)]` (`rustc E0453`). | Module visibility and typed wrappers lock `BaseInput -> Select -> Autocomplete -> Search` without widget bypasses. | `clippy.toml` bans `Color32::from_*`, `Stroke::new`, `Color`, and `Block::bordered` outside `ui/tokens.rs`; `scraper` checks SSR. |

## Implementation and `< 50 ms` Verification

Warning: Do not implement `Zone B` screens until `Zone A0`, `Zone A1`, and static checks pass.

1. Encode `DESIGN.md` tokens, bundled `400`, `500`, and `Monospace 400` fonts, and vector `Icon` paths in `Zone A0`.
2. Build `Zone A0` atoms (`BaseInput`, `BaseButton`, `PopoverSurface`, `Box`, `Stack`, `Text`) without `1px solid` splitters.
3. Compose `Zone A1` primitives along `BaseInput -> Select -> Autocomplete -> Search` and `BaseButton + PopoverSurface -> Modal / Drawer`.
4. Apply the stack configuration from [references/stack-zone-linters.md](references/stack-zone-linters.md).
5. Test positive and negative fixtures in `< 50 ms`:
   - **Positive fixture:** Confirm a `Zone B` screen composing `Search` and `Modal` with `DESIGN.md` tokens exits `0`.
   - **Negative boundary fixtures:** Confirm raw `<input>` in `Zone A1`, raw `<div>` in `Zone B`, and reverse DAG imports fail.
   - **Negative token fixtures:** Confirm inline `style`, `#ff0000`, `1px solid`, dingbat `→` (`U+2192`), and test-path imports fail.

## Failure Prevention

| Symptom | Check |
| :--- | :--- |
| `Autocomplete` or `Search` renders a raw `<input>` or `egui::TextEdit` | Verify `Zone A1` blocks raw controls and DAG ranks forbid skipping `Select` or `BaseInput`. |
| Child Rust module silences `clippy` via `#[allow]` | Set `#![forbid(clippy::disallowed_types, clippy::disallowed_methods)]` in `ui/composites/mod.rs` and `screens/mod.rs` (`rustc E0453`). |
| Go or PHP screen injects raw HTML strings | Ban `templ.Raw`, `template.HTML`, Blade `{!! !!}`, and Twig `\|raw` outside `Zone A0`. |
| Light-mode cards vanish without `1px` borders | Apply surface-container fills and soft Light-mode elevation shadows from `DESIGN.md` in `Zone A0`. |
| Linux CI renders wide `Bold 700` text or `.notdef` boxes (`□`) | Embed `Regular 400`, `Medium 500`, and `Monospace 400` fonts and assert `glyph_id != 0`. |
| Static check exceeds `50 ms` or boots a browser | Keep `ui-architecture` checks static over ASTs and types; move render snapshots to `fast-tests`. |
