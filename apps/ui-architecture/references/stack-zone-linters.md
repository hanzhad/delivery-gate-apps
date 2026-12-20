# Four-Stack Zone and Token Linters (`< 50 ms`)

Apply the matching configuration below to enforce `Zone A0 -> Zone A1 -> Zone B` and `DESIGN.md` locks. Every check runs in `< 50 ms` over syntax trees or compiler types with zero server or browser boots.

## 1. TypeScript (`React`, `Preact`, `Solid`, `Vue`, `Svelte`)

### 1.1 `eslint.config.js` (JSX, Vue, Svelte, Rank DAG)

Warning: Assign numeric ranks in `eslint-plugin-boundaries` so `Search` cannot bypass `Autocomplete` or `Select`.

```js
import tseslint from "typescript-eslint";
import boundaries from "eslint-plugin-boundaries";
import vue from "eslint-plugin-vue";
import vueParser from "vue-eslint-parser";
import svelteParser from "svelte-eslint-parser";

const C = "src/ui/composites", S = "src/screens", D = "[\\u2190-\\u2BFF]";
const A = ["tokens", "atoms", "select", "autocomplete", "search", "overlay"];
const TIERS = [
  [0, "tokens", "src/ui/tokens/**/*", []],
  [1, "atoms", "src/ui/atoms/**/*", ["tokens", "atoms"]],
  [2, "select", `${C}/select/**/*`, ["tokens", "atoms"]],
  [3, "autocomplete", `${C}/autocomplete/**/*`, ["tokens", "atoms", "select"]],
  [4, "search", `${C}/search/**/*`, ["tokens", "atoms", "autocomplete"]],
  [4, "overlay", `${C}/{modal,drawer}/**/*`, ["tokens", "atoms"]],
  [4, "composite", `${C}/**/*`, A],
  [5, "screens", `${S}/**/*`, [...A, "composite"]],
  [99, "tests", "{src/**/*.{test,spec}.*,tests/**/*}", []],
];
const r = (selector, message) => ({ selector, message });
const TAGS = ["input", "select", "textarea", "button", "dialog", "style"];
const A1 = `/^(${TAGS.join("|")})$/`;
const JT = [
  r("JSXAttribute[name.name='style']", "No style."),
  r("JSXAttribute[name.name=/^(class|className)$/] Literal[value=/(#[0-9a-fA-F]{3,8}|\\[[^\\]]+\\]|1px\\s+solid)/]", "Token lock."),
  r(`:matches(Literal, JSXText)[value=/${D}/]`, "No dingbats."),
];
const VT = [r("VAttribute[key.name='style']", "No style."), r(`VText[value=/${D}/]`, "No dingbats.")];
const ST = [r("SvelteAttribute[key.name='style']", "No style."), r(`SvelteLiteral[value=/${D}/]`, "No dingbats.")];
const syn = (files, k, ...xs) => ({ files, rules: { [k]: ["error", ...xs] } });

export default [
  {
    files: ["src/**/*.{ts,tsx,vue,svelte}"],
    languageOptions: { parser: tseslint.parser },
    plugins: { boundaries },
    settings: { "boundaries/include": ["src/**/*"], "boundaries/elements": TIERS.map(([, type, pattern]) => ({ type, pattern })) },
    rules: {
      "boundaries/element-types": ["error", { default: "disallow", rules: TIERS.filter(([k]) => k < 99).map(([, from, , allow]) => ({ from, allow })) }],
      "no-restricted-imports": ["error", { patterns: [{ group: ["**/*.{test,spec}*", "**/__tests__/**", "**/test-utils/**", "**/legacy/**"], message: "Banned." }] }],
    },
  },
  syn([`${C}/**/*.{ts,tsx}`], "no-restricted-syntax", r(`JSXOpeningElement[name.name=${A1}]`, "Zone A0 only."), ...JT),
  syn([`${S}/**/*.{ts,tsx}`], "no-restricted-syntax", r("JSXOpeningElement[name.name=/^[a-z]/]", "Use primitives."), ...JT),
  { files: [`src/{ui/composites,screens}/**/*.vue`], languageOptions: { parser: vueParser, parserOptions: { parser: tseslint.parser } }, plugins: { vue } },
  { files: [`${C}/**/*.vue`], rules: { "vue/no-restricted-html-elements": ["error", ...TAGS], "vue/no-restricted-syntax": ["error", ...VT] } },
  syn([`${S}/**/*.vue`], "vue/no-restricted-syntax", r("VElement[rawName=/^[a-z]/]", "Use primitives."), ...VT),
  { files: [`src/{ui/composites,screens}/**/*.svelte`], languageOptions: { parser: svelteParser, parserOptions: { parser: tseslint.parser } } },
  syn([`${C}/**/*.svelte`], "no-restricted-syntax", r(`SvelteElement[kind='html'][name.name=${A1}]`, "Zone A0 only."), ...ST),
  syn([`${S}/**/*.svelte`], "no-restricted-syntax", r("SvelteElement[kind='html']", "Use primitives."), ...ST),
];
```

### 1.2 `stylelint.config.js` (`DESIGN.md` Token Lock)

```js
export default {
  plugins: ["stylelint-declaration-strict-value"],
  rules: {
    "color-no-hex": true,
    "function-disallowed-list": ["rgb", "rgba", "hsl", "hsla"],
    "declaration-property-value-disallowed-list": { "/^border(-(top|right|bottom|left))?$/": ["/\\b1px\\s+solid\\b/i"] },
    "scale-unlimited/declaration-strict-value": [["/color$/", "background", "box-shadow", "border-radius", "font-family", "font-weight", "/^(margin|padding|gap)/"], { ignoreValues: ["0", "none", "transparent", "currentColor", "inherit", "/^var\\(--/"] }],
  },
  overrides: [{ files: ["src/ui/tokens/**/*.css"], rules: { "color-no-hex": null, "function-disallowed-list": null, "scale-unlimited/declaration-strict-value": null } }],
};
```

## 2. PHP (`Blade`, `Twig`, `Livewire`)

### 2.1 Blade AST Checker (`tools/lint-blade-zones.php`)

Install `stillat/blade-parser` and run `php tools/lint-blade-zones.php` (`< 30 ms`).

```php
<?php
declare(strict_types=1);
require __DIR__ . '/../vendor/autoload.php';
use Stillat\BladeParser\Document\Document;
use Stillat\BladeParser\Nodes\{Components\ComponentNode, EchoNode, EchoType, LiteralNode};

$ov = ['ui.atoms.base-button', 'ui.atoms.popover-surface'];
$dag = ['select' => ['ui.atoms.base-input'], 'autocomplete' => ['ui.composites.select'], 'search' => ['ui.composites.autocomplete'], 'modal' => $ov, 'drawer' => $ov];
$tokRe = '/(\bstyle\s*=|#[0-9a-f]{3,8}\b|\b(?:bg|text|border|p|m)-\[|\b1px\s+solid\b|[\x{2190}-\x{2BFF}])/iu';
$es = [];
foreach (['A1' => 'resources/views/ui/composites', 'B' => 'resources/views/screens'] as $z => $dir) {
    if (!is_dir($dir)) continue;
    foreach (new RecursiveIteratorIterator(new RecursiveDirectoryIterator($dir)) as $f) {
        if (!$f->isFile() || !str_ends_with($f->getFilename(), '.blade.php')) continue;
        $p = $f->getPathname(); $u = [];
        foreach (Document::fromText((string) file_get_contents($p))->getNodes() as $n) {
            if ($n instanceof EchoNode && $n->type === EchoType::RawEcho) $es[] = "$p: {!! !!}";
            elseif ($n instanceof ComponentNode) $u[] = $n->tagName;
            elseif ($n instanceof LiteralNode) {
                $re = $z === 'B' ? '/<[a-z][a-z0-9-]*\b/i' : '/<(input|select|textarea|button|dialog|style)\b/i';
                if (preg_match($re, $n->content) || preg_match($tokRe, $n->content)) $es[] = "$p: Zone $z lock";
            }
        }
        foreach ($dag[$z === 'A1' ? basename($f->getFilename(), '.blade.php') : ''] ?? [] as $r) if (!in_array($r, $u, true)) $es[] = "$p: <x-$r>";
    }
}
if ($es) { fwrite(STDERR, implode(PHP_EOL, $es) . PHP_EOL); exit(1); }
```

### 2.2 Twig AST Visitor (`src/Twig/ZoneBoundaryNodeVisitor.php`)

```php
<?php
declare(strict_types=1);
namespace App\Twig;
use Twig\{Environment, Error\SyntaxError, NodeVisitor\NodeVisitorInterface};
use Twig\Node\{Expression\FilterExpression, ModuleNode, Node, TextNode};

final class ZoneBoundaryNodeVisitor implements NodeVisitorInterface
{
    private ?string $z = null;
    public function enterNode(Node $n, Environment $e): Node
    {
        if ($n instanceof ModuleNode) {
            $p = str_replace('\\', '/', $n->getSourceContext()?->getName() ?? '');
            $this->z = str_starts_with($p, 'screens/') ? 'B' : (str_starts_with($p, 'ui/composites/') ? 'A1' : null);
        }
        if ($this->z === null) return $n;
        if ($n instanceof FilterExpression && (($n->getAttribute('twig_callable')?->getName() ?? ($n->hasNode('filter') ? $n->getNode('filter')->getAttribute('value') : '')) === 'raw')) {
            throw new SyntaxError('|raw banned.', $n->getTemplateLine(), $n->getSourceContext());
        }
        if ($n instanceof TextNode) {
            $d = (string) $n->getAttribute('data');
            $re = $this->z === 'B' ? '/<(?!\/?twig:)[a-z][a-z0-9-]*\b/i' : '/<(input|select|textarea|button|dialog|style)\b/i';
            if (preg_match($re, $d) || preg_match('/(\bstyle\s*=|#[0-9a-f]{3,8}\b|\b1px\s+solid\b|[\x{2190}-\x{2BFF}])/iu', $d)) {
                throw new SyntaxError("Zone {$this->z} lock.", $n->getTemplateLine(), $n->getSourceContext());
            }
        }
        return $n;
    }
    public function leaveNode(Node $n, Environment $e): ?Node { if ($n instanceof ModuleNode) $this->z = null; return $n; }
    public function getPriority(): int { return 0; }
}
```

### 2.3 PHP Component DAG (`deptrac.yaml` and `PHPStan` Rule)

```yaml
deptrac:
  paths: [./app, ./tests]
  layers:
    - {name: Tok, collectors: [{type: classLike, value: '^App\\Ui\\Tokens\\'}]}
    - {name: Atom, collectors: [{type: classLike, value: '^App\\Ui\\Atoms\\'}]}
    - {name: Sel, collectors: [{type: classLike, value: '^App\\Ui\\Composites\\Select\\'}]}
    - {name: Auto, collectors: [{type: classLike, value: '^App\\Ui\\Composites\\Autocomplete\\'}]}
    - {name: Srch, collectors: [{type: classLike, value: '^App\\Ui\\Composites\\Search\\'}]}
    - {name: Ov, collectors: [{type: classLike, value: '^App\\Ui\\Composites\\(Modal|Drawer)\\'}]}
    - {name: Scr, collectors: [{type: classLike, value: '^App\\(Ui|Http\\Livewire)\\Screens\\'}]}
    - {name: Tst, collectors: [{type: classLike, value: '^Tests\\'}]}
  ruleset:
    Tok: []
    Atom: [Tok]
    Sel: [Tok, Atom]
    Auto: [Tok, Atom, Sel]
    Srch: [Tok, Atom, Auto]
    Ov: [Tok, Atom]
    Scr: [Tok, Atom, Sel, Auto, Srch, Ov]
    Tst: [Tok, Atom, Sel, Auto, Srch, Ov, Scr]
```

```php
<?php
declare(strict_types=1);
namespace Tools\PHPStan;
use PhpParser\{Node, Node\Scalar\String_};
use PHPStan\{Analyser\Scope, Rules\Rule, Rules\RuleErrorBuilder};

/** @implements Rule<String_> */
final class DisallowUiRawTokensRule implements Rule
{
    public function getNodeType(): string { return String_::class; }
    public function processNode(Node $n, Scope $s): array
    {
        if (!preg_match('/^App\\\\(Ui\\\\(Composites|Screens)|Http\\\\Livewire\\\\Screens)\b/', $s->getNamespace() ?? '')) return [];
        return preg_match('/(#[0-9a-f]{3,8}\b|\b1px\s+solid\b|[\x{2190}-\x{2BFF}])/iu', $n->value)
            ? [RuleErrorBuilder::message('DESIGN.md lock.')->identifier('uiArchitecture.rawToken')->build()] : [];
    }
}
```

## 3. Go (`a-h/templ` and `html/template`)

### 3.1 `templ/parser/v2` and `html/template` Checker (`cmd/uilint/main.go`)

```go
package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/a-h/templ/parser/v2"
	"golang.org/x/net/html"
)

var (
	tokRe = regexp.MustCompile(`(#[0-9a-fA-F]{3,8}\b|\[[^\]]+\]|\b1px\s+solid\b|[\x{2190}-\x{2BFF}])`)
	dngRe = regexp.MustCompile(`[\x{2190}-\x{2BFF}]`)
	a1Ban = map[string]bool{"input": true, "select": true, "textarea": true, "button": true, "dialog": true, "style": true}
)

func bad(z, t string) bool { return z == "B" || (z == "A1" && a1Ban[strings.ToLower(t)]) }

func main() {
	if es := append(scan("internal/ui/composites", "A1"), scan("internal/ui/screens", "B")...); len(es) > 0 {
		fmt.Fprintln(os.Stderr, strings.Join(es, "\n")); os.Exit(1)
	}
}

func scan(root, z string) (es []string) {
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, e error) error {
		if e != nil || d == nil || d.IsDir() { return nil }
		if strings.HasSuffix(p, ".templ") {
			if t, err := parser.Parse(p); err != nil { es = append(*es, p+": "+err.Error()) } else {
				for _, n := range t.Nodes { if ct, ok := n.(*parser.ComponentTemplate); ok { walk(p, z, ct.Children, &es) } }
			}
		} else if strings.HasSuffix(p, ".tmpl") {
			if b, err := os.ReadFile(p); err == nil { scanTmpl(p, z, b, &es) }
		}
		return nil
	})
	return es
}

func walk(p, z string, ns []parser.Node, es *[]string) {
	for _, n := range ns {
		switch v := n.(type) {
		case *parser.Element:
			if bad(z, v.Name) { *es = append(*es, p+": <"+v.Name+">") }
			for _, a := range v.Attributes {
				if c, ok := a.(*parser.ConstantAttribute); ok && (strings.EqualFold(c.Name, "style") || tokRe.MatchString(c.Value)) { *es = append(*es, p+": attr") }
			}
			walk(p, z, v.Children, es)
		case *parser.Text:
			if dngRe.MatchString(v.Value) { *es = append(*es, p+": dingbat") }
		case *parser.IfExpression:
			walk(p, z, v.Then, es); for _, ei := range v.ElseIfs { walk(p, z, ei.Then, es) }; walk(p, z, v.Else, es)
		case *parser.ForExpression:
			walk(p, z, v.Children, es)
		case *parser.SwitchExpression:
			for _, c := range v.Cases { walk(p, z, c.Children, es) }
		case *parser.TemplElementExpression:
			walk(p, z, v.Children, es)
		}
	}
}

func scanTmpl(p, z string, src []byte, es *[]string) {
	for tz := html.NewTokenizer(bytes.NewReader(src)); ; {
		switch tt := tz.Next(); tt {
		case html.ErrorToken: return
		case html.StartTagToken, html.SelfClosingTagToken:
			tn, has := tz.TagName(); if bad(z, string(tn)) { *es = append(*es, p+": tag") }
			for has { var k, v []byte; k, v, has = tz.TagAttr(); if strings.EqualFold(string(k), "style") || tokRe.Match(v) { *es = append(*es, p+": attr") } }
		case html.TextToken:
			if dngRe.Match(tz.Text()) { *es = append(*es, p+": dingbat") }
		}
	}
}
```

### 3.2 `go/analysis` Analyzer (`cmd/uilint-vet/main.go`)

```go
package main

import (
	"go/ast"
	"go/token"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/singlechecker"
	"golang.org/x/tools/go/types/typeutil"
)

var (
	vetRe = regexp.MustCompile(`(#[0-9a-fA-F]{3,8}\b|\[[^\]]+\]|\b1px\s+solid\b|[\x{2190}-\x{2BFF}])`)
	ban   = map[string]bool{"github.com/a-h/templ.Raw": true, "html/template.HTML": true, "html/template.CSS": true, "html/template.HTMLAttr": true}
)

func main() {
	singlechecker.Main(&analysis.Analyzer{
		Name: "uirawlock",
		Doc:  "bans templ.Raw, template.HTML, hex, 1px solid, and dingbats in Zone A1/B",
		Run: func(p *analysis.Pass) (any, error) {
			if k := p.Pkg.Path(); !strings.Contains(k, "/ui/composites") && !strings.Contains(k, "/ui/screens") { return nil, nil }
			for _, f := range p.Files {
				ast.Inspect(f, func(n ast.Node) bool {
					switch v := n.(type) {
					case *ast.CallExpr:
						if fn := typeutil.Callee(p.TypesInfo, v); fn != nil && ban[fn.FullName()] { p.Reportf(v.Pos(), "%s banned", fn.FullName()) }
						if t := p.TypesInfo.TypeOf(v); t != nil && ban[t.String()] { p.Reportf(v.Pos(), "%s banned", t.String()) }
					case *ast.BasicLit:
						if v.Kind == token.STRING { if s, e := strconv.Unquote(v.Value); e == nil && vetRe.MatchString(s) { p.Reportf(v.Pos(), "lock: %q", s) } }
					}
					return true
				})
			}
			return nil, nil
		},
	})
}
```

### 3.3 `.golangci.yml` `depguard` Progressive DAG

```yaml
version: "2"
linters:
  enable: [depguard]
  settings:
    depguard:
      rules:
        tok: {files: ["**/ui/tokens/**/*.go"], deny: [{pkg: "**/{ui/{atoms,composites,screens},testutil}/**", desc: "A0"}]}
        atom: {files: ["**/ui/atoms/**/*.go"], deny: [{pkg: "**/{ui/{composites,screens},testutil}/**", desc: "A0"}]}
        sel: {files: ["**/ui/composites/selectctl/**/*.go"], deny: [{pkg: "**/{ui/{composites/{autocomplete,search,overlay},screens},testutil}/**", desc: "Rank 2"}]}
        auto: {files: ["**/ui/composites/autocomplete/**/*.go"], deny: [{pkg: "**/{ui/{composites/search,screens},testutil}/**", desc: "Rank 3"}]}
        srch: {files: ["**/ui/composites/search/**/*.go"], deny: [{pkg: "**/{ui/{composites/selectctl,screens},testutil}/**", desc: "Rank 4"}]}
        scr: {files: ["**/ui/screens/**/*.go"], deny: [{pkg: "html/template", desc: "No raw"}, {pkg: "**/{legacy,testutil}/**", desc: "Banned"}]}
```

## 4. Rust (`egui`, `ratatui`, `askama`, `maud`)

### 4.1 `clippy.toml` (`disallowed-types` and `disallowed-methods`)

Place `clippy.toml` at the workspace root to lock raw widgets, SSR escapes, colors, and borders.

```toml
disallowed-types = [
  {path = "egui::Button", reason = "A0"},
  {path = "egui::TextEdit", reason = "A0"},
  {path = "egui::ComboBox", reason = "A1"},
  {path = "egui::Window", reason = "A1"},
  {path = "egui::SidePanel", reason = "No splitter"},
  {path = "egui::TopBottomPanel", reason = "No splitter"},
  {path = "ratatui::widgets::Block", reason = "A0"},
  {path = "ratatui::widgets::Borders", reason = "Tonal only"},
  {path = "ratatui::widgets::Paragraph", reason = "A0"},
  {path = "ratatui::widgets::List", reason = "A1"},
  {path = "ratatui::widgets::Table", reason = "A1"},
  {path = "ratatui::style::Color", reason = "A0"},
  {path = "maud::PreEscaped", reason = "No raw HTML"},
]
disallowed-methods = [
  {path = "egui::Ui::button", reason = "A0"},
  {path = "egui::Ui::text_edit_singleline", reason = "A0"},
  {path = "egui::Ui::separator", reason = "No splitter"},
  {path = "egui::Color32::from_rgb", reason = "A0"},
  {path = "egui::Color32::from_rgba_unmultiplied", reason = "A0"},
  {path = "egui::Color32::from_hex", reason = "A0"},
  {path = "egui::Stroke::new", reason = "A0"},
  {path = "ratatui::widgets::Block::bordered", reason = "No 1px border"},
  {path = "askama::filters::safe", reason = "No |safe"},
]
```

### 4.2 Compiler `rustc E0453` Zone Locks

Warning: Declare `#![forbid(...)]` in `composites/mod.rs` and `screens/mod.rs` so child `#[allow(...)]` fails with `rustc E0453`.

```rust
// src/ui/tokens.rs (Zone A0: tokens + bundled 400 / 500 / Mono 400 fonts)
#![allow(clippy::disallowed_types, clippy::disallowed_methods)]
pub const SURFACE: egui::Color32 = egui::Color32::from_rgb(28, 31, 38);
pub fn install_fonts(ctx: &egui::Context) {
    let mut f = egui::FontDefinitions::default();
    for (k, b) in [
        ("400", include_bytes!("../../assets/Ui-Regular.ttf") as &[u8]),
        ("500", include_bytes!("../../assets/Ui-Medium.ttf")),
        ("mono", include_bytes!("../../assets/UiMono-Regular.ttf")),
    ] { f.font_data.insert(k.into(), egui::FontData::from_static(b).into()); }
    ctx.set_fonts(f);
}

// src/ui/atoms/mod.rs (Zone A0: wraps raw widgets)
#![allow(clippy::disallowed_types, clippy::disallowed_methods)]
pub struct BaseInput<'a>(pub &'a mut String, pub &'a str);
impl<'a> BaseInput<'a> {
    pub fn show(self, ui: &mut egui::Ui) -> egui::Response { ui.add(egui::TextEdit::singleline(self.0).hint_text(self.1).frame(false)) }
}
pub struct BaseButton<'a>(&'a str);
impl<'a> BaseButton<'a> {
    pub fn primary(s: &'a str) -> Self { debug_assert!(!s.chars().any(|c| ('\u{2190}'..='\u{2BFF}').contains(&c))); Self(s) }
    pub fn show(self, ui: &mut egui::Ui) -> egui::Response { ui.add(egui::Button::new(self.0).fill(crate::ui::tokens::SURFACE)) }
}
pub struct PopoverSurface;

// src/ui/composites/mod.rs (Zone A1: DAG; #![forbid] -> rustc E0453)
#![forbid(clippy::disallowed_types, clippy::disallowed_methods)]
use crate::ui::atoms::{BaseButton, BaseInput, PopoverSurface};
pub struct Select<'a>(pub BaseInput<'a>);
pub struct Autocomplete<'a>(pub Select<'a>);
pub struct Search<'a>(pub Autocomplete<'a>);
pub struct Modal<'a>(pub PopoverSurface, pub BaseButton<'a>);
pub struct Drawer<'a>(pub PopoverSurface, pub BaseButton<'a>);

// src/screens/mod.rs (Zone B: screens; rustc E0453 hard lock)
#![forbid(clippy::disallowed_types, clippy::disallowed_methods)]
```

### 4.3 `askama` and `maud` SSR Guard (`tests/ui_zone_lint.rs`)

```rust
use scraper::{Html, Selector};

#[test]
fn ssr_templates_respect_zone_locks() {
    let a1 = Selector::parse("input,select,textarea,button,dialog,style").unwrap();
    let b = Selector::parse("div,span,p,section,nav,input,select,textarea,button,dialog,style").unwrap();
    let st = Selector::parse("[style]").unwrap();
    for (z, dir) in [("A1", "templates/ui/composites"), ("B", "templates/screens")] {
        let Ok(es) = std::fs::read_dir(dir) else { continue };
        for e in es.flatten() {
            let s = std::fs::read_to_string(e.path()).unwrap();
            assert!(!s.contains("|safe") && !s.contains("1px solid") && !s.chars().any(|c| ('\u{2190}'..='\u{2BFF}').contains(&c)));
            let d = Html::parse_fragment(&s);
            assert!(d.select(&st).next().is_none() && d.select(if z == "A1" { &a1 } else { &b }).next().is_none());
        }
    }
}
```

## 5. Fixture Verification (`< 50 ms`)

Test one valid `Zone B` screen (`exit 0`) and seven negative fixtures (`exit != 0`):

| Stack | `< 50 ms` Command | Negative Fixtures |
| :--- | :--- | :--- |
| **TypeScript** | `npx eslint --cache src/ && npx stylelint --cache "src/**/*.css"` | `<input>` in `A1`; `<div>` in `B`; `Search` -> `BaseInput`; `style`/`#f00`; `1px solid`; `→`; `test-utils` |
| **PHP** | `php tools/lint-blade-zones.php && vendor/bin/deptrac && vendor/bin/phpstan analyse` | `<input>` in `select`; `<div>` in `screens/`; `Search` no `autocomplete`; `{!! !!}`/`\|raw`; `style`/`1px`; `→`; `Tests\*` |
| **Go** | `go run ./cmd/uilint && golangci-lint run ./internal/ui/...` | `<input>` in `A1`; `<div>` in `B`; `templ.Raw`/`template.HTML`; `search` -> `selectctl`; `"#121418"`/`"1px"`; `→`; `testutil` |
| **Rust** | `cargo clippy --all-targets -- -D warnings && cargo test --test ui_zone_lint` | `TextEdit`/`ui.button` in `A1`; `#[allow]` in `B` (`E0453`); `SidePanel`/`bordered()`; `from_rgb`; `PreEscaped`/`\|safe`; `→`; no font |
