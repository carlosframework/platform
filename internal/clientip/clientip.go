// Package clientip is the edge's one list of request headers that claim a
// visitor's address, and the one strip that removes them (amadan
// discussion #1791).
//
// A client can send any of these, and frameworks believe them: Rails reads
// Client-IP and raises IpSpoofAttackError when it disagrees with
// X-Forwarded-For; python-ipware reads X-Forwarded and Forwarded-For; many
// apps trust X-Real-IP or True-Client-IP outright. The edge already tells
// the app who connected, in X-Forwarded-For (written by setForwarded in
// internal/edge), so every other claim is a client's and goes.
//
// The platform's own forwarding headers are not in the list: Forwarded and
// X-Forwarded-For, -Host and -Proto in the spelling the platform writes are
// what a backhaul hop and a hub's tunnel (#1348) carry the real client in,
// and the proxies rewrite them on every leg. Only their underscore
// spellings are stripped here, because Rack, CGI and WSGI read
// X_Forwarded_For as the same variable as X-Forwarded-For.
package clientip

import (
	"net/http"
	"strings"
)

// Headers are the claim headers, each read as the visitor's address by
// some framework. Matched folded (lower case, _ as -), so every spelling a
// server maps onto the same variable goes too.
var Headers = []string{
	"X-Forwarded", "Forwarded-For", "Client-IP", "X-Real-IP", "True-Client-IP",
	"CF-Connecting-IP", "Fastly-Client-IP", "X-Client-IP", "X-Cluster-Client-IP", "X-Originating-IP",
}

// CDNHeaders are the two claim headers an app fronted by a CDN may ask to
// keep (the per-app opt-in): the CDN sets them to the address it saw.
// Kept only in their hyphen spelling.
var CDNHeaders = []string{"CF-Connecting-IP", "True-Client-IP"}

// platformForwarded are the headers the platform writes itself. Only an
// underscore spelling of one is stripped.
var platformForwarded = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"}

var (
	claims   = foldSet(Headers)
	cdn      = foldSet(CDNHeaders)
	platform = foldSet(platformForwarded)
)

func foldSet(names []string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[fold(n)] = true
	}
	return m
}

// fold is the spelling matching compares: lower case, _ as -, because CGI,
// Rack and WSGI read both as the same key (edgerules and the devbox front
// fold the same way).
func fold(s string) string { return strings.ToLower(strings.ReplaceAll(s, "_", "-")) }

// Strip deletes from h every claim header, in any spelling, and every
// underscore spelling of the platform's forwarding headers. With keepCDN,
// CF-Connecting-IP and True-Client-IP in their hyphen spelling stay. It
// works on raw maps (a request's Trailer), whose keys need not be
// canonical. A nil h is a no-op.
func Strip(h http.Header, keepCDN bool) {
	for key := range h {
		f := fold(key)
		underscore := strings.Contains(key, "_")
		switch {
		case claims[f]:
			if keepCDN && cdn[f] && !underscore {
				continue
			}
			delete(h, key)
		case underscore && platform[f]:
			delete(h, key)
		}
	}
}
