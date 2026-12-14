package imageurl

import (
	"net/http"
	"strings"
)

// Class is a variant's format class (spec §6, §7): the output format a
// request resolves to, and one part of the variant's cache key. An explicit
// f is its own class; f=auto resolves from Accept alone to avif, webp or
// legacy (JPEG, or PNG when the source has transparency, chosen by the
// engine).
type Class string

// The format classes.
const (
	ClassAVIF   Class = "avif"
	ClassWebP   Class = "webp"
	ClassJPEG   Class = "jpeg"
	ClassPNG    Class = "png"
	ClassLegacy Class = "legacy"
)

// FormatClass resolves a request's format class (§7). An explicit F is its
// own class whatever Accept says. Otherwise AVIF when the engine met the
// spike's AVIF bar (avifOK) and the request accepts image/avif, else WebP
// when it accepts image/webp, else legacy.
func FormatClass(o Options, h http.Header, avifOK bool) Class {
	if o.F != "" {
		return Class(o.F)
	}
	if avifOK && Acceptable(h, "image/avif") {
		return ClassAVIF
	}
	if Acceptable(h, "image/webp") {
		return ClassWebP
	}
	return ClassLegacy
}

// Acceptable reports whether a request's Accept header accepts mediaType, a
// lowercase "type/subtype" such as "image/avif" (§7, RFC 9110 §12.4.2 and
// §12.5.1).
//
// Media ranges are read across every Accept line. The format is acceptable
// when its most specific matching range ("type/subtype", else "type/*", else
// "*/*") has a q above zero. A request with no Accept line accepts
// everything; one whose ranges do not match accepts nothing.
//
// Two departures from a full RFC reading, both deliberate: parameters other
// than q are ignored rather than adding specificity, and a range whose q is
// not a valid qvalue is ignored entirely rather than read as q=1, so a
// malformed exclusion can never turn into an acceptance. Among equally
// specific ranges for the same type, the first one counts.
func Acceptable(h http.Header, mediaType string) bool {
	lines := h.Values("Accept")
	if len(lines) == 0 {
		return true
	}
	typ, _, ok := strings.Cut(mediaType, "/")
	if !ok {
		return false
	}
	const (
		none = iota
		anyWild
		typeWild
		exact
	)
	best, bestQ := none, false
	for _, line := range lines {
		for _, part := range strings.Split(line, ",") {
			rng, params, _ := strings.Cut(strings.TrimSpace(part), ";")
			rt, rs, ok := strings.Cut(strings.ToLower(strings.TrimSpace(rng)), "/")
			if !ok || rt == "" || rs == "" {
				continue
			}
			var spec int
			switch {
			case rt+"/"+rs == mediaType:
				spec = exact
			case rt == typ && rs == "*":
				spec = typeWild
			case rt == "*" && rs == "*":
				spec = anyWild
			default:
				continue
			}
			q, valid := rangeQ(params)
			if !valid || spec <= best {
				continue
			}
			best, bestQ = spec, q
		}
	}
	return bestQ
}

// rangeQ reads one media range's parameters and reports whether its q is
// above zero, and whether the parameters were valid. An absent q is q=1.
// A q that is not an RFC 9110 qvalue ("0" ["." 0*3DIGIT] / "1" ["."
// 0*3"0"]) makes the whole range invalid.
func rangeQ(params string) (positive, valid bool) {
	if strings.TrimSpace(params) == "" {
		return true, true
	}
	positive, valid = true, true
	for _, p := range strings.Split(params, ";") {
		name, val, _ := strings.Cut(strings.TrimSpace(p), "=")
		if !strings.EqualFold(strings.TrimSpace(name), "q") {
			continue
		}
		pos, ok := qvalue(strings.TrimSpace(val))
		if !ok {
			return false, false
		}
		positive = pos
	}
	return positive, valid
}

// qvalue parses an RFC 9110 §12.4.2 qvalue and reports whether it is above
// zero.
func qvalue(v string) (positive, ok bool) {
	if v == "" || len(v) > 5 {
		return false, false
	}
	whole, frac, dotted := strings.Cut(v, ".")
	if dotted && len(frac) > 3 {
		return false, false
	}
	for _, c := range frac {
		if c < '0' || c > '9' {
			return false, false
		}
	}
	switch whole {
	case "1":
		if strings.Trim(frac, "0") != "" {
			return false, false
		}
		return true, true
	case "0":
		return strings.Trim(frac, "0") != "", true
	}
	return false, false
}
