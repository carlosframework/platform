// The CLI's errors API — the read side of `carlos errors` and the write
// side of the telemetry settings object (spec 2026-09-07 §3.6). It shares
// the instance family's gate (instanceGate) exactly as the logs API does:
// same principal proof, same byte-identical 404, same rate limiter — and an
// app token may read its own app's errors, which is the trust the logs door
// already extends it.
package console

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/telemetry"
)

// errorsResponse is the wire shape `carlos errors` and the tab read.
type errorsResponse struct {
	Groups    []apperr.Group  `json:"groups"`
	Records   []apperr.Record `json:"records,omitempty"`
	Truncated bool            `json:"truncated"`
	LogLevel  string          `json:"log_level"`
	Sources   []string        `json:"sources"`
}

// handleAPIErrors answers `carlos errors`: the instance family's gate
// (an app token may read its own errors), the shared filter, one read.
func (s *Server) handleAPIErrors(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	f, level, bad := errorsFilterFromQuery(r.URL.Query(), time.Now())
	if bad != "" {
		jsonError(w, http.StatusBadRequest, bad)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	win, err := s.readErrors(ctx, acct.Sqid, app, f, level)
	if err != nil {
		log.Printf("console: api errors %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the errors")
		return
	}
	resp := errorsResponse{Groups: win.Groups, Records: win.Records, Truncated: win.Truncated, LogLevel: win.LogLevel, Sources: win.Sources}
	if resp.Groups == nil {
		resp.Groups = []apperr.Group{} // "no errors" is [], not null
	}
	if resp.Sources == nil {
		resp.Sources = []string{}
	}
	writeJSON(w, http.StatusOK, resp)
}

// availabilityResponse is the wire shape `carlos availability` reads: the
// errors shape without the log level, which Availability does not use.
type availabilityResponse struct {
	Groups    []apperr.Group  `json:"groups"`
	Records   []apperr.Record `json:"records,omitempty"`
	Truncated bool            `json:"truncated"`
	Sources   []string        `json:"sources"`
}

// handleAPIAvailability answers `carlos availability`: the errors API's
// gate and filter, the other half of the records (errView). source and
// level parse as they do for errors but do not narrow this read.
func (s *Server) handleAPIAvailability(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	f, _, bad := errorsFilterFromQuery(r.URL.Query(), time.Now())
	if bad != "" {
		jsonError(w, http.StatusBadRequest, bad)
		return
	}
	f.Source = ""
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	win, err := s.readAvailability(ctx, acct.Sqid, app, f)
	if err != nil {
		log.Printf("console: api availability %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read availability")
		return
	}
	resp := availabilityResponse{Groups: win.Groups, Records: win.Records, Truncated: win.Truncated, Sources: win.Sources}
	if resp.Groups == nil {
		resp.Groups = []apperr.Group{}
	}
	if resp.Sources == nil {
		resp.Sources = []string{}
	}
	writeJSON(w, http.StatusOK, resp)
}

// telemetryGate is the instance gate plus the owner rule the telemetry PUT
// keeps: the browser forms for these settings are owner-only, so the person
// path here is too. A SERVICE holds no account role (AccountByID does
// not populate Role), which is why this reads the kind first; a service is
// held to its minter's role now (ownerAuthority), so an owner who is made a
// member takes this reach of their credentials with them.
func (s *Server) telemetryGate(w http.ResponseWriter, r *http.Request) (string, *Account, string, bool) {
	return s.ownerGateSaying(w, r, "only an account owner can read or change an app's telemetry settings")
}

// ownerGateSaying is telemetryGate with its 403 in the caller's words, for
// a door that keeps the same owner rule about another setting
// (edgeRulesGate).
func (s *Server) ownerGateSaying(w http.ResponseWriter, r *http.Request, refusal string) (string, *Account, string, bool) {
	principal, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return "", nil, "", false
	}
	p, _ := principalFrom(r.Context())
	if (p.Kind == PrincipalUser && acct.Role != RoleOwner) || (p.Kind == PrincipalService && !s.ownerAuthority(p, acct)) {
		jsonError(w, http.StatusForbidden, refusal)
		return "", nil, "", false
	}
	return principal, acct, app, true
}

// handleAPITelemetryGet answers the app-level telemetry object as stored
// (absent halves absent, so the caller sees what is set on the app itself,
// not what it inherits). An owner, or a service credential the PUT would
// take, reads the whole object. A member who is not an owner reads the
// protection half alone (#491): the Protection tab already shows every
// member whether the app records only, so `carlos protection` shows them
// the same; the errors and analytics halves stay the owner's.
func (s *Server) handleAPITelemetryGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	// A member, or a service whose minter is not an owner now, sees only
	// protection (telemetryGate's rule).
	protectionOnly := (p.Kind == PrincipalUser && acct.Role != RoleOwner) || (p.Kind == PrincipalService && !s.ownerAuthority(p, acct))
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	st, _, err := telemetry.Read(ctx, s.cfg.Releases, telemetry.AppKey(acct.Sqid, app))
	if err != nil {
		log.Printf("console: api telemetry read %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the settings")
		return
	}
	if protectionOnly {
		st = telemetry.Settings{Protection: st.Protection}
	}
	writeJSON(w, http.StatusOK, st)
}

// telemetryPutBody is the PUT's body: telemetry.Settings, except that the
// block-probes switch has a key of its own. An absent or empty protection
// mode has always meant record only off, so a console from before that switch
// would read a protection half naming only probes as a change to record only.
// It refuses a body holding only this key, and changes nothing. The
// exceptions to it have a key of their own for the same reason.
type telemetryPutBody struct {
	Errors     *telemetry.Errors    `json:"errors"`
	Analytics  *telemetry.Analytics `json:"analytics"`
	Protection *struct {
		Mode string `json:"mode"`
	} `json:"protection"`
	ProtectionProbes       *string `json:"protection_probes"`
	ProtectionProbesExcept *string `json:"protection_probes_except"`
}

// errProbeExceptionsLost refuses a probes change on an app whose exceptions
// an older console dropped.
var errProbeExceptionsLost = errors.New("console: the app's probe exceptions are missing")

// handleAPITelemetryPut sets the app-level telemetry object: the errors log
// level, the analytics keys, the protection switches, or any of them in one
// call. Operate only — an app's own token must not widen what its owner
// sees.
func (s *Server) handleAPITelemetryPut(w http.ResponseWriter, r *http.Request) {
	principal, acct, app, ok := s.telemetryGate(w, r)
	if !ok {
		return
	}
	var body telemetryPutBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		jsonError(w, http.StatusBadRequest, "body: want {\"errors\":{\"log_level\":\"error|warn\"}} or {\"analytics\":{\"count\":\"edge|off\",\"door\":\"on|off\"}}")
		return
	}
	// Either half may be absent — a caller setting the log level must not
	// have to restate the analytics keys, and vice versa — but a body that
	// sets nothing is a mistake worth naming rather than a silent no-op.
	if body.Errors == nil && body.Analytics == nil && body.Protection == nil && body.ProtectionProbes == nil && body.ProtectionProbesExcept == nil {
		jsonError(w, http.StatusBadRequest, "nothing to set: want errors, analytics, protection or more than one")
		return
	}
	if body.Protection != nil && !validProtectionMode(body.Protection.Mode) {
		jsonError(w, http.StatusBadRequest, "protection.mode: want record or empty")
		return
	}
	if body.ProtectionProbes != nil && !validProtectionProbes(*body.ProtectionProbes) {
		jsonError(w, http.StatusBadRequest, "protection_probes: want block or empty")
		return
	}
	if body.ProtectionProbesExcept != nil {
		list, err := edgeguard.ParseExceptions(*body.ProtectionProbesExcept)
		if err != nil {
			jsonError(w, http.StatusBadRequest, "protection_probes_except: "+err.Error())
			return
		}
		body.ProtectionProbesExcept = &list
	}
	if body.Errors != nil && !telemetry.ValidLogLevel(body.Errors.LogLevel) {
		jsonError(w, http.StatusBadRequest, "errors.log_level: want error or warn")
		return
	}
	if a := body.Analytics; a != nil {
		if a.Count == "" && a.Door == "" {
			jsonError(w, http.StatusBadRequest, "analytics: want count, door or both")
			return
		}
		// An empty key means "leave this one alone", so only a value that is
		// present is checked — and "browser", the mode step 3 reserves, is
		// not one of them yet: a setting no box acts on must not be storable.
		if a.Count != "" && !validCount(a.Count) {
			jsonError(w, http.StatusBadRequest, "analytics.count: want edge or off")
			return
		}
		if a.Door != "" && !validDoor(a.Door) {
			jsonError(w, http.StatusBadRequest, "analytics.door: want on or off")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	err := s.updateAppTelemetryIf(ctx, acct, app, "telemetry", func(st *telemetry.Settings) error {
		// Decided on the object being replaced, so a retry decides again.
		if body.ProtectionProbes != nil && body.ProtectionProbesExcept == nil && telemetry.ExceptionsLost(*st) {
			return errProbeExceptionsLost
		}
		if body.Errors != nil {
			st.Errors = &telemetry.Errors{LogLevel: body.Errors.LogLevel}
		}
		if body.Analytics != nil {
			mergeAnalytics(st, body.Analytics.Count, body.Analytics.Door)
		}
		if body.Protection != nil {
			setProtection(st, func(p *telemetry.Protection) { p.Mode = body.Protection.Mode })
		}
		if body.ProtectionProbesExcept != nil {
			setProtection(st, func(p *telemetry.Protection) { p.SetProbesExcept(*body.ProtectionProbesExcept) })
		}
		if body.ProtectionProbes != nil {
			setProtection(st, func(p *telemetry.Protection) { p.SetProbes(*body.ProtectionProbes == telemetry.ProbesBlock) })
		}
		return nil
	})
	if errors.Is(err, errProbeExceptionsLost) {
		jsonError(w, http.StatusConflict, "protection_probes: the app's exceptions are missing, because an older console rewrote its settings; name them in protection_probes_except, or send it empty for none")
		return
	}
	if err != nil {
		log.Printf("console: api telemetry %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not write the setting")
		return
	}
	// The audit row names what THIS call changed: a PUT that moved the log
	// level and a PUT that turned counting on must not read alike in the
	// activity feed, and a half nobody sent must not be claimed as set.
	resp, actions, changed := map[string]string{}, []string(nil), []string(nil)
	if body.Errors != nil {
		actions = append(actions, "errors-level")
		resp["log_level"] = body.Errors.LogLevel
		changed = append(changed, "the Errors log level to "+body.Errors.LogLevel)
	}
	if body.Analytics != nil {
		actions = append(actions, "analytics-setting")
		if c := body.Analytics.Count; c != "" {
			resp["count"] = c
			changed = append(changed, "analytics counting to "+c)
		}
		if d := body.Analytics.Door; d != "" {
			resp["door"] = d
			changed = append(changed, "the analytics browser door to "+d)
		}
	}
	protection := body.Protection != nil || body.ProtectionProbes != nil || body.ProtectionProbesExcept != nil
	if protection {
		actions = append(actions, "protection-setting")
	}
	if body.Protection != nil {
		resp["protection_mode"] = body.Protection.Mode
		if body.Protection.Mode == telemetry.ProtectRecordOnly {
			changed = append(changed, "protection to record only")
		} else {
			changed = append(changed, "protection to block again")
		}
	}
	if body.ProtectionProbes != nil {
		resp["protection_probes"] = *body.ProtectionProbes
		if *body.ProtectionProbes == telemetry.ProbesBlock {
			changed = append(changed, "protection to block probes")
		} else {
			changed = append(changed, "protection to let probes through")
		}
	}
	if body.ProtectionProbesExcept != nil {
		list := *body.ProtectionProbesExcept
		resp["protection_probes_except"] = list
		if list == "" {
			changed = append(changed, "protection to make no exceptions for probes")
		} else {
			changed = append(changed, "protection to let probes through under "+strings.ReplaceAll(list, ",", ", "))
		}
	}
	action := actions[0]
	if len(actions) > 1 {
		action = "telemetry" // more than one half in one call
	}
	s.audit(acct, app, principal, action, "set "+strings.Join(changed, " and "))
	if body.Analytics != nil || protection {
		// The analytics and protection switches are BOX-consumed: the edge
		// counts or does not, refuses or only records, so every box has to
		// hear about the change rather than wait for the hourly floor. The
		// errors level is console-read and needs no bump.
		s.bumpSerial(ctx)
	}
	writeJSON(w, http.StatusOK, resp)
}
