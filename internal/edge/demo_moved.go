package edge

import (
	"crypto/ed25519"
	"html/template"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/democlaim"
)

var movedPage = template.Must(template.New("moved").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>{{.Title}}</title></head><body><main><h1>{{.Title}}</h1><p>{{.Body}}</p><p><a href="https://{{.Host}}" rel="noreferrer">{{.Link}}</a></p></main></body></html>`))

// DemoMovedReady reports whether this edge can verify and serve moved notices.
func (e *Edge) DemoMovedReady() bool {
	return e != nil && len(e.staticPub) == ed25519.PublicKeySize && demo.ValidDomain(e.demo.Domain) && demo.ValidDomain(e.appsDomain)
}

func (e *Edge) loadDemoMoved() {
	wire, err := e.reg.DemoMoved()
	if err != nil || len(wire) == 0 {
		return
	}
	rows, err := democlaim.VerifyMoved(e.staticPub, wire)
	if err != nil {
		return
	}
	next := make(map[string]democlaim.Moved, len(rows))
	for _, r := range rows {
		if !democlaim.MovedDomains(r, e.demo.Domain, e.appsDomain) {
			return
		}
		next[r.Host] = r
	}
	if old := e.demoMoved.Load(); old != nil {
		prior := make([]democlaim.Moved, 0, len(*old))
		for _, r := range *old {
			prior = append(prior, r)
		}
		if !democlaim.MovedMonotonic(prior, rows, time.Now().Unix()) {
			return
		}
	}
	e.demoMoved.Store(&next)
}
func (e *Edge) serveDemoMoved(w http.ResponseWriter, r *http.Request, host string) bool {
	if !e.demoHost(host) {
		return false
	}
	rows := e.demoMoved.Load()
	if rows == nil {
		return false
	}
	notice, ok := (*rows)[host]
	if !ok || time.Now().Unix() >= notice.ExpiresAt {
		return false
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; sandbox allow-top-navigation-by-user-activation")
	if r.Method != "GET" && r.Method != "HEAD" {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write([]byte(democlaim.MovedMethodRefusal + "\n"))
		return true
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method == "GET" {
		_ = movedPage.Execute(w, struct{ Title, Body, Host, Link string }{democlaim.MovedTitle, democlaim.MovedBody, notice.TargetHost, democlaim.MovedLink})
	}
	return true
}
