// Package edgerules is the grammar, validation and matching for an app's
// edge rules: request headers the app reserves for itself, which the edge
// strips from every visitor request, and private paths, which the edge
// answers 404 for (amadan discussion #1689).
//
// The setting is one bucket object per app, at Key(acct, app). The console
// checks it with Valid at set time, and the host checks it again with Parse
// at read time, because the console is not the only possible writer.
package edgerules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/textproto"
	"path"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/controlname"
)

const (
	// Schema is the only body schema this package reads or writes.
	Schema = 1
	// MaxHeaders and MaxPaths cap the two lists.
	MaxHeaders = 32
	MaxPaths   = 16
	// MaxEntryBytes caps each entry, the trailing * included.
	MaxEntryBytes = 128
	// MinPrefixLen is the fewest characters a header prefix needs before
	// its trailing *.
	MinPrefixLen = 4
)

// fileName is the object's name under the app's prefix.
const fileName = "edge-rules.json"

// ErrSchema is Parse's answer for a body whose schema is not Schema.
var ErrSchema = errors.New("edgerules: unsupported schema")

// Rules is the object's body: {"schema":1,"headers":[...],"paths":[...]},
// with "cdn_client_ip":true when the app keeps its CDN's address headers.
//
// A header entry is an HTTP token. A trailing * makes it a prefix. A path
// entry starts with /, is not / alone, and equals its own path.Clean.
//
// CDNClientIP is the app's opt-in (#1791) to receive CF-Connecting-IP and
// True-Client-IP, which the edge otherwise removes with every other header
// that claims a visitor's address (internal/clientip). It is omitted while
// false, so the stored object of an app that never turns it on is
// byte-for-byte what a box from before the field parses (Parse is strict).
type Rules struct {
	Schema      int      `json:"schema"`
	Headers     []string `json:"headers"`
	Paths       []string `json:"paths"`
	CDNClientIP bool     `json:"cdn_client_ip,omitempty"`
}

// Empty reports whether r sets nothing: no list entry and the CDN headers
// off. An empty object reads the same as an absent one.
func (r Rules) Empty() bool { return len(r.Headers) == 0 && len(r.Paths) == 0 && !r.CDNClientIP }

// Key is the app's edge-rules object, release.AppPrefix(acct, app) +
// "edge-rules.json" (TestKeyIsUnderTheAppPrefix pins the two together;
// spelled out so this package does not import internal/release). It sits
// under the app's change scope, so a write bumps the app's generation.
func Key(acct, app string) string { return "apps/" + acct + "/" + app + "/" + fileName }

// KeyFor is the inverse of Key: it answers the account and app for an
// edge-rules key, and ok=false for any other key.
func KeyFor(key string) (acct, app string, ok bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 4 || parts[0] != "apps" || parts[1] == "" || parts[3] != fileName || !controlname.ValidApp(parts[2]) {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// Headers an app may not reserve. Stripping one would break the app's own
// traffic (framing and hop-by-hop headers, framingNames) or a header the
// platform sets (platformNames and protectedPrefixes). Each refusal says
// which of the two it is. The lists are folded: lower case, with _ as -.
//
// framingNames also holds the two request headers the edge itself writes
// on requests it builds, which stripping could not keep from the app:
// Accept-Encoding (asset fills and held-stream legs set identity, and Go's
// transport adds gzip to a request that has none) and Last-Event-ID (a
// held stream's reopened leg carries the stream's cursor). Every other
// header the edge or its transports set on an upstream request falls under
// a protected prefix or name (X-Carlos-Hop*, Carlos-Link-App,
// X-Forwarded-*, ...) or is already a framing name (TE, Connection).
var (
	framingNames = []string{
		"host", "content-length", "content-type", "transfer-encoding",
		"connection", "upgrade", "te", "trailer",
		"accept-encoding", "last-event-id",
	}
	platformNames = []string{"forwarded", "x-real-ip"}
	// X-Carlos- covers geoip's X-Carlos-Geo-* headers.
	protectedPrefixes = []string{"x-forwarded-", "carlos-", "x-carlos-"}
)

// foldHeader is the spelling header matching compares: lower case, with _
// folded to -, because CGI, Rack and WSGI read both spellings as the same
// key (stripVisitorHeaders in internal/edge does the same).
func foldHeader(s string) string { return strings.ToLower(strings.ReplaceAll(s, "_", "-")) }

// Valid's refusals, in the words Paul approved (copy record
// docs/superpowers/plans/2026-12-04-edge-reserved-rules-copy.md, ER-11 to
// ER-21), each named by its copy-review id. The console sends them to the
// CLI as they are, so they are the owner's words, not a log's. refusal
// fills the {entry} and {clean} words.
const (
	// api.reserved.platformHeader
	msgPlatformHeader = "{entry}: the platform sets this header itself, so an app cannot reserve it"
	// api.reserved.framingHeader
	msgFramingHeader = "{entry}: requests need this header to work, so an app cannot reserve it"
	// api.reserved.shortPrefix
	msgShortPrefix = "{entry}: a header ending in * needs at least 4 characters before the *"
	// api.reserved.notHeader
	msgNotHeader = "{entry}: not a header name (letters, digits and - only)"
	// api.reserved.tooLong
	msgTooLong = "{entry}: longer than 128 characters"
	// api.reserved.duplicate
	msgDuplicate = "{entry}: listed twice"
	// api.reserved.tooManyHeaders
	msgTooManyHeaders = "at most 32 reserved headers per app"
	// api.reserved.tooManyPaths
	msgTooManyPaths = "at most 16 private paths per app"
	// api.reserved.pathSlash
	msgPathSlash = "{entry}: a private path starts with /"
	// api.reserved.pathRoot
	msgPathRoot = "/: that would close the whole app to visitors"
	// api.reserved.pathClean
	msgPathClean = "{entry}: write it as {clean}"
)

// refusal is text with its {entry} (and {clean}) words filled in one pass,
// so an entry that itself holds "{clean}" is shown as typed.
func refusal(text, entry string, clean ...string) error {
	pairs := []string{"{entry}", entry}
	if len(clean) > 0 {
		pairs = append(pairs, "{clean}", clean[0])
	}
	return errors.New(strings.NewReplacer(pairs...).Replace(text))
}

// Valid checks r against the grammar and the limits. Its error names the
// offending entry, in the approved words above. It does not look at Schema:
// Parse checks that, and Normalize sets it.
func Valid(r Rules) error {
	if len(r.Headers) > MaxHeaders {
		return errors.New(msgTooManyHeaders)
	}
	if len(r.Paths) > MaxPaths {
		return errors.New(msgTooManyPaths)
	}
	seen := make(map[string]bool, len(r.Headers))
	for _, h := range r.Headers {
		if err := validHeader(h); err != nil {
			return err
		}
		f := foldHeader(h)
		if seen[f] {
			return refusal(msgDuplicate, h)
		}
		seen[f] = true
	}
	seen = make(map[string]bool, len(r.Paths))
	for _, p := range r.Paths {
		if err := validPath(p); err != nil {
			return err
		}
		f := strings.ToLower(p)
		if seen[f] {
			return refusal(msgDuplicate, p)
		}
		seen[f] = true
	}
	return nil
}

// validHeader refuses a header entry. An empty entry is not a header name
// (no approved sentence says "empty"), and a * anywhere but the end makes
// the name not a token.
func validHeader(h string) error {
	if h == "" {
		return refusal(msgNotHeader, h)
	}
	if len(h) > MaxEntryBytes {
		return refusal(msgTooLong, h)
	}
	name, prefix := strings.CutSuffix(h, "*")
	if prefix && len(name) < MinPrefixLen {
		return refusal(msgShortPrefix, h)
	}
	if !isToken(name) {
		return refusal(msgNotHeader, h)
	}
	f := foldHeader(name)
	for _, p := range framingNames {
		if f == p || (prefix && strings.HasPrefix(p, f)) {
			return refusal(msgFramingHeader, h)
		}
	}
	for _, p := range platformNames {
		if f == p || (prefix && strings.HasPrefix(p, f)) {
			return refusal(msgPlatformHeader, h)
		}
	}
	for _, p := range protectedPrefixes {
		// Either way round: the entry falls under a platform prefix, or a
		// prefix entry covers the platform prefix.
		if strings.HasPrefix(f, p) || (prefix && strings.HasPrefix(p, f)) {
			return refusal(msgPlatformHeader, h)
		}
	}
	return nil
}

// isToken reports whether s is an RFC 9110 token, with no * in it: a * is
// only allowed as the trailing prefix mark, which the caller has cut.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("!#$%&'+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// validPath refuses a path entry. An empty entry does not start with /. A
// control byte has no sentence of its own: the clean form offered drops it.
func validPath(p string) error {
	if p == "" {
		return refusal(msgPathSlash, p)
	}
	if len(p) > MaxEntryBytes {
		return refusal(msgTooLong, p)
	}
	if !strings.HasPrefix(p, "/") {
		return refusal(msgPathSlash, p)
	}
	if p == "/" {
		return errors.New(msgPathRoot)
	}
	if c := dropControls(p); c != p {
		return refusal(msgPathClean, p, path.Clean(c))
	}
	if c := path.Clean(p); c != p {
		return refusal(msgPathClean, p, c)
	}
	return nil
}

// dropControls is p without its ASCII control bytes (below space, and DEL),
// every other byte kept as it is.
func dropControls(p string) string {
	b := make([]byte, 0, len(p))
	for i := 0; i < len(p); i++ {
		if c := p[i]; c >= 0x20 && c != 0x7f {
			b = append(b, c)
		}
	}
	return string(b)
}

// Normalize is the stored form of r: header case canonical (a trailing *
// kept), paths lower-cased, Schema set. The lists come back non-nil, so an
// empty setting marshals as [] rather than null.
func Normalize(r Rules) Rules {
	out := Rules{Schema: Schema, Headers: make([]string, 0, len(r.Headers)), Paths: make([]string, 0, len(r.Paths)), CDNClientIP: r.CDNClientIP}
	for _, h := range r.Headers {
		name, prefix := strings.CutSuffix(h, "*")
		name = textproto.CanonicalMIMEHeaderKey(name)
		if prefix {
			name += "*"
		}
		out.Headers = append(out.Headers, name)
	}
	for _, p := range r.Paths {
		out.Paths = append(out.Paths, strings.ToLower(p))
	}
	return out
}

// NormalizeValid is Normalize(r) when that stored form is itself Valid,
// and Valid's error when it is not. Lower-casing can lengthen a path entry
// (some Unicode lower cases take more bytes), so rules valid as written can
// be invalid as stored. Check the exact form you are about to store.
func NormalizeValid(r Rules) (Rules, error) {
	n := Normalize(r)
	if err := Valid(n); err != nil {
		return Rules{}, err
	}
	return n, nil
}

// Parse reads an object body. It decodes strictly: a field Rules does not
// have is an error (a misspelt list must not read as an empty one, lifting
// the rules it meant to set), and so is anything after the one JSON value.
// A schema other than Schema is ErrSchema; a body that breaks the grammar
// is Valid's error. {"schema":1} alone is the empty rules.
func Parse(body []byte) (Rules, error) {
	var r Rules
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Rules{}, fmt.Errorf("edgerules: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Rules{}, errors.New("edgerules: more than one JSON value")
	}
	if r.Schema != Schema {
		return Rules{}, fmt.Errorf("%w: %d", ErrSchema, r.Schema)
	}
	if err := Valid(r); err != nil {
		return Rules{}, err
	}
	return r, nil
}

// Matcher is compiled Rules, for the edge's request path. A nil *Matcher
// matches nothing.
type Matcher struct {
	names    map[string]bool // folded exact header names
	prefixes []string        // folded header prefixes, * cut
	paths    []string        // lower-cased path prefixes
	cdn      bool            // Rules.CDNClientIP
}

// Compile builds the Matcher for r. r must already be Valid.
func Compile(r Rules) *Matcher {
	m := &Matcher{names: make(map[string]bool, len(r.Headers)), cdn: r.CDNClientIP}
	for _, h := range r.Headers {
		if name, prefix := strings.CutSuffix(h, "*"); prefix {
			m.prefixes = append(m.prefixes, foldHeader(name))
		} else {
			m.names[foldHeader(h)] = true
		}
	}
	for _, p := range r.Paths {
		m.paths = append(m.paths, strings.ToLower(p))
	}
	return m
}

// Equal reports whether m and o enforce the same rules, entry for entry in
// the same order. Two nil matchers are equal; nil (no rules applied) and a
// compiled empty rule set are not.
func (m *Matcher) Equal(o *Matcher) bool {
	if m == nil || o == nil {
		return m == o
	}
	return maps.Equal(m.names, o.names) && slices.Equal(m.prefixes, o.prefixes) && slices.Equal(m.paths, o.paths) && m.cdn == o.cdn
}

// KeepsCDNClientIP reports whether the app opted in to CF-Connecting-IP
// and True-Client-IP (Rules.CDNClientIP). A nil m does not.
func (m *Matcher) KeepsCDNClientIP() bool { return m != nil && m.cdn }

// Empty reports whether m sets nothing: no header, no path and the CDN
// opt-in off. An app with the opt-in is not empty, so, like an app with
// rules, it is never held and never served from the far cache: those
// deliveries outlive the admission that decided the request's headers
// (#1791 R1). A nil m is empty.
func (m *Matcher) Empty() bool {
	return m == nil || len(m.names) == 0 && len(m.prefixes) == 0 && len(m.paths) == 0 && !m.cdn
}

// StripHeaders deletes every key in h that a header entry matches, folding
// case and _ to -. It works on raw maps too (a request's Trailer), whose
// keys need not be canonical.
func (m *Matcher) StripHeaders(h http.Header) {
	if m == nil || (len(m.names) == 0 && len(m.prefixes) == 0) {
		return
	}
	for key := range h {
		f := foldHeader(key)
		if m.names[f] {
			delete(h, key)
			continue
		}
		for _, p := range m.prefixes {
			if strings.HasPrefix(f, p) {
				delete(h, key)
				break
			}
		}
	}
}

// PrivatePath reports whether urlPath (a request's decoded URL.Path) falls
// under a path entry. It matches the cleaned, lower-cased path at a /
// boundary, so /__internal covers /__internal/x but not /__internals.
func (m *Matcher) PrivatePath(urlPath string) bool {
	if m == nil || len(m.paths) == 0 {
		return false
	}
	p := strings.ToLower(path.Clean("/" + urlPath))
	for _, pre := range m.paths {
		if p == pre || strings.HasPrefix(p, pre+"/") {
			return true
		}
	}
	return false
}
