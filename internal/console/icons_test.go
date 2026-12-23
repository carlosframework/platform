package console

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// The switcher's chrome is drawn, not typed: the disclosure caret and the
// menu's marks are inline SVG from icons.go, and the text glyphs they replace
// ("▾", "✓") are gone from the header. A glyph is whatever the reader's font
// decides it is — a caret that renders as a black triangle on one machine and
// a coloured emoji on another is not a control, and neither size nor colour
// obeys the page. An icon does both.
func TestSwitcherChromeIsInlineSVGNotTextGlyphs(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/"))
	h := header(t, body)

	summary, _, ok := strings.Cut(h, "</summary>")
	if !ok {
		t.Fatalf("no <summary> in the header:\n%s", h)
	}
	// The trigger's caret: a real <svg>, in the vendored idiom, hidden from
	// assistive tech because the account name beside it is the label.
	if !strings.Contains(summary, "<svg") {
		t.Errorf("the switcher trigger has no inline <svg> caret:\n%s", summary)
	}
	for _, want := range []string{`viewBox="0 0 24 24"`, `stroke="currentColor"`, `aria-hidden="true"`} {
		if !strings.Contains(summary, want) {
			t.Errorf("the caret svg is missing %s:\n%s", want, summary)
		}
	}
	// The menu marks the current account and offers a new one, both with
	// icons rather than a reused tick character.
	if n := strings.Count(h, "<svg"); n < 3 {
		t.Errorf("header has %d inline icons, want the caret plus a mark per menu row:\n%s", n, h)
	}
	// No chrome glyph survives anywhere in the header. Text arrows, ticks and
	// crosses are exactly what the icon set exists to replace.
	for _, glyph := range []string{"▾", "▼", "▽", "⌄", "✓", "✔", "✕", "✖", "×", "→", "←"} {
		if strings.Contains(h, glyph) {
			t.Errorf("header still uses the text glyph %q as chrome:\n%s", glyph, h)
		}
	}
}

// Same-origin, the console's version. internal/status asserts this on its
// published page with a flat "no http(s):// anywhere" ban; the console cannot
// use that ban verbatim because it legitimately LINKS out — for example,
// an app's canary host. A link is navigation the
// reader chooses. What must never appear is a SUBRESOURCE fetched from
// anywhere but this origin: anything the browser fetches on its own while
// rendering the page — a script, a stylesheet, a font, an image, an @import,
// a CSS url(). The customer console ships one HTML document with its CSS
// inline and its icons inline, and that is the whole of it. Vendoring the
// icons is what keeps this true.
//
// The operator shell (opshell.html) is allowed subresources. It
// loads Rastrillo's stylesheets and scripts, and it loads them from this
// origin only, through the {{asset "..."}} template func (/static/{hash}/...).
// sameOriginAssetTags is the exact shape it may use. The demo claim page
// may load only its embedded demo_claim.js through the same asset helper.
// Its shared console styles are inline and covered by an exact CSP hash.
// The DPA PDF's page header (dpa_pdf_header.html) may carry its one logo
// image, whose src is always a data: URI built in dpapdf.go. The app mark
// (appmark.html) may show the app's icon (appIconTag). The Carloku
// theme's icon, font and mark are allowed where themeAssetTags names them,
// each exactly as spelled there, once.
func TestConsoleTemplatesFetchNothingOffOrigin(t *testing.T) {
	err := fs.WalkDir(tmplFS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := tmplFS.ReadFile(path)
		if err != nil {
			return err
		}
		for _, bad := range offOriginFetches(path, string(b)) {
			t.Errorf("%s must fetch nothing off-origin; found %q", path, bad)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The allowance for opshell.html is narrow: a literal off-origin URL in the
// same tags still fails, as does an {{asset}} tag carrying a second,
// URL-shaped attribute. No other template gets the shell's general asset allowance.
func TestConsoleTemplatesOffOriginCheckRefusesLiteralURLsInTheShell(t *testing.T) {
	shell, err := tmplFS.ReadFile("templates/opshell.html")
	if err != nil {
		t.Fatal(err)
	}
	if got := offOriginFetches("templates/opshell.html", string(shell)); len(got) != 0 {
		t.Fatalf("the shipped opshell.html should pass, found %q", got)
	}
	for _, tc := range []struct{ name, path, add string }{
		{"https script", "templates/opshell.html", `<script defer src="https://example.com/x.js"></script>`},
		{"https stylesheet", "templates/opshell.html", `<link rel="stylesheet" href="https://example.com/x.css">`},
		{"protocol-relative script", "templates/opshell.html", `<script src="//example.com/x.js"></script>`},
		{"image", "templates/opshell.html", `<img src="https://example.com/x.png">`},
		{"asset plus a second url", "templates/opshell.html", `<script defer data-x="https://example.com/x.js" src="{{asset "rastrillo/shell.js"}}"></script>`},
		{"asset of a url", "templates/opshell.html", `<script defer src="{{asset "https://example.com/x.js"}}"></script>`},
		{"asset in another template", "templates/layout.html", `<link rel="stylesheet" href="{{asset "ops.css"}}">`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := offOriginFetches(tc.path, string(shell)+"\n"+tc.add+"\n"); len(got) == 0 {
				t.Errorf("%s with %s passed the off-origin check", tc.path, tc.add)
			}
		})
	}
}

// The DPA PDF header's allowance is its one logo tag, exactly: another image,
// a second logo tag, or the logo tag in another template still fails.
func TestConsoleTemplatesOffOriginCheckAllowsOnlyThePDFLogo(t *testing.T) {
	header, err := tmplFS.ReadFile("templates/dpa_pdf_header.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(header), dpaPDFHeaderLogoTag) {
		t.Fatal("dpa_pdf_header.html no longer has the logo tag the allowance names")
	}
	if got := offOriginFetches("templates/dpa_pdf_header.html", string(header)); len(got) != 0 {
		t.Fatalf("the shipped dpa_pdf_header.html should pass, found %q", got)
	}
	for _, tc := range []struct{ name, path, src string }{
		{"https image", "templates/dpa_pdf_header.html", string(header) + `<img src="https://example.com/x.png">`},
		{"second logo tag", "templates/dpa_pdf_header.html", string(header) + dpaPDFHeaderLogoTag},
		{"logo tag in another template", "templates/dpa_pdf.html", dpaPDFHeaderLogoTag},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := offOriginFetches(tc.path, tc.src); len(got) == 0 {
				t.Errorf("%s passed the off-origin check", tc.name)
			}
		})
	}
}

// appIconTag is the app_mark template's icon, whose src is always a path on
// this origin built by appIconURL (appicon.go).
const appIconTag = `<img src="{{.Icon}}" alt="" loading="lazy" decoding="async">`

// themeAssetTags are the Carloku theme's subresources, by the one template
// that may name each, exactly as spelled and once (carloku.html).
var themeAssetTags = map[string][]string{
	"templates/carloku.html": {
		`<link rel="icon" href="{{asset "carloku/mark.svg"}}" type="image/svg+xml">`,
		`<link rel="preload" href="{{asset "carloku/SchibstedGrotesk-Variable.woff2"}}" as="font" type="font/woff2" crossorigin>`,
		`src: url("{{asset "carloku/SchibstedGrotesk-Variable.woff2"}}") format("woff2");`,
	},
	"templates/door.html":           {`<img src="{{asset "carloku/mark.svg"}}" alt="" width="32" height="32">`},
	"templates/console_chrome.html": {`<img src="{{asset "carloku/mark.svg"}}" alt="" width="32" height="32">`},
	"templates/opshell.html":        {`<img src="{{asset "carloku/mark.svg"}}" alt="">`},
}

// The theme's allowance is those spellings, exactly: anything else in the
// same templates, a tag twice, or one of them in another template fails.
func TestConsoleTemplatesOffOriginCheckAllowsOnlyTheThemeAssets(t *testing.T) {
	for path, tags := range themeAssetTags {
		b, err := tmplFS.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		page := string(b)
		if got := offOriginFetches(path, page); len(got) != 0 {
			t.Fatalf("the shipped %s should pass, found %q", path, got)
		}
		bad := map[string]string{
			"https image":              page + `<img src="https://example.com/x.png">`,
			"https stylesheet":         page + `<link rel="stylesheet" href="https://example.com/x.css">`,
			"another asset":            page + `<img src="{{asset "ops.css"}}">`,
			"a second url on the mark": page + `<img srcset="//example.com/x.png" src="{{asset "carloku/mark.svg"}}" alt="">`,
			"a quoted https font":      page + `src: url("https://example.com/x.woff2") format("woff2");`,
			"a protocol-relative font": page + `src: url("//example.com/x.woff2") format("woff2");`,
		}
		for _, tag := range tags {
			if !strings.Contains(page, tag) {
				t.Errorf("%s no longer has %s, which the allowance names", path, tag)
			}
			bad["twice: "+tag] = page + tag
			if got := offOriginFetches("templates/layout.html", tag); len(got) == 0 {
				t.Errorf("%s passed the off-origin check in layout.html", tag)
			}
		}
		for name, src := range bad {
			if got := offOriginFetches(path, src); len(got) == 0 {
				t.Errorf("%s: %s passed the off-origin check", path, name)
			}
		}
	}
}

// offOriginFetches returns every banned spelling found in a template.
func offOriginFetches(path, src string) []string {
	banned := []string{
		"<script src", // an external script, the usual way an icon CDN arrives
		"<link ",      // stylesheets, fonts, preconnects, prefetches
		"src=",        // no <img>, <iframe> or <source> of any origin
		"@import",     // a stylesheet importing another
		"url(",        // a CSS-referenced asset of any origin
		"image-set(",  // ...and the other spelling of one
		`href="//`,    // protocol-relative, dodging the "http" ban entirely
		"cdn.",        // any CDN host, spelled anywhere at all
		"lucide.dev",  // the icons are vendored; the source URL lives in a Go comment
		"unpkg",
		"jsdelivr",
		"googleapis",
	}
	if path == "templates/opshell.html" {
		src = sameOriginAssetTags.ReplaceAllString(src, "")
	}
	if path == "templates/demo_claim.html" {
		src = strings.ReplaceAll(src, `<script src="{{asset "demo_claim.js"}}"></script>`, "")
	}
	if path == "templates/dpa_pdf_header.html" {
		src = strings.Replace(src, dpaPDFHeaderLogoTag, "", 1)
	}
	if path == "templates/appmark.html" {
		src = strings.Replace(src, appIconTag, "", 1)
	}
	for _, tag := range themeAssetTags[path] {
		src = strings.Replace(src, tag, "", 1)
	}
	var found []string
	for _, bad := range banned {
		if strings.Contains(src, bad) {
			found = append(found, bad)
		}
	}
	return found
}

// sameOriginAssetTags matches a <link> or <script> whose only URL is an
// {{asset "name"}} call: the name is a relative path with no scheme, no
// leading slash and no "//", and every other attribute is a bare word or a
// lower-case value with no ":" or "/" in it, so no URL can ride along.
var sameOriginAssetTags = func() *regexp.Regexp {
	const (
		attr  = `(?:\s+[a-z-]+(?:="[a-z -]*")?)*`
		asset = `"\{\{\s*asset\s+"[a-z0-9_-]+(?:[./][a-z0-9_-]+)*"\s*\}\}"`
	)
	return regexp.MustCompile(
		`<link` + attr + `\s+href=` + asset + attr + `\s*/?>` +
			`|<script` + attr + `\s+src=` + asset + attr + `\s*>`)
}()

// dpaPDFHeaderLogoTag is the DPA PDF header's logo image, exactly. Its
// LogoURL is a template.URL that renderDPAPDF only ever sets to a data: URI
// (TestDPAPDFLogoIsDataURIImage).
const dpaPDFHeaderLogoTag = `<img src="{{.LogoURL}}" alt="{{.Entity}}" style="display: block; max-height: 28pt; max-width: 3in;">`

var iconCall = regexp.MustCompile(`{{\s*icon\s+"([^"]*)"\s*}}`)

// icon returns "" for an unknown slug so a typo cannot 500 a page mid-render.
// This is the test that turns that empty string back into a failure, at build
// time, where a missing caret is cheap to fix.
func TestTemplateIconSlugsAllExist(t *testing.T) {
	used := 0
	err := fs.WalkDir(tmplFS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := tmplFS.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range iconCall.FindAllStringSubmatch(string(b), -1) {
			used++
			if icon(m[1]) == "" {
				t.Errorf("%s calls {{icon %q}}, which is not in icons.go", path, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if used == 0 {
		t.Error("no template uses {{icon}} — the chrome went back to text glyphs")
	}
}

// Every vendored icon is one self-contained, colour-inheriting, screen-reader
// -silent 24×24 SVG. Getting any of these wrong is invisible in review and
// obvious on the page: a hardcoded fill ignores dark mode, a stray absolute
// URL reintroduces the request vendoring exists to avoid.
func TestVendoredIconsAreSelfContained(t *testing.T) {
	if len(icons) == 0 {
		t.Fatal("the icon set is empty")
	}
	for slug, svg := range icons {
		s := string(svg)
		for _, want := range []string{
			"<svg", "</svg>", `viewBox="0 0 24 24"`,
			`stroke="currentColor"`, `aria-hidden="true"`, `class="icon"`,
		} {
			if !strings.Contains(s, want) {
				t.Errorf("icon %q is missing %s: %s", slug, want, s)
			}
		}
		for _, bad := range []string{"http://", "https://", "<image", "xlink:href", "url("} {
			if strings.Contains(s, bad) {
				t.Errorf("icon %q reaches outside the page (%q): %s", slug, bad, s)
			}
		}
		// CSS sizes the outer SVG. Shapes inside its viewBox, such as rect,
		// need their own dimensions to draw the icon.
		opening, _, ok := strings.Cut(s, ">")
		if !ok {
			t.Fatalf("icon %q has no opening SVG tag: %s", slug, s)
		}
		if strings.Contains(opening, " width=") || strings.Contains(opening, " height=") {
			t.Errorf("icon %q hardcodes a size instead of sizing from the text: %s", slug, s)
		}
	}
}

func TestDemoClaimTemplateRefusesOtherSubresources(t *testing.T) {
	const path = "templates/demo_claim.html"
	const allowed = `<script src="{{asset "demo_claim.js"}}"></script>`
	if got := offOriginFetches(path, allowed); len(got) != 0 {
		t.Fatal(got)
	}
	for _, tag := range []string{
		`<script src="https://example.com/demo_claim.js"></script>`,
		`<script src="//example.com/demo_claim.js"></script>`,
		`<script src="{{asset "https://example.com/demo_claim.js"}}"></script>`,
		`<script src="{{asset "demo_claim.js"}}" data-url="https://example.com"></script>`,
		`<script src="{{asset "other.js"}}"></script>`,
		`<img src="https://example.com/image.png">`,
		`<link rel="stylesheet" href="{{asset "ops.css"}}">`,
		`<link rel="stylesheet" href="https://example.com/theme.css">`,
		`<link rel="preload" href="https://example.com/font.woff2">`,
	} {
		if got := offOriginFetches(path, allowed+tag); len(got) == 0 {
			t.Errorf("allowed %s", tag)
		}
	}
}
