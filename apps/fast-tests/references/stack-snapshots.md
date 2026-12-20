# Zero-Boot Render & Semantic Snapshot Harnesses (`< 5 ms`)

Render components, templates, and screens in memory without starting browsers, HTTP servers, or database engines. Project the rendered tree into an indented semantic snapshot of landmarks, headings, controls, labels, variants, and states.

> [!WARNING]
> Do not snapshot raw outer HTML strings or PNG screenshots for structural UI tests. Utility-class edits break raw HTML diffs, and OS font rasterizers destabilize PNG diffs. Fail the serializer immediately when any interactive control resolves an empty accessible name.

## 1. TypeScript (`Vitest` + `happy-dom` + `dom-accessibility-api` + `vitest-axe`)

Configure `Vitest` with `pool: "threads"` and `environment: "happy-dom"`. Pair ARIA tree projection with `vitest-axe` while disabling `color-contrast` in virtual DOM runs.

```typescript
// test/semantic-tree.ts
import { computeAccessibleName } from "dom-accessibility-api";

const ROLES: Record<string, string> = {
  A: "link", BUTTON: "button", DIALOG: "dialog", FORM: "form", HEADER: "banner", LI: "listitem",
  MAIN: "main", NAV: "navigation", SELECT: "combobox", TD: "cell", TEXTAREA: "textbox", UL: "list",
};
const CONTROLS = new Set(["button", "checkbox", "combobox", "link", "radio", "switch", "tab", "textbox"]);

function roleOf(el: Element): string | null {
  const r = el.getAttribute("role");
  if (r) return r;
  if (/^H[1-6]$/.test(el.tagName)) return `heading[level=${el.tagName[1]}]`;
  if (el.tagName === "INPUT") {
    const t = (el.getAttribute("type") ?? "text").toLowerCase();
    if (t === "hidden") return null;
    return t === "checkbox" || t === "radio" ? t : t === "submit" || t === "button" ? "button" : "textbox";
  }
  return el.tagName === "A" && !el.hasAttribute("href") ? null : (ROLES[el.tagName] ?? null);
}

export function serializeSemanticTree(root: Element): string {
  const out: string[] = [];
  const walk = (el: Element, depth: number): void => {
    if (el.getAttribute("aria-hidden") === "true" || el.hasAttribute("hidden")) return;
    const role = roleOf(el);
    let next = depth;
    if (role) {
      const name = computeAccessibleName(el).replace(/\s+/g, " ").trim();
      if (CONTROLS.has(role.split("[")[0]) && !name) {
        throw new Error(`Unlabeled <${el.tagName.toLowerCase()}> (${role})`);
      }
      const attr = (k: string) => el.getAttribute(k);
      const flags = [
        attr("data-variant") ? `variant=${attr("data-variant")}` : "",
        el.hasAttribute("disabled") || attr("aria-disabled") === "true" ? "disabled" : "",
        el.hasAttribute("required") || attr("aria-required") === "true" ? "required" : "",
        attr("aria-expanded") !== null ? `expanded=${attr("aria-expanded")}` : "",
      ].filter(Boolean);
      out.push(`${"  ".repeat(depth)}${role}${name ? ` "${name}"` : ""}${flags.length ? ` [${flags.join(", ")}]` : ""}`);
      next++;
    }
    for (const c of Array.from(el.children)) walk(c, next);
  };
  walk(root, 0);
  return out.join("\n");
}
```

```typescript
// billing.screen.test.tsx
import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { axe } from "vitest-axe";
import { BillingScreen } from "./BillingScreen";
import { serializeSemanticTree } from "./test/semantic-tree";

describe("BillingScreen", () => {
  it("projects labeled controls and passes vitest-axe in < 5 ms", async () => {
    const { container } = render(<BillingScreen email="ops@example.com" />);
    expect(serializeSemanticTree(container)).toMatchInlineSnapshot(`
      "main
        heading[level=1] "Billing"
        textbox "Invoice email" [required]
        button "Save" [variant=primary]"
    `);
    const res = await axe(container, { rules: { "color-contrast": { enabled: false } } });
    expect(res.violations).toEqual([]);
  });
});
```

## 2. PHP (`PHPUnit` / `Pest` + PHP 8.4 `Dom\HTMLDocument` / `DomCrawler`)

Render Blade (`Blade::render()`), Twig (`$twig->render()`), or HTTP kernel responses in memory. Parse HTML with PHP 8.4 `Dom\HTMLDocument` or Symfony `DomCrawler` and assert text snapshots via `spatie/phpunit-snapshot-assertions`.

```php
<?php

declare(strict_types=1);

namespace Tests\Support;

use Dom\Element;
use Dom\HTMLDocument;
use RuntimeException;
use Symfony\Component\DomCrawler\Crawler;

final class HtmlProjector
{
  private const array ROLES = [
    'a' => 'link', 'button' => 'button', 'dialog' => 'dialog', 'form' => 'form', 'header' => 'banner',
    'li' => 'listitem', 'main' => 'main', 'nav' => 'navigation', 'select' => 'combobox',
    'td' => 'cell', 'textarea' => 'textbox', 'ul' => 'list',
  ];
  private const array CONTROLS = ['button', 'checkbox', 'combobox', 'link', 'radio', 'textbox'];

  public static function project(string $html): string
  {
    if (class_exists(HTMLDocument::class)) {
      $doc = HTMLDocument::createFromString($html, LIBXML_NOERROR);
      $root = $doc->body ?? $doc->documentElement;
    } else {
      $c = new Crawler($html);
      $root = $c->filter('body')->count() ? $c->filter('body')->getNode(0) : $c->getNode(0);
    }
    if (!($root instanceof Element || $root instanceof \DOMElement)) return '';
    $labels = [];
    $lines = [];
    self::indexLabels($root, $labels);
    self::walk($root, 0, $labels, $lines);
    return implode("\n", $lines);
  }

  private static function indexLabels(Element|\DOMElement $el, array &$labels): void
  {
    if (strtolower($el->tagName) === 'label' && ($for = (string) $el->getAttribute('for')) !== '') {
      $labels[$for] = self::clean($el->textContent ?? '');
    }
    foreach ($el->childNodes as $ch) {
      if ($ch instanceof Element || $ch instanceof \DOMElement) self::indexLabels($ch, $labels);
    }
  }

  private static function walk(Element|\DOMElement $el, int $d, array $labels, array &$lines): void
  {
    $a = fn(string $k): string => (string) $el->getAttribute($k);
    if ($a('aria-hidden') === 'true' || $el->hasAttribute('hidden')) return;
    $tag = strtolower($el->tagName);
    $role = self::roleOf($tag, $a('role'), $a('type'), $el->hasAttribute('href'));
    $next = $d;
    if ($role !== null) {
      $txt = in_array($tag, ['button', 'a', 'td', 'li'], true) || preg_match('/^h[1-6]$/', $tag) === 1
        ? self::clean($el->textContent ?? '') : '';
      $name = self::clean($a('aria-label')) ?: ($labels[$a('id')] ?? '') ?: $txt;
      if (in_array(explode('[', $role)[0], self::CONTROLS, true) && $name === '') {
        throw new RuntimeException("Unlabeled <{$tag}> ({$role})");
      }
      $fl = array_values(array_filter([
        $a('data-variant') !== '' ? 'variant=' . $a('data-variant') : '',
        ($el->hasAttribute('disabled') || $a('aria-disabled') === 'true') ? 'disabled' : '',
        ($el->hasAttribute('required') || $a('aria-required') === 'true') ? 'required' : '',
      ]));
      $lines[] = str_repeat('  ', $d) . $role . ($name !== '' ? " \"{$name}\"" : '')
        . ($fl !== [] ? ' [' . implode(', ', $fl) . ']' : '');
      $next++;
    }
    foreach ($el->childNodes as $ch) {
      if ($ch instanceof Element || $ch instanceof \DOMElement) self::walk($ch, $next, $labels, $lines);
    }
  }

  private static function roleOf(string $tag, string $role, string $type, bool $href): ?string
  {
    if ($role !== '') return $role;
    if (preg_match('/^h([1-6])$/', $tag, $m) === 1) return "heading[level={$m[1]}]";
    if ($tag === 'input') {
      return match (strtolower($type ?: 'text')) {
        'hidden' => null, 'checkbox' => 'checkbox', 'radio' => 'radio',
        'submit', 'button' => 'button', default => 'textbox',
      };
    }
    return ($tag === 'a' && !$href) ? null : (self::ROLES[$tag] ?? null);
  }

  private static function clean(string $s): string
  {
    return trim((string) preg_replace('/\s+/', ' ', $s));
  }
}
```

```php
public function test_billing_snapshot(): void
{
  $html = Blade::render('<main><h1>Pay</h1><label for="e">Email</label><input id="e" required></main>');
  $this->assertMatchesTextSnapshot(HtmlProjector::project($html));
}
```

## 3. Go (`go test` + `golang.org/x/net/html` + Golden Snapshot)

Render `templ` components, `html/template` views, or `http.Handler` responses into `bytes.Buffer` or `httptest.NewRecorder()`. Walk `golang.org/x/net/html` in memory and assert `testdata/*.snap` golden files.

```go
package testkit

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"golang.org/x/net/html"
)

var update = flag.Bool("update", false, "update snapshots")
var roles = map[string]string{
	"a": "link", "button": "button", "dialog": "dialog", "form": "form", "header": "banner",
	"li": "listitem", "main": "main", "nav": "navigation", "select": "combobox", "textarea": "textbox", "ul": "list",
}
var controls = map[string]bool{"button": true, "checkbox": true, "combobox": true, "link": true, "radio": true, "textbox": true}

func ProjectSemanticHTML(r io.Reader) (string, error) {
	doc, err := html.Parse(r)
	if err != nil {
		return "", err
	}
	labels := map[string]string{}
	var idx func(*html.Node)
	idx = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "label" {
			if f := attrsOf(n)["for"]; f != "" {
				labels[f] = textOf(n)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			idx(c)
		}
	}
	idx(doc)

	var lines []string
	var walk func(*html.Node, int) error
	walk = func(n *html.Node, depth int) error {
		if n.Type == html.ElementNode {
			at := attrsOf(n)
			if _, hid := at["hidden"]; hid || at["aria-hidden"] == "true" {
				return nil
			}
			if role := roleOf(n.Data, at); role != "" {
				name := nameOf(n, at, labels)
				if controls[strings.SplitN(role, "[", 2)[0]] && name == "" {
					return fmt.Errorf("unlabeled <%s> (%s)", n.Data, role)
				}
				var fl []string
				if v := at["data-variant"]; v != "" { fl = append(fl, "variant="+v) }
				if _, ok := at["disabled"]; ok || at["aria-disabled"] == "true" { fl = append(fl, "disabled") }
				if _, ok := at["required"]; ok || at["aria-required"] == "true" { fl = append(fl, "required") }
				if hx := at["hx-target"]; hx != "" { fl = append(fl, "hx-target="+hx) }
				s := strings.Repeat("  ", depth) + role
				if name != "" { s += fmt.Sprintf(" %q", name) }
				if len(fl) > 0 { s += " [" + strings.Join(fl, ", ") + "]" }
				lines = append(lines, s)
				depth++
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if err := walk(c, depth); err != nil { return err }
		}
		return nil
	}
	if err := walk(doc, 0); err != nil {
		return "", err
	}
	return strings.Join(lines, "\n"), nil
}

func AssertGoldenSnapshot(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", name+".snap")
	norm := strings.ReplaceAll(got, "\r\n", "\n") + "\n"
	if *update {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(norm), 0o644); err != nil { t.Fatal(err) }
		return
	}
	want, err := os.ReadFile(p)
	if err != nil { t.Fatalf("read %s (-update): %v", p, err) }
	if strings.ReplaceAll(string(want), "\r\n", "\n") != norm {
		t.Fatalf("mismatch %s:\nWANT:\n%s\nGOT:\n%s", name, want, norm)
	}
}

func roleOf(tag string, at map[string]string) string {
	if r := at["role"]; r != "" { return r }
	if len(tag) == 2 && tag[0] == 'h' && tag[1] >= '1' && tag[1] <= '6' {
		return fmt.Sprintf("heading[level=%c]", tag[1])
	}
	if tag == "input" {
		switch t := strings.ToLower(at["type"]); t {
		case "hidden": return ""
		case "checkbox", "radio": return t
		case "submit", "button": return "button"
		default: return "textbox"
		}
	}
	if _, ok := at["href"]; tag == "a" && !ok { return "" }
	return roles[tag]
}

func nameOf(n *html.Node, at, labels map[string]string) string {
	if l := strings.Join(strings.Fields(at["aria-label"]), " "); l != "" { return l }
	if id := at["id"]; id != "" && labels[id] != "" { return labels[id] }
	switch n.Data {
	case "button", "a", "h1", "h2", "h3", "h4", "h5", "h6", "th", "td", "li": return textOf(n)
	}
	return ""
}

func attrsOf(n *html.Node) map[string]string {
	m := make(map[string]string, len(n.Attr))
	for _, a := range n.Attr {
		m[a.Key] = a.Val
	}
	return m
}

func textOf(n *html.Node) string {
	var b bytes.Buffer
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode { b.WriteString(cur.Data + " ") }
		for c := cur.FirstChild; c != nil; c = c.NextSibling { walk(c) }
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}
```

## 4. Rust (`egui_kittest`, `ratatui` `TestBackend`, and SSR `scraper` + `insta`)

### 4A. Native GUI (`egui_kittest` + `AccessKit` + Clip Geometry + Font Tofu Check)

`egui` computes glyph layout and paint rectangles in CPU RAM without GPU or OS windows. Verify font coverage (`glyph_id != 0`), clip bounds (`visual_rect <= clip_rect`), and `AccessKit` trees in `< 3 ms`.

```rust
use egui::{epaint::ClippedShape, Context, FontFamily, FontId, Pos2, Rect, Shape, Vec2};
use egui_kittest::{kittest::Queryable, Harness};

pub fn assert_font_ok(ctx: &Context, sample: &str) {
  ctx.fonts(|f| {
    let id = FontId::new(14.0, FontFamily::Proportional);
    for ch in sample.chars().filter(|c| !c.is_whitespace()) {
      let glyph_id = f.lock().fonts.font(&id).glyph_info(ch).id;
      assert_ne!(glyph_id.0, 0, "Font tofu (glyph_id == 0) for {:?}", ch);
    }
  });
}

pub fn assert_clips(shapes: &[ClippedShape], eps: f32) {
  fn chk(clip: Rect, shape: &Shape, eps: f32) {
    if let Shape::Vec(nested) = shape {
      for s in nested { chk(clip, s, eps); }
      return;
    }
    let v = shape.visual_bounding_rect();
    if !v.is_finite() || v.width() <= 0.0 || v.height() <= 0.0 || !clip.is_finite() { return; }
    assert!(
      v.min.x >= clip.min.x - eps && v.min.y >= clip.min.y - eps
        && v.max.x <= clip.max.x + eps && v.max.y <= clip.max.y + eps,
      "visual_rect {:?} overflows clip_rect {:?}", v, clip
    );
  }
  for ClippedShape { clip_rect, shape } in shapes { chk(*clip_rect, shape, eps); }
}

pub fn dump_accesskit(h: &Harness<'_>) -> String {
  let mut out = Vec::new();
  fn walk(n: egui_kittest::Node<'_>, d: usize, out: &mut Vec<String>) {
    let raw = n.accesskit_node();
    let lbl = raw.label().unwrap_or("").trim();
    let ctrl = matches!(raw.role(), accesskit::Role::Button | accesskit::Role::CheckBox
      | accesskit::Role::ComboBox | accesskit::Role::TextInput | accesskit::Role::Tab);
    assert!(!ctrl || !lbl.is_empty(), "Unlabeled {:?}", raw.role());
    let mut s = format!("{}{:?}", "  ".repeat(d), raw.role());
    if !lbl.is_empty() { s.push_str(&format!(" {:?}", lbl)); }
    if raw.is_disabled() { s.push_str(" [disabled]"); }
    out.push(s);
    for c in n.children() { walk(c, d + 1, out); }
  }
  walk(h.root(), 0, &mut out);
  out.join("\n")
}

#[test]
fn settings_screen_snapshots() {
  let draw = |ui: &mut egui::Ui| { ui.heading("Settings"); let _ = ui.button("Lock"); };
  for (name, size) in [("desktop", Vec2::new(1280.0, 800.0)), ("mobile", Vec2::new(390.0, 844.0))] {
    let mut h = Harness::builder().with_size(size).build_ui(draw);
    h.run_steps(2);
    assert_font_ok(&h.ctx, "Settings Настройки — 01");
    let raw = egui::RawInput { screen_rect: Some(Rect::from_min_size(Pos2::ZERO, size)), ..Default::default() };
    let full_output = h.ctx.run(raw, |ctx| { egui::CentralPanel::default().show(ctx, draw); });
    assert_clips(&full_output.shapes, 1.5);
    insta::assert_snapshot!(format!("settings_{name}"), dump_accesskit(&h));
  }
}
```

### 4B. Terminal UI (`ratatui::backend::TestBackend` + `insta`)

```rust
use ratatui::{backend::TestBackend, widgets::Paragraph, Terminal};

pub fn render_tui<F: FnOnce(&mut ratatui::Frame<'_>)>(w: u16, h: u16, draw: F) -> String {
  let mut term = Terminal::new(TestBackend::new(w, h)).expect("TestBackend");
  term.draw(draw).expect("draw");
  let buf = term.backend().buffer();
  (0..h)
    .map(|y| (0..w).map(|x| buf[(x, y)].symbol()).collect::<String>().trim_end().to_string())
    .collect::<Vec<_>>()
    .join("\n")
}

#[test]
fn status_bar_snapshot() {
  insta::assert_snapshot!(render_tui(40, 2, |f| f.render_widget(Paragraph::new("Ready"), f.area())));
}
```

### 4C. Server-Rendered HTML (`askama` / `maud` + `scraper` + `insta`)

```rust
use scraper::{ElementRef, Html, Node};

pub fn project_ssr_html(html: &str) -> Result<String, String> {
  let doc = Html::parse_document(html);
  let mut out = Vec::new();
  fn walk(el: ElementRef<'_>, depth: usize, out: &mut Vec<String>) -> Result<(), String> {
    let v = el.value();
    if v.attr("aria-hidden") == Some("true") || v.attr("hidden").is_some() { return Ok(()); }
    let tag = v.name();
    let role = v.attr("role").map(str::to_string).or_else(|| match tag {
      "main" => Some("main".into()), "nav" => Some("navigation".into()),
      "form" => Some("form".into()), "button" => Some("button".into()),
      "input" if v.attr("type") != Some("hidden") => Some("textbox".into()),
      "a" if v.attr("href").is_some() => Some("link".into()),
      "h1" | "h2" | "h3" => Some(format!("heading[level={}]", &tag[1..])),
      _ => None,
    });
    let mut next = depth;
    if let Some(r) = role {
      let raw = v.attr("aria-label").map(str::to_string).unwrap_or_else(|| el.text().collect::<Vec<_>>().join(" "));
      let name = raw.split_whitespace().collect::<Vec<_>>().join(" ");
      if matches!(r.as_str(), "button" | "textbox" | "link") && name.is_empty() {
        return Err(format!("Unlabeled <{tag}> ({r})"));
      }
      let var = v.attr("data-variant").map(|x| format!(" [variant={x}]")).unwrap_or_default();
      let lbl = if name.is_empty() { String::new() } else { format!(" {name:?}") };
      out.push(format!("{}{r}{lbl}{var}", "  ".repeat(depth)));
      next++;
    }
    for c in el.children() {
      if matches!(c.value(), Node::Element(_)) {
        if let Some(cr) = ElementRef::wrap(c) { walk(cr, next, out)?; }
      }
    }
    Ok(())
  }
  walk(doc.root_element(), 0, &mut out)?;
  Ok(out.join("\n"))
}
```
