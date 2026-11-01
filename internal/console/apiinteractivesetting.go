// The interactive sessions setting (rootfs apps spec §5.10, C9): `carlos
// apps set --interactive on|off`. While it is off, no member can open a
// terminal on the app's instances with `carlos run -it` or `carlos console`.
//
// GATE: apiAccountApp proves membership, and the route is registered with
// the ZERO role set: a session is a live shell into production data, so a
// credential the app holds must not open that door for itself. Turning it
// ON is an account owner's act; any member may turn it OFF, since off only
// takes authority away.
package console

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
)

const (
	// RFS-6-C38: a member asked to turn it on.
	apiInteractiveOwnerOnly = "only an owner of the account can turn interactive sessions on"
	// RFS-6-C39: the body did not say on or off.
	apiInteractiveMissing = "say whether interactive sessions are on or off"
	// RFS-6-C40: "on" or "off", the app, then "cli".
	apiInteractiveAudit = "turned interactive sessions %s for %s (%s)"
)

func (s *Server) handleAPIInteractivePut(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, apiSwapLimited)
		return
	}
	// A pointer, so an absent field is refused rather than read as off. The
	// strict reader refuses a misspelt key by name.
	var req struct {
		Interactive *bool `json:"interactive"`
	}
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	if req.Interactive == nil {
		jsonError(w, http.StatusBadRequest, apiInteractiveMissing)
		return
	}
	on := *req.Interactive
	if on && acct.Role != RoleOwner {
		jsonError(w, http.StatusForbidden, apiInteractiveOwnerOnly)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	got, err := appconfig.SetInteractive(ctx, s.cfg.Releases, acct.Sqid, app, on)
	if err != nil {
		s.configStoreError(w, fmt.Sprintf("api interactive %s/%s", acct.Sqid, app), err)
		return
	}
	s.audit(acct, app, addr, "interactive", fmt.Sprintf(apiInteractiveAudit, onOff(got), app, "cli"))
	// The box reads the setting with the app's config: the serial makes the
	// fast loop read it within seconds.
	s.bumpSerial(ctx)
	writeJSON(w, http.StatusOK, map[string]any{"interactive": got})
}

// onOff is the setting's own value word.
func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
