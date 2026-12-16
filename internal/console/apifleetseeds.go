// The fleet seeds door (fleet seeded create design §3.5, plan Task 15).
//
// A customer-fleet box cannot write records: the store door refuses it
// (ruling 4). So it reports what it did with a file seed here, and the
// console makes the record's transition:
//
//	POST /api/fleet/seeds/{account}/{app}/{host}/placed|failed|rolledback
//	{"id": "<seed id>", "code": "<code>", "held": "<where>"}
//
// The box sends codes, never text (decisions D4, D12): the console maps a
// code to its approved sentence, and keeps held so the delete door can name
// where the copy is from the host alone.
//
// This door is the only way a fleet file seed reaches rolled-back. The box
// reports rolledback only after it has proved nothing of the seed is left
// (provision.rollbackFleetFileSeed, design §3.6), and that is what lets the
// finish here release the hostname.
//
// The gates, in order: the box's identity and its ownership of the record
// (fleetSeedRecord), each refused with the identical 404 before anything
// about the record is revealed; then the body (400); then, under the app's
// record lock and with ownership checked again there, the record's own seed
// id and state (409 when the record says otherwise, nothing changed).

package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// fleetSeedRecord authenticates the caller exactly as replicaFleetRecord
// does (replicacoordinator.go): the tunnel name and bearer token are an
// active box of a fleet the path's account owns, and the record is placed
// on that fleet ("fleet/<fleet>") and not retired. Then the seed is a file
// seed, and the caller owns the record: FleetBox names it, or there is no
// FleetBox and the caller is the fleet's sole active box (a file seed's
// record is created unlabelled, plan G1). A record that carries a replica
// assignment is refused outright: the box grants itself ownership by
// assignment (provision ownsRecord), but no create path writes one on a
// file seed's record, so one there is not a record this door knows how to
// own, and it is answered like any other caller's.
//
// Any failure is false, which every caller answers with the byte-identical
// http.NotFound before anything about the record is revealed. It answers
// the record and the caller's box label.
func (s *Server) fleetSeedRecord(r *http.Request) (*provision.Record, string, bool) {
	account, app, host := r.PathValue("account"), r.PathValue("app"), r.PathValue("host")
	if !release.ValidAccount(account) || !release.ValidApp(app) || !provision.ValidHostShape(host) {
		return nil, "", false
	}
	name := r.Header.Get("Carlos-Tunnel-Name")
	fleet, box, ok := strings.Cut(name, "/")
	if !ok {
		return nil, "", false
	}
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil || !bearer || !fleetIdentityOK(reg, name, token, fleet, account) {
		return nil, "", false
	}
	rec, _, err := s.readRecord(r.Context(), account, app, host)
	if err != nil || rec == nil || rec.Retired || rec.Region != registry.PlacementTarget(fleet) {
		return nil, "", false
	}
	if rec.Seed == nil || rec.Seed.Kind != seeds.KindFile || rec.ReplicaAssignment != nil {
		return nil, "", false
	}
	switch rec.FleetBox {
	case box:
	case "":
		sole, ok := soleActiveFleetBox(reg, fleet)
		if !ok || sole.Box != box {
			return nil, "", false
		}
	default:
		return nil, "", false
	}
	return rec, box, true
}

// fleetSeedReport is the door's body. code is only for failed; held only
// with code copy-in-storage. replicaPayload decodes it: unknown fields
// refused, one document, at most 8 KiB.
type fleetSeedReport struct {
	ID   string `json:"id"`
	Code string `json:"code,omitempty"`
	Held string `json:"held,omitempty"`
}

// fleetSeedReason maps a failed report's code to the sentence the record
// keeps (FS-27 to FS-30); ok is false for anything else.
func fleetSeedReason(code string) (string, bool) {
	switch code {
	case provision.SeedCodeMismatch:
		return fileSeedBoxMismatchCopy, true
	case provision.SeedCodeNotADatabase:
		return fileSeedBoxIntegrityCopy, true
	case provision.SeedCodeCopyExists:
		return fileSeedCopyExistsCopy, true
	case provision.SeedCodeCopyInStorage:
		return fileSeedCopyInStorageCopy, true
	}
	return "", false
}

// failedReason is the reason a failed report leaves on seed, and ok false
// for a report the record refuses (409, nothing written). On a seed that is
// not yet aborted, the code's own sentence (FS-27 to FS-30). On an
// already-aborted one only copy-in-storage lands (decision D6; review
// rounds 1 and 2), from the rollback that found a copy, whatever the
// abort's reason: it records where the copy is held, which the delete
// door's sentence keys on, and it keeps the reason the seed already has
// (a console's FS-17 or an upload's failure, a box's earlier code),
// setting FS-30 only over none. So a later report never overwrites why
// the seed was abandoned, and never loses where its copy is. Any other
// code on an aborted seed is refused, so nothing clears Held or FS-30.
func failedReason(seed *provision.SeedSource, code string) (string, bool) {
	reason, _ := fleetSeedReason(code)
	if seed == nil || seed.State != seeds.StateAborted {
		return reason, true
	}
	if code != provision.SeedCodeCopyInStorage {
		return "", false
	}
	if seed.Reason != "" {
		return seed.Reason, true
	}
	return reason, true
}

// fleetSeedReportValid is the body's grammar for op (plan Task 15): a seed
// id that passes seeds.Check; for failed, a known code, with held exactly
// when the code is copy-in-storage and then one of the three places; for
// placed and rolledback, neither.
func fleetSeedReportValid(op, host string, b fleetSeedReport) bool {
	if seeds.Check(host, b.ID) != nil {
		return false
	}
	if op != provision.FleetSeedFailed {
		return b.Code == "" && b.Held == ""
	}
	if _, ok := fleetSeedReason(b.Code); !ok {
		return false
	}
	if b.Code != provision.SeedCodeCopyInStorage {
		return b.Held == ""
	}
	switch b.Held {
	case provision.SeedHeldReplica, provision.SeedHeldStaging, provision.SeedHeldBoth:
		return true
	}
	return false
}

func (s *Server) handleFleetSeedPlaced(w http.ResponseWriter, r *http.Request) {
	s.fleetSeedDoor(w, r, provision.FleetSeedPlaced)
}

func (s *Server) handleFleetSeedFailed(w http.ResponseWriter, r *http.Request) {
	s.fleetSeedDoor(w, r, provision.FleetSeedFailed)
}

func (s *Server) handleFleetSeedRolledBack(w http.ResponseWriter, r *http.Request) {
	s.fleetSeedDoor(w, r, provision.FleetSeedRolledBack)
}

// fleetSeedDoor is the three handlers' one body. The answers carry no text
// a box could show anyone: 200 done (or already done), 400 a body outside
// the grammar, 404 not this caller's, 409 the record says otherwise, 502
// the write failed. The box needs only the status (seedfleetdoor.go).
func (s *Server) fleetSeedDoor(w http.ResponseWriter, r *http.Request, op string) {
	if _, _, ok := s.fleetSeedRecord(r); !ok {
		http.NotFound(w, r)
		return
	}
	// A claim console admits no seed (seedFleetReady refuses it first, plan
	// R3-1), and neither sweeps nor finishes one, so it records no seed's
	// transition either: the claim sentence, after the owner gate so any
	// other caller still gets the identical 404, and before anything is
	// read or written.
	if s.cfg.HostClaim {
		ref := seedClaimConsoleRefusal()
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	var body fleetSeedReport
	if !replicaPayload(r, &body) || !fleetSeedReportValid(op, r.PathValue("host"), body) {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	acct, app, host := r.PathValue("account"), r.PathValue("app"), r.PathValue("host")
	// The sign-in shape lock, shared, before the record lock (spec §4.3),
	// held through the finish below.
	h, unhold := s.holdSigninShape()
	defer unhold()
	unauthorized, changed := false, false
	err := s.withRecordLock(acct, app, func() error {
		// Ownership again, under the lock: the record and the fleet's
		// boxes may have moved since the first look.
		rec, _, ok := s.fleetSeedRecord(r)
		if !ok {
			unauthorized = true
			return nil
		}
		var err error
		changed, err = s.fleetSeedTransition(r.Context(), rec, op, body)
		return err
	})
	switch {
	case unauthorized:
		http.NotFound(w, r)
		return
	case errors.Is(err, provision.ErrSeedConflict), errors.Is(err, os.ErrNotExist):
		http.Error(w, http.StatusText(http.StatusConflict), http.StatusConflict)
		return
	case err != nil:
		log.Printf("console: fleet seeds door: %s/%s/%s: seed %s %s: %v", acct, app, host, body.ID, op, err)
		http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
		return
	}
	if changed {
		log.Printf("console: fleet seeds door: %s/%s/%s: seed %s %s", acct, app, host, body.ID, op)
	}
	if op == provision.FleetSeedRolledBack {
		// After the record lock is released (plan R1-2): withRecordLock
		// holds the app lock, and with lifetimes on the finish retires the
		// record through withAppHost, which takes the same non-reentrant
		// mutex. finishSeed checks the seed id and state itself, and its
		// CAS protects the record; a finish that fails is the seeds sweep's
		// to retry, and the transition the box reported stands. The finish
		// deletes the seed's fleet snapshot too (finishSeedOnce): one place
		// owns that delete.
		//
		// Overlapping finishes are safe (review P3-3). The finish runs in
		// the request, and a store teardown can take storeTeardownTimeout
		// (60s) while the box's client and the hub give up at 30s. The
		// box's retry then finds the record rolled-back: the transition is
		// a no-op, and a second finishSeed runs beside the first (or beside
		// the sweep's). Every finish step is idempotent, the store teardown
		// is under its walk lock, and the record goes only by a CAS on the
		// etag of a read that saw this seed rolled-back, so the second
		// either finds work done or loses that CAS and stops.
		if err := s.finishSeed(context.WithoutCancel(r.Context()), h, acct, app, host, body.ID); err != nil {
			log.Printf("console: fleet seeds door: %s/%s/%s: finish seed %s: %v (the seeds sweep retries)", acct, app, host, body.ID, err)
		}
	}
	w.WriteHeader(http.StatusOK)
}

// fleetSeedTransition applies op to rec's seed under the record lock, and
// answers whether it changed the record. Only the record's own seed id is
// acted on. A record already where op would put it (the box's answer was
// lost, or a held copy is re-reported every pass) is a no-op: nothing is
// written and the serial stays. Otherwise the record CAS decides
// (provision.ErrSeedConflict when its seed is not in a state op starts
// from), and a write that lands bumps the serial.
func (s *Server) fleetSeedTransition(ctx context.Context, rec *provision.Record, op string, b fleetSeedReport) (bool, error) {
	seed := rec.Seed
	if seed.ID != b.ID {
		return false, provision.ErrSeedConflict
	}
	var mut func(*provision.Record) error
	switch op {
	case provision.FleetSeedPlaced:
		if seed.State == seeds.StatePlaced {
			return false, nil
		}
		mut = provision.SeedPlace(b.ID)
	case provision.FleetSeedFailed:
		// A report the record already says (the same code again, or a held
		// copy re-reported every pass) is a no-op.
		if mapped, _ := fleetSeedReason(b.Code); seed.State == seeds.StateAborted && seed.Held == b.Held &&
			(seed.Reason == mapped || b.Code == provision.SeedCodeCopyInStorage && seed.Reason != "") {
			return false, nil
		}
		mut = func(cur *provision.Record) error {
			reason, ok := failedReason(cur.Seed, b.Code)
			if !ok {
				return provision.ErrSeedConflict
			}
			return provision.SeedFail(b.ID, reason, b.Held)(cur)
		}
	case provision.FleetSeedRolledBack:
		if seed.State == seeds.StateRolledBack {
			return false, nil
		}
		mut = provision.SeedRolledBack(b.ID)
	default:
		return false, provision.ErrSeedConflict
	}
	// The CAS is bound to the ownership the caller was checked against
	// under the lock: a record that moved fleet or box, or retired, since
	// that read is refused like any other record that says otherwise.
	region, box := rec.Region, rec.FleetBox
	owned := func(cur *provision.Record) error {
		if cur.Retired || cur.Region != region || cur.FleetBox != box {
			return provision.ErrSeedConflict
		}
		return mut(cur)
	}
	if _, err := provision.SetRecordSeed(ctx, s.cfg.Releases, rec.Account, rec.App, rec.Host, owned); err != nil {
		return false, err
	}
	if op == provision.FleetSeedPlaced {
		// Placed, the seed's snapshot is spent. Absent is fine; a delete
		// that fails is the seeds sweep's to retry, which deletes a placed
		// seed's snapshot. A rolled-back seed's goes with its finish.
		key := seeds.FleetSnapshotKey(rec.Account, rec.App, rec.Host, b.ID)
		if err := s.cfg.Releases.Delete(ctx, key); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("console: fleet seeds door: %s: delete the snapshot of seed %s: %v (the seeds sweep retries)", rec.Host, b.ID, err)
		}
	}
	s.bumpSerial(ctx)
	return true, nil
}
