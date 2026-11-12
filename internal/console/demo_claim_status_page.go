package console

import (
	"net/http"
	"time"
)

// The browser's status capability names exactly one operation. It cannot
// select work, prove identity, or authorize any agent endpoint. SQL only.
func (s *Server) handleDemoClaimBrowserStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.demoClaimOrigin(r) || (r.Header.Get("Origin") == "" && r.Header.Get("Sec-Fetch-Site") != "same-origin") {
		jsonError(w, http.StatusForbidden, demoClaimWrongSite)
		return
	}
	if r.URL.RawQuery != "" {
		jsonError(w, http.StatusBadRequest, demoClaimBadRequest)
		return
	}
	if s.cfg.HostClaim || s.store.claimGated() {
		jsonError(w, http.StatusServiceUnavailable, demoClaimUnavailable)
		return
	}
	raw := demoClaimCookie(r)
	op, _, err := s.store.demoClaimKeptOperation(r.Context(), raw, time.Now())
	if err != nil {
		var hash string
		err = s.store.db.QueryRowContext(r.Context(), `SELECT flow_hash FROM demo_claim_browsers WHERE hash=? AND operation_id='' AND purpose=? AND expires_at>?`, hashToken(raw), demoClaimBrowserStatusPurpose, time.Now().Unix()).Scan(&hash)
		if raw == "" || err != nil {
			jsonError(w, http.StatusUnauthorized, demoClaimIntentExpired)
			return
		}
		op, err = s.store.demoClaimOpForFlow(r.Context(), hash)
		if err != nil || !demoClaimResultExpiry(op).After(time.Now()) {
			jsonError(w, http.StatusUnauthorized, demoClaimIntentExpired)
			return
		}
	}
	state, step := demoClaimProgressStep(op.Phase)
	body := map[string]any{"state": state, "step": step}
	// Past the commit the claim cannot be rolled back (demo_claim_transfer.go
	// refuses an abort after it), and finishing may run past the deadline, so
	// the page must not judge it by the rollback deadline.
	if state == "claiming" {
		body["committed"] = op.Phase == "committed"
	}
	if state == "claimed" {
		body["url"] = "https://" + s.canon(r.Context()).host(op.Target.Host) // as the platform shows it (canonical.go)
	}
	demoClaimReply(w, http.StatusOK, body)
}

func demoClaimProgressStep(phase string) (string, int) {
	switch phase {
	case "reserved", "freezing", "copying":
		return "claiming", 1
	case "aborting":
		return "stopping", 0
	case "verifying", "committed":
		return "claiming", 2
	case "done":
		return "claimed", 3
	case "aborted":
		return "aborted", 0
	default:
		return "claiming", 0
	}
}
