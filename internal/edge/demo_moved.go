package edge

import (
	"crypto/ed25519"
	_ "embed"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/democlaim"
)

//go:embed demo_assets/moved.css
var demoMovedCSS string

type demoMovedView struct{ Title, OldHost, Host, Link, Until string }

var movedPage = template.Must(template.New("moved").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>{{.Title}}</title><link rel="stylesheet" href="/.carlos/demo/moved.css"></head><body><main class="moved"><div class="moved-in"><div class="arrow"><del>{{.OldHost}}</del><svg viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="M4 12h15M13 6l6 6-6 6"/></svg><span>{{.Host}}</span></div><h1>{{.Title}}</h1><a class="go" href="https://{{.Host}}" rel="noreferrer">{{.Link}}</a><p class="addr">https://{{.Host}}</p><p class="until">{{.Until}}</p></div></main></body></html>`))

// DemoMovedReady reports whether this edge can verify and serve moved notices.
func (e *Edge) DemoMovedReady() bool {
	return e != nil && len(e.staticPub) == ed25519.PublicKeySize && demo.ValidDomain(e.demo.Domain)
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
		if !democlaim.MovedEdgeDomains(r, e.demo.Domain) {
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
	if r.URL.Path == demoAssetPrefix+"moved.css" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return e.serveDemoAsset(w, r)
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src https://"+r.Host+demoAssetPrefix+"moved.css; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; sandbox allow-top-navigation-by-user-activation")
	if r.Method != "GET" && r.Method != "HEAD" {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write([]byte(democlaim.MovedMethodRefusal + "\n"))
		return true
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method == "GET" {
		_ = movedPage.Execute(w, demoMovedView{Title: demoUXCopy["MOVED-UX-01"], OldHost: notice.Host, Host: notice.TargetHost, Link: demoUXCopy["MOVED-UX-05"], Until: strings.ReplaceAll(demoUXCopy["MOVED-UX-04"], "{date}", demoNoticeDate(notice.ExpiresAt))})
	}
	return true
}
