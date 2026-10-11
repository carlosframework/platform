// The host-retry door (zero-downtime spec §8.4, §9.1): `carlos instances
// retry <host>` clears one instance's failure hold, and its next attempt
// runs as a canary. The app-wide retry is `carlos promote --retry`, which
// re-signs the channel pointer; this door has no signing to do.
//
// The request rides the narrowed-restart log as selector kind "retry"
// (release.RestartScopeRetry). A box built before that kind steps over it;
// one built after hands it to its rollout manager. ROLE: operate, as
// `carlos restart` is.
package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

const (
	apiRetryStore     = "could not write the retry request. Try again"
	apiRetryHostAudit = "requested a retry of %s on %s (%s)"
	apiRetryNotHeld   = "%s is not held back by a failed build, as far as its box last reported, so there is nothing to retry"
)

var (
	errRetryNoRecord = errors.New("retry: no such instance")
	errRetryNotHeld  = errors.New("retry: not held")
)

// retryHostBuild is the build holding host back, as its box reports it. The
// record must exist in this account and app (the instance family's 404), and
// the report must be this app's own (boxJoin.rollout), read through the same
// loader as the list and the instance page (loadRolloutJoin). A box that could not
// arm its scheduler reports no hold, so its host is not held.
func (s *Server) retryHostBuild(ctx context.Context, acct *Account, app, host string) (string, error) {
	if _, err := provision.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app, host); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", errRetryNoRecord
		}
		return "", err
	}
	join, _ := s.loadRolloutJoin(ctx, acct.Sqid, time.Now(), nil)
	ro := join.rollout(host, acct.Sqid, app)
	if ro == nil || ro.Unavailable != "" || ro.HeldBy == "" {
		return "", errRetryNotHeld
	}
	return ro.HeldBy, nil
}

// requestHostRetry appends the retry request, by the same append the
// narrowed-restart door uses, and announces it on the serial.
func (s *Server) requestHostRetry(ctx context.Context, acct, app, host string) (release.RestartRequest, error) {
	req, err := release.AppendRestartScope(ctx, s.cfg.Releases, acct, app,
		release.RestartScope{Kind: release.RestartScopeRetry, Value: host})
	if err != nil {
		return release.RestartRequest{}, err
	}
	s.bumpSerial(ctx)
	return req, nil
}

func (s *Server) handleAPIInstanceRetry(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	host := r.PathValue("host")
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. wait a minute and try again")
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable,
			"no deployment bucket on this host. this console cannot request a retry")
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	message, ok := checkedActivityMessage(w, req.Message)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	build, err := s.retryHostBuild(ctx, acct, app, host)
	switch {
	case errors.Is(err, errRetryNoRecord):
		http.NotFound(w, r)
		return
	case errors.Is(err, errRetryNotHeld):
		jsonError(w, http.StatusConflict, fmt.Sprintf(apiRetryNotHeld, host))
		return
	case err != nil:
		log.Printf("console: api instance retry %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the instance")
		return
	}
	rr, err := s.requestHostRetry(ctx, acct.Sqid, app, host)
	if err != nil {
		log.Printf("console: api instance retry %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, apiRetryStore)
		return
	}
	s.auditActivity(acct, app, addr, Activity{Action: "retry", TargetType: "instance", Target: host,
		Message: message, Detail: fmt.Sprintf(apiRetryHostAudit, build, host, "cli")})
	writeJSON(w, http.StatusOK, map[string]any{"result": "requested", "id": rr.ID, "version": build, "host": host})
}
