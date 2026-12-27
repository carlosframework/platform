package console

// The record-only switch (probe-burst spec §5a): one app's protection
// records what it would have refused and refuses nothing. It lives in the
// app's own telemetry.json beside the analytics switch, so it reaches every
// edge serving the app on the same settings pass, and its form door is the
// analytics setting's, gate for gate. The words are the approved burst copy
// deck's (docs/superpowers/plans/2026-10-31-probe-burst-limit-copy.md).

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"

	"github.com/carlosframework/platform/internal/telemetry"
)

// The flashes after a save (deck PB-C08 and PB-C09).
const (
	protectionRecordOnlyFlash = "Protection now records only for this app. It takes effect within seconds."
	protectionBlocksFlash     = "Protection can block on this app again. It takes effect within seconds."
)

// validProtectionMode reports whether mode is a protection mode an owner may
// store: record only, or "" for the default.
func validProtectionMode(mode string) bool {
	return mode == "" || mode == telemetry.ProtectRecordOnly
}

// validProtectionProbes reports whether probes is a value an owner may store
// for the block-probes switch: block, or "" for recorded and let through.
func validProtectionProbes(probes string) bool {
	return probes == "" || probes == telemetry.ProbesBlock
}

// setProtection makes one change to st's protection switches and leaves the
// other switch as it was. With both off the block is removed, so the stored
// object holds only what someone set.
func setProtection(st *telemetry.Settings, change func(*telemetry.Protection)) {
	var p telemetry.Protection
	if st.Protection != nil {
		p = *st.Protection
	}
	change(&p)
	st.Protection = &p
	if p == (telemetry.Protection{}) {
		st.Protection = nil
	}
}

// protectionAudit is the audit row's detail for a save of mode.
func protectionAudit(mode string) string {
	if mode == telemetry.ProtectRecordOnly {
		return "set protection to record only for this app"
	}
	return "set protection to block again for this app"
}

// handleAppProtectionSetting is the Protection tab's switch: the session,
// then the constant-time CSRF compare, then the bare 404 a non-owner gets,
// as handleAppAnalyticsSetting. The edge acts on it, so the serial moves.
func (s *Server) handleAppProtectionSetting(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if role != RoleOwner {
		http.NotFound(w, r)
		return
	}
	// The tab's two buttons send one of the two modes; anything else is no
	// form of ours.
	mode := r.FormValue("mode")
	if !validProtectionMode(mode) {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	back := "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app) + "/protection"
	if s.cfg.Releases == nil {
		s.setFlash(w, "err", "No deployment bucket on this host, so this setting cannot be stored.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if err := s.appSettingWrite(r.Context(), acct, app, "protection-setting", func(st *telemetry.Settings) {
		setProtection(st, func(p *telemetry.Protection) { p.Mode = mode })
	}); errors.Is(err, errSettingAppGone) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		log.Printf("console: protection setting %s/%s: %v", acct.Sqid, app, err)
		s.setFlash(w, "err", "The setting could not be saved — try again in a moment.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	s.audit(acct, app, addr, "protection-setting", protectionAudit(mode))
	// Box-consumed: every edge serving the app picks it up on the next
	// settings pass, so the serial moves rather than waiting for the floor.
	s.bumpSerial(r.Context())
	flash := protectionBlocksFlash
	if mode == telemetry.ProtectRecordOnly {
		flash = protectionRecordOnlyFlash
	}
	s.setFlash(w, "ok", flash)
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// readRecordOnly is whether app's own settings turn its protection to record
// only, read under instanceStoreTimeout. ok is false when there is no bucket
// or the read failed: the tab then shows neither the notice nor the control,
// rather than a switch position it does not know.
func (s *Server) readRecordOnly(ctx context.Context, sqid, app string) (on, ok bool) {
	if s.cfg.Releases == nil {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	defer cancel()
	st, _, err := telemetry.Read(ctx, s.cfg.Releases, telemetry.AppKey(sqid, app))
	if err != nil {
		log.Printf("console: protection setting read %s/%s: %v", sqid, app, err)
		return false, false
	}
	return telemetry.RecordOnly(st), true
}
