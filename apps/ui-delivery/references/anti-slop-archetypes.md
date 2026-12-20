# Anti-Slop Rules, Product Archetypes & Wave 3 Parity Checklist

Apply these stack-agnostic invariants during Wave 2 screen implementation and Wave 3 parity verification across `TypeScript`, `PHP`, `Go`, and `Rust`.
Treat every "Forbidden Slop" entry as a Wave 3 failure unless the approved Stitch `DESIGN.md` specifies an explicit exception.

## 1. Stack-Agnostic Spatial, Typography, Elevation & CTA Rules

### Spatial Layering & Chrome Budget

- Keep permanent navigation, toolbar, and filter chrome `<= 20%` of viewport area (`<= 25%` on `390x844` mobile viewports).
- Replace `260 px` permanent sidebars with collapsed icon rails (`<= 80 px`), overlay `≡` drawers, and full-bleed hero scrims.
- Strip default framework splitters (`1 px` panel dividers, nested box-in-box borders, and unrequested accent outlines).
- Keep horizontal filter and chip bars on one row (`0` wrapped multi-row chip walls, `0` desktop `◀ ▶` scroll arrows).

### Typography & Vector Iconography

- Bundle deterministic `Regular 400`, `Medium 500`, and `Monospace 400` TTF/WOFF2 fonts whenever binary-size rules permit embedding.
- Assert `0` `.notdef` glyphs (`glyph_id != 0`) across Latin and Cyrillic copy to block `DejaVu Sans Bold 700` fallback.
- Reserve `600/700` weights for headings and key numerals; keep body text at `400` and control labels at `500`.
- Render `100%` vector, SVG, or SDF icons and emblems (`0` Unicode dingbats `U+2190..U+2BFF`, `0` `1-3` letter colored boxes).

### Tonal Elevation & Semantic Color

- Separate hierarchy through `DESIGN.md` tonal surface steps (`canvas -> surface-low -> surface-high -> floating`) instead of `1 px` wireframe lines.
- Add a soft elevation shadow to Light-mode cards on tinted canvases so card edges remain legible without borders.
- Enforce WCAG contrast: `>= 4.5:1` for normal text, `>= 3.0:1` for active strokes, or `>= 1.25:1` for filled inputs.
- Restrict semantic `error` red tokens to failed or destructive states; never style active or connected states in red.

### CTA Hierarchy, Disclosures & Copy Hygiene

- Render at most `1` `Primary` CTA per viewport (or `1` inside an active modal/drawer that scrims the underlying view).
- Keep `Secondary`, `Tonal`, `Ghost`, and `Icon` variants visually distinct; never inflate secondary settings actions into accent pills.
- Label action controls with imperative verbs (`Connect`, `Sign out`, `Reveal secret`, `Export`), never passive state nouns.
- Render progressive disclosures as tonal `DisclosureCard` containers (`Icon · Label · Value >`), never naked underlined links in utility UIs.
- Include `title`, context `subtitle`, and an accessible close (`×`) button in every `Modal` and slide-over `Drawer` header.
- Forbid tautological badges (`Connected [Connected]`, or repeating header tags inside a bottom `Details` card).
- Forbid placeholder slop (`DEMO`, `/tmp/*nonexistent*`, `"Encrypted on disk"`, or developer usernames) in UI code and test fixtures.

## 2. Four Product Archetypes

Warning: Match the product medium defined in `DESIGN.md` and `01-heritage-triage.md`; never flatten media, mobile, or utility apps into an admin grid.

### A. 10-Foot TV / Media (`1920x1080` D-Pad & Remote)

| Dimension | Mandatory Standard | Forbidden Slop (Wave 3 Fail) |
| :--- | :--- | :--- |
| **Canvas & Hero** | Full-bleed ambient backdrop dissolving via gradient scrim into canvas; direct hero actions (`Watch`, `From start`, `Guide`). | Dead `#111111` background; `1 px` boxed hero banner; permanent left sidebar on Home. |
| **Grid & Density** | Collapsed or overlay rail (`0 px` permanent width loss); `>= 5` borderless rounded posters per `1080p` row; focus-only tile captions. | Grey coffin cards framing posters; `< 4` oversized tiles per row; multi-line text permanently rendered beneath unfocused posters. |
| **Focus & Idle** | High-contrast D-Pad focus ring (`>= 3:1`, `0` focus traps); `30 s` idle chrome fade; real vector QR pairing card and vector provider emblems. | Hover-only affordances; `"Idle"` status pills; gradient `DEMO` boxes or `1-3` letter square badges instead of vector emblems/QR modules. |

### B. Mobile Companion (`390x844` Touch First)

| Dimension | Mandatory Standard | Forbidden Slop (Wave 3 Fail) |
| :--- | :--- | :--- |
| **Thumb Zone & Chrome** | Primary controls anchored in lower thumb zone or bottom bar; top header + filter chrome `<= 25%` of `844 px`; `>= 44x44 px` tap targets. | `< 32 px` top-corner toolbar icons; `4-6` wrapped filter chip rows consuming `> 40%` of viewport height. |
| **Lists & Sheets** | Single-row horizontal chip strip (`scrollbar-width: none`); grouped drill-down rows (`Icon · Label · Value >`); bottom sheet for rich `Now Playing` / timeshift controls. | Desktop horizontal scrollbars or `◀ ▶` buttons on chip bars; multi-pane split layouts; full-screen forms for two-field adjustments. |

### C. Desktop Utility / Native GUI (`1280x800` & `720x540` Focused Tool)

| Dimension | Mandatory Standard | Forbidden Slop (Wave 3 Fail) |
| :--- | :--- | :--- |
| **Spatial Layout** | Calm single-column primary list (`max-width: 720 px`) with floating slide-over inspector drawer and full-window backdrop scrim. | Rigid 2-pane `1 px` splitters; 10-field floating dialog windows; permanent side inspector crushing `720x540` layouts. |
| **Controls & Feedback** | `1` `Primary` CTA; inline icon actions (`Reveal`, `Copy`) inside value boxes; tonal `DisclosureCard` triggers; transient bottom `Snackbar`. | Naked blue hyperlinks; loud accent pills on quiet `Ghost`/`Secondary` actions; permanent top `Success:` banners; duplicate bottom `Details` cards. |

### D. Web SaaS / SSR Admin (`TypeScript`, `PHP` Blade/Twig/Livewire, `Go` `templ`/`html/template`, `Rust` `askama`/`maud`)

| Dimension | Mandatory Standard | Forbidden Slop (Wave 3 Fail) |
| :--- | :--- | :--- |
| **Landmarks & Chrome** | Collapsible rail or single compact top bar (`<= 20%` chrome); semantic `<header>`, `<nav>`, `<main>` landmarks; `1` `Primary` toolbar CTA. | Stacked double navbars + permanent `280 px` sidebar + boxed sub-header; `3+` competing `Primary` buttons in one toolbar. |
| **Tables & SSR Forms** | Right-aligned tabular numerals (`tabular-nums`); explicit `<label>` + method/CSRF attributes on SSR forms; quiet `Ghost`/`Icon` row actions; target-scoped HTMX/Livewire swaps preserving scroll/focus. | Unlabeled filter `<input>` elements; loud `Primary` or `Danger` pills repeated on every table row; vanity KPI cards duplicating table row counts; full-page scroll jumps on filter updates. |

## 3. Wave 3 Table-Driven Parity Checklist (`< 1 s`)

Execute one table-driven test across `screen x state x theme` (`populated`, `loading`, `settling`, `empty`, `filtered`, `error`, `light`, `dark`).
Use the `fast-tests` in-process harness for `TypeScript` (`Vitest` + `vitest-axe`), `PHP` (`Dom\HTMLDocument`), `Go` (`x/net/html`), or `Rust` (`egui_kittest`, `ratatui`, `scraper`):

| Check ID | Table-Driven Assertion (`screen x state x theme`) | Fail Condition |
| :--- | :--- | :--- |
| **1. Zone & Kill-List Lock** | Run `ui-architecture` AST, compiler, and token rules across `Zone A0`, `Zone A1`, and `Zone B`. | `> 0` raw host tags/widgets, inline styles, raw `#hex` values, or imports outside `Keep List`. |
| **2. Primary CTA Singleton** | Count visible `Primary` controls in the active root view (or active modal/drawer). | `count > 1`, or CTA label/variant diverges from approved Stitch HTML. |
| **3. Semantics & Modals** | Resolve accessible names and roles for every interactive node and open `Modal`/`Drawer`. | Any unnamed control, missing form label, or modal lacking `title`, `subtitle`, or `×` close button. |
| **4. Chrome & Density** | Measure persistent nav/filter footprint and primary row/grid item count against archetype budget. | Chrome `> 20%` (`> 25%` mobile), wrapped chip rows, or item density below `Keep List` baseline. |
| **5. Contrast & Elevation** | Audit token contrast ratios (`4.5:1` text, `3.0:1` large/stroke, `1.25:1` fill) and Light card shadows. | Sub-threshold contrast pair, missing Light-mode card elevation shadow, or `error` red on positive state. |
| **6. Clipping & Glyphs** | Check `visual_rect <= clip_rect`, sibling bounds, `scrollWidth <= clientWidth` (web snapshot), and bundled font `glyph_id`. | Clipped text/widget, overlapping siblings, horizontal viewport overflow, or `glyph_id == 0` (`.notdef` tofu). |
| **7. Tautology & Fixtures** | Scan serialized semantic tree and visible text nodes per row, header, and inspector panel. | Repeated status/tag value in same unit, dingbats (`U+2190..U+2BFF`), letter-box icons, `DEMO`, `/tmp/*nonexistent*`, or owner username. |
| **8. State & Scroll Reset** | Assert deep-scroll -> filter/tab mutation and `loading` -> `settling` -> `empty` transitions. | `scrollOffset != 0` after filter change, focus index outside `[0, count - 1]`, or `EmptyState` shown while `loading || settling`. |
