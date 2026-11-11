package edge

import (
	"bytes"
	"html/template"
	"net/http"
)

// The offline page (linked deployments spec §6.4): what a visitor gets for
// an app published from a home deployment while no home connection is up.
// It says the app runs at its owner's home and home is offline, a 503 with
// Retry-After, no-store and noindex, in the pattern of the disabled page
// (plandisabled.go). It never echoes the host or anything else from the
// request. Fleet apps keep their plain answer (errFleetDark).

// The page's words: the approved copy deck
// (docs/drafts/linked-deployments-copy/deck.md), verbatim, one per ID.
const (
	copyLD34 = "Offline right now"                                                                           // <title>
	copyLD35 = "This app is offline right now"                                                               // heading
	copyLD36 = "It runs at its owner's home, and home is offline at the moment. Try again in a few minutes." // body
	// The home edge's 502 for a linked request whose pin selects no app on
	// this box (Task 8, ServeLinked).
	copyLD51 = "This app isn't running on this box right now."
)

// linkOfflineRetryAfter is the offline page's Retry-After, in seconds: a
// home redials within seconds of coming back, and a hub restart drops every
// link for about that long (§6.8).
const linkOfflineRetryAfter = 30

var linkOfflineTemplate = template.Must(template.New("link-offline").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>{{.Title}}</title>
<style>
body{font:16px/1.5 system-ui,sans-serif;max-width:32rem;margin:20vh auto 0;padding:0 1.5rem;color:#222}
h1{font-size:1.25rem;font-weight:600;margin:0 0 .5rem}
p{margin:0;color:#555}
</style>
</head>
<body>
<h1>{{.Heading}}</h1>
<p>{{.Body}}</p>
</body>
</html>
`))

// linkOfflinePage is rendered once: its only inputs are constants.
var linkOfflinePage = func() []byte {
	var buf bytes.Buffer
	if err := linkOfflineTemplate.Execute(&buf, map[string]string{
		"Title": copyLD34, "Heading": copyLD35, "Body": copyLD36,
	}); err != nil {
		panic(err) // fixed at build time; caught by the package's tests
	}
	return buf.Bytes()
}()

// serveLinkOffline writes the offline page: 503, Retry-After, no-store,
// through the 503 helper (unavailable.go), which also names the site and
// the box (#421 finding 1).
func serveLinkOffline(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	UnavailableHeader(w, "link-offline", linkOfflineRetryAfter)
	if r.Method != http.MethodHead {
		w.Write(linkOfflinePage)
	}
}
