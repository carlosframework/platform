// The app policy door (instance sizes and egress spec §6, #328, #329):
// GET and PUT /api/cli/apps/{account}/{app}/policy, the operator's view and
// edit of one app's policy object (internal/apppolicy): the private
// addresses its instances may reach and the sizes they run at.
//
// GATE: system operators only, both doors: apiSystemRoller (an owner of the
// ops account, or an address on CARLOS_SYSTEM_OPERATORS) in the handler, and
// the ZERO role Set at the mux (authcli.go). An egress allow opens private
// addresses to an app's instances, so no credential an app holds may reach
// the door that writes it, and no service role is the right holder of an
// operator's decision.
//
// The audit is not best-effort here, unlike s.audit: spec §6 says every
// change is recorded, so the event is written first, inside the write, and a
// change whose event could not be written is refused before anything is
// signed, recorded or published.
//
// Revisions. A box keeps the highest revision it has verified, so every write
// is signed one above both the revision the bucket's verified record carries
// and the one this console's table last recorded (apppolicy_store.go). The
// table is the authority for content once a revision is recorded: the door
// records the signed bytes BEFORE it writes them to the bucket, so a write
// whose reply is lost, or a bucket writer that puts an older record back, can
// never leave the console building on, or re-signing, content older than
// what it last signed (Astra plan R1-1). The change stands once recorded; a
// failed publication is finished by the re-sign pass or the next write.
//
// One writer per bucket (ruling 10, policylease.go). Nothing is signed
// without the writer lease, and every signing and publication attempt is
// bound to the holding the write began under (policyAttempt). A NEW holding
// means another console may have written since this one last did, so the
// first write of an app in a new holding builds on the bucket's verified
// record rather than on this console's table, unless the bucket still holds
// exactly what this console last published (then a publication a crash
// interrupted is still finished). A directory deployment's console is the
// only writer by construction and never rebases.
package console

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/egressaddr"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Door copy (approved by delegation, Luna pass 2026-10-26; deck copy-instance-policy-plan1.md;
// the two size lists are PS-2-C09 and PS-2-C13 of the S2 deck).
const (
	policyNothingMsg       = "nothing to set: send egress_allow, default_size or size"
	policyDefaultSizeMsg   = "default_size must be small, standard, large, xlarge, one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, or empty for the build's size"
	policySizeMsg          = "size must be small, standard, large, xlarge, one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, or default"
	policyNoInstanceMsg    = "no instance %s in this app"
	policyPreconditionMsg  = "send If-Match with the policy's etag, or If-None-Match: * when there is none"
	policyChangedMsg       = "the policy changed since it was read. read it again and retry"
	policyRecordFailedMsg  = "the change could not be recorded, so it was not made. try again"
	policyAuditFailedMsg   = "the change could not be audited, so it was not made. try again"
	policyUnpublishedMsg   = "the change is recorded but not yet published. run the command again to publish it now"
	policyReadFailedMsg    = "could not read the policy. try again"
	policyAppReplacedMsg   = "the app was deleted, renamed or moved while the change was being made, so it was not made"
	policyInvalidHostMsg   = "invalid host"
	policyAuditAction      = "app-policy"
	policyBodyLimit        = 8 << 10
	policySizeValueDefault = "default"
)

// policyPutReq is the PUT body. null or absent leaves a field as it is; []
// clears the allow; "" clears the default size; a size value of "default"
// removes that host's override.
type policyPutReq struct {
	EgressAllow *[]string      `json:"egress_allow"`
	DefaultSize *string        `json:"default_size"`
	Size        *policySizeReq `json:"size"`
	// clearedStale is set by applyPolicyChange, never decoded: the PUT
	// clears an override whose instance has since been recreated (its
	// record's CreatedAt differs), so the clear changes no effective size
	// (policyClearedOverrideChecks, #892).
	clearedStale bool
}

type policySizeReq struct {
	Host  string `json:"host"`
	Value string `json:"value"`
}

// policyReply is both doors' answer. ETag is the object's ("" when there is
// none) and is also the ETag header. NotChecked is checkEgressGrant's.
type policyReply struct {
	Policy     apppolicy.Policy `json:"policy"`
	ETag       string           `json:"etag"`
	NotChecked []string         `json:"not_checked"`
	Stale      []string         `json:"stale_overrides,omitempty"`
	// EgressConflicts (GET only) is the policy's allowed addresses that the
	// fleet-address report last found on a fleet box (#328).
	EgressConflicts []string `json:"egress_conflicts,omitempty"`
	// Committed (PUT only) is each box's committed figure after a size
	// change (policysize.go): information, never a gate.
	Committed []sizeCommittedBox `json:"committed,omitempty"`
	// Warnings is information, never a gate: on a PUT, PS-2-C03 for each
	// fleet box whose sizes may add up to more than its budget after a
	// fleet size change (fleetSizeWarnings, #892 S2 P8); on the GET and
	// every PUT, PS-2-C18 for each instance already too big to deploy
	// beside itself at the app's copies (fleetOverlapWarnings, #892).
	Warnings []string `json:"warnings,omitempty"`
}

// policyLock is the app's policy mutex, the store's (Store.AppPolicyLock), so
// every path that frees the name or moves an app onto it takes the same one
// (apppolicy_names.go). The door holds it from before its base read until its
// reply; the re-sign pass and a create that clears an earlier app's policy
// share it.
func (s *Server) policyLock(accountID int64, app string) *sync.Mutex {
	return s.store.AppPolicyLock(accountID, app)
}

// policyTouched reports whether holding n already chose a base for key.
// Holdings are numbered from 1, so n 0 (a reader holding nothing) is never
// touched.
func (s *Server) policyTouched(key string, n uint64) bool {
	s.policySyncedMu.Lock()
	defer s.policySyncedMu.Unlock()
	got, ok := s.policySynced[key]
	return ok && got == n
}

func (s *Server) markPolicyTouched(key string, n uint64) {
	s.policySyncedMu.Lock()
	defer s.policySyncedMu.Unlock()
	if s.policySynced == nil {
		s.policySynced = map[string]uint64{}
	}
	s.policySynced[key] = n
}

// policyReadHolding is the holding a read evaluates the base rules under:
// the current one while its lease is healthy, else holding 0, which no write
// ever marks, so a console not holding the lease shows what a takeover would
// build on. It takes no lease.
func (s *Server) policyReadHolding() policyHolding {
	if s.cfg.Bucket == "" {
		return policyHolding{n: 1, sole: true}
	}
	s.policyStateMu.Lock()
	cur := s.policyCur
	s.policyStateMu.Unlock()
	if cur != nil && cur.h.lease.Err() == nil {
		return cur.h
	}
	return policyHolding{}
}

// policyPub is the key policies verify against: the signing key's own half
// when this console signs, else the pinned release key.
func (s *Server) policyPub() ed25519.PublicKey {
	if len(s.cfg.Key) == ed25519.PrivateKeySize {
		if pub, ok := s.cfg.Key.Public().(ed25519.PublicKey); ok {
			return pub
		}
	}
	return s.cfg.ReleasePub
}

// policyRefusal is a policyBase failure with the answer the door gives.
type policyRefusal struct {
	status int
	msg    string
	err    error
}

func (e *policyRefusal) Error() string { return e.err.Error() }
func (e *policyRefusal) Unwrap() error { return e.err }

// policyBase reads the bucket's object and the table's row and chooses the
// policy a write builds on (Task 9 step 7): the base, the bucket's ETag ("" for
// no object), the revision the next write signs, and the row (as adopted, when
// commit adopted the bucket's record). commit is false for a read: nothing is
// recorded and no holding is marked.
func (s *Server) policyBase(ctx context.Context, acct *Account, app string, h policyHolding, commit bool) (base apppolicy.Policy, etag string, next uint64, row AppPolicyRow, err error) {
	base, etag, next, row, _, err = s.policyBaseFor(ctx, acct, app, h, commit)
	return base, etag, next, row, err
}

// policyBaseFor is policyBase that also answers the app's current
// incarnation under claims ("" without), which the door stamps.
func (s *Server) policyBaseFor(ctx context.Context, acct *Account, app string, h policyHolding, commit bool) (base apppolicy.Policy, etag string, next uint64, row AppPolicyRow, cur string, err error) {
	r, err := s.readPolicyBase(ctx, acct, app, h, commit)
	return r.base, r.etag, r.next, r.row, r.cur, err
}

// policyBaseRead is readPolicyBase's whole answer: policyBaseFor's, and the
// bucket's object as read (bucket nil when it is absent or does not verify),
// which the re-sign pass compares with the recorded bytes.
type policyBaseRead struct {
	base   apppolicy.Policy
	etag   string
	next   uint64
	row    AppPolicyRow
	cur    string
	bucket *apppolicy.Policy
	wire   []byte
}

func (s *Server) readPolicyBase(ctx context.Context, acct *Account, app string, h policyHolding, commit bool) (policyBaseRead, error) {
	var (
		base apppolicy.Policy
		row  AppPolicyRow
		cur  string
		err  error
	)
	pub := s.policyPub()
	key := acct.Sqid + "/" + app
	b, wire, etag, gerr := apppolicy.GetForUpdate(ctx, s.cfg.Releases, pub, acct.Sqid, app)
	absent := false
	switch {
	case gerr == nil:
	case errors.Is(gerr, os.ErrNotExist):
		absent, etag = true, ""
	case errors.Is(gerr, apppolicy.ErrUnverifiable):
		b = nil
	default:
		return policyBaseRead{base: base, row: row}, &policyRefusal{http.StatusBadGateway, policyReadFailedMsg, gerr}
	}
	row, err = s.store.AppPolicyRecordContext(ctx, acct.ID, app)
	if err != nil {
		return policyBaseRead{base: base, row: row}, &policyRefusal{http.StatusBadGateway, policyReadFailedMsg, err}
	}
	recorded := row.Revision
	var bucketRev uint64
	if b != nil {
		bucketRev = b.Revision
	}
	adopt := func() error {
		if !commit {
			return nil
		}
		if err := s.store.AdoptAppPolicyContext(ctx, acct.ID, app, b.Revision, wire, etag); err != nil {
			return &policyRefusal{http.StatusServiceUnavailable, policyRecordFailedMsg, err}
		}
		row = AppPolicyRow{AccountID: acct.ID, Sqid: acct.Sqid, App: app, Revision: max(recorded, b.Revision),
			Wire: wire, SyncedETag: etag}
		return nil
	}
	// durable is false when the base chosen is not represented in the
	// table, so marking the holding would change what the next request
	// builds on.
	durable := true
	notBuilding := func(why error) {
		s.policyLogf("console: app policy %s/%s: not building on the stored object: %v", acct.Sqid, app, why)
	}

	switch {
	case absent:
		// An absent object is a purge, a create-time clear or a first write
		// that never landed. The re-sign pass never revives one, so neither
		// does the door: the recorded content is not used.
		base = apppolicy.Policy{V: 1}
	case !h.sole && !s.policyTouched(key, h.n) && etag != row.SyncedETag && !bytes.Equal(wire, row.Wire):
		// A new holding, and the bucket holds something this console did not
		// last publish: another console may have written it.
		if b == nil {
			// Nothing to adopt, so the takeover's empty base lives only in
			// this decision. The holding is not marked: until a write
			// records new content (writePolicy marks it then), every
			// request of this holding decides again and starts empty,
			// never on the older recorded content a refused write would
			// otherwise expose.
			notBuilding(gerr)
			base = apppolicy.Policy{V: 1}
			durable = false
			break
		}
		if err := adopt(); err != nil {
			return policyBaseRead{base: base, row: row}, err
		}
		base = *b
		s.policyLogf("console: app policy %s/%s: new writer holding; building on the bucket's record (revision %d)",
			acct.Sqid, app, b.Revision)
	case b != nil && b.Revision > recorded:
		// A database restored from backup, or a record this console signed
		// and then lost the row of: only a holder of the release key signs
		// one, so it is adopted.
		if err := adopt(); err != nil {
			return policyBaseRead{base: base, row: row}, err
		}
		base = *b
	case recorded > 0:
		p, err := apppolicy.OpenKey(pub, row.Wire, acct.Sqid, app)
		if err != nil {
			return policyBaseRead{base: base, row: row}, &policyRefusal{http.StatusBadGateway, policyReadFailedMsg, err}
		}
		base = p
		switch {
		case b == nil:
			notBuilding(gerr)
		case b.Revision < recorded:
			notBuilding(fmt.Errorf("it is revision %d, below the recorded %d", b.Revision, recorded))
		case !samePolicyPayload(wire, row.Wire):
			notBuilding(fmt.Errorf("it is revision %d with other content than the recorded one", b.Revision))
		}
	default:
		// No row, and an object that does not verify.
		notBuilding(gerr)
		base = apppolicy.Policy{V: 1}
	}

	if s.cfg.HostClaim {
		cur, err = s.store.ClaimAppID(acct.ID, app)
		if err != nil {
			return policyBaseRead{base: base, row: row}, &policyRefusal{http.StatusServiceUnavailable, policyReadFailedMsg, err}
		}
		if base.AppID != cur {
			// A predecessor's policy that a failed create-time clear left.
			if base.Revision != 0 {
				s.policyLogf("console: app policy %s/%s: stored policy is for incarnation %q, not %q; starting empty",
					acct.Sqid, app, base.AppID, cur)
			}
			base = apppolicy.Policy{V: 1}
		}
	}
	if commit && durable {
		s.markPolicyTouched(key, h.n)
	}
	return policyBaseRead{base: base, etag: etag, next: max(recorded, bucketRev) + 1, row: row, cur: cur,
		bucket: b, wire: wire}, nil
}

// samePolicyPayload reports whether two signed records carry the same
// payload, whatever their signatures.
func samePolicyPayload(a, b []byte) bool {
	var wa, wb struct {
		Payload string `json:"payload"`
	}
	if json.Unmarshal(a, &wa) != nil || json.Unmarshal(b, &wb) != nil {
		return false
	}
	return wa.Payload != "" && wa.Payload == wb.Payload
}

// policyAccountApp resolves the path's account and app for an operator: a
// missing account or app is the same bare 404 as the operator gate's. inc is
// the live app the request found, which a write checks again under the
// app's policy lock before it writes anything (policyStillTheApp).
func (s *Server) policyAccountApp(w http.ResponseWriter, r *http.Request) (*Account, string, AppIncarnation, bool) {
	acct, err := s.store.AccountBySqid(r.PathValue("account"))
	if err != nil {
		s.policyLogf("console: app policy: account: %v", err)
		jsonError(w, http.StatusServiceUnavailable, policyReadFailedMsg)
		return nil, "", AppIncarnation{}, false
	}
	if acct == nil {
		http.NotFound(w, r)
		return nil, "", AppIncarnation{}, false
	}
	app := r.PathValue("app")
	inc, ok, err := s.store.AppIncarnationContext(r.Context(), acct.ID, app)
	if err != nil {
		s.policyLogf("console: app policy %s/%s: app: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusServiceUnavailable, policyReadFailedMsg)
		return nil, "", AppIncarnation{}, false
	}
	if !ok {
		http.NotFound(w, r)
		return nil, "", AppIncarnation{}, false
	}
	if s.refuseLinkedJSON(w, r, acct, app) {
		return nil, "", AppIncarnation{}, false
	}
	return acct, app, inc, true
}

// policyStillTheApp is the write's check, under the app's policy lock and
// right before it audits, signs, records and publishes, that the name still
// names the live app the request found at its start (final review finding
// 2). A purge, move or rename that freed the name since (and a create that
// took it again) changes the answer; none can run while the lock is held,
// so the write lands on the app it was asked for or not at all. A trashed
// app is refused too: the request was for a live one.
func (s *Server) policyStillTheApp(ctx context.Context, acct *Account, app string, inc AppIncarnation) *doorRefusal {
	// A local read, outside the publish budget: a write whose budget ran
	// out is answered by its holding check in writePolicy, not here.
	now, ok, err := s.store.AppIncarnationContext(context.WithoutCancel(ctx), acct.ID, app)
	switch {
	case err != nil:
		s.policyLogf("console: app policy %s/%s: recheck the app: %v", acct.Sqid, app, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyReadFailedMsg}
	case !ok || now != inc:
		s.policyLogf("console: app policy %s/%s: the app was deleted, renamed or moved during the request; nothing written",
			acct.Sqid, app)
		return &doorRefusal{Status: http.StatusConflict, Msg: policyAppReplacedMsg}
	}
	return nil
}

func (s *Server) policyRefuse(w http.ResponseWriter, acct *Account, app string, err error) {
	s.policyLogf("console: app policy %s/%s: %v", acct.Sqid, app, err)
	var ref *policyRefusal
	if errors.As(err, &ref) {
		jsonError(w, ref.status, ref.msg)
		return
	}
	jsonError(w, http.StatusBadGateway, policyReadFailedMsg)
}

// handleAPIPolicyGet answers the policy a write would build on now (the
// recorded content, {v:1} for an absent or unusable object, {v:1} for another
// incarnation's policy under claims), the bucket's ETag, and the overrides
// whose instance is gone or was recreated. It records nothing and takes no
// lease. An expired record is shown as stored; its signed_at says when.
func (s *Server) handleAPIPolicyGet(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	acct, app, _, ok := s.policyAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, doorKeyNoBucketMsg)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), doorKeyPublishBudget)
	defer cancel()
	base, etag, _, _, err := s.policyBase(ctx, acct, app, s.policyReadHolding(), false)
	if err != nil {
		s.policyRefuse(w, acct, app, err)
		return
	}
	w.Header().Set("ETag", etag)
	writeJSON(w, http.StatusOK, policyReply{Policy: base, ETag: etag, NotChecked: []string{},
		Stale: s.staleOverrides(ctx, acct, app, base), EgressConflicts: policyEgressConflicts(base, s.egressConflicts()),
		Warnings: s.fleetOverlapWarnings(ctx, acct, app, base)})
}

// policyEgressConflicts is p's allowed addresses that are in the report's
// conflicts, in p's order. The report is keyed by address alone and keeps
// an address until its next pass, so it is matched against the allow as it
// stands now: an address since revoked is not named.
func policyEgressConflicts(p apppolicy.Policy, conflicts map[string]string) []string {
	var out []string
	for _, a := range p.EgressAllow {
		if _, ok := conflicts[a]; ok {
			out = append(out, a)
		}
	}
	return out
}

// policyPrecondition is the write's compare-and-swap target: If-Match's
// ETag, or "" for If-None-Match: * (there is no object). ok is false when
// the request carries neither.
func policyPrecondition(r *http.Request) (string, bool) {
	if m := strings.TrimSpace(r.Header.Get("If-Match")); m != "" {
		return m, true
	}
	if strings.TrimSpace(r.Header.Get("If-None-Match")) == "*" {
		return "", true
	}
	return "", false
}

// handleAPIPolicyPut changes the app's policy: compare-and-swap on the
// object's ETag, under the app's policy lock and the writer lease, audited
// before anything is signed, recorded before it is published. Every refusal
// before the write writes nothing.
func (s *Server) handleAPIPolicyPut(w http.ResponseWriter, r *http.Request) {
	addr, _, ok := s.apiSystemRoller(w, r)
	if !ok {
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
	var req policyPutReq
	if !readJSONStrictLimit(w, r, &req, policyBodyLimit) {
		return
	}
	if req.EgressAllow == nil && req.DefaultSize == nil && req.Size == nil {
		jsonError(w, http.StatusBadRequest, policyNothingMsg)
		return
	}
	want, ok := policyPrecondition(r)
	if !ok {
		jsonError(w, http.StatusPreconditionRequired, policyPreconditionMsg)
		return
	}

	// Detached from the client: once a change is recorded it stands, and a
	// client that hangs up must not cut its publication short.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), doorKeyPublishBudget)
	defer cancel()
	if s.policyBeforeLock != nil {
		s.policyBeforeLock(acct.Sqid, app)
	}
	// The place door holds this same lock from its fleet-size destination
	// check through its record walk (#892 S2 P7), so a size check here and
	// a move there never both pass on each other's old state. LOCK ORDER
	// (fleets.go placeAppTarget): the app lock, when taken, comes before
	// this one; this door takes no app lock.
	mu := s.policyLock(acct.ID, app)
	mu.Lock()
	defer mu.Unlock()
	hold, ref := s.policyWriter(ctx)
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	old, etag, next, _, cur, err := s.policyBaseFor(ctx, acct, app, hold, true)
	if s.policyAfterBase != nil {
		s.policyAfterBase(acct.Sqid, app)
	}
	if err != nil {
		s.policyRefuse(w, acct, app, err)
		return
	}
	if want != etag {
		jsonError(w, http.StatusPreconditionFailed, policyChangedMsg)
		return
	}
	pol, status, msg := s.applyPolicyChange(ctx, acct, app, old, &req)
	if status != 0 {
		jsonError(w, status, msg)
		return
	}
	if s.cfg.HostClaim {
		pol.AppID = cur
	}
	// A fleet size needs FleetSizesFloor on every channel the app's boxes
	// follow (#892 S2 P3, R11): replicaFloorMu from the size check's
	// barrier through the publication, so a system publication below the
	// floor and this size never both pass. LOCK ORDER: after this app's
	// name lock (above), as the copies and place doors take it.
	// It is released once the publication is done (final review finding
	// 2), before the reply's warnings are read: a slow report must not
	// hold every other floor operation.
	unlockFloor := func() {}
	if policyChecksFleetSize(old, pol, req) {
		unlockFloor = sync.OnceFunc(s.lockFleetSizes())
		defer unlockFloor()
	}
	committed, warnings, ref := s.policySizeCheck(ctx, acct, app, old, pol, req)
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if s.replicaFloorHooks.policyAfterSizeCheck != nil {
		s.replicaFloorHooks.policyAfterSizeCheck(acct.Sqid, app)
	}
	notChecked := []string{}
	if req.EgressAllow != nil {
		nc, status, msg := s.checkEgressGrant(ctx, acct, app, old.EgressAllow, pol.EgressAllow)
		if status != 0 {
			jsonError(w, status, msg)
			return
		}
		if nc != nil {
			notChecked = nc
		}
	}
	detail := policyAuditDetail(old, pol, req)
	if ref := s.policyStillTheApp(ctx, acct, app, inc); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}

	var (
		refusal  *doorRefusal
		reply    policyReply
		ran      bool
		announce bool
	)
	errRefused := errors.New("console: app policy: refused")
	// Check the holding before mutation admission reads SQL. A lapsed
	// writer must retain the lease refusal even if its request expired.
	_, done, ref := s.policyAttempt(ctx, hold)
	done()
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	err = s.appMutation(ctx, acct, app, policyAuditAction, func(ctx context.Context) error {
		ran = true
		reply, announce, refusal = s.writePolicy(ctx, acct, app, addr, hold, pol, next, etag, detail)
		if refusal != nil {
			return errRefused
		}
		return nil
	})
	if announce {
		// Once the mutation has settled, refused or not: the object
		// changed, or may have (publishPolicy), so the app-policy token
		// moves (#1357).
		s.bumpSerialAppPolicy(ctx)
	}
	switch {
	case refusal != nil:
		jsonError(w, refusal.Status, refusal.Msg)
		return
	case !ran:
		s.policyLogf("console: app policy %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusServiceUnavailable, policyRecordFailedMsg)
		return
	case err != nil:
		// Recorded and published; only the mutation's own close failed.
		s.policyLogf("console: app policy %s/%s: after the write: %v", acct.Sqid, app, err)
	}
	unlockFloor()
	reply.NotChecked = notChecked
	reply.Committed = committed
	reply.Warnings = append(warnings, s.fleetOverlapPutWarnings(r.Context(), acct, app, pol)...)
	w.Header().Set("ETag", reply.ETag)
	writeJSON(w, http.StatusOK, reply)
}

// writePolicy is the write itself, inside the app mutation: the holding
// check, the mandatory audit, the check before signing, the signing, the
// record, and the publication. A refusal says what the caller answers.
// announce is publishPolicy's: the caller moves the app-policy token once
// its own mutation has settled.
func (s *Server) writePolicy(ctx context.Context, acct *Account, app, addr string, hold policyHolding,
	p apppolicy.Policy, next uint64, etag, detail string) (reply policyReply, announce bool, refusal *doorRefusal) {
	life, lifeErr := s.store.AppLife(acct.ID, app)
	if lifeErr != nil || life != nil && life.DemoID != "" && (p.Demo == nil || p.Demo.ID != life.DemoID || p.Demo.Lifetime != life.Lifetime || p.Demo.ExpiresAt != life.ExpiresAt) {
		return policyReply{}, false, &doorRefusal{Status: http.StatusForbidden, Msg: demoCopy["DEMO-POLICY"]}
	}
	if p.Demo != nil && (life == nil || life.DemoID != p.Demo.ID || !life.Temporary()) {
		return policyReply{}, false, &doorRefusal{Status: http.StatusForbidden, Msg: demo.ErrPolicy.Error()}
	}
	_, done, ref := s.policyAttempt(ctx, hold)
	done()
	if ref != nil {
		return policyReply{}, false, ref
	}
	if err := s.auditRequired(ctx, acct, app, addr, detail); err != nil {
		s.policyLogf("console: app policy %s/%s: audit: %v", acct.Sqid, app, err)
		return policyReply{}, false, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyAuditFailedMsg}
	}
	p.Account, p.App, p.Revision, p.SignedAt = acct.Sqid, app, next, time.Now().UTC()
	_, done, ref = s.policyAttempt(ctx, hold)
	if ref != nil {
		return policyReply{}, false, ref
	}
	wire, err := apppolicy.Sign(s.cfg.Key, p)
	done()
	if err != nil {
		s.policyLogf("console: app policy %s/%s: sign: %v", acct.Sqid, app, err)
		return policyReply{}, false, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyRecordFailedMsg}
	}
	if err := s.store.RecordAppPolicyContext(ctx, acct.ID, app, next, wire); err != nil {
		s.policyLogf("console: app policy %s/%s: record revision %d: %v", acct.Sqid, app, next, err)
		return policyReply{}, false, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyRecordFailedMsg}
	}
	// The content this holding builds on is now the table's.
	s.markPolicyTouched(acct.Sqid+"/"+app, hold.n)
	newETag, announce, ref := s.publishPolicy(ctx, acct, app, hold, wire, next, etag)
	if ref != nil {
		return policyReply{}, announce, ref
	}
	if err := s.store.SyncedAppPolicyContext(ctx, acct.ID, app, next, newETag); err != nil {
		// The row stays pending, so the re-sign pass keeps it a candidate,
		// and the next write finds the bytes equal to the recorded ones.
		s.policyLogf("console: app policy %s/%s: mark revision %d published: %v", acct.Sqid, app, next, err)
	}
	return policyReply{Policy: p, ETag: newETag}, announce, nil
}

// publishPolicy writes the recorded bytes, compare-and-swap on etag, each
// attempt bound to the holding (Astra plan R3-1): a refused check, or an
// attempt cut off by its holding, is the lease-lost refusal and no further
// attempt is made. A lost compare-and-swap re-reads under that attempt's
// check: a record at or above this revision with other bytes is another
// writer's and is never overwritten; otherwise the next attempt writes the
// same bytes against the new ETag, up to doorKeyPublishAttempts. An object
// that existed at the base read and has disappeared since (a purge) is never
// recreated; a create whose object is still absent is tried again as a create.
//
// landed reports whether any attempt may have changed the object, a refused
// publication included (a write that outlived its holding or lost its
// reply still landed): the caller moves the app-policy token (#1357) after
// its holding and mutation have settled, never inside them.
func (s *Server) publishPolicy(ctx context.Context, acct *Account, app string, hold policyHolding,
	wire []byte, next uint64, etag string) (newETag string, landed bool, refusal *doorRefusal) {
	lost := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyLeaseLostMsg}
	unpublished := &doorRefusal{Status: http.StatusBadGateway, Msg: policyUnpublishedMsg}
	pub := s.policyPub()
	created := etag == ""
	for attempt := 0; attempt < doorKeyPublishAttempts; attempt++ {
		actx, done, ref := s.policyAttempt(ctx, hold)
		if ref != nil {
			return "", landed, ref
		}
		put, err := apppolicy.PutWire(actx, s.cfg.Releases, acct.Sqid, app, wire, etag)
		landed = landed || policyWriteMayHaveLanded(err)
		if err == nil && !hold.sole && actx.Err() != nil {
			// The store answered after the attempt's holding check expired:
			// a write that outlived its holding is never reported published.
			// The row stays pending.
			done()
			s.policyLogf("console: app policy %s/%s: publish revision %d: the writer holding ended during the write", acct.Sqid, app, next)
			return "", landed, lost
		}
		if err == nil {
			done()
			return put, landed, nil
		}
		if !hold.sole && actx.Err() != nil {
			done()
			s.policyLogf("console: app policy %s/%s: publish revision %d: the writer holding ended: %v", acct.Sqid, app, next, err)
			return "", landed, lost
		}
		if !errors.Is(err, release.ErrCASConflict) {
			done()
			s.policyLogf("console: app policy %s/%s: publish revision %d: %v", acct.Sqid, app, next, err)
			return "", landed, unpublished
		}
		b, got, gotETag, gerr := apppolicy.GetForUpdate(actx, s.cfg.Releases, pub, acct.Sqid, app)
		ended := !hold.sole && actx.Err() != nil
		done()
		switch {
		case ended:
			s.policyLogf("console: app policy %s/%s: publish revision %d: the writer holding ended", acct.Sqid, app, next)
			return "", landed, lost
		case gerr == nil && bytes.Equal(got, wire):
			// The bucket holds these bytes; whoever wrote them, announce.
			return gotETag, true, nil
		case gerr == nil && b.Revision >= next:
			s.policyLogf("console: app policy %s/%s: publish revision %d: the bucket holds another writer's revision %d",
				acct.Sqid, app, next, b.Revision)
			return "", landed, lost
		case gerr == nil || errors.Is(gerr, apppolicy.ErrUnverifiable):
			etag = gotETag
		case errors.Is(gerr, os.ErrNotExist) && created:
			// Still no object: the next attempt is the same create.
		default:
			s.policyLogf("console: app policy %s/%s: publish revision %d: re-read: %v", acct.Sqid, app, next, gerr)
			return "", landed, unpublished
		}
	}
	s.policyLogf("console: app policy %s/%s: publish revision %d: %d attempts lost the compare-and-swap",
		acct.Sqid, app, next, doorKeyPublishAttempts)
	return "", landed, unpublished
}

// policyWriteMayHaveLanded reports whether a policy PutWire or Delete that
// answered err may have changed the object: anything but a lost
// compare-and-swap or an absent object, the store's own sentinels for a
// request refused before writing. The store has no sentinel for a denied
// request, so a denial is treated as possibly landed: a spurious listing is
// cheap, a missed revoke is not.
func policyWriteMayHaveLanded(err error) bool {
	return !errors.Is(err, release.ErrCASConflict) && !errors.Is(err, os.ErrNotExist)
}

// policyResignAction is the re-sign's app mutation.
const policyResignAction = "app-policy-resign"

// errPolicyResignLost is resignAppPolicy's answer when the pass's writer
// holding is lost: the pass stops there.
var errPolicyResignLost = errors.New("console: app policies: the writer lease was lost")

// policyCandidate is one app the re-sign pass reads. discovered is a
// listed key with no row: it stays in policyDiscovered until a pass
// processes it.
type policyCandidate struct {
	acct       *Account
	app        string
	discovered bool
}

// resignAppPolicies re-signs every live app policy with a fresh SignedAt, as
// resignDoorKeys does the door-key records: StartDoorKeyResign runs it at
// start and every doorKeyResignEvery, well inside apppolicy.Lifetime. The
// pass at start is also the restart recovery: it finishes any publication a
// crash or a lost write interrupted.
//
// The content and the revision both come from the table, never from the
// bucket (Task 9; the door keys' database-as-authority rule, Astra plan
// R1-1): the door records the signed bytes before it publishes them, so the
// bucket may hold the recorded revision, an interrupted publication's
// predecessor, a replayed older record or bytes that do not verify, and the
// pass publishes the recorded one over any of them. A higher revision the
// bucket holds is adopted first (policyBase's rule), which is safe because
// only a console with the release key can have signed it.
//
// Only present objects are re-signed. An absent one is a purge or a
// create-time clear, never revived: the row is marked a confirmed absence
// and leaves the candidates until an operator writes again. And the write is
// replace-only on the ETag just read, so a purge between the read and the
// write is never undone.
//
// The candidates are the table's live and pending rows, read on every pass,
// so a publication whose sync mark failed is still re-signed (Astra plan
// R4-2). The bucket's prefix is listed only on this process's first pass in
// a holding, and on every pass while it holds none (another console may hold
// the lease and have written apps this table does not know), so a steady
// state costs one Get per live policy per pass and no listing (spec §3a).
// A listed policy with no row is kept as a candidate across passes until one
// processes it: a failed read or adoption is retried by the next pass, never
// by another listing.
//
// Nothing is signed without the writer lease (ruling 10): with candidates
// the pass takes one holding, and every app's signing and publication is
// bound to it through policyAttempt, so a holding lost part way through
// stops the pass and nothing more is read or written (Astra plan R3-1).
func (s *Server) resignAppPolicies(ctx context.Context) {
	if len(s.cfg.Key) == 0 || s.cfg.Releases == nil {
		return
	}
	cands, err := s.policyResignCandidates(ctx)
	if err != nil {
		s.policyLogf("console: app policies: re-sign: %v", err)
		jobFailed(ctx, fmt.Errorf("app policies: re-sign: %w", err))
		return
	}
	if len(cands) == 0 {
		return
	}
	hold, ref := s.policyWriter(ctx)
	if ref != nil {
		s.policyLogf("console: app policies: not re-signing; %s", ref.Msg)
		return
	}
	for _, c := range cands {
		err := s.resignAppPolicy(ctx, c.acct, c.app, hold)
		if errors.Is(err, errPolicyResignLost) {
			s.policyLogf("console: app policies: stopped re-signing at %s/%s; the writer lease was lost", c.acct.Sqid, c.app)
			return
		}
		if err != nil {
			s.policyLogf("console: app policy %s/%s: re-sign: %v", c.acct.Sqid, c.app, err)
			jobFailed(ctx, fmt.Errorf("app policy %s/%s: re-sign: %w", c.acct.Sqid, c.app, err))
			continue
		}
		if c.discovered {
			// Processed: adopted into the table, found absent, or left
			// alone as unverifiable. The row, or the next listing, carries
			// it from here.
			s.forgetDiscoveredPolicy(c.acct.Sqid, c.app)
		}
	}
}

// policyResignCandidates is the pass's apps, sorted: every live or pending
// row, and every listed key that has no row and no pass has processed yet
// (policyDiscovered), whether this pass listed or an earlier one did.
func (s *Server) policyResignCandidates(ctx context.Context) ([]policyCandidate, error) {
	rows, err := s.store.AppPolicyRowsContext(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []policyCandidate
	for _, r := range rows {
		seen[r.Sqid+"/"+r.App] = true
		out = append(out, policyCandidate{acct: &Account{ID: r.AccountID, Sqid: r.Sqid}, app: r.App})
	}

	n := s.policyReadHolding().n
	s.policyStateMu.Lock()
	listed := n != 0 && s.policyListedN == n
	s.policyStateMu.Unlock()
	if !listed {
		present, err := apppolicy.Present(ctx, s.cfg.Releases)
		if err != nil {
			s.policyLogf("console: app policies: %v", err)
		} else {
			s.policyStateMu.Lock()
			s.policyListedN = n
			for key := range present {
				sqid, app, ok := policyKeyApp(key)
				if !ok {
					s.policyLogf("console: app policies: skipping %s: not an app policy key", key)
					continue
				}
				if !seen[sqid+"/"+app] {
					if s.policyDiscovered == nil {
						s.policyDiscovered = map[[2]string]bool{}
					}
					s.policyDiscovered[[2]string{sqid, app}] = true
				}
			}
			s.policyStateMu.Unlock()
		}
	}
	// Every listed key with no row, from this listing or an earlier one not
	// yet processed.
	s.policyStateMu.Lock()
	discovered := slices.Collect(maps.Keys(s.policyDiscovered))
	s.policyStateMu.Unlock()
	for _, k := range discovered {
		sqid, app := k[0], k[1]
		if seen[sqid+"/"+app] {
			s.forgetDiscoveredPolicy(sqid, app) // a row carries it now
			continue
		}
		acct, err := s.store.AccountBySqid(sqid)
		if err != nil {
			s.policyLogf("console: app policy %s/%s: account: %v", sqid, app, err)
			continue
		}
		if acct == nil {
			s.policyLogf("console: app policy %s/%s: no such account; skipped (the purge sweep owns it)", sqid, app)
			s.forgetDiscoveredPolicy(sqid, app)
			continue
		}
		out = append(out, policyCandidate{acct: acct, app: app, discovered: true})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].acct.Sqid != out[j].acct.Sqid {
			return out[i].acct.Sqid < out[j].acct.Sqid
		}
		return out[i].app < out[j].app
	})
	return out, nil
}

// forgetDiscoveredPolicy drops a listed key from policyDiscovered.
func (s *Server) forgetDiscoveredPolicy(sqid, app string) {
	s.policyStateMu.Lock()
	delete(s.policyDiscovered, [2]string{sqid, app})
	s.policyStateMu.Unlock()
}

// policyKeyApp is the account and app a listed key is the policy of: ok only
// when the key is exactly apppolicy.Key(sqid, app) for a valid account and
// app.
func policyKeyApp(key string) (sqid, app string, ok bool) {
	rest, ok := strings.CutPrefix(key, apppolicy.Prefix)
	if !ok {
		return "", "", false
	}
	sqid, file, ok := strings.Cut(rest, "/")
	if !ok {
		return "", "", false
	}
	app, ok = strings.CutSuffix(file, ".json")
	if !ok || !release.ValidAccount(sqid) || !release.ValidApp(app) || apppolicy.Key(sqid, app) != key {
		return "", "", false
	}
	return sqid, app, true
}

// resignAppPolicy re-signs one app's policy under its policy lock and as its
// app mutation, within doorKeyPublishBudget, bound to hold. A lost holding is
// errPolicyResignLost; any other failure is this app's alone.
func (s *Server) resignAppPolicy(ctx context.Context, acct *Account, app string, hold policyHolding) error {
	mu := s.policyLock(acct.ID, app)
	mu.Lock()
	defer mu.Unlock()
	// Nothing of a later app is read once the holding is gone.
	_, done, ref := s.policyAttempt(ctx, hold)
	done()
	if ref != nil {
		return errPolicyResignLost
	}
	ctx, cancel := context.WithTimeout(ctx, doorKeyPublishBudget)
	defer cancel()
	var (
		res      error
		ran      bool
		announce bool
	)
	err := s.appMutation(ctx, acct, app, policyResignAction, func(ctx context.Context) error {
		ran = true
		announce, res = s.resignAppPolicyLocked(ctx, acct, app, hold)
		return res
	})
	if announce {
		// After the mutation has settled: the repair changed what boxes
		// read, so the app-policy token moves (#1357).
		s.bumpSerialAppPolicy(ctx)
	}
	if ran && res != nil {
		return res
	}
	return err
}

// resignAppPolicyLocked is the re-sign itself: the base read, then the
// recorded content signed again at its recorded revision, recorded, and
// published replace-only on the ETag just read. announce reports a repair
// (the bucket held other bytes than the record) whose write may have
// landed; an ordinary re-sign keeps the content and never announces.
func (s *Server) resignAppPolicyLocked(ctx context.Context, acct *Account, app string, hold policyHolding) (announce bool, err error) {
	r, err := s.readPolicyBase(ctx, acct, app, hold, true)
	if s.policyAfterBase != nil {
		s.policyAfterBase(acct.Sqid, app)
	}
	if err != nil {
		return announce, err
	}
	row := r.row
	if r.etag == "" {
		// Absent: a purge or a create-time clear. Never recreated; the row
		// is a confirmed absence until an operator writes again.
		if row.Revision == 0 {
			return announce, nil
		}
		if err := s.store.SyncedAppPolicyContext(ctx, acct.ID, app, row.Revision, ""); err != nil {
			return announce, fmt.Errorf("mark revision %d absent: %w", row.Revision, err)
		}
		return announce, nil
	}
	if r.base.Revision == 0 {
		// The base is empty: the object does not verify and there is no row
		// this holding may build on, or (under claims) the stored policy is
		// another incarnation's, which policyBase has logged. The console
		// never signs bytes it neither recorded nor verified.
		if !s.policyOtherIncarnation(acct, app, row, r.cur) {
			s.policyLogf("console: app policy %s/%s: not re-signing an object that does not verify; an operator write repairs it",
				acct.Sqid, app)
		}
		return announce, nil
	}
	p, err := apppolicy.OpenKey(s.policyPub(), row.Wire, acct.Sqid, app)
	if err != nil {
		return announce, fmt.Errorf("open recorded revision %d: %w", row.Revision, err)
	}
	repair := !bytes.Equal(r.wire, row.Wire)
	if repair {
		var held uint64
		if r.bucket != nil {
			held = r.bucket.Revision
		}
		s.policyLogf("console: app policy %s/%s: the bucket held revision %d, not the recorded %d; publishing the recorded one",
			acct.Sqid, app, held, row.Revision)
	}
	rev := row.Revision
	p.Revision, p.SignedAt = rev, time.Now().UTC()

	_, done, ref := s.policyAttempt(ctx, hold)
	if ref != nil {
		return announce, errPolicyResignLost
	}
	wire, err := apppolicy.Sign(s.cfg.Key, p)
	done()
	if err != nil {
		return announce, fmt.Errorf("sign revision %d: %w", rev, err)
	}
	// The record never lags the bucket.
	if err := s.store.ResignAppPolicyContext(ctx, acct.ID, app, rev, wire); err != nil {
		return announce, fmt.Errorf("record re-signed revision %d: %w", rev, err)
	}
	actx, done, ref := s.policyAttempt(ctx, hold)
	if ref != nil {
		return announce, errPolicyResignLost
	}
	// One attempt, replace-only: a lost compare-and-swap is never retried.
	newETag, err := apppolicy.PutWire(actx, s.cfg.Releases, acct.Sqid, app, wire, r.etag)
	ended := !hold.sole && actx.Err() != nil
	done()
	// An ordinary re-sign keeps the content; boxes take its new ETag at
	// their backstop.
	announce = repair && policyWriteMayHaveLanded(err)
	switch {
	case ended:
		// A write that outlived its holding is never reported published;
		// the row stays pending.
		s.policyLogf("console: app policy %s/%s: re-sign revision %d: the writer holding ended during the write", acct.Sqid, app, rev)
		return announce, errPolicyResignLost
	case errors.Is(err, release.ErrCASConflict) || errors.Is(err, os.ErrNotExist):
		s.policyLogf("console: app policy %s/%s: the object changed since it was read; not re-signing it in this pass", acct.Sqid, app)
		return announce, nil
	case err != nil:
		return announce, fmt.Errorf("publish re-signed revision %d: %w", rev, err)
	}
	if err := s.store.SyncedAppPolicyContext(ctx, acct.ID, app, rev, newETag); err != nil {
		return announce, fmt.Errorf("mark re-signed revision %d published: %w", rev, err)
	}
	return announce, nil
}

// policyOtherIncarnation reports whether, under claims, the recorded policy
// belongs to another incarnation of the app than cur.
func (s *Server) policyOtherIncarnation(acct *Account, app string, row AppPolicyRow, cur string) bool {
	if !s.cfg.HostClaim || row.Revision == 0 {
		return false
	}
	p, err := apppolicy.OpenKey(s.policyPub(), row.Wire, acct.Sqid, app)
	return err == nil && p.AppID != cur
}

// applyPolicyChange applies the request to a copy of base (Task 9 step 8):
// the normalized allow, the default size, one host's override captured with
// its instance record's CreatedAt, and every other override whose instance is
// gone or was recreated dropped, so no member door ever writes the object. A
// non-zero status refuses with msg.
func (s *Server) applyPolicyChange(ctx context.Context, acct *Account, app string, base apppolicy.Policy, req *policyPutReq) (apppolicy.Policy, int, string) {
	if base.Demo != nil || base.EgressMode != "" {
		return base, http.StatusForbidden, demoCopy["DEMO-POLICY"]
	}
	p := base
	p.EgressAllow = slices.Clone(base.EgressAllow)
	p.Sizes = maps.Clone(base.Sizes)
	if req.EgressAllow != nil {
		norm, err := egressaddr.Normalize(*req.EgressAllow)
		if err != nil {
			return p, http.StatusBadRequest, err.Error()
		}
		p.EgressAllow = norm
	}
	if req.DefaultSize != nil {
		if v := *req.DefaultSize; v != "" {
			if _, ok := cgroup.SizeByName(v); !ok {
				return p, http.StatusBadRequest, policyDefaultSizeMsg
			}
		}
		p.DefaultSize = *req.DefaultSize
	}
	setHost := ""
	if req.Size != nil {
		v := req.Size.Value
		if v != policySizeValueDefault {
			if _, ok := cgroup.SizeByName(v); !ok {
				return p, http.StatusBadRequest, policySizeMsg
			}
		}
		host := strings.ToLower(req.Size.Host)
		if !provision.ValidHostShape(host) {
			return p, http.StatusBadRequest, policyInvalidHostMsg
		}
		rec, _, err := s.readRecord(ctx, acct.Sqid, app, host)
		if errors.Is(err, os.ErrNotExist) {
			return p, http.StatusNotFound, fmt.Sprintf(policyNoInstanceMsg, host)
		}
		if err != nil {
			s.policyLogf("console: app policy %s/%s: record %s: %v", acct.Sqid, app, host, err)
			return p, http.StatusBadGateway, policyReadFailedMsg
		}
		if v == policySizeValueDefault {
			o, had := p.Sizes[host]
			req.clearedStale = had && !o.CreatedAt.Equal(rec.CreatedAt)
			delete(p.Sizes, host)
		} else {
			if p.Sizes == nil {
				p.Sizes = map[string]apppolicy.SizeOverride{}
			}
			p.Sizes[host] = apppolicy.SizeOverride{Size: v, CreatedAt: rec.CreatedAt}
		}
		setHost = host
	}
	for host, o := range p.Sizes {
		if host == setHost {
			continue
		}
		if current, err := s.overrideCurrent(ctx, acct, app, host, o); err != nil {
			s.policyLogf("console: app policy %s/%s: record %s: %v", acct.Sqid, app, host, err)
		} else if !current {
			delete(p.Sizes, host)
		}
	}
	if len(p.Sizes) == 0 {
		p.Sizes = nil
	}
	return p, 0, ""
}

// overrideCurrent reports whether host's override was set on the instance
// that exists now: its record is present and has the override's CreatedAt.
func (s *Server) overrideCurrent(ctx context.Context, acct *Account, app, host string, o apppolicy.SizeOverride) (bool, error) {
	rec, _, err := s.readRecord(ctx, acct.Sqid, app, host)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return rec.CreatedAt.Equal(o.CreatedAt), nil
}

// staleOverrides lists, sorted, the override hosts whose instance record is
// absent or has another CreatedAt. A record that cannot be read is left out.
func (s *Server) staleOverrides(ctx context.Context, acct *Account, app string, p apppolicy.Policy) []string {
	var stale []string
	for host, o := range p.Sizes {
		current, err := s.overrideCurrent(ctx, acct, app, host, o)
		if err != nil {
			s.policyLogf("console: app policy %s/%s: record %s: %v", acct.Sqid, app, host, err)
			continue
		}
		if !current {
			stale = append(stale, host)
		}
	}
	sort.Strings(stale)
	return stale
}

// checkEgressGrant is the fleet-address check on a new egress allow (spec
// §4.2), called whenever the request carries egress_allow; old is the stored
// list, next the normalized new one. A non-zero status refuses with msg
// before the audit; notChecked is the reply's not_checked. Only what next
// adds to old is checked (egressfleet.go), so a revoke never reads the
// fleet's addresses and always goes through.
func (s *Server) checkEgressGrant(ctx context.Context, acct *Account, app string, old, next []string) (notChecked []string, status int, msg string) {
	added, err := grantAdded(old, next)
	if err != nil {
		return nil, http.StatusBadRequest, err.Error()
	}
	notChecked, ref := s.egressGrantCheck(ctx, added)
	if ref != nil {
		return nil, ref.Status, ref.Msg
	}
	return notChecked, 0, ""
}

// auditRequired records the change's event and returns its failure: for the
// policy door the audit is part of the write, never best-effort (spec §6).
func (s *Server) auditRequired(ctx context.Context, acct *Account, app, addr, detail string) error {
	return s.store.RecordEventContext(ctx, acct.ID, app, addr, policyAuditAction, detail, time.Now())
}

// policyAuditDetail names what the request changed, old -> new, ending
// " (cli)". A request that changed nothing names what it sent.
func policyAuditDetail(old, next apppolicy.Policy, req policyPutReq) string {
	var sent, changed []string
	add := func(part string, differs bool) {
		sent = append(sent, part)
		if differs {
			changed = append(changed, part)
		}
	}
	allow := func(l []string) string {
		if len(l) == 0 {
			return "none"
		}
		return strings.Join(l, ", ")
	}
	defaultSize := func(v string) string {
		if v == "" {
			return "the build's size"
		}
		return v
	}
	if req.EgressAllow != nil {
		a, b := allow(old.EgressAllow), allow(next.EgressAllow)
		add("egress allow: "+a+" -> "+b, a != b)
	}
	if req.DefaultSize != nil {
		a, b := defaultSize(old.DefaultSize), defaultSize(next.DefaultSize)
		add("default size: "+a+" -> "+b, a != b)
	}
	if req.Size != nil {
		host := strings.ToLower(req.Size.Host)
		size := func(p apppolicy.Policy) string {
			if o, ok := p.Sizes[host]; ok {
				return o.Size
			}
			return "the app's size"
		}
		a, b := size(old), size(next)
		add("size of "+host+": "+a+" -> "+b, a != b)
	}
	parts := changed
	if len(parts) == 0 {
		parts = sent
	}
	return strings.Join(parts, "; ") + " (cli)"
}
