package docsite

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDiagramFence(t *testing.T) {
	d, err := ParseDiagramFence("diagram", "file: system-map.svg\nOne console, one bucket\nand a fleet of boxes.")
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != "diagram" || len(d.Frames) != 1 || d.Frames[0].File != "system-map.svg" || d.Frames[0].Caption != "One console, one bucket and a fleet of boxes." {
		t.Errorf("diagram parsed as %+v", d)
	}

	s, err := ParseDiagramFence("stepper", "title: A request wakes an instance\nframe: wake-1.svg\nThe request arrives.\nframe: wake-2.svg\nThe edge holds it.\nframe: wake-3.svg\nThe instance answers.")
	if err != nil {
		t.Fatal(err)
	}
	if s.Title != "A request wakes an instance" || len(s.Frames) != 3 || s.Frames[2].File != "wake-3.svg" || s.Frames[1].Caption != "The edge holds it." {
		t.Errorf("stepper parsed as %+v", s)
	}

	refusals := map[string][2]string{
		"no file line":     {"diagram", "One console."},
		"empty caption":    {"diagram", "file: map.svg\n  \n"},
		"one frame":        {"stepper", "title: T\nframe: a.svg\nOnly one."},
		"no title":         {"stepper", "frame: a.svg\nOne.\nframe: b.svg\nTwo."},
		"empty frame":      {"stepper", "title: T\nframe: a.svg\nframe: b.svg\nTwo."},
		"path escape":      {"diagram", "file: ../x.svg\nCaption."},
		"upper case name":  {"diagram", "file: X.SVG\nCaption."},
		"not an svg":       {"diagram", "file: map.png\nCaption."},
		"unknown kind":     {"chart", "file: map.svg\nCaption."},
		"text before file": {"stepper", "title: T\nloose text\nframe: a.svg\nOne.\nframe: b.svg\nTwo."},
	}
	for name, c := range refusals {
		if _, err := ParseDiagramFence(c[0], c[1]); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func diagramSite(t *testing.T, body string) *Site {
	t.Helper()
	p := Parse("guide", body)
	return &Site{Sections: []Section{{Title: "Guides", Pages: []*Page{p}}}, BySlug: map[string]*Page{"guide": p}}
}

func TestCheckDiagramsFindsMissingFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "here.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o644); err != nil {
		t.Fatal(err)
	}
	site := diagramSite(t, "# Guide\n\n```diagram\nfile: here.svg\nPresent.\n```\n\n```stepper\ntitle: T\nframe: here.svg\nOne.\nframe: gone.svg\nTwo.\n```\n")
	problems := CheckDiagrams(site, dir)
	if len(problems) != 1 || !strings.Contains(problems[0], "gone.svg") || !strings.Contains(problems[0], "guide") {
		t.Errorf("problems = %q, want one naming guide and gone.svg", problems)
	}
}

func TestCheckDiagramsReportsBadFences(t *testing.T) {
	site := diagramSite(t, "# Guide\n\n```stepper\ntitle: T\nframe: a.svg\nOnly one.\n```\n")
	problems := CheckDiagrams(site, t.TempDir())
	if len(problems) != 1 || !strings.Contains(problems[0], "guide:3") {
		t.Errorf("problems = %q, want one naming guide:3", problems)
	}
}

func TestCheckDiagramsRefusesActiveSVG(t *testing.T) {
	for name, svg := range map[string]string{
		"script":     `<svg><script>alert(1)</script></svg>`,
		"onload":     `<svg onload="alert(1)"></svg>`,
		"onclick":    `<svg><rect OnClick="x()"/></svg>`,
		"javascript": `<svg><a href="javascript:alert(1)"><text>x</text></a></svg>`,
		"foreign":    `<svg><foreignObject><div>x</div></foreignObject></svg>`,
		// Astra's final review: a blocklist missed these.
		"slash onload":    `<svg/onload=alert(1)></svg>`,
		"encoded js href": `<svg><a href="java&#x73;cript:alert(1)"><text>x</text></a></svg>`,
		"xlink js":        `<svg xmlns:xlink="http://www.w3.org/1999/xlink"><use xlink:href="java&#x73;cript:x"/></svg>`,
		"iframe":          `<svg></svg><iframe srcdoc="&lt;script&gt;alert(1)&lt;/script&gt;"></iframe>`,
		"style element":   `<svg><style>body { display: none }</style></svg>`,
		"style attribute": `<svg><rect style="display:none"/></svg>`,
		"external use":    `<svg><use href="https://example.com/x.svg#a"/></svg>`,
		"data uri":        `<svg><image href="data:image/svg+xml;base64,PHN2Zz4="/></svg>`,
		"doctype entity":  `<!DOCTYPE svg [<!ENTITY x "y">]><svg>&x;</svg>`,
		"unquoted attr":   `<svg><rect width=10 /></svg>`,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "bad.svg"), []byte(svg), 0o644); err != nil {
			t.Fatal(err)
		}
		site := diagramSite(t, "# Guide\n\n```diagram\nfile: bad.svg\nCaption.\n```\n")
		problems := CheckDiagrams(site, dir)
		if len(problems) != 1 || !strings.Contains(problems[0], "bad.svg") {
			t.Errorf("%s: problems = %q, want one naming bad.svg", name, problems)
		}
	}
}

func TestCheckDiagramsOnTheRealCorpus(t *testing.T) {
	site, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range CheckDiagrams(site, filepath.Join(root, "diagrams")) {
		t.Error(p)
	}
}

func TestCheckDiagramsAcceptsAPlainSVG(t *testing.T) {
	dir := t.TempDir()
	svg := `<?xml version="1.0" encoding="UTF-8"?>
<!-- a comment is fine -->
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 40" role="img" aria-labelledby="t">
  <title id="t">Console &amp; boxes</title>
  <defs><marker id="arrow" viewBox="0 0 10 10" refX="5" refY="5" markerWidth="6" markerHeight="6" orient="auto"><path d="M0 0 L10 5 L0 10 z"/></marker></defs>
  <g class="parts">
    <rect class="shape on" x="1" y="1" width="40" height="20" rx="4"/>
    <circle cx="70" cy="10" r="5" class="shape"/>
    <line class="line" x1="41" y1="11" x2="65" y2="11" marker-end="url(#arrow)"/>
    <text x="5" y="15" class="small" text-anchor="start">edge <tspan class="on">on</tspan></text>
    <use href="#arrow"/>
  </g>
</svg>`
	if err := os.WriteFile(filepath.Join(dir, "plain.svg"), []byte(svg), 0o644); err != nil {
		t.Fatal(err)
	}
	site := diagramSite(t, "# Guide\n\n```diagram\nfile: plain.svg\nCaption.\n```\n")
	if problems := CheckDiagrams(site, dir); len(problems) != 0 {
		t.Errorf("a plain SVG was refused: %q", problems)
	}
}

func TestUnclosedFenceIsCaught(t *testing.T) {
	if line, ok := UnclosedFence("# Guide\n\n```stepper\ntitle: T\nframe: a.svg\nOne.\n"); !ok || line != 3 {
		t.Errorf("UnclosedFence = %d, %v; want 3, true", line, ok)
	}
	if _, ok := UnclosedFence("# Guide\n\n```sh\nx\n```\n"); ok {
		t.Error("a closed fence was reported")
	}
	site := diagramSite(t, "# Guide\n\n```stepper\ntitle: T\nframe: a.svg\nOnly one.\n")
	problems := CheckDiagrams(site, t.TempDir())
	if len(problems) != 1 || !strings.Contains(problems[0], "guide:3") || !strings.Contains(problems[0], "never closed") {
		t.Errorf("problems = %q, want one naming guide:3 and an unclosed fence", problems)
	}
}

func TestEveryFenceInTheCorpusIsClosed(t *testing.T) {
	site, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range site.Pages() {
		if line, ok := UnclosedFence(p.Body); ok {
			t.Errorf("%s:%d: a fence is never closed, so the rest of the page renders as code", p.Slug, line)
		}
	}
}
