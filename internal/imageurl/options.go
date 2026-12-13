// Package imageurl is the grammar of the edge's image resize URLs:
//
//	/.carlos/img/<options>/<source path>[?<source query>]
//
// It parses and renders the options in their one canonical form (spec §3),
// checks a source path against the asset rule (§3), decides whether a request
// may go unsigned under the declared sizes (§4), and owns the signature (§5)
// and the Accept negotiation behind f=auto (§7).
//
// The package is pure: no I/O, no clocks, no globals that change. The edge
// handler and the CLI both build on it, so a URL the CLI prints is exactly a
// URL the edge accepts.
//
// The spec is docs/superpowers/specs/2026-11-10-edge-image-resize-design.md.
package imageurl

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// Prefix is the path every image resize URL starts with (§3).
const Prefix = "/.carlos/img/"

// Dimension and quality bounds (§3).
const (
	maxDimension = 4096
	maxQuality   = 100
)

// Signature shape (§5): <kid>.<mac>, the kid 8 lowercase base32 characters,
// the mac 16 bytes in unpadded base64url (22 characters).
const (
	kidLen = 8
	macLen = 16
)

// Options are a request's resize options (§3). A zero or "" field is absent,
// which is also how a default is held: Fit is "" (inside) or "cover"; F is
// "" (auto), "avif", "webp", "jpeg" or "png". Sig is the s option, checked
// here only for its shape.
type Options struct {
	W, H, Q int
	Fit, F  string
	Sig     string
}

// SplitURL splits a request URL into its options segment and source path.
// It answers false unless the path was decoded with no percent-encoding to
// preserve (RawPath empty, the asset rule) and starts with Prefix, and unless
// both the options segment and the source are non-empty. The source starts
// with "/". Neither part is validated further: callers use ParseOptions and
// CanonicalSource. The source query is u.RawQuery, untouched.
func SplitURL(u *url.URL) (opts, source string, ok bool) {
	if u == nil || u.RawPath != "" || !strings.HasPrefix(u.Path, Prefix) {
		return "", "", false
	}
	rest := u.Path[len(Prefix):]
	i := strings.IndexByte(rest, '/')
	if i <= 0 {
		return "", "", false
	}
	return rest[:i], rest[i:], true
}

// ParseOptions parses an options segment by the §3 grammar. Anything that is
// not already the canonical form (Canonical) is refused: a key out of order
// or repeated, a default spelled out, a leading zero or a sign. The error is
// a diagnostic for logs and tests, not text for a visitor.
func ParseOptions(seg string) (Options, error) {
	var o Options
	if seg == "" {
		return o, errors.New("imageurl: empty options")
	}
	for _, part := range strings.Split(seg, ",") {
		key, val, found := strings.Cut(part, "=")
		if !found || key == "" || val == "" {
			return Options{}, fmt.Errorf("imageurl: option %q is not key=value", part)
		}
		var err error
		switch key {
		case "w":
			o.W, err = parseInt(val, maxDimension)
		case "h":
			o.H, err = parseInt(val, maxDimension)
		case "q":
			o.Q, err = parseInt(val, maxQuality)
		case "fit":
			switch val {
			case "inside":
				o.Fit = "" // the default; refused below as spelled out
			case "cover":
				o.Fit = val
			default:
				err = fmt.Errorf("unknown fit %q", val)
			}
		case "f":
			switch val {
			case "auto":
				o.F = "" // the default; refused below as spelled out
			case "avif", "webp", "jpeg", "png":
				o.F = val
			default:
				err = fmt.Errorf("unknown format %q", val)
			}
		case "s":
			if !sigShape(val) {
				err = errors.New("signature is not <kid>.<mac>")
			}
			o.Sig = val
		default:
			err = errors.New("unknown option")
		}
		if err != nil {
			return Options{}, fmt.Errorf("imageurl: option %q: %w", key, err)
		}
	}
	if o.W == 0 && o.H == 0 {
		return Options{}, errors.New("imageurl: neither w nor h")
	}
	if o.Fit == "cover" && (o.W == 0 || o.H == 0) {
		return Options{}, errors.New("imageurl: fit=cover without both w and h")
	}
	if c := o.Canonical(); c != seg {
		return Options{}, fmt.Errorf("imageurl: options %q are not canonical (%q)", seg, c)
	}
	return o, nil
}

// parseInt reads a decimal integer from 1 to max, digits only. Leading zeros
// are refused by the canonical comparison in ParseOptions.
func parseInt(s string, max int) (int, error) {
	if len(s) > len(strconv.Itoa(max)) {
		return 0, fmt.Errorf("%q out of range", s)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("%q is not a decimal integer", s)
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, err
	}
	if n < 1 || n > max {
		return 0, fmt.Errorf("%d out of range 1 to %d", n, max)
	}
	return n, nil
}

// sigShape reports whether s is <8 lowercase base32>.<22 base64url>, the mac
// part in its one canonical encoding (16 bytes, unused trailing bits zero), so
// a signature too has exactly one spelling.
func sigShape(s string) bool {
	_, _, ok := parseSig(s)
	return ok
}

// Canonical renders o in the one canonical form: w, h, fit, q, f, s, each
// present only when set, defaults omitted.
func (o Options) Canonical() string {
	s := o.WithoutSig()
	if o.Sig != "" {
		s += ",s=" + o.Sig
	}
	return s
}

// WithoutSig renders o's canonical form without s: the string a signature
// covers (§5) and part of the variant key.
func (o Options) WithoutSig() string {
	var parts []string
	if o.W != 0 {
		parts = append(parts, "w="+strconv.Itoa(o.W))
	}
	if o.H != 0 {
		parts = append(parts, "h="+strconv.Itoa(o.H))
	}
	if o.Fit != "" {
		parts = append(parts, "fit="+o.Fit)
	}
	if o.Q != 0 {
		parts = append(parts, "q="+strconv.Itoa(o.Q))
	}
	if o.F != "" {
		parts = append(parts, "f="+o.F)
	}
	return strings.Join(parts, ",")
}

// CanonicalSource reports whether a source path is canonical by the asset
// rule (§3, asset design §5.1): it starts with "/", holds no "%", and equals
// its own path.Clean with any trailing slash restored. "/" alone is refused:
// a source names something below a declared prefix. Callers have already
// required an empty RawPath (SplitURL).
func CanonicalSource(p string) bool {
	if len(p) < 2 || p[0] != '/' || strings.ContainsRune(p, '%') {
		return false
	}
	c := path.Clean(p)
	if strings.HasSuffix(p, "/") && !strings.HasSuffix(c, "/") {
		c += "/"
	}
	return c == p
}

// UnsignedAllowed reports whether o may be served without a signature under
// the declared sizes (§4 and the plan's spec gap 2): w absent or in sizes; h
// absent, or with w absent in sizes, or with w present equal to w; q and f
// absent. fit is free. No sizes declared: nothing is allowed unsigned. Sig is
// not looked at; whether a present s must verify is the caller's rule.
func UnsignedAllowed(o Options, sizes []int) bool {
	if len(sizes) == 0 || (o.W == 0 && o.H == 0) || o.Q != 0 || o.F != "" {
		return false
	}
	if o.W != 0 && !declared(sizes, o.W) {
		return false
	}
	if o.H != 0 {
		if o.W == 0 {
			return declared(sizes, o.H)
		}
		return o.H == o.W
	}
	return true
}

func declared(sizes []int, n int) bool {
	for _, s := range sizes {
		if s == n {
			return true
		}
	}
	return false
}
