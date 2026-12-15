package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// Fleet box maintenance (#1900): take one box of a bring-your-own fleet out
// of service and put the same box back, keeping its label, token, claims
// and hostname-history record.
//
// `carlos fleets maintenance start` is the drain (drainBoxHeld) with three
// differences:
//
//   - Before anything is written it records the maintenance in the
//     console's own store (fleet_box_maintenance, one row per fleet, so one
//     box of a fleet at a time), with the record keys of every single-copy
//     instance the drain moves (Moves).
//   - Copy placement (replicaNext) treats a record with a copy on the box
//     differently: its copy there is retired without a replacement, so the
//     record runs below its count (Tito's boxes cannot hold a fourth copy),
//     and only while every other copy of the record is on a fresh,
//     non-draining box and serving (the hub's verdict, CopyHealthy), its
//     assignment is at its count and nothing else of it is retiring. The
//     record key is added to Owed before the assignment is written; while
//     the box is in maintenance an owed record gets no copy anywhere else.
//     One rule bounds all of it, enforced in one place
//     (placeWithMaintenance): maintenance never leaves an assignment with
//     fewer copies than ordinary placement would give it, capped at n-1
//     (and never below one), so an app loses at most one copy to it and
//     ordinary repair of every other box still runs.
//   - The box is never detached, so no add-box is needed to bring it back
//     and the hostname history's growth rule (N9, #404) never applies.
//
// `carlos fleets maintenance end` needs the box fresh and at the label
// floor, and is one pass: it writes the phase "ending", clears the start's
// drain mark, tries once to move each Moves record back to the box (one
// that cannot go stays where it is), deletes the row and hands the copies
// to ordinary placement, which refills each record at its count, on this
// box when it is the one free. The phase is only a crash marker: a pass
// that finds an ending row finishes the same pass (continueFleetMaintenance),
// as it also finishes a start that crashed between its row and its drain
// mark, and drops the row of a box that was detached.
//
// Empty (maintenanceProgressOf) is the console's view plus the box's
// heartbeat. It does not prove that every moved instance has finished its
// final sync and released its lease: the box deletes a moved route before
// its stop completes. A graceful shutdown of the machine does that work
// (the agent checkpoints and releases every lease on stop), which is why
// the machine must be stopped, resized or rebooted with one. A box-side
// proof is the follow-up (#1930).
//
// Everything here runs under the fleet's lock (lockFleet), as the drain,
// the relabel pass and replica placement do, so the read-modify-writes of
// the row never race each other.

// The phases of a maintenance row.
const (
	maintenanceStarted = "started"
	maintenanceEnding  = "ending"
)

// maintenanceDrainCleared is the row's draining_since once its ending has
// cleared the start's drain mark.
const maintenanceDrainCleared = -1

// fleetMaintenance is one fleet's maintenance row.
type fleetMaintenance struct {
	Fleet, Label, Account string
	Phase                 string
	StartedAt             int64 // unix nanoseconds
	DrainingSince         int64 // the registry's drain start, 0 until it is known
	StartedBy             string
	// Moves are the record keys (provision.RecordKey) of the single-copy
	// instances the start moved off the box; Owed those of the records
	// whose copy on the box the maintenance retired. Both sorted.
	Moves, Owed []string
}

func (m *fleetMaintenance) owes(key string) bool {
	return m != nil && slices.Contains(m.Owed, key)
}

func (s *Store) migrateFleetMaintenance() error {
	// Migrations run once at open, before any request: no caller context.
	_, err := s.db.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS fleet_box_maintenance (
  fleet TEXT PRIMARY KEY,
  label TEXT NOT NULL,
  account TEXT NOT NULL,
  phase TEXT NOT NULL CHECK(phase IN ('started','ending')),
  started_at INTEGER NOT NULL,
  draining_since INTEGER NOT NULL DEFAULT 0,
  started_by TEXT NOT NULL,
  moves TEXT NOT NULL DEFAULT '[]',
  owed TEXT NOT NULL DEFAULT '[]',
  updated_at INTEGER NOT NULL
)`)
	return err
}

const fleetMaintenanceColumns = `fleet,label,account,phase,started_at,draining_since,started_by,moves,owed`

func scanFleetMaintenance(row interface{ Scan(...any) error }) (*fleetMaintenance, error) {
	var m fleetMaintenance
	var moves, owed string
	if err := row.Scan(&m.Fleet, &m.Label, &m.Account, &m.Phase, &m.StartedAt, &m.DrainingSince, &m.StartedBy, &moves, &owed); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(moves), &m.Moves); err != nil {
		return nil, fmt.Errorf("fleet maintenance %s: moves: %w", m.Fleet, err)
	}
	if err := json.Unmarshal([]byte(owed), &m.Owed); err != nil {
		return nil, fmt.Errorf("fleet maintenance %s: owed: %w", m.Fleet, err)
	}
	return &m, nil
}

// fleetMaintenance is fleet's maintenance row, nil when none.
func (s *Store) fleetMaintenance(ctx context.Context, fleet string) (*fleetMaintenance, error) {
	m, err := scanFleetMaintenance(s.db.QueryRowContext(ctx, `SELECT `+fleetMaintenanceColumns+` FROM fleet_box_maintenance WHERE fleet=?`, fleet))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

// insertFleetMaintenance writes m when fleet has no row; otherwise it
// answers the row there, unchanged, with inserted false.
func (s *Store) insertFleetMaintenance(ctx context.Context, m fleetMaintenance) (got *fleetMaintenance, inserted bool, err error) {
	moves, owed := maintenanceKeysJSON(m.Moves), maintenanceKeysJSON(m.Owed)
	res, err := s.db.ExecContext(ctx, `INSERT INTO fleet_box_maintenance(`+fleetMaintenanceColumns+`,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(fleet) DO NOTHING`,
		m.Fleet, m.Label, m.Account, m.Phase, m.StartedAt, m.DrainingSince, m.StartedBy, moves, owed, time.Now().UnixNano())
	if err != nil {
		return nil, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	got, err = s.fleetMaintenance(ctx, m.Fleet)
	if err == nil && got == nil {
		err = fmt.Errorf("fleet maintenance %s: row missing after insert", m.Fleet)
	}
	return got, n == 1, err
}

// setFleetMaintenancePhase, setFleetMaintenanceDrain and
// setFleetMaintenanceMoves each write one column of the row of m's fleet
// and label, and update m. The owed list has its own writers
// (addFleetMaintenanceOwed, dropFleetMaintenanceOwed), which copy
// placement calls with a row it read itself, so no writer here carries a
// stale copy of another's column. A row that is gone, or holds another
// box, is an error: the caller's view of the maintenance is stale.
func (s *Store) setFleetMaintenancePhase(ctx context.Context, m *fleetMaintenance, phase string) error {
	if err := s.setFleetMaintenanceColumn(ctx, m, `phase=?`, phase); err != nil {
		return err
	}
	m.Phase = phase
	return nil
}

func (s *Store) setFleetMaintenanceDrain(ctx context.Context, m *fleetMaintenance, since int64) error {
	if err := s.setFleetMaintenanceColumn(ctx, m, `draining_since=?`, since); err != nil {
		return err
	}
	m.DrainingSince = since
	return nil
}

func (s *Store) setFleetMaintenanceMoves(ctx context.Context, m *fleetMaintenance, moves []string) error {
	if err := s.setFleetMaintenanceColumn(ctx, m, `moves=?`, maintenanceKeysJSON(moves)); err != nil {
		return err
	}
	m.Moves = moves
	return nil
}

func (s *Store) setFleetMaintenanceColumn(ctx context.Context, m *fleetMaintenance, set string, value any) error {
	res, err := s.db.ExecContext(ctx, `UPDATE fleet_box_maintenance SET `+set+`,updated_at=? WHERE fleet=? AND label=?`, value, time.Now().UnixNano(), m.Fleet, m.Label)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		err = fmt.Errorf("fleet maintenance %s/%s: no such row", m.Fleet, m.Label)
	}
	return err
}

// addFleetMaintenanceOwed and dropFleetMaintenanceOwed change the owed
// list of fleet's row for label in one transaction, answering the row as
// written. No row for that box is an error.
func (s *Store) addFleetMaintenanceOwed(ctx context.Context, fleet, label, key string) (*fleetMaintenance, error) {
	return s.editFleetMaintenanceOwed(ctx, fleet, label, func(owed []string) []string { return addKey(owed, key) })
}

func (s *Store) dropFleetMaintenanceOwed(ctx context.Context, fleet, label string, keys ...string) (*fleetMaintenance, error) {
	return s.editFleetMaintenanceOwed(ctx, fleet, label, func(owed []string) []string {
		for _, key := range keys {
			owed = dropKey(owed, key)
		}
		return owed
	})
}

func (s *Store) editFleetMaintenanceOwed(ctx context.Context, fleet, label string, edit func([]string) []string) (*fleetMaintenance, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	m, err := scanFleetMaintenance(tx.QueryRowContext(ctx, `SELECT `+fleetMaintenanceColumns+` FROM fleet_box_maintenance WHERE fleet=? AND label=?`, fleet, label))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("fleet maintenance %s/%s: no such row", fleet, label)
	}
	if err != nil {
		return nil, err
	}
	next := edit(m.Owed)
	if slices.Equal(next, m.Owed) {
		return m, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE fleet_box_maintenance SET owed=?,updated_at=? WHERE fleet=? AND label=?`, maintenanceKeysJSON(next), time.Now().UnixNano(), fleet, label); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	m.Owed = next
	return m, nil
}

// deleteFleetMaintenance removes fleet's row for label, if it is still
// that box's.
func (s *Store) deleteFleetMaintenance(ctx context.Context, fleet, label string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM fleet_box_maintenance WHERE fleet=? AND label=?`, fleet, label)
	return err
}

// fleetMaintenanceLabels is every fleet's box in maintenance, by fleet.
func (s *Store) fleetMaintenanceLabels(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT fleet,label FROM fleet_box_maintenance`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var fleet, label string
		if err := rows.Scan(&fleet, &label); err != nil {
			return nil, err
		}
		out[fleet] = label
	}
	return out, rows.Err()
}

func maintenanceKeysJSON(keys []string) string {
	if keys == nil {
		keys = []string{}
	}
	raw, _ := json.Marshal(keys)
	return string(raw)
}

// addKey and dropKey keep a sorted, duplicate-free key list.
func addKey(keys []string, key string) []string {
	if slices.Contains(keys, key) {
		return keys
	}
	keys = append(slices.Clone(keys), key)
	sort.Strings(keys)
	return keys
}

func dropKey(keys []string, key string) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return k == key })
}

// Copy approved by Paul in the copy review of #1900 (ids fm.*, record
// docs/superpowers/plans/2026-12-12-fleet-maintenance-copy.json).
func msgMaintenanceManaged() string {
	return "maintenance is for fleets whose boxes you run yourself. on a managed fleet, replace a box with carlos fleets boxes add and carlos fleets boxes remove"
}

func msgMaintenanceOther(fleet, label string) string {
	return fmt.Sprintf("%s/%s is in maintenance. one box of a fleet is in maintenance at a time. end it with carlos fleets maintenance end %s %s first", fleet, label, fleet, label)
}

func msgMaintenanceDetached(fleet, label string) string {
	return fmt.Sprintf("%s/%s is detached. there is nothing to take out of service", fleet, label)
}

func msgMaintenanceStuck(fleet, label string, apps []string) string {
	return fmt.Sprintf("cannot start maintenance on %s/%s. no other box can take the instances of %s yet. nothing changed", fleet, label, strings.Join(apps, ", "))
}

const msgMaintenanceClaims = "carlos fleets maintenance is not available on this console"

func msgMaintenanceNotIn(fleet, label string) string {
	return fmt.Sprintf("%s/%s is not in maintenance. there is nothing to end", fleet, label)
}

func msgMaintenanceSilent(fleet, label string) string {
	return fmt.Sprintf("%s/%s has not reported since its machine stopped. start the machine, wait until carlos fleets show lists its version, then run this again", fleet, label)
}

func msgMaintenanceNotReady(fleet, label, rel string) string {
	return fmt.Sprintf("%s/%s reports, but cannot take instances yet: it runs %s. update it, then run this again", fleet, label, releaseOrUnknown(rel))
}

func msgMaintenanceRootfs(fleet, label string) string {
	return fmt.Sprintf("%s/%s reports, but cannot run rootfs apps yet. wait a minute, then run this again", fleet, label)
}

const (
	msgMaintenanceIncomplete = "could not read the whole fleet. nothing changed. try again"
	msgMaintenanceStartFail  = "could not start maintenance. try again"
	msgMaintenanceEndFail    = "could not end maintenance. try again"
)

func auditMaintenanceStart(fleet, label string) string {
	return fmt.Sprintf("started maintenance on %s/%s (cli)", fleet, label)
}

func auditMaintenanceEnd(fleet, label string) string {
	return fmt.Sprintf("ended maintenance on %s/%s (cli)", fleet, label)
}

// The start's and end's refusals, told apart by the doors.
var (
	errMaintenanceManaged    = errors.New("fleet maintenance: managed fleet")
	errMaintenanceNotIn      = errors.New("fleet maintenance: box not in maintenance")
	errMaintenanceSilent     = errors.New("fleet maintenance: box not reporting")
	errMaintenanceIncomplete = errors.New("fleet maintenance: fleet not read whole")
)

// maintenanceOtherError is the start's refusal while another box of the
// fleet is in maintenance.
type maintenanceOtherError struct{ fleet, label string }

func (e *maintenanceOtherError) Error() string { return msgMaintenanceOther(e.fleet, e.label) }

// maintenanceStuckError is the start's refusal when some instance on the
// box has nowhere to go.
type maintenanceStuckError struct {
	fleet, label string
	apps         []string
}

func (e *maintenanceStuckError) Error() string { return msgMaintenanceStuck(e.fleet, e.label, e.apps) }

// maintenanceNotReadyError is the end's refusal of a box that reports but
// cannot take instances back.
type maintenanceNotReadyError struct {
	msg string
}

func (e *maintenanceNotReadyError) Error() string { return e.msg }

// startFleetMaintenance is the start's work for fleet's box label, by
// actor. already reports that the box was in maintenance before this call
// (a re-run, which only makes sure the drain mark is there).
func (s *Server) startFleetMaintenance(ctx context.Context, acct *Account, fleet, label, actor string, accepted acceptedUnsaved, now time.Time) (already bool, err error) {
	if s.cfg.HostClaim {
		return false, errFleetDrainHostClaim
	}
	if s.cfg.Releases == nil || s.cfg.Registry == "" {
		return false, errors.New("no release store configured")
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return false, err
	}
	f, err := reg.GetFleet(fleet)
	if err != nil {
		return false, err
	}
	if f == nil {
		return false, fmt.Errorf("no fleet %q", fleet)
	}
	if f.Managed {
		return false, errMaintenanceManaged
	}
	unlock := s.lockFleet(fleet)
	defer unlock()
	box, err := findFleetBox(reg, fleet, label)
	if err != nil {
		return false, err
	}
	if box == nil || box.Status != "active" {
		return false, errFleetBoxNotActive
	}
	m, err := s.store.fleetMaintenance(ctx, fleet)
	if err != nil {
		return false, err
	}
	if m != nil && (m.Label != label || m.Phase == maintenanceEnding) {
		// An ending is finished by maintenance end (run again), never
		// turned back into a start under the box's put-backs.
		return false, &maintenanceOtherError{fleet: fleet, label: m.Label}
	}
	if m != nil {
		// A re-run: the row is there; make sure the drain mark is too.
		return true, s.ensureMaintenanceDrain(ctx, reg, m, now)
	}
	var row *fleetMaintenance
	stuck, since, err := s.drainBoxHeld(ctx, fleet, label, now, func(plan []relabel) error {
		if err := s.savedCopyGate(ctx, fleet, label, relabelMoves(plan), accepted, now); err != nil {
			return err
		}
		next := fleetMaintenance{Fleet: fleet, Label: label, Account: acct.Sqid, Phase: maintenanceStarted, StartedAt: now.UnixNano(), StartedBy: actor}
		for _, p := range plan {
			next.Moves = addKey(next.Moves, replicaRecordKey(p.rec))
		}
		got, inserted, err := s.store.insertFleetMaintenance(ctx, next)
		if err != nil {
			return err
		}
		if !inserted {
			// Only a fleet lock held elsewhere could get here (another
			// console process): refuse rather than share the row.
			return &maintenanceOtherError{fleet: fleet, label: got.Label}
		}
		row = got
		return nil
	})
	if len(stuck) > 0 {
		return false, &maintenanceStuckError{fleet: fleet, label: label, apps: stuck}
	}
	if errors.Is(err, errFleetDrainIncomplete) {
		return false, errMaintenanceIncomplete
	}
	if err != nil {
		return false, err
	}
	if err := s.store.setFleetMaintenanceDrain(ctx, row, since); err != nil {
		// The pass records the drain start later (ensureMaintenanceDrain).
		log.Printf("console: fleet maintenance %s/%s: record the drain start: %v", fleet, label, err)
	}
	log.Printf("console: fleet maintenance %s/%s: started by %s, %d instances to move", fleet, label, actor, len(row.Moves))
	return false, nil
}

// ensureMaintenanceDrain finishes a start that recorded its row and not yet
// its drain mark, or not its drain start: the mark is set (SetFleetBoxDraining
// keeps an existing start) and its start saved on the row. Phase started only.
func (s *Server) ensureMaintenanceDrain(ctx context.Context, reg consoleRegistry, m *fleetMaintenance, now time.Time) error {
	if m.Phase != maintenanceStarted {
		return nil
	}
	since, err := reg.SetFleetBoxDraining(m.Fleet, m.Label, now.UnixNano())
	if err != nil {
		return err
	}
	if since == m.DrainingSince {
		return nil
	}
	return s.store.setFleetMaintenanceDrain(ctx, m, since)
}

// endFleetMaintenance is the end's work for fleet's box label. pending
// reports that the end's one pass could not finish now (the drain mark
// moved under it, or a write failed) and the relabel pass finishes it.
func (s *Server) endFleetMaintenance(ctx context.Context, fleet, label string, accepted acceptedUnsaved, now time.Time) (pending bool, err error) {
	if s.cfg.HostClaim {
		return false, errFleetDrainHostClaim
	}
	if s.cfg.Releases == nil || s.cfg.Registry == "" {
		return false, errors.New("no release store configured")
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return false, err
	}
	unlock := s.lockFleet(fleet)
	defer unlock()
	m, err := s.store.fleetMaintenance(ctx, fleet)
	if err != nil {
		return false, err
	}
	if m == nil || m.Label != label {
		return false, errMaintenanceNotIn
	}
	box, err := findFleetBox(reg, fleet, label)
	if err != nil {
		return false, err
	}
	if box == nil || box.Status != "active" {
		return false, errFleetBoxNotActive
	}
	v, err := s.loadFleetViewRequiredAt(ctx, fleet, now, true)
	if err != nil {
		return false, err
	}
	if !v.Complete {
		return false, errMaintenanceIncomplete
	}
	b, ok := v.box(label)
	if !ok || !b.Fresh {
		return false, errMaintenanceSilent
	}
	if !b.AtLabelFloor {
		return false, &maintenanceNotReadyError{msg: msgMaintenanceNotReady(fleet, label, b.Release)}
	}
	if pb, rel := v.labelsPausedBy(); pb != "" {
		return false, &fleetPausedError{fleet: fleet, box: pb, rel: rel}
	}
	if m.Phase == maintenanceStarted && !(b.RootfsReady && b.AtRootfsFloor) {
		for _, rec := range v.Records {
			if slices.Contains(m.Moves, replicaRecordKey(rec)) && rec.Runtime == provision.RuntimeRootfsV1 {
				return false, &maintenanceNotReadyError{msg: msgMaintenanceRootfs(fleet, label)}
			}
		}
	}
	// The instances to put back are named before anything is written, and
	// the row keeps only those judged here, so a later pass that finishes
	// this end moves no other.
	plan := s.maintenanceBackPlan(ctx, &v, m)
	if err := s.savedCopyGate(ctx, fleet, "", relabelMoves(plan), accepted, now); err != nil {
		return false, err
	}
	judged := []string{}
	for _, p := range plan {
		judged = addKey(judged, replicaRecordKey(p.rec))
	}
	if !slices.Equal(judged, m.Moves) {
		if err := s.store.setFleetMaintenanceMoves(ctx, m, judged); err != nil {
			return false, err
		}
	}
	if m.Phase != maintenanceEnding {
		if err := s.store.setFleetMaintenancePhase(ctx, m, maintenanceEnding); err != nil {
			return false, err
		}
		log.Printf("console: fleet maintenance %s/%s: ending", fleet, label)
	}
	return s.continueMaintenanceEnding(ctx, reg, &v, m, box, now)
}

// continueMaintenanceEnding is the end's one pass from v (read whole under
// the fleet lock): clear the start's drain mark, try once to move each
// Moves record back, delete the row and hand the copies to ordinary
// placement. pending reports that the row stays for the relabel pass to
// finish (the drain mark moved under us, or a write failed).
func (s *Server) continueMaintenanceEnding(ctx context.Context, reg consoleRegistry, v *fleetView, m *fleetMaintenance, box *registry.FleetBox, now time.Time) (pending bool, err error) {
	// The maintenance clears only its own drain, once: the start recorded
	// its start time (0 only if the start crashed before it could, when
	// the mark there is the start's own), and the clear records
	// maintenanceDrainCleared so no later pass clears a drain set since.
	if m.DrainingSince != maintenanceDrainCleared {
		if box.DrainingSince != 0 && (m.DrainingSince == 0 || box.DrainingSince == m.DrainingSince) {
			cleared, err := reg.ClearFleetBoxDraining(m.Fleet, m.Label, box.DrainingSince)
			if err != nil {
				return true, err
			}
			if !cleared {
				return true, nil // the mark moved under us: a later pass reads it again
			}
			box.DrainingSince = 0
		}
		if box.DrainingSince == 0 {
			if err := s.store.setFleetMaintenanceDrain(ctx, m, maintenanceDrainCleared); err != nil {
				return true, err
			}
		}
	}
	if box.DrainingSince == 0 {
		for i := range v.Boxes {
			if v.Boxes[i].Label == m.Label {
				v.Boxes[i].Draining, v.Boxes[i].DrainingSince = false, time.Time{}
			}
		}
	}
	paused, _ := v.labelsPausedBy()
	switch {
	case box.DrainingSince != 0:
		// Someone else's drain: nothing goes back to a box being drained.
		log.Printf("console: fleet maintenance %s/%s: the box is draining again (since %d); its instances stay where they are", m.Fleet, m.Label, box.DrainingSince)
	case paused != "":
		// Rule 8: no label moves while the fleet is paused. The end door
		// refuses a paused fleet; this is a resumed end that met one.
		log.Printf("console: fleet maintenance %s/%s: the fleet is paused; its instances stay where they are", m.Fleet, m.Label)
	default:
		s.moveMaintenanceBack(ctx, v, m, now)
	}
	if err := s.store.deleteFleetMaintenance(ctx, m.Fleet, m.Label); err != nil {
		return true, err
	}
	log.Printf("console: fleet maintenance %s/%s: ended", m.Fleet, m.Label)
	// The row is gone, so placement is ordinary: each record below its
	// count is refilled where it fits, the box among the candidates.
	if err := s.reconcileReplicaFleet(ctx, m.Fleet, *v, now); err != nil {
		log.Printf("console: fleet maintenance %s/%s: copy placement: %v; the relabel pass retries", m.Fleet, m.Label, err)
	}
	return false, nil
}

// moveMaintenanceBack tries once to move each of m's Moves records still
// labelled to another box back to m's box. One that cannot go (gone, now
// copies, its manifest unverifiable, refused by the app's destinations, the
// box below a floor it needs, a write that lost a race) stays where it is.
func (s *Server) moveMaintenanceBack(ctx context.Context, v *fleetView, m *fleetMaintenance, now time.Time) {
	plan := s.maintenanceBackPlan(ctx, v, m)
	landed := s.writeRelabelsLanded(ctx, m.Fleet, plan, now)
	if len(landed) < len(plan) {
		log.Printf("console: fleet maintenance %s/%s: %d of %d moves back landed; the rest stay where they are", m.Fleet, m.Label, len(landed), len(plan))
	}
}

// maintenanceBackPlan is the moves moveMaintenanceBack makes, as if the
// maintenance's own drain mark were already cleared. A record made since
// the maintenance started is another instance under the same name: the start
// did not move it, and the end does not either.
func (s *Server) maintenanceBackPlan(ctx context.Context, v *fleetView, m *fleetMaintenance) []relabel {
	b, _ := v.box(m.Label)
	b.Draining = false
	byKey := map[string]provision.Record{}
	for _, rec := range v.Records {
		byKey[replicaRecordKey(rec)] = rec
	}
	var plan []relabel
	for _, key := range m.Moves {
		rec, ok := byKey[key]
		if !ok || rec.ReplicaAssignment != nil || rec.FleetBox == "" || rec.FleetBox == m.Label || !fleetLabelsRecord(rec) || rec.CreatedAt.UnixNano() > m.StartedAt {
			continue // gone, now copies, already back, unlabelled, or made since
		}
		movable, stateless, err := s.movableVerified(ctx, rec)
		if err != nil || !movable {
			log.Printf("console: fleet maintenance %s/%s: %s stays on %s (movable %v, %v)", m.Fleet, m.Label, rec.Host, rec.FleetBox, movable, err)
			continue
		}
		if s.recordDestinationsRefused(ctx, rec, m.Fleet, v.Boxes)[m.Label] ||
			!b.destinationFor(rec.Runtime == provision.RuntimeRootfsV1) || (stateless && !atStatelessRuntimeFloor(b.Release)) {
			log.Printf("console: fleet maintenance %s/%s: %s cannot run on the box now; it stays on %s", m.Fleet, m.Label, rec.Host, rec.FleetBox)
			continue
		}
		plan = append(plan, relabel{rec: rec, to: m.Label, reason: "maintenance end"})
	}
	return plan
}

// settleMaintenanceOwed drops each owed key that no longer needs this box:
// its record is gone, has no assignment or holds a copy on the box again.
// v must be whole. m is refreshed from the store first, since copy
// placement writes the owed list itself.
func (s *Server) settleMaintenanceOwed(ctx context.Context, v *fleetView, m *fleetMaintenance) {
	cur, err := s.store.fleetMaintenance(ctx, m.Fleet)
	if err != nil || cur == nil || cur.Label != m.Label {
		return
	}
	*m = *cur
	if !v.Complete || len(m.Owed) == 0 {
		return
	}
	byKey := map[string]provision.Record{}
	for _, rec := range v.Records {
		byKey[replicaRecordKey(rec)] = rec
	}
	var settled []string
	for _, key := range m.Owed {
		rec, ok := byKey[key]
		done := !ok || rec.ReplicaAssignment == nil
		if !done {
			a := rec.ReplicaAssignment
			done = a.Contains(m.Label)
		}
		if done {
			settled = append(settled, key)
		}
	}
	if len(settled) == 0 {
		return
	}
	next, err := s.store.dropFleetMaintenanceOwed(ctx, m.Fleet, m.Label, settled...)
	if err != nil {
		log.Printf("console: fleet maintenance %s/%s: save owed copies: %v", m.Fleet, m.Label, err)
		return
	}
	*m = *next
}

// continueFleetMaintenance is the relabel pass's share, under the fleet's
// lock with the pass's view: drop the row of a box that is no longer
// active, finish a start's drain mark, and finish an end's one pass.
func (s *Server) continueFleetMaintenance(ctx context.Context, fleet string, v *fleetView, now time.Time) {
	m, err := s.store.fleetMaintenance(ctx, fleet)
	if err != nil {
		log.Printf("console: fleet maintenance %s: read: %v", fleet, err)
		jobFailed(ctx, err)
		return
	}
	if m == nil {
		return
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		jobFailed(ctx, err)
		return
	}
	box, err := findFleetBox(reg, fleet, m.Label)
	if err != nil {
		jobFailed(ctx, err)
		return
	}
	if box == nil || box.Status != "active" {
		log.Printf("console: fleet maintenance %s/%s: the box is detached; maintenance dropped", fleet, m.Label)
		if err := s.store.deleteFleetMaintenance(ctx, fleet, m.Label); err != nil {
			jobFailed(ctx, err)
		}
		return
	}
	switch m.Phase {
	case maintenanceStarted:
		if err := s.ensureMaintenanceDrain(ctx, reg, m, now); err != nil {
			log.Printf("console: fleet maintenance %s/%s: drain mark: %v", fleet, m.Label, err)
			jobFailed(ctx, err)
		}
		s.settleMaintenanceOwed(ctx, v, m)
	case maintenanceEnding:
		if !v.Complete {
			return // the end's pass needs every record: the next pass
		}
		if b, ok := v.box(m.Label); !ok || !b.Fresh || !b.AtLabelFloor {
			return // the end door's own conditions, again
		}
		if _, err := s.continueMaintenanceEnding(ctx, reg, v, m, box, now); err != nil {
			log.Printf("console: fleet maintenance %s/%s: %v", fleet, m.Label, err)
			jobFailed(ctx, err)
		}
	}
}

// box is v's active box label.
func (v fleetView) box(label string) (fleetBoxView, bool) {
	for _, b := range v.Boxes {
		if b.Label == label {
			return b, true
		}
	}
	return fleetBoxView{}, false
}

// maintenanceMayTake is the one-copy-at-a-time rule for a record with a
// copy on the box in maintenance: its assignment is at its count n (two or
// more), nothing of it is retiring, and every other copy is on a fresh,
// non-draining box of v and serving by the hub's verdict.
func maintenanceMayTake(rec provision.Record, current replicas.Assignment, v fleetView, label string, n int) bool {
	if n < 2 || len(current.Retiring) > 0 || len(current.Boxes) < n {
		return false
	}
	healthy := v.CopyHealthy[replicaRecordKey(rec)]
	for _, other := range current.Boxes {
		if other == label {
			continue
		}
		b, ok := v.box(other)
		if !ok || !b.Fresh || b.Draining || !healthy[other] {
			return false
		}
	}
	return true
}

// maintenancePlacement is how copy placement treats one record while its
// fleet has a box in maintenance (maintenancePlacementFor). Applied only
// through placeWithMaintenance.
type maintenancePlacement struct {
	// restrict limits placement to allowed (which may be empty).
	restrict bool
	allowed  []string
	// pin keeps the box in maintenance eligible, so the record's copy
	// there stays while ordinary repair runs around it.
	pin string
}

func (mp maintenancePlacement) active() bool { return mp.restrict || mp.pin != "" }

// maintenancePlacementFor is the one-copy-at-a-time rule applied to rec,
// from the candidates placement computed (#1900). Phase started applies
// the rules below; an ending (the end's crash marker) only pins a copy on
// the box until its drain mark is cleared, and otherwise places as usual.
//
//   - a copy on the box, n >= 2: when maintenanceMayTake holds, placement
//     is restricted to the record's current boxes, so the copy on the
//     (draining, ineligible) box retires with no replacement; otherwise
//     the box is pinned eligible and ordinary placement runs, so a lost
//     box elsewhere is still retired and replaced and a count change
//     still converges, and the copy here waits;
//   - a copy on the box, n = 1: it moves like a single instance, to
//     another box when one can take it; when none can, the box is pinned
//     and the copy stays (the start's empty never comes);
//   - an owed record: restricted to its current boxes, so the copy taken
//     is not placed anywhere else while the box is out.
//
// placeWithMaintenance holds every one of these to the floor.
func maintenancePlacementFor(rec provision.Record, current replicas.Assignment, v fleetView, n int, candidates []replicas.Candidate) maintenancePlacement {
	m := v.Maintenance
	if m == nil || rec.ReplicaAssignment == nil {
		return maintenancePlacement{}
	}
	if m.Phase == maintenanceEnding {
		// Until the end's pass has cleared the drain mark (a clear that
		// failed or lost a race, a crash between the phase and the clear),
		// the box is still draining: a copy waiting there stays, pinned,
		// rather than retire as an ordinary drain would retire it (Fable
		// round 3, P2-1). Nothing is taken and nothing is restricted.
		if m.DrainingSince != maintenanceDrainCleared && current.Contains(m.Label) {
			return maintenancePlacement{pin: m.Label}
		}
		return maintenancePlacement{}
	}
	if current.Contains(m.Label) {
		if n < 2 {
			for _, c := range candidates {
				if c.Eligible && c.Label != m.Label && !slices.Contains(current.Retiring, c.Label) {
					return maintenancePlacement{}
				}
			}
			return maintenancePlacement{pin: m.Label}
		}
		if maintenanceMayTake(rec, current, v, m.Label, n) {
			return maintenancePlacement{restrict: true, allowed: slices.Clone(current.Boxes)}
		}
		return maintenancePlacement{pin: m.Label}
	}
	if m.owes(replicaRecordKey(rec)) {
		return maintenancePlacement{restrict: true, allowed: slices.Clone(current.Boxes)}
	}
	return maintenancePlacement{}
}

// maintenanceFloor is the fewest copies maintenance may leave a record
// with when ordinary placement would give it ordinary of its n: never
// more than one below ordinary's answer at the count, and never fewer
// than ordinary when ordinary itself is short (#1900, A1). n-1 is held
// to at least one, so a record of one copy is never left with none.
func maintenanceFloor(ordinary, n int) int {
	return min(ordinary, max(n-1, 1))
}

// placeWithMaintenance is the one place maintenance changes a copy
// placement, and the one place its floor is enforced. It places
// current as usual, then with mp applied, and answers the second unless it
// falls below maintenanceFloor of the first; then it answers ordinary
// placement capped at the floor, so the record runs short by at most the
// one copy maintenance took and every other lost copy is still replaced.
func placeWithMaintenance(current replicas.Assignment, candidates []replicas.Candidate, mp maintenancePlacement) (replicas.Assignment, error) {
	ordinary, err := replicas.Place(current, candidates)
	if err != nil || !mp.active() {
		return ordinary, err
	}
	adjusted := slices.Clone(candidates)
	for i := range adjusted {
		if mp.pin != "" && adjusted[i].Label == mp.pin {
			adjusted[i].Eligible = true
		}
		if mp.restrict && !slices.Contains(mp.allowed, adjusted[i].Label) {
			adjusted[i].Eligible = false
		}
	}
	next, err := replicas.Place(current, adjusted)
	if err != nil {
		return replicas.Assignment{}, err
	}
	floor := maintenanceFloor(len(ordinary.Boxes), current.Desired)
	if len(next.Boxes) >= floor {
		return next, nil
	}
	short := current
	short.Desired = floor
	capped, err := replicas.Place(short, candidates)
	if err != nil {
		return replicas.Assignment{}, err
	}
	capped.Desired = current.Desired
	return capped, nil
}

// maintenanceCopyHealth fills v.CopyHealthy for every record with a copy on
// the box in maintenance (phase started): record key, box, serving. A hub
// that cannot be read leaves every copy not serving, so nothing is taken.
func (s *Server) maintenanceCopyHealth(ctx context.Context, v *fleetView) {
	m := v.Maintenance
	if m == nil || m.Phase != maintenanceStarted {
		return
	}
	var recs []provision.Record
	for _, rec := range v.Records {
		if a := rec.ReplicaAssignment; a != nil && a.Contains(m.Label) && replicas.ValidateAssignment(*a) == nil {
			recs = append(recs, rec)
		}
	}
	v.CopyHealthy = map[string]map[string]bool{}
	if len(recs) == 0 {
		return
	}
	views, err := s.replicaViews(ctx, recs)
	if err != nil {
		log.Printf("console: fleet maintenance %s/%s: copy health: %v; no copy is stopped this pass", m.Fleet, m.Label, err)
		return
	}
	for _, rec := range recs {
		healthy := map[string]bool{}
		for _, c := range views[rec.Host].Copies {
			if c.Healthy && c.Box != "" {
				healthy[c.Box] = true
			}
		}
		v.CopyHealthy[replicaRecordKey(rec)] = healthy
	}
}

// maintenanceProgress is what is left on the box in maintenance, from v:
// single-copy instances still labelled to it, and copies still assigned or
// retiring there; waiting names the apps whose copy waits for the rest of
// the app (maintenanceMayTake), sorted. Phase ending counts what is left to
// put back instead, from the row.
type maintenanceProgress struct {
	State     string   `json:"state"` // emptying, empty or ending
	Instances int      `json:"instances"`
	Copies    int      `json:"copies"`
	Waiting   []string `json:"waiting,omitempty"`
	Since     string   `json:"since"`
}

func maintenanceProgressOf(v fleetView, m *fleetMaintenance, copies func(provision.Record) int) maintenanceProgress {
	p := maintenanceProgress{Since: time.Unix(0, m.StartedAt).UTC().Format(time.RFC3339)}
	if m.Phase == maintenanceEnding {
		p.State, p.Instances, p.Copies = "ending", len(m.Moves), len(m.Owed)
		return p
	}
	waiting := map[string]bool{}
	for _, rec := range v.Records {
		if !fleetLabelsRecord(rec) {
			continue
		}
		a := rec.ReplicaAssignment
		if a == nil {
			if rec.FleetBox == m.Label {
				p.Instances++
			}
			continue
		}
		if a.Contains(m.Label) || slices.Contains(a.Retiring, m.Label) {
			p.Copies++
		}
		if a.Contains(m.Label) && !maintenanceMayTake(rec, *a, v, m.Label, copies(rec)) {
			waiting[rec.App] = true
		}
	}
	for app := range waiting {
		p.Waiting = append(p.Waiting, app)
	}
	sort.Strings(p.Waiting)
	p.State = "emptying"
	if p.Instances == 0 && p.Copies == 0 {
		// Labels and stop proofs are the console's side. Empty also needs
		// the box's own word: a heartbeat taken after the start that holds
		// no instance route. A box drops a moved route before its stop and
		// final sync finish, so this is not proof they have (the graceful
		// shutdown the docs require is; #1930 is the box-side proof).
		// Until then, the box's count is what is left.
		b, ok := v.box(m.Label)
		reported := ok && b.Fresh && b.LastSeen.After(time.Unix(0, m.StartedAt))
		switch {
		case reported && b.Hosting == 0:
			p.State = "empty"
		case reported:
			p.Instances = b.Hosting
		}
	}
	return p
}

// fleetMaintenanceView is fleet's maintenance progress for show, nil when
// no box of it is in maintenance. A view that is not whole answers
// complete false, with the row's phase and no counts.
func (s *Server) fleetMaintenanceView(ctx context.Context, fleet string) (label string, p *maintenanceProgress, err error) {
	m, err := s.store.fleetMaintenance(ctx, fleet)
	if err != nil || m == nil {
		return "", nil, err
	}
	v, err := s.loadFleetViewRequiredAt(ctx, fleet, time.Now(), true)
	if err != nil {
		return m.Label, nil, err
	}
	v.Maintenance = m
	s.maintenanceCopyHealth(ctx, &v)
	out := maintenanceProgressOf(v, m, func(rec provision.Record) int { return rec.ReplicaAssignment.Desired })
	if !v.Complete && out.State != "ending" {
		out.State, out.Instances, out.Copies, out.Waiting = "unknown", 0, 0, nil
	}
	return m.Label, &out, nil
}

// handleAPIFleetMaintenanceStart answers `carlos fleets maintenance start`.
func (s *Server) handleAPIFleetMaintenanceStart(w http.ResponseWriter, r *http.Request) {
	addr, acct, fleet, _, ok := s.apiFleet(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. wait a minute and try again")
		return
	}
	var req struct {
		Accept acceptedUnsaved `json:"accept_no_saved_copy"`
	}
	if !readJSONLimit(w, r, &req, acceptBodyLimit) {
		return
	}
	label := r.PathValue("label")
	if fleet.Managed {
		jsonError(w, http.StatusConflict, msgMaintenanceManaged())
		return
	}
	already, err := s.startFleetMaintenance(r.Context(), acct, fleet.Name, label, addr, req.Accept, time.Now())
	if writeNoSavedCopy(w, err) {
		return
	}
	var other *maintenanceOtherError
	var stuck *maintenanceStuckError
	var paused *fleetPausedError
	switch {
	case errors.Is(err, errFleetDrainHostClaim):
		jsonError(w, http.StatusConflict, msgMaintenanceClaims)
		return
	case errors.Is(err, errMaintenanceManaged):
		jsonError(w, http.StatusConflict, msgMaintenanceManaged())
		return
	case errors.Is(err, errFleetBoxNotActive):
		jsonError(w, http.StatusConflict, msgMaintenanceDetached(fleet.Name, label))
		return
	case errors.As(err, &other), errors.As(err, &stuck), errors.As(err, &paused):
		jsonError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, errMaintenanceIncomplete):
		jsonError(w, http.StatusServiceUnavailable, msgMaintenanceIncomplete)
		return
	case err != nil:
		log.Printf("console: fleet maintenance start %s/%s/%s: %v", acct.Sqid, fleet.Name, label, err)
		jsonError(w, http.StatusServiceUnavailable, msgMaintenanceStartFail)
		return
	}
	if !already {
		s.audit(acct, fleet.Name, addr, "fleet-maintenance-start", auditMaintenanceStart(fleet.Name, label))
	}
	writeJSON(w, http.StatusOK, map[string]any{"already": already})
}

// handleAPIFleetMaintenanceEnd answers `carlos fleets maintenance end`.
func (s *Server) handleAPIFleetMaintenanceEnd(w http.ResponseWriter, r *http.Request) {
	addr, acct, fleet, _, ok := s.apiFleet(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. wait a minute and try again")
		return
	}
	var req struct {
		Accept acceptedUnsaved `json:"accept_no_saved_copy"`
	}
	if !readJSONLimit(w, r, &req, acceptBodyLimit) {
		return
	}
	label := r.PathValue("label")
	pending, err := s.endFleetMaintenance(r.Context(), fleet.Name, label, req.Accept, time.Now())
	if writeNoSavedCopy(w, err) {
		return
	}
	var notReady *maintenanceNotReadyError
	var paused *fleetPausedError
	switch {
	case errors.As(err, &paused):
		jsonError(w, http.StatusConflict, paused.Error())
		return
	case errors.Is(err, errFleetDrainHostClaim):
		jsonError(w, http.StatusConflict, msgMaintenanceClaims)
		return
	case errors.Is(err, errMaintenanceNotIn):
		jsonError(w, http.StatusConflict, msgMaintenanceNotIn(fleet.Name, label))
		return
	case errors.Is(err, errFleetBoxNotActive):
		jsonError(w, http.StatusConflict, msgMaintenanceDetached(fleet.Name, label))
		return
	case errors.Is(err, errMaintenanceSilent):
		jsonError(w, http.StatusConflict, msgMaintenanceSilent(fleet.Name, label))
		return
	case errors.As(err, &notReady):
		jsonError(w, http.StatusConflict, notReady.Error())
		return
	case errors.Is(err, errMaintenanceIncomplete):
		jsonError(w, http.StatusServiceUnavailable, msgMaintenanceIncomplete)
		return
	case err != nil:
		log.Printf("console: fleet maintenance end %s/%s/%s: %v", acct.Sqid, fleet.Name, label, err)
		jsonError(w, http.StatusServiceUnavailable, msgMaintenanceEndFail)
		return
	}
	s.audit(acct, fleet.Name, addr, "fleet-maintenance-end", auditMaintenanceEnd(fleet.Name, label))
	writeJSON(w, http.StatusOK, map[string]any{"pending": pending})
}
