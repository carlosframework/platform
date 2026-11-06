package docsite

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Diagrams in the docs are fenced blocks the website renders as figures,
// inlining each SVG from docs/site/diagrams/ so it takes the page's
// colours. Two kinds:
//
//	```diagram
//	file: system-map.svg
//	The caption, one or more lines.
//	```
//
//	```stepper
//	title: A request wakes a sleeping instance
//	frame: wake-1.svg
//	The first frame's caption.
//	frame: wake-2.svg
//	The second frame's caption.
//	```
//
// A stepper reads as numbered figures without JavaScript and as one frame
// at a time with it. The website parses the same format (the website's
// hack/docs-markdown.mjs), so a change here changes there too.

// Figure is one SVG and its caption.
type Figure struct {
	File    string
	Caption string
}

// Diagram is one diagram or stepper fence.
type Diagram struct {
	Page   string
	Line   int
	Kind   string // "diagram" or "stepper"
	Title  string // steppers only
	Frames []Figure
}

var diagramFile = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\.svg$`)

// An inlined SVG is checked against an allowlist, not a blocklist (Astra's
// final review found encoded and unusual forms a blocklist missed). The
// website's hack/docs-markdown.mjs applies the same rules.
var (
	svgProlog    = regexp.MustCompile(`^\s*<\?xml[^>]*\?>`)
	svgComment   = regexp.MustCompile(`(?s)<!--.*?-->`)
	svgTag       = regexp.MustCompile(`<(/?)([^\s/>]+)([^>]*)>`)
	svgAttrs     = regexp.MustCompile(`^(\s+[A-Za-z_:][\w:.-]*\s*=\s*("[^"]*"|'[^']*'))*\s*/?\s*$`)
	svgAttr      = regexp.MustCompile(`([A-Za-z_:][\w:.-]*)\s*=\s*("[^"]*"|'[^']*')`)
	svgEntity    = regexp.MustCompile(`&(?:amp|lt|gt|quot|apos);`)
	svgLocalRef  = regexp.MustCompile(`^#[A-Za-z_][\w-]*$`)
	svgURL       = regexp.MustCompile(`url\(`)
	svgLocalURLs = regexp.MustCompile(`^(?:[^u]|u[^r]|ur[^l]|url[^(]|url\(#[A-Za-z_][\w-]*\))*$`)
)

var svgElements = setOf("svg", "g", "defs", "title", "desc", "rect", "circle", "ellipse", "line", "polyline", "polygon", "path", "text", "tspan", "marker", "use", "linearGradient", "radialGradient", "stop", "clipPath", "symbol")

var svgAttributes = setOf("id", "class", "viewBox", "width", "height", "x", "y", "x1", "y1", "x2", "y2", "cx", "cy", "r", "rx", "ry", "dx", "dy", "d", "points", "transform",
	"fill", "fill-opacity", "stroke", "stroke-width", "stroke-dasharray", "stroke-linecap", "stroke-linejoin", "stroke-opacity", "opacity",
	"font-size", "font-weight", "font-family", "letter-spacing", "text-anchor", "dominant-baseline",
	"role", "aria-label", "aria-labelledby", "aria-hidden", "focusable", "xmlns", "xmlns:xlink", "version", "preserveAspectRatio",
	"marker-start", "marker-mid", "marker-end", "markerWidth", "markerHeight", "markerUnits", "refX", "refY", "orient",
	"offset", "stop-color", "stop-opacity", "gradientUnits", "clip-path", "clipPathUnits", "href", "xlink:href")

func setOf(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// svgProblem returns why an SVG may not be inlined, or "" if it may.
func svgProblem(svg string) string {
	body := svgComment.ReplaceAllString(svgProlog.ReplaceAllString(svg, ""), "")
	if strings.Contains(body, "<!") {
		return "carries a DOCTYPE, CDATA or entity declaration"
	}
	if amps := strings.Count(body, "&"); amps != len(svgEntity.FindAllString(body, -1)) {
		return "carries a character reference other than &amp; &lt; &gt; &quot; &apos;"
	}
	tags := svgTag.FindAllStringSubmatch(body, -1)
	if strings.Count(body, "<") != len(tags) {
		return "carries a < that does not open a tag"
	}
	for _, m := range tags {
		name, attrs := m[2], m[3]
		if !svgElements[name] {
			return fmt.Sprintf("carries a <%s> element, which is not on the allowed list", name)
		}
		if m[1] == "/" {
			if strings.TrimSpace(attrs) != "" {
				return fmt.Sprintf("carries a malformed </%s>", name)
			}
			continue
		}
		if !svgAttrs.MatchString(attrs) {
			return fmt.Sprintf("carries an unquoted or malformed attribute on <%s>", name)
		}
		for _, a := range svgAttr.FindAllStringSubmatch(attrs, -1) {
			key, val := a[1], a[2][1:len(a[2])-1]
			if !svgAttributes[key] {
				return fmt.Sprintf("carries a %s attribute, which is not on the allowed list", key)
			}
			if (key == "href" || key == "xlink:href") && !svgLocalRef.MatchString(val) {
				return fmt.Sprintf("carries %s=%q; only links to #ids in the same SVG are allowed", key, val)
			}
			if svgURL.MatchString(val) && !svgLocalURLs.MatchString(val) {
				return fmt.Sprintf("carries %s=%q; url() may only point to #ids in the same SVG", key, val)
			}
		}
	}
	return ""
}

// UnclosedFence reports the 1-based line of a fence that is opened and
// never closed. Markdown renders such a fence to the end of the page,
// swallowing everything after it, and the page parser records only
// closed fences, so the other gates would never see it.
func UnclosedFence(body string) (int, bool) {
	open, mark := 0, ""
	for i, line := range strings.Split(body, "\n") {
		m, _, ok := fenceDelim(strings.TrimSpace(line))
		if !ok {
			continue
		}
		if open == 0 {
			open, mark = i+1, m
		} else if sameFence(m, mark) {
			open, mark = 0, ""
		}
	}
	return open, open != 0
}

// ParseDiagramFence parses the body of a diagram or stepper fence.
func ParseDiagramFence(kind, body string) (Diagram, error) {
	d := Diagram{Kind: kind}
	lines := strings.Split(strings.TrimSpace(body), "\n")
	var cur *Figure
	var caption []string
	flush := func() error {
		if cur == nil {
			return nil
		}
		cur.Caption = strings.Join(strings.Fields(strings.Join(caption, " ")), " ")
		if cur.Caption == "" {
			return fmt.Errorf("%s has no caption", cur.File)
		}
		d.Frames = append(d.Frames, *cur)
		cur, caption = nil, nil
		return nil
	}
	start := func(key, line string) error {
		name := strings.TrimSpace(strings.TrimPrefix(line, key))
		if !diagramFile.MatchString(name) {
			return fmt.Errorf("%q is not a diagram file name (lower case letters, digits and hyphens, ending .svg)", name)
		}
		if err := flush(); err != nil {
			return err
		}
		cur = &Figure{File: name}
		return nil
	}
	switch kind {
	case "diagram":
		if len(lines) == 0 || !strings.HasPrefix(lines[0], "file:") {
			return d, errors.New("a diagram fence starts with a file: line")
		}
		if err := start("file:", lines[0]); err != nil {
			return d, err
		}
		caption = lines[1:]
		if err := flush(); err != nil {
			return d, err
		}
	case "stepper":
		if len(lines) == 0 || !strings.HasPrefix(lines[0], "title:") {
			return d, errors.New("a stepper fence starts with a title: line")
		}
		d.Title = strings.TrimSpace(strings.TrimPrefix(lines[0], "title:"))
		if d.Title == "" {
			return d, errors.New("the stepper's title is empty")
		}
		for _, line := range lines[1:] {
			if strings.HasPrefix(line, "frame:") {
				if err := start("frame:", line); err != nil {
					return d, err
				}
				continue
			}
			if cur == nil {
				if strings.TrimSpace(line) != "" {
					return d, errors.New("text before the first frame: line")
				}
				continue
			}
			caption = append(caption, line)
		}
		if err := flush(); err != nil {
			return d, err
		}
		if len(d.Frames) < 2 {
			return d, fmt.Errorf("a stepper needs at least 2 frames, this one has %d", len(d.Frames))
		}
	default:
		return d, fmt.Errorf("%q is not a diagram kind", kind)
	}
	return d, nil
}

// CheckDiagrams parses every diagram and stepper fence in the site and
// checks each SVG it names exists under dir and is inert. Each problem
// names the page and the fence's line. A missing dir is treated as empty.
func CheckDiagrams(site *Site, dir string) []string {
	var problems []string
	checked := map[string]string{}
	for _, p := range site.Pages() {
		if line, ok := UnclosedFence(p.Body); ok {
			problems = append(problems, fmt.Sprintf("%s:%d: a fence is never closed, so the rest of the page renders as code", p.Slug, line))
		}
		for _, f := range p.Fences {
			if f.Lang != "diagram" && f.Lang != "stepper" {
				continue
			}
			where := fmt.Sprintf("%s:%d", p.Slug, f.Line)
			d, err := ParseDiagramFence(f.Lang, f.Body)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", where, err))
				continue
			}
			for _, fr := range d.Frames {
				verdict, seen := checked[fr.File]
				if !seen {
					verdict = checkSVG(filepath.Join(dir, fr.File))
					checked[fr.File] = verdict
				}
				if verdict != "" {
					problems = append(problems, fmt.Sprintf("%s: %s %s", where, fr.File, verdict))
				}
			}
		}
	}
	return problems
}

func checkSVG(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "does not exist in docs/site/diagrams"
	}
	if why := svgProblem(string(raw)); why != "" {
		return why + " (an inlined SVG may hold only drawing elements and attributes)"
	}
	return ""
}
