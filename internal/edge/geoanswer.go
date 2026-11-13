package edge

import (
	"encoding/json"
	"net/http"
	"path"
	"strconv"

	"github.com/carlosframework/platform/internal/geoip"
)

// GeoPath is the visitor's country for a site's own pages (discussion #962).
// A static site runs no code, so it never sees the X-Carlos-Geo-* headers an
// app receives; its page script fetches this path instead, from its own
// origin, and the edge answers it from the request's one geo answer
// (geoip spec §8.1): the same lookup, the same trust in a hop or a tunnel,
// and nothing when the deployment has no database.
//
// The path is the platform's, on every site this edge serves, beside
// /.carlos/gate and the HA control paths: a site's own file or an app's own
// route at it is never reached. Every spelling that cleans to it is the
// edge's too (isGeoPath), so "/.carlos/geo/" cannot reach a directory the
// site shipped there.
const GeoPath = "/.carlos/geo"

// isGeoPath reports whether a request path is GeoPath once cleaned: doubled
// slashes, dot segments and a trailing slash resolve first, as the static
// handler's own path.Clean would resolve them onto a file.
func isGeoPath(p string) bool {
	if p == "" {
		return false
	}
	if p[0] != '/' {
		p = "/" + p
	}
	return path.Clean(p) == GeoPath
}

// geoAnswerBody is the answer: the visitor's country as an ISO 3166-1 code,
// and the database that placed it, which a page showing anything worked out
// from it must credit, as the headers' Source. Both are null unless the
// lookup placed the visitor in a country: no database, an address the
// database cannot place, a door call and a hit with only a point all read
// "unknown".
func geoAnswerBody(a geoip.Answer) []byte {
	var body struct {
		Country *string `json:"country"`
		Source  *string `json:"source"`
	}
	if a.State == geoip.StateHit && a.Country != "" {
		body.Country = &a.Country
		if a.Source != "" {
			body.Source = &a.Source
		}
	}
	b, _ := json.Marshal(body) // two optional strings: cannot fail
	return b
}

// serveGeoAnswer answers GeoPath. It is about the visitor, not the site, and
// it is never stored: no-store, private and Vary: * keep it out of every
// cache between here and the browser, and Edge.ServeHTTP answers it ahead of
// the page cache, the asset catch and the response cache, which never see
// it. It sets no cookie and keeps nothing. GET and HEAD only; any other
// method is 405, never passed to the site.
func serveGeoAnswer(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store, private")
	h.Set("Vary", "*")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	a, ok := geoAnswerFrom(r.Context())
	if !ok {
		a = geoip.Off()
	}
	body := geoAnswerBody(a)
	h.Set("Content-Type", "application/json")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}
