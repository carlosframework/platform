package console

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/pushsubmit"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The push doors (platform push submission design, decision 6; plan Task
// 5): an app's push status for its members, and an operator's pause and
// resume. The pause is apps/<acct>/<app>/push/pause.json, which each box's
// agent reads and enforces in the control socket's POST /v1/push; this
// console only writes it and announces the write (bumpSerial).
//
// Grants are not shown, and cannot be: they are a file on each box,
// beside the APNs key, that this console never reads (decision 4). So
// "set up" in the status never means "this app can send".

// pushTimeout bounds one push door's bucket reads and write.
const pushTimeout = 10 * time.Second

// pushRecordMax bounds the instance records the status reads.
const pushRecordMax = 500

// apiPushBox is one box hosting a route of the app: whether its pusher
// reports armed.
type apiPushBox struct {
	Label string `json:"label"`
	Armed bool   `json:"armed"`
}

// apiPushStatus is the push doors' answer.
type apiPushStatus struct {
	Account string       `json:"account"`
	App     string       `json:"app"`
	Paused  bool         `json:"paused"`
	By      string       `json:"by,omitempty"`
	At      string       `json:"at,omitempty"`
	Boxes   []apiPushBox `json:"boxes"`
	// GrantsShown is always false: the console cannot read the grants.
	GrantsShown bool `json:"grants_shown"`
}

// handleAPIPushStatus answers `carlos push status`: the configured pause
// (the record as written, whatever the agents have read yet) and the
// fresh boxes hosting the app, each set up or not. A member's door.
func (s *Server) handleAPIPushStatus(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pushTimeout)
	defer cancel()
	ans, err := s.pushStatus(ctx, acct.Sqid, app)
	if err != nil {
		log.Printf("console: api push status %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, pushCopy.Unreadable)
		return
	}
	writeJSON(w, http.StatusOK, ans)
}

// handleAPIPushPause answers `carlos push pause` and `carlos push resume`
// (body {"paused": bool}), for a platform operator only, on any account's
// app by its exact sqid (pushPauseTarget).
// Gates, in order: a person who is a platform operator (anyone else gets
// PPS-C9 before any lookup, so the answer says nothing about the target),
// the target (byte-identical 404s), the write rate, the body.
func (s *Server) handleAPIPushPause(w http.ResponseWriter, r *http.Request) {
	p, ok := principalFrom(r.Context())
	if !ok || !s.principalPlatformOperator(p) {
		jsonError(w, http.StatusForbidden, pushCopy.OperatorOnly)
		return
	}
	acct, app, ok := s.pushPauseTarget(w, r)
	if !ok {
		return
	}
	if !s.cli.write.allow(p.Address, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct {
		Paused *bool `json:"paused"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Paused == nil {
		jsonError(w, http.StatusBadRequest, pushCopy.SayPaused)
		return
	}
	if !*req.Paused && s.refuseHeldResume(w, r, acct, app) {
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, pushCopy.WriteFailed)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pushTimeout)
	defer cancel()
	rec := pushsubmit.Pause{Paused: *req.Paused, By: p.Address, At: time.Now().UTC().Format(time.RFC3339)}
	// One app mutation (claimAppMutation): on a host-claim console the
	// bucket boundary admits an app-scoped write only inside one.
	err := s.claimAppMutation(ctx, acct, app, "push-pause", func(ctx context.Context) error {
		return s.swapPushPause(ctx, acct.Sqid, app, func(raw []byte) (*pushsubmit.Pause, error) {
			// A record that can't be read is not a hold, and is replaced.
			if cur, _ := parsePushPause(raw); !rec.Paused && pushHeld(cur) {
				// An operator's action may have come since it was asked about
				// above; one being taken back is no reason to refuse.
				if acts, err := s.store.OpenActionsFor(ctx, acct.ID); err != nil {
					return nil, err
				} else if stoppedBy(acts, app) != nil {
					return nil, errPushHeld
				}
			}
			return &rec, nil
		})
	})
	if errors.Is(err, errPushHeld) && s.refuseHeldResume(w, r, acct, app) {
		return
	}
	if err != nil {
		log.Printf("console: api push pause %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, pushCopy.WriteFailed)
		return
	}
	action := "push resumed"
	if *req.Paused {
		action = "push paused"
	}
	s.audit(acct, app, p.Address, "push-pause", action+" (cli)")
	s.bumpSerial(ctx)
	ans, err := s.pushStatus(ctx, acct.Sqid, app)
	if err != nil {
		// The write landed; only the status read failed.
		log.Printf("console: api push pause %s/%s: status: %v", acct.Sqid, app, err)
		ans = apiPushStatus{Account: acct.Sqid, App: app, Paused: rec.Paused, By: rec.By, At: rec.At, Boxes: []apiPushBox{}}
	}
	writeJSON(w, http.StatusOK, ans)
}

// errPushHeld refuses a resume of push an operator's action holds.
var errPushHeld = errors.New("an operator action holds it")

// parsePushPause reads a push pause record; none (raw empty) is nil.
func parsePushPause(raw []byte) (*pushsubmit.Pause, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var p pushsubmit.Pause
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Server) pushPause(ctx context.Context, acct, app string) (*pushsubmit.Pause, error) {
	raw, _, err := s.cfg.Releases.Get(ctx, pushsubmit.PauseKey(acct, app))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parsePushPause(raw)
}

// swapPushPause replaces an app's push pause record with what next answers
// for it, nil leaving it alone; raw is nil when there is none. The store's
// Put is create-only or replace-only, so it swaps the etag it read, and
// asks next again when another write landed between.
func (s *Server) swapPushPause(ctx context.Context, acct, app string, next func(raw []byte) (*pushsubmit.Pause, error)) error {
	key := pushsubmit.PauseKey(acct, app)
	for attempt := 0; ; attempt++ {
		raw, etag, err := s.cfg.Releases.Get(ctx, key)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		rec, err := next(raw)
		if err != nil || rec == nil {
			return err
		}
		body, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if _, err = s.cfg.Releases.Put(ctx, key, body, etag); err == nil || !errors.Is(err, release.ErrCASConflict) || attempt == 3 {
			return err
		}
	}
}

// pushPauseTarget resolves the pause door's {account}/{app}. An exact sqid
// (?exact=sqid, which --account-id sends) reaches any account, as an
// operator's brake must; any other reference goes through the caller's own
// memberships (apiPrincipalAccount), as appRegionCaller does. Every
// failure is that path's byte-identical 404.
func (s *Server) pushPauseTarget(w http.ResponseWriter, r *http.Request) (*Account, string, bool) {
	var acct *Account
	if exactSqidAsked(r) {
		a, err := s.store.AccountBySqid(r.PathValue("account"))
		if err != nil {
			log.Printf("console: api push pause: account lookup: %v", err)
			http.NotFound(w, r)
			return nil, "", false
		}
		acct = a
	}
	if acct == nil {
		_, a, ok := s.apiPrincipalAccount(w, r)
		if !ok {
			return nil, "", false
		}
		acct = a
	}
	app := r.PathValue("app")
	found, err := s.store.HasAppIn(acct.ID, app)
	if err != nil {
		log.Printf("console: api push pause: has-app %s/%s: %v", acct.Sqid, app, err)
	}
	if err != nil || !found {
		http.NotFound(w, r)
		return nil, "", false
	}
	if s.refuseLinkedJSON(w, r, acct, app) {
		return nil, "", false
	}
	s.captureCopiesAdmission(r, acct, app)
	return acct, app, true
}

// pushStatus is the app's configured pause and its hosting boxes.
func (s *Server) pushStatus(ctx context.Context, acct, app string) (apiPushStatus, error) {
	ans := apiPushStatus{Account: acct, App: app, Boxes: []apiPushBox{}}
	if s.cfg.Releases == nil {
		return ans, errors.New("no deployment bucket")
	}
	body, _, err := s.cfg.Releases.Get(ctx, pushsubmit.PauseKey(acct, app))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return ans, err
	default:
		var p pushsubmit.Pause
		if err := json.Unmarshal(body, &p); err != nil {
			return ans, err
		}
		ans.Paused, ans.By, ans.At = p.Paused, p.By, p.At
	}
	recs, unreadable, err := s.listRecordsStrict(ctx, acct, app, pushRecordMax)
	if err != nil {
		return ans, err
	}
	if len(unreadable) > 0 {
		return ans, errors.New("instance records unreadable")
	}
	hosts := map[string]bool{}
	for _, rec := range recs {
		hosts[rec.Host] = true
	}
	boxes, err := s.submissionBoxes(ctx, acct)
	if err != nil {
		return ans, err
	}
	ans.Boxes = pushBoxJoin(boxes, hosts, time.Now())
	return ans, nil
}

// pushBoxJoin is the fresh boxes that report a route of the app (installed
// or serving), each with its pusher's armed bit, sorted by label. A stale
// box says nothing. It is submissionBoxJoin's walk, for the pusher's bit.
func pushBoxJoin(boxes []status.Box, hosts map[string]bool, now time.Time) []apiPushBox {
	out := []apiPushBox{}
	for _, b := range boxes {
		if b.Metrics == nil || status.BoxStale(b, now, status.SnapshotPeriod) {
			continue
		}
		hosting := false
		for host := range b.Metrics.RouteVersions {
			hosting = hosting || hosts[host]
		}
		for host := range b.Metrics.RouteServing {
			hosting = hosting || hosts[host]
		}
		if hosting && !slices.ContainsFunc(out, func(x apiPushBox) bool { return x.Label == b.Label }) {
			out = append(out, apiPushBox{Label: b.Label, Armed: b.Metrics.PusherArmed})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}
