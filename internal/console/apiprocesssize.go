// The process-size door (#1743, spec 2026-12-06-process-formation-design.md
// §6.1, §6.2, §6.8): PUT /api/cli/apps/{account}/{app}/policy/process-size
// gives one worker of a rootfs app on an owned fleet a memory limit of its
// own, or clears it. It is its own route, so an older console answers 404.
//
// GATE: system operators only (apiSystemRoller), the policy door's gate,
// and the ZERO role Set at the mux.
//
// The wanted sizes live in the console's table (app_process_sizes), keyed by
// the app's lifetime, and only this door writes it: in one SQL transaction
// with the audit row, the first-use obligation, the publication state and
// the recorded signed revision (Store.RecordPolicyWithProcessSize). The
// bucket publication follows the commit, so a refused or failed request
// leaves no wanted row for a later write to publish. Every policy write
// then carries the table's sizes (policyProcessSizes).
//
// LOCK ORDER: the app lock (lockApp), then the app's name (policy) lock,
// then the fleet lock (replicaFloorMu, lockFleetSizes): the order of the
// place door (fleets.go) and the policy PUT (apipolicy.go). All three are
// held until the reply. A create holds the app lock for its own check
// (sizedCreate), so a create and this door never both decide on each
// other's old state; and a system publication below
// release.ProcessSizesFloor is judged under the fleet lock, so it either
// lands first and the door's barrier reads it, or is judged after the
// obligation is written.
//
// A host-claim console refuses the door, set and clear, before anything is
// read or written: no worker runs under host claims, and the three tables
// are written there with no permit (store_gate.go).
package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// Door copy (docs/superpowers/plans/2026-12-07-process-sizes-copy.md). Each
// text is the record's, byte for byte; pzFill fills its {name} words.
const (
	processSizeUnconfirmedMsg = "the process size is saved, but the console floor is not confirmed yet. run the same command again"                                                                                    // PZ-40
	processSizeSeedMsg        = "{app} has a process size, so its instances cannot be created from a seed or an import, which leave them on no box. create the instance without one, or clear the process size first"  // PZ-41
	processSizeNotRootfsMsg   = "{host} is not a rootfs instance. process sizes work only for rootfs apps"                                                                                                             // PZ-05
	processSizePlatformMsg    = "{host} runs on a platform box. process sizes work only for apps on your own fleet"                                                                                                    // PZ-06
	processSizeBoxModeMsg     = "{box} runs with host claims or gVisor, where workers do not run. process sizes need every box of the fleet to run without them"                                                       // PZ-07
	processSizeUndeclaredMsg  = "{worker} is not a worker of {app}'s serving release. its workers: {workers}"                                                                                                          // PZ-08
	processSizeNameMsg        = "{worker} is not a worker name: lower-case letters, digits and -, up to 16 characters, starting with a letter"                                                                         // PZ-42
	processSizeReservedMsg    = "{process} cannot have a process size. web takes the app's size, and release and console run in the copy's slice. name a worker"                                                       // PZ-09
	processSizeWholeMsg       = "{size} is a size for a whole instance. a process size is one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g"                                                                     // PZ-10
	processSizeNotSizeMsg     = "{size} is not a size. a process size is one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g"                                                                                      // PZ-43
	processSizeUnlabelledMsg  = "{host} is not labelled to a box or assigned as copies, so any box of the fleet could take it, with no room checked for its process sizes. label it first with carlos instances label" // PZ-32
	processSizeAuditMsg       = "process size of {worker}: {from} -> {to} (cli)"                                                                                                                                       // PZ-44
)

// The second round (Task 16): the lines the first round's strings stood in
// for.
const (
	processSizeClaimConsoleMsg      = "this console runs with host claims, so it refuses to set or clear process sizes: no worker runs under host claims"                                                                                                                                                                                                                                                                                                                                                                                                     // PZ-50
	processSizeNoWorkersMsg         = "{worker} is not a worker of {app}'s serving release, which declares no workers. set its process size only after the serving release declares it"                                                                                                                                                                                                                                                                                                                                                                       // PZ-51
	processSizeTooManyMsg           = "{app} already has process sizes for {max} workers, the most an app can have. clear one before setting another"                                                                                                                                                                                                                                                                                                                                                                                                         // PZ-53
	processSizeUnreadMsg            = "could not read every instance and box of {app}, so the process size was not set. try again later"                                                                                                                                                                                                                                                                                                                                                                                                                      // PZ-54
	processSizeNoBoxMsg             = "{app}'s fleet has no active box, so there is no box to check the process size against. add a box to the fleet, then set it again"                                                                                                                                                                                                                                                                                                                                                                                      // PZ-55
	processSizeCreateMsg            = "{app} has a process size, so {host} must be placed on one box or assigned as copies when created; the console normally chooses the box, but `carlos instances create` has no option to choose one. nothing was created. the boxes changed or could not all be read, or the console found no box to place it on; try again in those cases. with `--addr`, the console never places the instance on a box, so trying again will never work. clear the size with `carlos apps set {app} --process <worker> --size \"\"`." // PZ-56
	processSizeCreateNoBoxMsg       = "{app} has a process size, and its fleet has no active box to place {host} on. the instance was not created. add a box to the fleet, or clear the process size first"                                                                                                                                                                                                                                                                                                                                                   // PZ-57
	processSizeCreateUnplaceableMsg = "{app} has a process size, so {host} must be placed on a box when it is created, and it cannot be: {reason}. the instance was not created"                                                                                                                                                                                                                                                                                                                                                                              // PZ-58
	processSizeMovedMsg             = "{app}'s policy changed twice while this ran, during a check or republish, so the process size was not set. run the same command again"                                                                                                                                                                                                                                                                                                                                                                                 // PZ-59
)

// processSizeNone stands for no size where the door's audit row (PZ-44)
// names one, the size it changes from or to: the policy audit's own word
// ("egress allow: none").
const processSizeNone = "none" // PZ-52

// pzFill is text with each {name} word replaced: pairs are name, value.
func pzFill(text string, pairs ...string) string {
	return strings.NewReplacer(pairs...).Replace(text)
}

// processSizeHooks are the door's and the sized create's TEST SEAMS, nil in
// production: the door before it takes the app lock, after the app lock,
// after the app's name lock, after the fleet lock, and after its refusals
// and signature, right before its transaction; and the create after it
// read whether the app has a process size.
type processSizeHooks struct {
	doorBeforeLock, doorAppLocked, doorNameLocked, doorFleetLocked, doorBeforeRecord func(sqid, app string)
	// getStateRead: the policy GET after it read the publication state and
	// before it reads the table (processSizeSeenBefore).
	getStateRead func(sqid, app string)
	// getObserve: the policy GET after its bucket read, before it
	// compares what it saw (processSizeObserveRead).
	getObserve func(sqid, app string)
	createRead func(sqid, app string, sized bool)
}

// processSizePutReq is the door's body: {"type":"sidekiq","size":"12g"}. An
// empty size clears the worker's entry.
type processSizePutReq struct {
	Type string `json:"type"`
	Size string `json:"size"`
}

// processCapable reports whether rec has a process a size could apply to:
// every record but a static one, which has no process and is never
// labelled (fleetLabelsRecord).
func processCapable(rec provision.Record) bool {
	return fleetLabelsRecord(rec)
}

// processSizeConsoleRefusal is the door's refusal on a console with host
// claims on, or with the claim SQL gate armed (controller carry, Task 11):
// 409 before anything is read or written, for a set and for a clear.
func (s *Server) processSizeConsoleRefusal() *doorRefusal {
	if s.processSizesIgnored() {
		return &doorRefusal{Status: http.StatusConflict, Msg: processSizeClaimConsoleMsg}
	}
	return nil
}

// processSizeRequest checks the body alone, in the door's order: a reserved
// process (PZ-09), a name that is not a worker's (PZ-42), a size that is
// not one (PZ-43), and a size for a whole instance (PZ-10). size is the
// zero Size for a clear.
func processSizeRequest(req processSizePutReq) (size cgroup.Size, ref *doorRefusal) {
	switch req.Type {
	case release.ProcessWeb, release.ProcessRelease, release.ProcessConsole:
		return size, &doorRefusal{Status: http.StatusBadRequest, Msg: pzFill(processSizeReservedMsg, "{process}", req.Type)}
	}
	if !release.ValidWorkerName(req.Type) {
		return size, &doorRefusal{Status: http.StatusBadRequest, Msg: pzFill(processSizeNameMsg, "{worker}", req.Type)}
	}
	if req.Size == "" {
		return size, nil
	}
	size, ok := cgroup.SizeByName(req.Size)
	if !ok {
		return size, &doorRefusal{Status: http.StatusBadRequest, Msg: pzFill(processSizeNotSizeMsg, "{size}", req.Size)}
	}
	if !cgroup.FleetSize(size.Name) {
		return size, &doorRefusal{Status: http.StatusConflict, Msg: pzFill(processSizeWholeMsg, "{size}", req.Size)}
	}
	return size, nil
}

// handleAPIProcessSizePut sets or clears one worker's process size.
func (s *Server) handleAPIProcessSizePut(w http.ResponseWriter, r *http.Request) {
	addr, _, ok := s.apiSystemRoller(w, r)
	if !ok {
		return
	}
	if ref := s.processSizeConsoleRefusal(); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	acct, app, inc, ok := s.policyAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, apiSwapLimited)
		return
	}
	if !s.doorKeyWritable(w) {
		return
	}
	var req processSizePutReq
	if !readJSONStrictLimit(w, r, &req, policyBodyLimit) {
		return
	}
	size, ref := processSizeRequest(req)
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	// Detached from the client, as the policy PUT: once the change is
	// recorded it stands, and a client that hangs up must not cut its
	// publication short.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), doorKeyPublishBudget)
	defer cancel()
	reply, ref := s.setProcessSize(ctx, acct, app, inc, processSizeChange{worker: req.Type, size: size.Name, by: addr})
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	// #892's PS-2-C18 report, as on every policy PUT: read only now,
	// with setProcessSize's locks (app, name and fleet) all released, so a
	// slow report holds no other door. After the door's own PZ-17.
	reply.Warnings = append(reply.Warnings, s.fleetOverlapPutWarnings(r.Context(), acct, app, reply.Policy)...)
	w.Header().Set("ETag", reply.ETag)
	writeJSON(w, http.StatusOK, reply)
}

// processSizeChange is one request: worker's size becomes size ("" clears
// it), asked by by.
type processSizeChange struct {
	worker, size, by string
}

// processSizeDoor is what the door holds once it has its locks, its
// writer holding and its base.
type processSizeDoor struct {
	acct     *Account
	app      string
	hold     policyHolding
	base     policyBaseRead
	lifetime string
	table    map[string]string
}

// setProcessSize is the door under its locks, in the plan's order: the
// locks; the identity recheck; the writer holding and the base; the
// idempotent retry; the refusals; the signature, the transaction and the
// publication (writeProcessSize); and the console floor (processSizeFloor),
// which runs for every request that got as far as the table, a clear and a
// failed publication included.
func (s *Server) setProcessSize(ctx context.Context, acct *Account, app string, inc AppIncarnation, c processSizeChange) (policyReply, *doorRefusal) {
	hook := func(f func(sqid, app string)) {
		if f != nil {
			f(acct.Sqid, app)
		}
	}
	hook(s.processSizeHooks.doorBeforeLock)
	// LOCK ORDER: app, then name, then fleet (the file comment). Never
	// another way round.
	defer s.lockApp(acct.Sqid, app)()
	hook(s.processSizeHooks.doorAppLocked)
	defer s.store.lockAppNames(appNameKey{acct.ID, app})()
	hook(s.processSizeHooks.doorNameLocked)
	// The fleet lock from the floor barrier (processSizeRefusal) through
	// the transaction that writes the obligation, so a publication below
	// the floor and this size never both pass.
	defer s.lockFleetSizes()()
	hook(s.processSizeHooks.doorFleetLocked)

	if ref := s.policyStillTheApp(ctx, acct, app, inc); ref != nil {
		return policyReply{}, ref
	}
	hold, ref := s.policyWriter(ctx)
	if ref != nil {
		return policyReply{}, ref
	}
	// Read without commit: the door never adopts a bucket record (Paul's
	// ruling F3, 2026-12-08). While the bucket is ahead of the database it
	// refuses, on every branch, the idempotent retry and the owed
	// republish included, before anything is read or written that could
	// refuse later: PZ-59, run the same command again. The next re-sign
	// adopts the bucket's record, and the same command then succeeds: the
	// refusal hands the app to that pass's in-memory candidates, since a
	// pass that listed earlier in this holding lists no more (Review D R3
	// P1, Paul's ruling A).
	base, err := s.readPolicyBase(ctx, acct, app, hold, false)
	if err != nil {
		s.policyLogf("console: process size %s/%s: %v", acct.Sqid, app, err)
		var refused *policyRefusal
		if errors.As(err, &refused) {
			return policyReply{}, &doorRefusal{Status: refused.status, Msg: refused.msg}
		}
		return policyReply{}, &doorRefusal{Status: http.StatusBadGateway, Msg: policyReadFailedMsg}
	}
	if base.bucketAhead {
		s.policyLogf("console: process size %s/%s: the bucket holds a record the database has not adopted; refused until a re-sign adopts it", acct.Sqid, app)
		s.queueDiscoveredPolicy(acct.Sqid, app)
		return policyReply{}, &doorRefusal{Status: http.StatusConflict, Msg: pzFill(processSizeMovedMsg, "{app}", app)}
	}
	if base.base.Demo != nil || base.base.EgressMode != "" {
		return policyReply{}, &doorRefusal{Status: http.StatusForbidden, Msg: demoCopy["DEMO-POLICY"]}
	}
	lifetime, table, err := s.store.AppProcessSizes(ctx, acct.ID, app)
	if err != nil || lifetime == "" {
		s.policyLogf("console: process size %s/%s: the table (lifetime %q): %v", acct.Sqid, app, lifetime, err)
		return policyReply{}, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyReadFailedMsg}
	}
	d := processSizeDoor{acct: acct, app: app, hold: hold, base: base, lifetime: lifetime, table: table}

	var reply policyReply
	if table[c.worker] == c.size {
		// The table already holds exactly what is asked: the idempotent
		// retry. No revision and no audit row.
		if reply, ref = s.processSizeSettled(ctx, d); ref != nil {
			_ = s.processSizeFloor(ctx)
			return policyReply{}, ref
		}
	} else {
		var warn func(apppolicy.Policy) []string
		if ref := processSizeCountRefusal(app, table, c); ref != nil {
			return policyReply{}, ref
		}
		if c.size != "" {
			// A clear is never refused for the fleet's state: a removed
			// worker's entry can always be cleared.
			if warn, ref = s.processSizeCheck(ctx, d, c); ref != nil {
				return policyReply{}, ref
			}
		}
		var committed bool
		reply, committed, ref = s.writeProcessSize(ctx, d, c)
		if ref != nil {
			if committed {
				_ = s.processSizeFloor(ctx)
			}
			return policyReply{}, ref
		}
		if warn != nil {
			reply.Warnings = warn(reply.Policy)
		}
	}
	if ref := s.processSizeFloor(ctx); ref != nil {
		return policyReply{}, ref
	}
	// Nothing below refuses: this reply is a 200. The first-use notice
	// goes with a set: a clear, or a clear of nothing, never uses it up.
	if c.size != "" {
		reply.FirstProcessSize = s.processSizeFirstUse(ctx)
	}
	reply.NotChecked = []string{}
	// The write has landed: a view that cannot be read is logged and left
	// out of this 200.
	_ = s.policyProcessSizeView(ctx, acct, app, &reply, false)
	return reply, nil
}

// processSizeCountRefusal is PZ-53 (409): a set that would give the app a
// process size for more workers than a signed policy may carry
// (release.MaxWorkers, apppolicy.Validate). It is refused here, before
// anything is checked or signed, so the operator is told what to clear
// and never to try again. A clear, and a new size for a worker that has
// one, add no entry and pass.
func processSizeCountRefusal(app string, table map[string]string, c processSizeChange) *doorRefusal {
	if _, has := table[c.worker]; c.size == "" || has || len(table) < release.MaxWorkers {
		return nil
	}
	return &doorRefusal{Status: http.StatusConflict,
		Msg: pzFill(processSizeTooManyMsg, "{app}", app, "{max}", strconv.Itoa(release.MaxWorkers))}
}

// processSizeFloor is the door's last step (spec §6.8): it meets the
// deployment's first-use obligation (ensureProcessSizesConsoleFloor) and
// answers PZ-40 (503) while the obligation is still unconfirmed, since
// until the floor key is in the bucket no box refuses an older console.
func (s *Server) processSizeFloor(ctx context.Context) *doorRefusal {
	unconfirmed := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: processSizeUnconfirmedMsg}
	if _, err := s.ensureProcessSizesConsoleFloor(ctx); err != nil {
		s.policyLogf("console: process sizes: the console floor: %v", err)
		return unconfirmed
	}
	exists, confirmed, err := s.store.FloorObligation(ctx)
	if err != nil {
		s.policyLogf("console: process sizes: the floor obligation: %v", err)
		return unconfirmed
	}
	if exists && !confirmed {
		return unconfirmed
	}
	return nil
}

// processSizeFirstUse reports whether the reply the door is about to
// answer 200 is the first success since the deployment's console floor was
// confirmed (Store.AnnounceFloorObligation): the reply that carries
// first_process_size, for the first-use notice. The marker is the store's,
// so the notice is given once whichever call confirmed the obligation: this
// one, an earlier one that then failed to publish, or the re-sign pass. A
// failure is logged and answers false; the next success tries again.
func (s *Server) processSizeFirstUse(ctx context.Context) bool {
	first, err := s.store.AnnounceFloorObligation(ctx, s.now())
	if err != nil {
		s.policyLogf("console: process sizes: the first-use notice: %v", err)
		return false
	}
	return first
}

// processSizeSettled answers a request the table already holds. In every
// publication state but owed there is nothing to do. With owed (a revision
// this console recorded is not confirmed published; absent included) the
// operator's command publishes the recorded revision again: no new
// revision, no audit row, then confirmPublished (pre-flight ruling C15).
// When the recorded policy does not carry the table's sizes the state is
// left to the re-sign, which repairs it at a new revision. It records
// nothing of the base: a bucket ahead of the database was refused before
// (ruling F3).
func (s *Server) processSizeSettled(ctx context.Context, d processSizeDoor) (policyReply, *doorRefusal) {
	acct, app := d.acct, d.app
	reply := policyReply{Policy: d.base.base, ETag: d.base.etag}
	pub, err := s.store.ProcessSizePublication(ctx, d.lifetime)
	if err != nil {
		s.policyLogf("console: process size %s/%s: publication state: %v", acct.Sqid, app, err)
		return reply, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyReadFailedMsg}
	}
	row := d.base.row
	if pub.State != psStateOwed || row.Revision == 0 {
		return reply, nil
	}
	recorded, err := apppolicy.OpenKey(s.policyPub(), row.Wire, acct.Sqid, app)
	if err != nil || !maps.Equal(recorded.ProcessSizes, d.table) {
		s.policyLogf("console: process size %s/%s: revision %d is owed and does not carry the wanted sizes (%v); left to the re-sign",
			acct.Sqid, app, row.Revision, err)
		return reply, nil
	}
	_, done, ref := s.policyAttempt(ctx, d.hold)
	done()
	if ref != nil {
		return reply, ref
	}
	var (
		refusal  *doorRefusal
		ran      bool
		announce bool
	)
	errRefused := errors.New("console: process size: refused")
	err = s.appMutation(ctx, acct, app, policyAuditAction, func(ctx context.Context) error {
		ran = true
		newETag, landed, ref := s.publishPolicy(ctx, acct, app, d.hold, row.Wire, row.Revision, d.base.etag)
		announce = landed
		_, _ = s.confirmPublished(ctx, acct, app, d.lifetime, row.Revision, newETag, refusalErr(ref))
		if ref != nil {
			refusal = ref
			return errRefused
		}
		reply.Policy, reply.ETag = recorded, newETag
		return nil
	})
	if announce {
		// Once the mutation has settled, refused or not: the owed revision
		// is out, or may be, so the app-policy token moves (#1357) and
		// boxes take it now, as after the door's own write (branch review
		// R1).
		s.bumpSerialAppPolicy(ctx)
	}
	switch {
	case refusal != nil:
		return reply, refusal
	case !ran:
		s.policyLogf("console: process size %s/%s: %v", acct.Sqid, app, err)
		return reply, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyRecordFailedMsg}
	case err != nil:
		s.policyLogf("console: process size %s/%s: after the publication: %v", acct.Sqid, app, err)
	}
	return reply, nil
}

// refusalErr is ref as an error, nil for nil.
func refusalErr(ref *doorRefusal) error {
	if ref == nil {
		return nil
	}
	return errors.New(ref.Msg)
}

// processSizeCheck reads what a set is judged on and judges it
// (processSizeRefusal): the app's live process-capable records and every
// box they can run on. On success it returns the warning the reply carries
// (fleetSizeWarnings over the same read: information, never a refusal).
func (s *Server) processSizeCheck(ctx context.Context, d processSizeDoor, c processSizeChange) (warn func(apppolicy.Policy) []string, ref *doorRefusal) {
	acct, app := d.acct, d.app
	unread := processSizeUnread(app)
	all, ok := s.policySizeRecords(ctx, acct, app, "")
	if !ok {
		return nil, unread
	}
	recs := processSizeRecords(all)
	appFleet := ""
	if len(recs) == 0 {
		placement, err := s.sizeAppPlacement(acct, app)
		if err != nil {
			s.policyLogf("console: process size %s/%s: placement: %v", acct.Sqid, app, err)
			return nil, unread
		}
		appFleet, _ = registry.FleetPlacement(placement)
	}
	boxes, complete, fleetOnly, err := s.sizeBoxes(ctx, acct, recs, nil, appFleet)
	if err != nil {
		s.policyLogf("console: process size %s/%s: boxes: %v", acct.Sqid, app, err)
		complete = false
	}
	size, _ := cgroup.SizeByName(c.size)
	if ref := s.processSizeRefusal(ctx, acct, app, c.worker, size, recs, boxes, complete, fleetOnly); ref != nil {
		return nil, ref
	}
	return func(next apppolicy.Policy) []string { return fleetSizeWarnings(boxes, recs, next) }, nil
}

// processSizeUnread is PZ-54 (503): a read the door judges a set on (the
// app's records, its placement, a box, a followed channel) failed or was
// not whole. Nothing was changed, and a later try can work.
func processSizeUnread(app string) *doorRefusal {
	return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: pzFill(processSizeUnreadMsg, "{app}", app)}
}

// processSizeRecords is the records a process size is about: live and
// process-capable, sorted by host so a refusal names the same one each
// time. A static record has no process, and a retired one starts none.
func processSizeRecords(all []provision.Record) []provision.Record {
	var recs []provision.Record
	for _, rec := range all {
		if !rec.Retired && processCapable(rec) {
			recs = append(recs, rec)
		}
	}
	slices.SortFunc(recs, func(a, b provision.Record) int { return strings.Compare(a.Host, b.Host) })
	return recs
}

// processSizeRefusal is the door's rule for setting typ to size, over one
// read of the app's live process-capable records (recs) and of every box
// they can run on (boxes, complete and fleetOnly are sizeBoxes's); nil when
// the size may be set. In order:
//
//   - a record that is not rootfs is PZ-05, and one not placed on a fleet
//     is PZ-06, as is an app with no box of a fleet the account owns;
//   - a record neither labelled to a box nor assigned as copies is PZ-32:
//     provisioning lets every box of the fleet take such a record with no
//     console gate, so no room would have been checked for its sizes;
//   - an incomplete read is PZ-54 (503), and a whole read that finds no
//     active box PZ-55 (409): trying again does not help until one joins;
//   - the console, a box, or a channel a box follows below
//     release.ProcessSizesFloor is PZ-12. The floor is asked before the
//     box's other facts, which a box below it may not report;
//   - a box that is not admissible (sizeBox.processSizeAdmissible: under
//     host claims, on gVisor, or with a sandbox it did not name, which
//     fails closed) is PZ-07 naming it;
//   - a worker no serving release declares is PZ-08, listing those that
//     are (declaredWorkers), or PZ-51 when none is declared at all;
//   - a size the smallest box cannot hold (sizeFits) is PS-2-C01.
//
// The caller holds replicaFloorMu (lockFleetSizes) from here through its
// write.
func (s *Server) processSizeRefusal(ctx context.Context, acct *Account, app, typ string, size cgroup.Size, recs []provision.Record, boxes []sizeBox, complete, fleetOnly bool) *doorRefusal {
	conflict := func(msg string) *doorRefusal { return &doorRefusal{Status: http.StatusConflict, Msg: msg} }
	for _, rec := range recs {
		if rec.Runtime != provision.RuntimeRootfsV1 {
			return conflict(pzFill(processSizeNotRootfsMsg, "{host}", rec.Host))
		}
	}
	for _, rec := range recs {
		if _, onFleet := registry.FleetPlacement(rec.Region); !onFleet {
			return conflict(pzFill(processSizePlatformMsg, "{host}", rec.Host))
		}
	}
	if !fleetOnly {
		// The app is placed on no fleet, or on one that is not the
		// account's: with no record to name, the app stands for it.
		subject := app
		if len(recs) > 0 {
			subject = recs[0].Host
		}
		return conflict(pzFill(processSizePlatformMsg, "{host}", subject))
	}
	for _, rec := range recs {
		if rec.FleetBox == "" && rec.ReplicaAssignment == nil {
			return conflict(pzFill(processSizeUnlabelledMsg, "{host}", rec.Host))
		}
	}
	if !complete {
		return processSizeUnread(app)
	}
	if len(boxes) == 0 {
		return conflict(pzFill(processSizeNoBoxMsg, "{app}", app))
	}
	floor := fmt.Sprintf(processSizeFloorMsg, release.ProcessSizesFloor)
	if !s.processSizesConsoleAtFloor() {
		return conflict(floor)
	}
	for _, b := range boxes {
		if !b.atProcessFloor {
			return conflict(floor)
		}
	}
	if ref := s.fleetFloorChannelBarrier(ctx, boxes, release.ProcessSizesFloor, floor); ref != nil {
		if ref.Status == http.StatusServiceUnavailable {
			// The barrier's own unread line is fleet-size copy.
			return processSizeUnread(app)
		}
		return ref
	}
	for _, b := range boxes {
		if !b.processSizeAdmissible() {
			return conflict(pzFill(processSizeBoxModeMsg, "{box}", b.Box))
		}
	}
	declared, err := s.declaredWorkers(ctx, acct, app, recs)
	if err != nil {
		s.policyLogf("console: process size %s/%s: serving releases: %v", acct.Sqid, app, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyReadFailedMsg}
	}
	if len(declared) == 0 {
		return conflict(pzFill(processSizeNoWorkersMsg, "{worker}", typ, "{app}", app))
	}
	if !slices.Contains(declared, typ) {
		return conflict(pzFill(processSizeUndeclaredMsg, "{worker}", typ, "{app}", app, "{workers}", strings.Join(declared, ", ")))
	}
	smallest := boxes[0]
	for _, b := range boxes[1:] {
		if b.TotalMiB < smallest.TotalMiB {
			smallest = b
		}
	}
	if !sizeFits(smallest.TotalMiB, size) {
		return conflict(fmt.Sprintf(fleetSizeRoomMsg, size.Name, smallest.Box))
	}
	return nil
}

// declaredWorkers is the workers the app's serving releases declare,
// sorted: for each of recs, the release it is pinned to, else the head of
// the channel it follows, read as the copies door reads a record's target
// (its signed promotion record and the manifest that hashes to it). A
// worker counts when any one of them declares it, so instances serving
// different releases do not block each other's workers. A channel with no
// head declares nothing; a release that cannot be read is an error.
func (s *Server) declaredWorkers(ctx context.Context, acct *Account, app string, recs []provision.Record) ([]string, error) {
	heads := map[string]string{}
	seen := map[string]bool{}
	declared := map[string]bool{}
	for _, rec := range recs {
		ver := rec.Pin
		if ver == "" {
			head, read := heads[rec.Channel]
			if !read {
				p, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app, rec.Channel)
				switch {
				case err == nil && p != nil:
					head = p.Version
				case err != nil && !errors.Is(err, os.ErrNotExist):
					return nil, fmt.Errorf("channel %s: %w", rec.Channel, err)
				}
				heads[rec.Channel] = head
			}
			ver = head
		}
		if ver == "" || seen[ver] {
			continue
		}
		seen[ver] = true
		m, err := release.AuthorizedManifest(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app, ver)
		if err != nil {
			return nil, fmt.Errorf("release %s: %w", ver, err)
		}
		if m == nil {
			return nil, fmt.Errorf("release %s: no manifest", ver)
		}
		for name := range m.Processes {
			if release.ValidWorkerName(name) {
				declared[name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(declared)), nil
}

// writeProcessSize is the change itself: inside the app mutation, the next
// policy in memory (the base with the table's sizes and the change in
// hand), the signature, the one transaction, then the publication and its
// confirmation. committed is true once the transaction committed: the
// setting stands, and a refusal after it is the publication's. Once the
// mutation has settled, refused or not, a publication that may have landed
// moves the app-policy token (bumpSerialAppPolicy, #1357), so boxes take it
// within seconds, as after a policy PUT.
func (s *Server) writeProcessSize(ctx context.Context, d processSizeDoor, c processSizeChange) (reply policyReply, committed bool, ref *doorRefusal) {
	acct, app := d.acct, d.app
	// Check the holding before mutation admission reads SQL, as the PUT.
	_, done, ref := s.policyAttempt(ctx, d.hold)
	done()
	if ref != nil {
		return policyReply{}, false, ref
	}
	var (
		refusal  *doorRefusal
		ran      bool
		announce bool
	)
	errRefused := errors.New("console: process size: refused")
	err := s.appMutation(ctx, acct, app, policyAuditAction, func(ctx context.Context) error {
		ran = true
		reply, committed, announce, refusal = s.recordProcessSize(ctx, d, c)
		if refusal != nil {
			return errRefused
		}
		return nil
	})
	if announce {
		s.bumpSerialAppPolicy(ctx)
	}
	switch {
	case refusal != nil:
		return policyReply{}, committed, refusal
	case !ran:
		s.policyLogf("console: process size %s/%s: %v", acct.Sqid, app, err)
		return policyReply{}, false, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyRecordFailedMsg}
	case err != nil:
		// Recorded and published; only the mutation's own close failed.
		s.policyLogf("console: process size %s/%s: after the write: %v", acct.Sqid, app, err)
	}
	return reply, committed, nil
}

// recordProcessSize is writeProcessSize inside the mutation. announce is
// publishPolicy's landed.
func (s *Server) recordProcessSize(ctx context.Context, d processSizeDoor, c processSizeChange) (reply policyReply, committed, announce bool, ref *doorRefusal) {
	acct, app, hold, base := d.acct, d.app, d.hold, d.base
	failed := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyRecordFailedMsg}
	if ref := s.policyDemoRefusal(acct, app, base.base); ref != nil {
		return policyReply{}, false, false, ref
	}
	next := maps.Clone(d.table)
	if next == nil {
		next = map[string]string{}
	}
	from := next[c.worker]
	if c.size == "" {
		delete(next, c.worker)
	} else {
		next[c.worker] = c.size
	}
	if len(next) == 0 {
		next = nil
	}
	p := base.base
	// The table is the authority: an entry the base carries (a record a
	// re-sign or a PUT adopted from the bucket, or a database restored
	// from before a set)
	// that neither the table nor this change holds is removed by this
	// revision. It is a removal (spec §6.2): named in the state, and
	// audited (PZ-38) in the transaction beside the door's own row.
	// And a wanted entry the base lacks (an older writer dropped it, and no
	// read has seen it yet) that this revision carries is put back: a
	// repair, recorded as one (PZ-28, Review D P2-1). A clear of it is not.
	restored := processSizesRestored(d.table, p.ProcessSizes, next, base.etag != "" && p.Revision != 0)
	var removed []string
	if _, extra := psDiff(d.table, p.ProcessSizes); len(extra) > 0 {
		_, gone := psDiff(next, p.ProcessSizes)
		for _, e := range extra {
			if slices.Contains(gone, e) {
				removed = append(removed, e)
			}
		}
	}
	p.EgressAllow, p.Sizes, p.ProcessSizes = slices.Clone(p.EgressAllow), maps.Clone(p.Sizes), next
	p.Account, p.App, p.Revision, p.SignedAt = acct.Sqid, app, base.next, time.Now().UTC()
	_, done, ref := s.policyAttempt(ctx, hold)
	if ref != nil {
		return policyReply{}, false, false, ref
	}
	wire, err := apppolicy.Sign(s.cfg.Key, p)
	done()
	if err != nil {
		s.policyLogf("console: process size %s/%s: sign: %v", acct.Sqid, app, err)
		return policyReply{}, false, false, failed
	}
	if f := s.processSizeHooks.doorBeforeRecord; f != nil {
		f(acct.Sqid, app)
	}
	value := func(size string) string {
		if size == "" {
			return processSizeNone
		}
		return size
	}
	now := s.now()
	audit := policyAuditEvent{AccountID: acct.ID, App: app, Address: c.by, Action: policyAuditAction, At: now,
		Detail: pzFill(processSizeAuditMsg, "{worker}", c.worker, "{from}", value(from), "{to}", value(c.size))}
	rec := policyRecording{lifetime: d.lifetime, rev: base.next, wire: wire, absent: base.etag == "", wantedEmpty: len(next) == 0,
		audit: &audit, change: &c, extra: removed, missing: restored}
	if len(removed) > 0 {
		rec.before = append(rec.before, policyAuditEvent{AccountID: acct.ID, App: app, Address: c.by, Action: policyAuditAction, At: now,
			Detail: processSizeRemovedDetail(removed, base.next)})
	}
	if len(restored) > 0 {
		rec.before = append(rec.before, policyAuditEvent{AccountID: acct.ID, App: app, Address: c.by, Action: policyAuditAction, At: now,
			Detail: processSizeRepairDetail(psEvent{Missing: restored}, next, base.next)})
	}
	if err := s.recordPolicyTracked(ctx, acct, app, rec, now); err != nil {
		s.policyLogf("console: process size %s/%s: record revision %d: %v", acct.Sqid, app, base.next, err)
		return policyReply{}, false, false, processSizeRecordRefusal(app, err, failed)
	}
	// The content this holding builds on is now the table's.
	s.markPolicyTouched(acct.Sqid+"/"+app, hold.n)
	newETag, announce, ref := s.publishPolicy(ctx, acct, app, hold, wire, base.next, base.etag)
	// A failed synced mark is logged there and leaves the state owed.
	_, _ = s.confirmPublished(ctx, acct, app, d.lifetime, base.next, newETag, refusalErr(ref))
	if ref != nil {
		return policyReply{}, true, announce, ref
	}
	return policyReply{Policy: p, ETag: newETag}, true, announce, nil
}

// policyRecording is one recorded revision of an app whose process sizes
// are tracked: what recordPolicyTracked writes in one transaction. absent
// says the base read found no bucket object; wantedEmpty that the sizes
// the revision carries are none. change, when not nil, is the door's change
// of the table; audit, when not nil, is the row inserted with it. extra is
// the entries (worker=size) the policy the write builds on carried and the
// table lacks, which the revision removes; missing the wanted workers that
// policy lacked, which the revision puts back (processSizesRestored).
// repair says the revision is the re-sign's repair.
type policyRecording struct {
	lifetime            string
	rev                 uint64
	wire                []byte
	absent, wantedEmpty bool
	audit               *policyAuditEvent
	change              *processSizeChange
	extra, missing      []string
	repair              bool
	// before, with change, is the audit rows inserted ahead of audit: the
	// removal of the entries in extra (PZ-38), and the repair of the
	// workers in missing (PZ-28).
	before []policyAuditEvent
}

// processSizesRestored is the workers a write puts back: wanted before the
// change (was), lacking or at another size in the policy the write builds
// on (base), and carried by the revision it records (next). The base is an
// older writer's when it lacks them, so the revision is a repair (Review D
// P2-1). A worker the change clears is not put back: an intentional clear
// stays an ordinary clear. None when the base is not a recorded policy whose
// object is in the bucket (recorded false): an absent object is owed, not
// dropped, and an empty base has dropped nothing.
func processSizesRestored(was, base, next map[string]string, recorded bool) []string {
	if !recorded {
		return nil
	}
	missing, _ := psDiff(was, base)
	var out []string
	for _, worker := range missing {
		if next[worker] != "" {
			out = append(out, worker)
		}
	}
	return out
}

// processSizeRecordRefusal is the door's answer to a recording that
// failed with err: PZ-59 (409) when the publication state moved under both
// of recordPolicyTracked's attempts, since the door sent no precondition
// and the policy PUT's "read it again" is not its answer; failed for
// anything else.
func processSizeRecordRefusal(app string, err error, failed *doorRefusal) *doorRefusal {
	if errors.Is(err, errProcessSizePublicationMoved) {
		return &doorRefusal{Status: http.StatusConflict, Msg: pzFill(processSizeMovedMsg, "{app}", app)}
	}
	return failed
}

// recordPolicyTracked records r and moves the publication state with it,
// in one transaction. The state it writes is nextProcessSizePublication's:
// the stored state, read here and never assembled in memory, after the
// entries the revision removes (psSeenRecordedExtra, which makes it a
// removal) or else the wanted entries it puts back (psSeenRecordedMissing,
// a drop the revision repairs), an absence the base read saw (psSeenAbsent) and then the
// recording: psRepairStarted for a repair of an open incident, psRecorded
// for every other revision. The write is a compare-and-set on the state read; when a
// policy GET moved it in between, the state is read and the events applied
// once more, and a second loss is errProcessSizePublicationMoved (pre-flight
// ruling C9).
func (s *Server) recordPolicyTracked(ctx context.Context, acct *Account, app string, r policyRecording, now time.Time) error {
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		var was psPublication
		if was, err = s.store.ProcessSizePublication(ctx, r.lifetime); err != nil {
			return err
		}
		pub := was
		switch {
		case len(r.extra) > 0:
			pub, _ = nextProcessSizePublication(pub, psEvent{Kind: psSeenRecordedExtra, Extra: r.extra, Missing: r.missing, Now: now})
		case len(r.missing) > 0:
			pub, _ = nextProcessSizePublication(pub, psEvent{Kind: psSeenRecordedMissing, Missing: r.missing, Now: now})
		}
		if r.absent {
			pub, _ = nextProcessSizePublication(pub, psEvent{Kind: psSeenAbsent, WantedEmpty: r.wantedEmpty, Now: now})
		}
		// Which event the recording is, never which state follows: a
		// repair that finds no open incident (a writer settled it since
		// the observation) is a recorded revision like any other.
		recorded := psEvent{Kind: psRecorded, Revision: r.rev, Now: now}
		if r.repair && pub.open() {
			recorded.Kind = psRepairStarted
		}
		pub, _ = nextProcessSizePublication(pub, recorded)
		if c := r.change; c != nil {
			err = s.store.RecordPolicyWithProcessSize(ctx, acct.ID, app, r.rev, r.wire, r.lifetime, c.worker, c.size, c.by, was, pub, *r.audit, r.before, now)
		} else {
			err = s.store.RecordPolicyAndPublication(ctx, acct.ID, app, r.rev, r.wire, r.lifetime, was, pub, r.audit)
		}
		if !errors.Is(err, errProcessSizePublicationMoved) {
			return err
		}
	}
	return err
}

// psConfirmAttempts bounds confirmPublished's compare-and-set loop.
const psConfirmAttempts = 3

// confirmPublished is the one definition of published (spec §6.2): the
// object was put AND the console's row was marked synced. After a
// publication of revision rev (pubErr its failure, newETag the ETag it got
// back) it marks the row synced (Store.SyncedAppPolicy) and only then
// applies psPublished; a failure of the publication or of the mark applies
// psPublishFailed, which leaves the state as it is. The state is written by
// compare-and-set on the state read; on a lost swap it reads again and
// applies its event to what it finds. It returns the state it left. The
// door, the policy PUT and the re-sign all call it, and nothing else
// applies psPublished. markErr is the synced mark's failure, nil when the
// publication itself failed or the mark was made: the re-sign pass reports
// it as a failed job, as it does for an app with no process size.
func (s *Server) confirmPublished(ctx context.Context, acct *Account, app, lifetime string, rev uint64, newETag string, pubErr error) (left psPublication, markErr error) {
	if pubErr == nil {
		if err := s.store.SyncedAppPolicyContext(ctx, acct.ID, app, rev, newETag); err != nil {
			// The row stays pending, so the re-sign pass keeps it a
			// candidate, and its observation settles the state.
			s.policyLogf("console: app policy %s/%s: mark revision %d published: %v", acct.Sqid, app, rev, err)
			pubErr, markErr = err, err
		}
	}
	ev := psEvent{Kind: psPublished, Revision: rev, Now: s.now()}
	if pubErr != nil {
		ev.Kind = psPublishFailed
	}
	var was psPublication
	for attempt := 0; attempt < psConfirmAttempts; attempt++ {
		var err error
		if was, err = s.store.ProcessSizePublication(ctx, lifetime); err != nil {
			s.policyLogf("console: app policy %s/%s: publication state: %v", acct.Sqid, app, err)
			return was, markErr
		}
		next, _ := nextProcessSizePublication(was, ev)
		if ev.Kind == psPublishFailed || psSame(was, next) {
			return next, markErr // nothing to write: the state is as stored
		}
		swapped, err := s.store.CompareAndSetProcessSizePublication(ctx, lifetime, was, next)
		if err != nil {
			s.policyLogf("console: app policy %s/%s: publication state %s at revision %d: %v", acct.Sqid, app, next.State, rev, err)
			return was, markErr
		}
		if swapped {
			return next, markErr
		}
	}
	s.policyLogf("console: app policy %s/%s: publication state moved %d times while revision %d was confirmed", acct.Sqid, app, psConfirmAttempts, rev)
	return was, markErr
}

// policyProcessSizes is the process sizes a policy write publishes for app:
// the console's table (spec §6.2: written from the table on every policy
// write), nil for none, with the app's lifetime. A console that ignores
// process sizes (processSizesIgnored: host claims, or a gated store)
// publishes none whatever its table holds, and gets no lifetime, so no
// caller there reads or writes a publication state: no worker runs under
// host claims, and the door refuses there.
func (s *Server) policyProcessSizes(ctx context.Context, acct *Account, app string) (sizes map[string]string, lifetime string, err error) {
	if s.processSizesIgnored() {
		return nil, "", nil
	}
	lifetime, sizes, err = s.store.AppProcessSizes(ctx, acct.ID, app)
	if err != nil {
		return nil, "", fmt.Errorf("process sizes: %w", err)
	}
	if len(sizes) == 0 {
		sizes = nil
	}
	return sizes, lifetime, nil
}

// policyProcessSizeView fills reply's process-size fields from the
// console's own tables: the wanted sizes, the stored publication state
// (nothing for none and published) and, when undeclared is asked, the
// entries no serving release declares. An app with no process size and no
// state adds nothing, and reads nothing beyond the two tables. A read of
// either table that fails is logged, its field is left out, and it is
// returned: the policy GET refuses on it (Review C R3 P2-2), since an
// omitted state reads as a confirmed one, while the door, whose write has
// landed, answers without it. The undeclared entries are information: a
// read for them that fails is logged and the field left out.
func (s *Server) policyProcessSizeView(ctx context.Context, acct *Account, app string, reply *policyReply, undeclared bool) error {
	lifetime, sizes, err := s.store.AppProcessSizes(ctx, acct.ID, app)
	if err != nil {
		s.policyLogf("console: app policy %s/%s: process sizes: %v", acct.Sqid, app, err)
		return err
	}
	if lifetime == "" {
		return nil
	}
	if len(sizes) > 0 {
		reply.WantedProcessSizes = sizes
	}
	pub, err := s.store.ProcessSizePublication(ctx, lifetime)
	if err != nil {
		s.policyLogf("console: app policy %s/%s: publication state: %v", acct.Sqid, app, err)
		return err
	}
	reply.ProcessSizePublication = pub.view()
	if !undeclared || len(sizes) == 0 {
		return nil
	}
	all, ok := s.policySizeRecords(ctx, acct, app, "")
	if !ok {
		return nil
	}
	declared, err := s.declaredWorkers(ctx, acct, app, processSizeRecords(all))
	if err != nil {
		s.policyLogf("console: app policy %s/%s: serving releases: %v", acct.Sqid, app, err)
		return nil
	}
	for _, worker := range slices.Sorted(maps.Keys(sizes)) {
		if !slices.Contains(declared, worker) {
			reply.UndeclaredProcessSizes = append(reply.UndeclaredProcessSizes, worker)
		}
	}
	return nil
}

// ---- creates of an app with a process size ----------------------------------

// The create doors' kinds, as sizedCreate asks them. A seed door and the
// import door leave their record unlabelled on purpose, to be labelled by
// its binding once the copy has run.
const (
	createDoorSeed   = "seed"
	createDoorImport = "import"
)

type createDoorKey struct{}

// withCreateDoor is ctx naming the create door whose record write it
// carries, for the locked record writers (sizedCreate).
func withCreateDoor(ctx context.Context, door string) context.Context {
	return context.WithValue(ctx, createDoorKey{}, door)
}

// createDoorOf is the door withCreateDoor named, "" for the ordinary
// create.
func createDoorOf(ctx context.Context) string {
	door, _ := ctx.Value(createDoorKey{}).(string)
	return door
}

// seedCreateDoor is the door kind of a seed door's record.
func seedCreateDoor(rec provision.Record) string {
	if rec.Seed != nil && rec.Seed.Kind == seeds.KindImport {
		return createDoorImport
	}
	return createDoorSeed
}

// sizedCreateEarly is sizedCreate as the instance create runs it before
// any paid work (Review D P2-2): after the ordinary labeller and before the
// private store is provisioned, so a create the size or label rule refuses
// leaves no store behind. Its result is kept through the write: a record it
// labels reaches the locked writer labelled. The writer's own sizedCreate,
// under the app lock (ruling C14), still decides; this one answers the same
// refusals early. It does not call the createRead seam, which marks the
// decision under the app lock.
func (s *Server) sizedCreateEarly(ctx context.Context, acct *Account, app string, rec *provision.Record, door string) *doorRefusal {
	return s.sizedCreateWith(ctx, acct, app, rec, door, nil)
}

// sizedCreateRefused is the instance create's early process-size
// admission (sizedCreateEarly) as one call: a refusal is written to w,
// with the ordinary create's Retry-After on C39, and reported true; a pass
// marks the create stage instanceCreateAfterSizeCheck. door is the seed
// door's kind for a seed or an import, "" for the ordinary create.
func (s *Server) sizedCreateRefused(ctx context.Context, w http.ResponseWriter, acct *Account, app string, rec *provision.Record, door, fleetName string) bool {
	ref := s.sizedCreateEarly(ctx, acct, app, rec, door)
	if ref == nil {
		instanceCreateStage(instanceCreateAfterSizeCheck, rec.Host)
		return false
	}
	if fleetName != "" && ref.Msg == msgFleetCreateUnavailable(fleetName) {
		w.Header().Set("Retry-After", fleetCreateRetryAfter) // C39 only
	}
	jsonError(w, ref.Status, ref.Msg)
	return true
}

// seedRequestDoor is the create door kind of a seed request: an import's
// when imp, else a seed's.
func seedRequestDoor(imp bool) string {
	if imp {
		return createDoorImport
	}
	return createDoorSeed
}

// lateCreateRefusal is what the instance create adds to a refusal from its
// record writer, under the app lock: the writer's C39 (sizedCreate) gets
// the ordinary create's Retry-After, and a refusal after the store walk
// (a size set since the early check) logs the store it leaves behind, as
// the sibling-apex undo does (#408 §3): listed by carlos store status and
// reused by a retry of this host.
func lateCreateRefusal(w http.ResponseWriter, ref *doorRefusal, fleetName, privateBucket, sqid, app, host string) {
	if fleetName != "" && ref.Msg == msgFleetCreateUnavailable(fleetName) {
		w.Header().Set("Retry-After", fleetCreateRetryAfter)
	}
	if privateBucket != "" {
		log.Printf("console: api instances create %s/%s/%s: refused after the store walk; its store %s WAS LEFT BEHIND", sqid, app, host, privateBucket)
	}
}

// sizedCreate is the create doors' rule for an app with a process size
// (spec §6.1): every process-capable record of such an app is labelled to
// a box or assigned as copies from the moment it is written, because
// provisioning lets any box of the fleet take a record that is neither.
// Each locked record writer calls it on the record it is about to persist,
// under the app lock it holds (pre-flight ruling C14), which the
// process-size door holds too.
//
//   - a static record: nil at once, nothing read; an untracked app: nil,
//     nothing read beyond its marker (sizedCreateSizes); a tracked app
//     with no process size: nil, nothing read beyond the table;
//   - a seed or an import (door): PZ-41, since those doors leave their
//     record unlabelled on purpose;
//   - a record already labelled or assigned: nil;
//   - a fleet with exactly one active box, where the ordinary create
//     labels nothing: the box passes the destination gate
//     (appDestinationRefusal) and the ordinary create labeller then labels
//     rec to it (fleetCreateLabelIn), marking the box and stamping the
//     label time. Not on a host-claim console, which labels nothing here;
//   - a fleet with no active box is PZ-57; a record the platform cannot
//     place is PZ-58 with C46's reason; anything else PZ-56. These are the
//     create's own lines: the instance does not exist yet, so PZ-32's
//     "label it first" is not its answer.
func (s *Server) sizedCreate(ctx context.Context, acct *Account, app string, rec *provision.Record, door string) *doorRefusal {
	return s.sizedCreateWith(ctx, acct, app, rec, door, s.processSizeHooks.createRead)
}

// sizedCreateWith is sizedCreate with read, the seam called once the table
// is read (nil for none).
func (s *Server) sizedCreateWith(ctx context.Context, acct *Account, app string, rec *provision.Record, door string, read func(sqid, app string, sized bool)) *doorRefusal {
	// A static record has no process: it is made as before, with no read
	// that could refuse it (Review D P2-4).
	if s.store == nil || acct == nil || !processCapable(*rec) {
		return nil
	}
	sizes, err := s.sizedCreateSizes(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: create %s/%s/%s: process sizes: %v", acct.Sqid, app, rec.Host, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyReadFailedMsg}
	}
	if read != nil {
		read(acct.Sqid, app, len(sizes) > 0)
	}
	if len(sizes) == 0 {
		return nil
	}
	if door == createDoorSeed || door == createDoorImport {
		return &doorRefusal{Status: http.StatusConflict, Msg: pzFill(processSizeSeedMsg, "{app}", app)}
	}
	if rec.FleetBox != "" || rec.ReplicaAssignment != nil {
		return nil
	}
	unlabelled := &doorRefusal{Status: http.StatusConflict, Msg: pzFill(processSizeCreateMsg, "{app}", app, "{host}", rec.Host)}
	ctx = withAppPolicyMemo(ctx)
	fleet, placed := registry.FleetPlacement(rec.Region)
	if !placed {
		// Not a fleet: the destination gate's own refusal for the app.
		if ref := s.appDestinationRefusal(ctx, acct, app, sizeBox{Box: rec.Region}); ref != nil {
			return ref
		}
		return unlabelled
	}
	if s.cfg.HostClaim {
		return unlabelled
	}
	// The whole view, which a one-box fleet's ordinary read is not.
	v, verr := s.loadFleetViewRequiredAt(ctx, fleet, time.Now(), true)
	if verr != nil || len(v.Boxes) != 1 {
		if verr != nil {
			log.Printf("console: create %s/%s/%s: fleet %s view: %v", acct.Sqid, app, rec.Host, fleet, verr)
			return unlabelled
		}
		if len(v.Boxes) == 0 && v.Complete {
			return &doorRefusal{Status: http.StatusConflict, Msg: pzFill(processSizeCreateNoBoxMsg, "{app}", app, "{host}", rec.Host)}
		}
		return unlabelled
	}
	if ref := s.appDestinationRefusal(ctx, acct, app, v.Boxes[0].sizeBox(fleet)); ref != nil {
		return ref
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		log.Printf("console: create %s/%s/%s: registry: %v", acct.Sqid, app, rec.Host, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgFleetCreateUnavailable(fleet)}
	}
	var (
		head    *channelHead
		headErr error
	)
	if rec.KindOrDefault() == "instance" {
		head, headErr = s.readChannelHeadChecked(ctx, acct.Sqid, app, rec.Channel)
	}
	unplaceable := func(host, reason string) string {
		return pzFill(processSizeCreateUnplaceableMsg, "{app}", app, "{host}", host, "{reason}", reason)
	}
	return s.fleetCreateLabelIn(ctx, reg, fleet, v, nil, rec, head, headErr, v.Boxes, unplaceable)
}

// sizedCreateSizes is the process sizes a create of the live app under
// (accountID, app) is judged on. Its first read is the app's lifetime with
// its tracked marker (AppLifetimeTracked, ruling F2), in the place of the
// wanted-table read it replaces: an untracked app, a trashed one or none
// has no size, and reads neither size table. A tracked app's table is then
// read, and a failure of either read is returned: the create fails
// closed.
func (s *Server) sizedCreateSizes(ctx context.Context, accountID int64, app string) (map[string]string, error) {
	_, trashed, tracked, err := s.store.AppLifetimeTracked(ctx, accountID, app)
	switch {
	case errors.Is(err, errAppLifetimeNone):
		return nil, nil
	case err != nil:
		return nil, err
	case !tracked || trashed:
		return nil, nil
	}
	_, sizes, err := s.store.AppProcessSizes(ctx, accountID, app)
	return sizes, err
}

// sizedCreateRecord is sizedCreate for a writer that holds no account
// (createRecordMarkedLocked): the account is read by the record's sqid. An
// account that cannot be read refuses; one that does not exist has no
// process size.
func (s *Server) sizedCreateRecord(ctx context.Context, rec *provision.Record) *doorRefusal {
	if s.store == nil {
		return nil
	}
	acct, err := s.store.AccountBySqid(rec.Account)
	if err != nil {
		log.Printf("console: create %s/%s/%s: account: %v", rec.Account, rec.App, rec.Host, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyReadFailedMsg}
	}
	return s.sizedCreate(ctx, acct, rec.App, rec, createDoorOf(ctx))
}
