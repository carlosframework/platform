package console

// Retiring a canary: deleting a canary/<name> channel pointer that nothing
// follows (#1634). Two doors share one guard and one delete:
//
//   - the browser's Retire button on an app's Releases tab
//     (handleRetireCanary);
//   - `carlos canary retire`, the same act for a member over the CLI API
//     (handleAPIRetireCanary).
//
// An app this console has no row for is out of reach of both: an
// operator door for it waits on box reports that name every route's app
// and channel, since its followers have no records to go by.
//
// Shipped releases are never touched: a retire un-points, it never deletes
// bits. Every door fails CLOSED: "could not check who follows this channel"
// never reads as "nobody does".

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The CLI doors' answers (#1634). Reviewed by Luna under delegation
// (2026-12-01).
const (
	textRetireBadName   = "%q is not a canary name"
	textRetireNoBucket  = "no deployment bucket on this host, so this console cannot retire a canary"
	textRetireNoCanary  = "%s has no canary named %s"
	textRetireFollowed  = "canary %s still has a host (%s) following it. Delete that instance or move it to another channel, then retire the canary"
	textRetireUnsettled = "%s was not retired: an instance of %s changed in the last 15 minutes, a box has not reported, or the canary changed while it was checked. Nothing was deleted. Try again in 15 minutes"
	textRetireCheck     = "could not check what follows %s, so nothing was deleted. Try again"
	textRetireStore     = "could not read the deployment bucket, so nothing was deleted. Try again"
	textRetireFailed    = "retiring %s failed, so it may still be there. Try again"
	textRetireActivity  = "retired canary %s (cli)"
)

// errNoCanary is checkCanaryRetire's answer when the channel has no pointer.
var errNoCanary = errors.New("no such canary")

// canaryFollowedError is checkCanaryRetire's answer when a host follows the
// channel: retiring the pointer would strand it.
type canaryFollowedError struct{ host string }

func (e *canaryFollowedError) Error() string { return "host " + e.host + " follows the channel" }

// canaryPointerReadError is checkCanaryRetire's answer when the pointer
// itself could not be read.
type canaryPointerReadError struct{ err error }

func (e *canaryPointerReadError) Error() string { return "read the canary pointer: " + e.err.Error() }
func (e *canaryPointerReadError) Unwrap() error { return e.err }

// canaryRetireCheck is what a retire read before any confirmation: the
// app's record stamps, compared again under the app lock, and the pointer's
// key and ETag, deleted only if still exactly that revision.
type canaryRetireCheck struct {
	acct, app, channel string
	key, etag          string
	before             map[string]time.Time
}

// validRetireChannel reports whether channel is canary/<name> for a name
// the store could hold: one segment, release.ValidChannel's alphabet.
func validRetireChannel(channel string) bool {
	name, ok := strings.CutPrefix(channel, release.RungCanary+"/")
	return ok && name != "" && !strings.Contains(name, "/") && release.ValidChannel(channel)
}

// checkCanaryRetire is the guard every retire door asks first. It takes the
// app's record stamps, then the channel's followers (channelHosts: the
// console box's registry, every instance and sidecar record, and the settle
// rule over box reports and recent changes), then reads the pointer.
//
// Its answers: a *canaryFollowedError, errNoCanary, a
// *canaryPointerReadError, an error wrapping errRetireUnsettled, or any
// other error for a check that could not be made. Every one refuses.
func (s *Server) checkCanaryRetire(ctx context.Context, acct, app, channel string) (*canaryRetireCheck, error) {
	checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	// The app's records as they stand before the check, compared again just
	// before the delete: the check itself runs without the app lock, so a
	// record created, changed or deleted in between refuses the retire
	// (recordStamps).
	before, err := s.recordStamps(checkCtx, acct, app)
	var hosts []string
	if err == nil {
		hosts, err = s.channelHosts(checkCtx, acct, app, channel)
	}
	cancel()
	if err != nil {
		return nil, err
	}
	if len(hosts) > 0 {
		return nil, &canaryFollowedError{host: hosts[0]}
	}
	readCtx, cancelRead := context.WithTimeout(ctx, 15*time.Second)
	defer cancelRead()
	key := release.ChannelKey(acct, app, channel)
	_, etag, err := s.cfg.Releases.Get(readCtx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNoCanary
	}
	if err != nil {
		return nil, &canaryPointerReadError{err: err}
	}
	return &canaryRetireCheck{acct: acct, app: app, channel: channel, key: key, etag: etag, before: before}, nil
}

// deleteRetiredCanary deletes the pointer c read, under the app lock, inside
// mutate (the door's app mutation). A change to the app's records or to the
// pointer since the check is an error wrapping errRetireUnsettled, and
// nothing is deleted.
func (s *Server) deleteRetiredCanary(ctx context.Context, c *canaryRetireCheck, mutate func(context.Context, func(context.Context) error) error) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// The app lock from the re-list through the delete: every console
	// record write holds it too (recordlock.go), so a follower created or
	// moved onto this channel lands before the re-list, which refuses, or
	// after the pointer is gone (#407).
	unlockApp := s.lockApp(c.acct, c.app)
	defer unlockApp()
	return mutate(ctx, func(ctx context.Context) error {
		if h := s.retireBeforeDeleteHook; h != nil {
			h()
		}
		after, err := s.recordStamps(ctx, c.acct, c.app)
		if err != nil {
			return err
		}
		if !maps.Equal(c.before, after) {
			return fmt.Errorf("%w: the app's records changed during the check", errRetireUnsettled)
		}
		// The pointer must still be the one read above: a promotion or a
		// removal meanwhile refuses.
		if _, cur, gerr := s.cfg.Releases.Get(ctx, c.key); gerr != nil || cur != c.etag {
			if gerr != nil && !errors.Is(gerr, os.ErrNotExist) {
				return gerr
			}
			return fmt.Errorf("%w: the canary's pointer changed during the check", errRetireUnsettled)
		}
		// Delete exactly the pointer read above: a promotion since then
		// conflicts, and the retire is refused rather than deleting bytes
		// this check never saw.
		if err := release.DeleteIfMatch(ctx, s.cfg.Releases, c.key, c.etag); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				return fmt.Errorf("%w: the canary's pointer changed during the check", errRetireUnsettled)
			}
			return err
		}
		// No console record write lands between the comparison above and
		// this delete: each holds the app lock held here. One that waited
		// lands after it, on a channel with no pointer: the same as creating
		// an instance on a channel nobody has promoted, which the create
		// door allows. No restore is attempted: the store cannot tell
		// "deleted the revision read" from "already gone", so putting bytes
		// back could resurrect a pointer someone else removed.
		return nil
	})
}

// appRetireMutation is deleteRetiredCanary's mutate for an app this console
// has: the door's ordinary app mutation.
func (s *Server) appRetireMutation(acct *Account, app string) func(context.Context, func(context.Context) error) error {
	return func(ctx context.Context, fn func(context.Context) error) error {
		return s.appMutation(ctx, acct, app, "canary-retire", fn)
	}
}

// handleRetireCanary removes a canary's channel pointer from the browser.
// Shipped releases are untouched: retirement un-points, it never deletes
// bits.
func (s *Server) handleRetireCanary(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if s.refuseAppNoBucket(w, r) {
		return
	}
	if s.cfg.Key == nil {
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Promotions disabled",
			"No signing key on this host — the console is running read-only.")
		return
	}
	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		dest := "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app)
		if tab := releaseBackTab(r); tab != "" {
			dest += "/" + tab
		}
		http.Redirect(w, r, dest, http.StatusSeeOther)
	}
	name := strings.ToLower(strings.TrimSpace(r.FormValue("name")))
	if !canaryNameRe.MatchString(name) {
		back("err", "Invalid canary name.")
		return
	}
	channel := "canary/" + name
	// A canary with followers is load-bearing: retiring its pointer would
	// strand every host on it. Fail CLOSED on a registry error: an "I
	// couldn't check" must never be read as "nobody follows this channel".
	chk, err := s.checkCanaryRetire(r.Context(), acct.Sqid, app, channel)
	var followed *canaryFollowedError
	var readErr *canaryPointerReadError
	switch {
	case err == nil:
	case errors.Is(err, errRetireUnsettled):
		// Nobody follows the channel by any record, but the app changed too
		// recently (or a box still serves a host with no record) for that
		// to be the whole story yet.
		log.Printf("console: retire %s %s: %v", app, channel, err)
		back("err", "Could not verify no hosts follow this channel — try again.")
		return
	case errors.As(err, &followed):
		back("err", "Canary "+name+" still has a host ("+followed.host+") following it — remove or repoint that route first.")
		return
	case errors.Is(err, errNoCanary):
		back("err", "No canary named "+name+" here.")
		return
	case errors.As(err, &readErr):
		back("err", "Could not read the release store. Please try again.")
		return
	default:
		log.Printf("console: retire %s %s: check followers: %v", app, channel, err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error",
			"Could not verify no hosts follow this channel — try again.")
		return
	}
	if !confirmed(r) {
		s.confirmRetireCanary(w, r, addr, raw, acct, role, app, name)
		return
	}
	err = s.deleteRetiredCanary(r.Context(), chk, s.appRetireMutation(acct, app))
	if errors.Is(err, errRetireUnsettled) {
		log.Printf("console: retire %s %s: %v", app, channel, err)
		back("err", "Could not verify no hosts follow this channel — try again.")
		return
	}
	if err != nil {
		log.Printf("console: retire %s %s: %v", app, channel, err)
		back("err", "Retiring the canary failed: "+err.Error())
		return
	}
	s.auditActivity(acct, app, addr, Activity{Action: "canary-retire", TargetType: "channel", Target: "canary/" + name, Detail: "retired canary " + name})
	back("ok", "Retired canary "+name+" — its channel pointer is gone; shipped releases are untouched.")
}

// writeRetireRefusal answers a CLI door's refused check or delete, and
// reports whether err was one (nil is not).
func writeRetireRefusal(w http.ResponseWriter, err error, acct, app, channel string) bool {
	var followed *canaryFollowedError
	var readErr *canaryPointerReadError
	name := strings.TrimPrefix(channel, release.RungCanary+"/")
	switch {
	case err == nil:
		return false
	case errors.As(err, &followed):
		jsonError(w, http.StatusConflict, fmt.Sprintf(textRetireFollowed, name, followed.host))
	case errors.Is(err, errRetireUnsettled):
		log.Printf("console: api retire %s/%s %s: %v", acct, app, channel, err)
		jsonError(w, http.StatusConflict, fmt.Sprintf(textRetireUnsettled, channel, app))
	case errors.Is(err, errNoCanary):
		jsonError(w, http.StatusNotFound, fmt.Sprintf(textRetireNoCanary, app, name))
	case errors.As(err, &readErr):
		log.Printf("console: api retire %s/%s %s: %v", acct, app, channel, err)
		jsonError(w, http.StatusBadGateway, textRetireStore)
	default:
		log.Printf("console: api retire %s/%s %s: %v", acct, app, channel, err)
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf(textRetireCheck, channel))
	}
	return true
}

// handleAPIRetireCanary is POST /api/cli/apps/{account}/{app}/canary/retire,
// `carlos canary retire` (#1634): the browser's Retire for a member over the
// CLI. It is closed to service credentials, like resign: deleting a pointer
// is a person's act. The body names the canary ({"name": "x"} for
// canary/x); the console checks and deletes in one request, since the CLI
// has no confirmation card and the guard refuses while anything follows.
//
// The name is any one channel segment (validRetireChannel), wider than the
// browser's canaryNameRe on purpose: carlos canary mints names up to 63
// characters, and a promote may name any canary/<segment>, so a pointer the
// browser cannot name is still one a member can retire here. The follower
// match is on the exact channel string, so the guard is the same.
func (s *Server) handleAPIRetireCanary(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, textTooManyRequests)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	channel := release.RungCanary + "/" + req.Name
	if !validRetireChannel(channel) {
		jsonError(w, http.StatusBadRequest, fmt.Sprintf(textRetireBadName, req.Name))
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, textRetireNoBucket)
		return
	}
	if len(s.cfg.Key) == 0 {
		jsonError(w, http.StatusServiceUnavailable, textNoReleaseKey)
		return
	}
	chk, err := s.checkCanaryRetire(r.Context(), acct.Sqid, app, channel)
	if writeRetireRefusal(w, err, acct.Sqid, app, channel) {
		return
	}
	err = s.deleteRetiredCanary(r.Context(), chk, s.appRetireMutation(acct, app))
	if errors.Is(err, errRetireUnsettled) {
		writeRetireRefusal(w, err, acct.Sqid, app, channel)
		return
	}
	if err != nil {
		log.Printf("console: api retire %s/%s %s: %v", acct.Sqid, app, channel, err)
		jsonError(w, http.StatusBadGateway, fmt.Sprintf(textRetireFailed, channel))
		return
	}
	s.auditActivity(acct, app, addr, Activity{Action: "canary-retire", TargetType: "channel", Target: channel,
		Detail: fmt.Sprintf(textRetireActivity, req.Name)})
	writeJSON(w, http.StatusOK, map[string]string{"result": "retired", "channel": channel})
}
