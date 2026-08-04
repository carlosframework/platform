// Package leakscan is the fail-closed post-build verifier (spec §6.2's "the
// tool re-scans its own output with the identical detector set and refuses to
// emit the corpus on any surviving hit", §6.5). It deliberately does NOT import
// internal/ledger/prompts/redact, and independence_test.go proves it over the
// real build graph.
//
// A verifier that shares the redactor's rules cannot catch what a rule couldn't
// match — Eleven's own source records a personal string that leaked three times
// for exactly that reason. So this package re-implements the same IDEA with a
// wider net and a different algorithm: its job is to refuse, and a false
// positive costs one build while a false negative is public forever.
//
// The four independences, and where each one lives:
//
//	(a) separate package, no import edge   — independence_test.go
//	(b) a looser SUPERSET rule set         — rules.go (each widening is commented
//	                                         against the redactor floor it beats)
//	(c) a different algorithm for the
//	    shared idea: Shannon entropy over
//	    a sliding window, not a charset
//	    run plus a class test              — entropy.go
//	(d) both representations scanned:
//	    decoded strings AND raw bytes      — Scan, below
//
// It is a leaf package on purpose. Everything it needs about the contributor's
// budget, the CLAUDE.local.md sentinels and the crown-jewel list arrives as
// plain strings in Config, so nothing about how the corpus was produced can
// reach the thing that judges it.
package leakscan

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Hit is one finding: what tripped, and where. Path is a JSON pointer-ish
// trail; Excerpt is a masked window, never the secret itself — a verifier that
// prints the credential to the terminal is its own leak.
type Hit struct {
	Rule    string
	File    string
	Path    string
	Excerpt string
}

// Literals are exact substrings this scan refuses outright: every personal-file
// entry, every CLAUDE.local.md sentinel, every crown-jewel term. Literals need
// no pattern to match themselves, which is precisely the class the redactor's
// pattern rules can miss — a personal entry containing a regex metacharacter
// compiles to a pattern that cannot match its own text.
//
// Sentinels are the CLAUDE.local.md phrases. They are scanned identically to
// Literals and kept as a separate field only so a hit can name which list it
// came from; the operator's remedy differs.
type Config struct {
	Literals  []string
	Sentinels []string
}

const (
	// RawPath marks a hit found in the raw serialized bytes rather than at a
	// decoded position. It is not a JSON pointer because the byte that tripped
	// may not be inside any decodable value at all — which is the point.
	RawPath = "#raw"

	// KeySuffix marks a hit found in an object KEY rather than a value. Tool
	// output serialises hostname→stats maps and the like; a key is content.
	KeySuffix = "#key"

	// ExcerptRunes is the masked window's cap. Spec: "a masked 24-char window".
	ExcerptRunes = 24
)

// KnownCategories is the published redaction vocabulary — spec §6.2's eleven
// detector categories plus §6.3's personal and session-withheld and CARLOS's
// crown-jewel. A ⟦redacted: …⟧ marker naming anything else was not written by
// the redactor, so something forged one.
//
// This list is DUPLICATED from the redactor on purpose: leakscan may not import
// it. The duplication fails CLOSED — a category added there and forgotten here
// turns every corpus carrying it into a refusal, which costs a build. The
// opposite mistake would cost a leak.
func KnownCategories() []string {
	return []string{
		"personal",
		"claude-local-md",
		"private-key",
		"binary-payload",
		"api-key",
		"jwt",
		"url-token",
		"email",
		"auth-header",
		"env-secret",
		"kv-secret",
		"high-entropy",
		"session-withheld",
		"crown-jewel",
	}
}

var knownCategory = func() map[string]bool {
	m := make(map[string]bool)
	for _, c := range KnownCategories() {
		m[c] = true
	}
	return m
}()

// Scan checks one finished corpus file BOTH ways: decoded (so escape sequences
// don't manufacture matches, symmetric with how the redactor walked the
// strings) and raw (so material the decoder never hands back — a duplicate JSON
// key, bytes trailing a complete value, a file that does not parse at all — is
// still checked against the literal set). Markers are blanked to a single space
// first, so a redacted value must leave nothing behind that still detects, and
// a marker can never join two innocent runs into a match.
//
// Blanking to a SPACE rather than to nothing is load-bearing twice over: it
// breaks the runs the entropy and base64 rules scan, and it breaks the
// non-space value classes the env-secret, url-token and auth-header rules
// require — so a correctly redacted corpus reads clean.
func Scan(cfg Config, name string, data []byte) []Hit {
	out := &hits{}
	blanked, forged := blankMarkers(string(data))
	for _, cat := range forged {
		out.add(Hit{Rule: "unknown-marker", File: name, Path: RawPath, Excerpt: mask(cat)})
	}

	// The raw pass runs whatever the file's shape turns out to be.
	for _, f := range literalFindings(cfg, blanked) {
		out.add(Hit{Rule: f.rule, File: name, Path: RawPath, Excerpt: mask(f.text)})
	}

	docs, err := decode(data)
	if err != nil {
		// A staged file the scanner cannot decode is a refusal on its own — but
		// refusing on the parse error alone would leave the bytes unscanned, and
		// a truncated file is exactly where a half-written secret sits.
		out.add(Hit{Rule: "unparseable", File: name, Path: rawPathAt(err), Excerpt: ""})
		for _, f := range allFindings(cfg, blanked) {
			out.add(Hit{Rule: f.rule, File: name, Path: RawPath, Excerpt: mask(f.text)})
		}
		return out.list
	}
	for _, d := range docs {
		walk(cfg, name, d.path, d.value, out)
	}
	return out.list
}

// ScanDir scans every file in a staged corpus directory, recursively. Any hit
// at all is a refusal — there is no threshold and no allowlist. Everything is
// scanned, including files the build did not expect to be there: a staging
// directory is not a place to keep notes.
func ScanDir(cfg Config, dir string) ([]Hit, error) {
	var all []Hit
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		all = append(all, Scan(cfg, filepath.ToSlash(rel), b)...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return all, nil
}

// String renders a hit for an operator's terminal. It carries the rule, the
// file and the path and the MASKED excerpt, and never the matched bytes.
func (h Hit) String() string {
	return fmt.Sprintf("%s: %s at %s (%s)", h.File, h.Rule, h.Path, h.Excerpt)
}

// ---------------------------------------------------------------- markers

// blankMarkers replaces every well-formed ⟦redacted: <category>⟧ with a single
// space and returns the categories that are not in the published vocabulary.
//
// Anything marker-SHAPED that this does not match — a missing space, a stray
// ⟦redacted with no terminator — is reported too. The only ways such a string
// reaches a staged corpus are forgery and a bug in the redactor, and both are
// reasons to stop the build.
func blankMarkers(s string) (string, []string) {
	var forged []string
	out := reMarker.ReplaceAllStringFunc(s, func(m string) string {
		cat := reMarker.FindStringSubmatch(m)[1]
		if !knownCategory[cat] {
			forged = append(forged, cat)
		}
		return " "
	})
	if strings.Contains(out, markerOpen) {
		forged = append(forged, "malformed marker")
	}
	return out, forged
}

// ---------------------------------------------------------------- decoding

type doc struct {
	path  string
	value any
}

// decode reads the corpus's two real shapes — one JSON document per file
// (index.json, the manifest, a prompts shard) and one JSON object per line
// (<session>.jsonl) — and nothing else. A file that is neither is unparseable,
// which is a refusal.
func decode(data []byte) ([]doc, error) {
	var whole any
	if err := json.Unmarshal(data, &whole); err == nil {
		return []doc{{path: "", value: whole}}, nil
	}
	var docs []doc
	var seen bool
	for i, ln := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		var v any
		if err := json.Unmarshal([]byte(ln), &v); err != nil {
			// The wrapped *json.SyntaxError carries an offset relative to THIS
			// LINE, which rawPathAt would print as if it were a file offset. The
			// line number is what the operator can act on, so it replaces it.
			return nil, positionErr{where: "line=" + strconv.Itoa(i+1)}
		}
		seen = true
		docs = append(docs, doc{path: "/" + strconv.Itoa(i), value: v})
	}
	if !seen {
		// An empty (or whitespace-only) staged file carries nothing to leak.
		return nil, nil
	}
	return docs, nil
}

// positionErr carries WHERE a file failed to decode and nothing about what was
// there. A decoder's own message quotes the offending character, and a staged
// corpus file is the last place to start echoing bytes into a terminal.
type positionErr struct{ where string }

func (e positionErr) Error() string { return "does not decode at " + e.where }

// rawPathAt names the position of a decode failure. A position is position, not
// content, so it is safe to print. Every failure decode reports comes from the
// line loop — a whole-file document that does not parse is retried as a single
// line and fails there — so a line number is always what there is to say.
func rawPathAt(err error) string {
	var pos positionErr
	if errors.As(err, &pos) {
		return RawPath + ":" + pos.where
	}
	return RawPath
}

// ---------------------------------------------------------------- walking

func walk(cfg Config, name, path string, v any, out *hits) {
	switch t := v.(type) {
	case string:
		for _, f := range scanString(cfg, t) {
			out.add(Hit{Rule: f.rule, File: name, Path: path, Excerpt: mask(f.text)})
		}
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			kf := scanString(cfg, k)
			// A key that is itself secret material must not be echoed into the
			// path, which the operator's terminal prints.
			seg := escapeSegment(k)
			if len(kf) > 0 {
				seg = mask(k)
			}
			for _, f := range kf {
				out.add(Hit{Rule: f.rule, File: name, Path: path + "/" + seg + KeySuffix, Excerpt: mask(f.text)})
			}
			walk(cfg, name, path+"/"+seg, t[k], out)
		}
	case []any:
		for i, e := range t {
			walk(cfg, name, path+"/"+strconv.Itoa(i), e, out)
		}
	}
}

// scanString blanks the decoded string's markers and then runs every rule over
// what is left.
//
// The markers have to be blanked HERE as well as over the raw bytes: the walk
// decodes the original file, so a marker the raw pass blanked is still present
// in the string the decoder hands back. A forged category found this way is
// reported at its decoded path, which is where it can actually be found — and
// it is how a \u-escaped forgery, invisible in the raw bytes, is still caught.
func scanString(cfg Config, s string) []finding {
	blanked, forged := blankMarkers(s)
	out := make([]finding, 0, len(forged))
	for _, cat := range forged {
		out = append(out, finding{"unknown-marker", cat})
	}
	return append(out, allFindings(cfg, blanked)...)
}

// escapeSegment is RFC 6901's pointer escaping, so a key containing a slash
// cannot be read as two path segments.
func escapeSegment(k string) string {
	k = strings.ReplaceAll(k, "~", "~0")
	k = strings.ReplaceAll(k, "/", "~1")
	if len([]rune(k)) > 64 {
		k = string([]rune(k)[:64]) + "…"
	}
	return k
}

// ---------------------------------------------------------------- output

// mask renders the SHAPE of matched text and never its content: every letter
// becomes A or a, every digit 0, everything else a dot. It is capped at
// ExcerptRunes. The shape is enough to recognise a finding across two runs and
// to tell a key from a token; the operator finds the actual bytes with Path,
// in the staged file, which is still on disk precisely so they can.
func mask(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n == ExcerptRunes {
			break
		}
		switch {
		case unicode.IsUpper(r):
			b.WriteByte('A')
		case unicode.IsLower(r):
			b.WriteByte('a')
		case unicode.IsDigit(r):
			b.WriteByte('0')
		default:
			b.WriteByte('.')
		}
		n++
	}
	return b.String()
}

// hits collects findings, one per rule per path. A refusal needs one, and a
// scanner that prints the same rule two hundred times for one base64 blob is a
// scanner an operator stops reading.
type hits struct {
	list []Hit
	seen map[string]bool
}

func (h *hits) add(x Hit) {
	if h.seen == nil {
		h.seen = make(map[string]bool)
	}
	k := x.Rule + "\x00" + x.File + "\x00" + x.Path
	if h.seen[k] {
		return
	}
	h.seen[k] = true
	h.list = append(h.list, x)
}
