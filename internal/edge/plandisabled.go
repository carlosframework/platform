package edge

import (
	"bytes"
	"html/template"
	"net/http"
	"strconv"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
)

// The disabled page (plans 4d): what visitors get for something a lapsed
// account's plan no longer covers. It says nothing about plans or payment,
// so an owner's billing is not published (Call 1); the details are the
// account's, in the console. A 503 with no-store and noindex, no
// Retry-After: nothing will change by waiting. It never echoes the host or
// anything else from the request.

// The page's words. Kept together so a copy change is one place. Approved
// by delegation (Luna, docs/superpowers/specs/LUNA-COPY-RESULT-PLANS-4D1.md).
const (
	disabledTitle   = "Not available"
	disabledHeading = "This site is not available right now"
	disabledBody    = "If you own this site, sign in to the console for help."
)

// answerTemplate is a page with one thing to say: a mark, a heading and a
// sentence on the shared card (gate/card.css). The disabled page, the offline
// page and a private box's refusal are each rendered from it once.
var answerTemplate = template.Must(template.New("answer").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>{{.Title}}</title>
<style>{{.CSS}}</style>
</head>
<body>
<main>
{{.Mark}}
<h1>{{.Heading}}</h1>
<p>{{.Body}}</p>
</main>
</body>
</html>
`))

// disabledPage is rendered once: its only inputs are constants.
var disabledPage = func() []byte {
	var buf bytes.Buffer
	if err := answerTemplate.Execute(&buf, map[string]any{
		"CSS": gate.CardCSS(), "Mark": gate.MarkOffline,
		"Title": disabledTitle, "Heading": disabledHeading, "Body": disabledBody,
	}); err != nil {
		panic(err) // fixed at build time; caught by the package's tests
	}
	return buf.Bytes()
}()

// SetPlanDisabledFor installs the turned-off hook (plans 4d): whether a lapse
// turned off what a request reaches, given the route it resolved to and the
// request's host (internal/host's planDisabledFor). nil, the default and
// every box without a plan catalog, turns nothing off. Safe to call while
// serving.
func (e *Edge) SetPlanDisabledFor(f func(rt registry.Route, host string) bool) {
	if f == nil {
		e.planDisabled.Store(nil)
		return
	}
	e.planDisabled.Store(&f)
}

// planDisabledAdmit answers a turned-off route or host with the disabled
// page and reports false; true lets the request on. ServeHTTP calls it
// after the import gate, before the meter, the password gate, the cache and
// the activator, so a turned-off thing is not served, billed or woken. The
// platform's status host is never turned off.
func (e *Edge) planDisabledAdmit(w http.ResponseWriter, r *http.Request, host string, rt registry.Route) bool {
	f := e.planDisabled.Load()
	if f == nil || rt.Kind == "status" || !(*f)(rt, host) {
		return true
	}
	// Keyed on the route, never the request's host: under a catch-all every
	// invented label would add a map entry and a journal line
	// (logThrottled's contract). The line names the route and, when it
	// differs, the host of the request that was logged, quoted.
	msg := "plan: answered " + rt.Host + " with the disabled page (turned off after a lapse)"
	if host != rt.Host {
		msg += " for host " + strconv.Quote(host)
	}
	e.logThrottled("plan-disabled "+rt.Host, msg)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	UnavailableNoRetry(w, "plan-disabled")
	if r.Method != http.MethodHead {
		w.Write(disabledPage)
	}
	return false
}
