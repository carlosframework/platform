package console

import (
	"net/http"
	"net/url"
)

// appRedirect answers a retired app page with a 303 to sub under the same
// app (sub starts with "/"). It runs accountApp first, so the session and
// membership gates answer exactly as on the page itself: a non-member gets
// the same 404 an unknown account gets, never a redirect that would confirm
// the app exists. No flash; the query string is dropped.
//
// It is a plain helper, not a handler factory: every retired page registers
// a named handler that calls it, so the route walkers in svcroutes_test.go
// can read each door's body.
func (s *Server) appRedirect(w http.ResponseWriter, r *http.Request, sub string) {
	_, _, acct, _, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	http.Redirect(w, r, "/a/"+url.PathEscape(acct.Sqid)+"/apps/"+url.PathEscape(app)+sub, http.StatusSeeOther)
}

// handleAppDeploymentsRedirect is the retired Deployments tab: Live now on
// the Releases page took its table.
func (s *Server) handleAppDeploymentsRedirect(w http.ResponseWriter, r *http.Request) {
	s.appRedirect(w, r, "/releases")
}

// handleAppPipelineRedirect is the old pipeline page's GET: the Settings
// tab's Release pipeline section replaced it.
func (s *Server) handleAppPipelineRedirect(w http.ResponseWriter, r *http.Request) {
	s.appRedirect(w, r, "/settings/pipeline")
}

// redirectRetiredHost answers a request to one of RedirectHosts with a
// permanent redirect to the same path and query on Origin (308 for a method
// other than GET and HEAD, so it is kept), and reports whether it did.
// ServeHTTP asks it before the mux: it is purely host-based and touches no
// session or account state.
func (s *Server) redirectRetiredHost(w http.ResponseWriter, r *http.Request) bool {
	if !s.redirects[normalizeHost(r.Host)] {
		return false
	}
	code := http.StatusMovedPermanently
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		code = http.StatusPermanentRedirect // 308 keeps the method
	}
	http.Redirect(w, r, s.cfg.Origin+redirectTarget(r.URL), code)
	return true
}
