package edge

import (
	"context"
	"net/http"
	"strings"
)

// pageCacheHeader is an app's opt-in to the page cache (edge page cache
// design §4.1): "Carlos-Page-Cache: on", optionally with
// `; ignore-cookies="a,b"` naming cookies that do not change the page. It is
// the app's word to this edge, never the visitor's: every client-boundary
// scrub removes it (clientScrubVocabulary), on every box, whether or not the
// box caches pages.
const pageCacheHeader = "Carlos-Page-Cache"

// pageMark is what a request's final response said in Carlos-Page-Cache.
// Marked: a well-formed opt-in, with Ignore its ignorable cookie names. Bad:
// the header was there but was not one (two lines, an unknown word or
// parameter, a list that does not parse); a Bad mark is not an opt-in, so
// today's rules apply to the response. Neither: no marker.
type pageMark struct {
	Marked bool
	Ignore []string
	Bad    bool
}

// pageMarkKey is the request-context key of a request's holder.
type pageMarkKey struct{}

// withPageMarkHolder returns r with a fresh, empty holder in its context.
// ServeHTTP attaches one to every proxied request to an instance route,
// before the activator or the proxy runs, so the outbound request the proxy
// clones (and the response's Request) carries it to takePageMark.
func withPageMarkHolder(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), pageMarkKey{}, &pageMark{}))
}

// pageMarkOf returns r's holder, or nil when r has none. It is written by
// takePageMark in the proxy's ModifyResponse and read once the proxy has
// returned, on the same request's goroutine.
func pageMarkOf(r *http.Request) *pageMark {
	if r == nil {
		return nil
	}
	m, _ := r.Context().Value(pageMarkKey{}).(*pageMark)
	return m
}

// takePageMark records resp's Carlos-Page-Cache in its request's holder. It
// reads the final response header only: never a trailer (which arrives after
// the response could be judged) and never a 1xx (which never reaches
// ModifyResponse, and is refused here besides). Each final response replaces
// the record, so the holder describes the response that is delivered. With
// no holder it does nothing; the scrub that follows removes the header
// either way.
func takePageMark(resp *http.Response) {
	if resp == nil || resp.StatusCode < 200 {
		return
	}
	m := pageMarkOf(resp.Request)
	if m == nil {
		return
	}
	*m = parsePageMark(resp.Header.Values(pageCacheHeader))
}

// parsePageMark reads the marker's lines. Exactly one line, the word "on",
// then at most one ignore-cookies parameter whose value is a quoted,
// comma-separated list of cookie names (HTTP tokens), each trimmed. Word and
// parameter name are matched case-insensitively, as HTTP matches parameter
// names; whitespace is allowed around ";" and inside the list, not around
// "=". Anything else is Bad.
func parsePageMark(values []string) pageMark {
	if len(values) == 0 {
		return pageMark{}
	}
	bad := pageMark{Bad: true}
	if len(values) != 1 {
		return bad
	}
	parts := strings.Split(values[0], ";")
	if !strings.EqualFold(strings.TrimSpace(parts[0]), "on") {
		return bad
	}
	m := pageMark{Marked: true}
	seen := false
	for _, p := range parts[1:] {
		name, val, ok := strings.Cut(strings.TrimSpace(p), "=")
		if !ok || seen || !strings.EqualFold(name, "ignore-cookies") {
			return bad
		}
		seen = true
		if len(val) < 2 || val[0] != '"' || val[len(val)-1] != '"' {
			return bad
		}
		inner := val[1 : len(val)-1]
		if strings.ContainsAny(inner, `"\`) {
			return bad
		}
		for _, c := range strings.Split(inner, ",") {
			c = strings.TrimSpace(c)
			if !isToken(c) {
				return bad
			}
			m.Ignore = append(m.Ignore, c)
		}
	}
	return m
}
