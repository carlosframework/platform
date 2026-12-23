package console

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The customer console's stylesheet: console_chrome.html and the Rastrillo
// day theme it includes. docs/console-styleguide.md covers these pages only.
var styleguideCSS = []string{"templates/console_chrome.html", "templates/units.html", "templates/fiesta.html", "templates/door.html"}

var (
	guideFence = regexp.MustCompile("(?s)```html\n(.*?)```")
	// guideClassAttr is a class attribute in any form HTML allows: double
	// quotes, single quotes or none. Each form yields one submatch.
	guideClassAttr = regexp.MustCompile(`(?i)\bclass\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
	// guideClassWord is any class= at all, so an attribute guideClassAttr
	// could not read is an error rather than a silent skip.
	guideClassWord = regexp.MustCompile(`(?i)\bclass\s*=`)
	cssComment     = regexp.MustCompile(`(?s)/\*.*?\*/`)
	tmplAction     = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	cssString      = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'`)
	// cssPrelude is the text before a "{": a selector list or an at-rule.
	// Declarations sit between "{" and "}" and are never matched, because
	// the prelude cannot cross a brace.
	cssPrelude   = regexp.MustCompile(`([^{}]*)\{`)
	cssClassName = regexp.MustCompile(`\.(-?[_a-zA-Z][_a-zA-Z0-9-]*)`)
)

// styleguideClasses is every class named in an ```html block of the guide.
// It fails on a class attribute it cannot read, so no snippet class can
// slip past the check.
func styleguideClasses(guide string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, block := range guideFence.FindAllStringSubmatch(guide, -1) {
		attrs := guideClassAttr.FindAllStringSubmatch(block[1], -1)
		if n := len(guideClassWord.FindAllStringIndex(block[1], -1)); n != len(attrs) {
			return nil, fmt.Errorf("an html block has %d class attributes but only %d could be read:\n%s", n, len(attrs), block[1])
		}
		for _, attr := range attrs {
			for _, c := range strings.Fields(attr[1] + " " + attr[2] + " " + attr[3]) {
				out[c] = true
			}
		}
	}
	return out, nil
}

// definedClasses is every class a CSS selector in css names. Comments,
// template actions, quoted strings and declaration values are not
// selectors, so a class spelled only in one of those does not count.
func definedClasses(css string) map[string]bool {
	css = tmplAction.ReplaceAllString(css, "")
	css = cssComment.ReplaceAllString(css, "")
	css = cssString.ReplaceAllString(css, `""`)
	out := map[string]bool{}
	for _, pre := range cssPrelude.FindAllStringSubmatch(css, -1) {
		if strings.HasPrefix(strings.TrimSpace(pre[1]), "@") {
			continue // @media, @supports, @keyframes: conditions, not selectors
		}
		for _, m := range cssClassName.FindAllStringSubmatch(pre[1], -1) {
			out[m[1]] = true
		}
	}
	return out
}

// TestConsoleStyleguideClassesExist keeps docs/console-styleguide.md honest:
// every class its snippets use must still be defined by the console's CSS,
// so renaming or deleting one fails here until the guide follows.
func TestConsoleStyleguideClassesExist(t *testing.T) {
	guide, err := os.ReadFile("../../docs/console-styleguide.md")
	if err != nil {
		t.Fatal(err)
	}
	var css strings.Builder
	for _, name := range styleguideCSS {
		b, err := tmplFS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		css.Write(b)
	}
	used, err := styleguideClasses(string(guide))
	if err != nil {
		t.Fatal(err)
	}
	if len(used) < 30 {
		t.Fatalf("found only %d classes in the guide's html blocks; is the fence format still ```html?", len(used))
	}
	defined := definedClasses(css.String())
	var missing []string
	for c := range used {
		if !defined[c] {
			missing = append(missing, c)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("docs/console-styleguide.md uses classes the console CSS no longer defines: %v\n"+
			"Update the guide (or restore the class) in the same change.", missing)
	}
}

// TestStyleguideDriftCheckBites shows the check is not vacuous. On the
// guide side every attribute form is read and an unreadable one is an
// error; on the CSS side a class spelled only in a comment, a template
// action, a declaration value or an at-rule condition is not defined.
func TestStyleguideDriftCheckBites(t *testing.T) {
	guide := "```html\n<p class=\"banner a\">x</p><p class='b c'>y</p><p CLASS=d>z</p>\n```\n<p class=\"prose-only\">"
	used, err := styleguideClasses(guide)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"banner", "a", "b", "c", "d"} {
		if !used[c] {
			t.Errorf("styleguideClasses missed %q: %v", c, used)
		}
	}
	if used["prose-only"] {
		t.Errorf("styleguideClasses read a class outside an html block: %v", used)
	}
	if _, err := styleguideClasses("```html\n<p class=>x</p>\n```"); err == nil {
		t.Error("an unreadable class attribute was skipped, want an error")
	}

	defined := definedClasses(`{{define "x"}}
.banner, main .tile:hover { color: red; }
@media (min-width: 40rem) { .wide > p { margin: 0; } }
p::before { content: ".in-string"; font-size: 1.5rem; }
a[href=".in-attr"] { color: blue; }
/* .in-comment is gone */ {{/* .in-tmpl-comment */}} {{.InAction}}
{{end}}`)
	for _, c := range []string{"banner", "tile", "wide"} {
		if !defined[c] {
			t.Errorf("definedClasses missed %q: %v", c, defined)
		}
	}
	for _, c := range []string{"in-string", "in-attr", "in-comment", "in-tmpl-comment", "InAction", "5rem"} {
		if defined[c] {
			t.Errorf("definedClasses counted %q, which no selector names: %v", c, defined)
		}
	}
}
