package registry

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/timerspec"
)

var ErrHAWake = errors.New("ha_wake_invalid")

type HAWakeImport struct {
	DepartureRef, DepartureIID    string
	ExpectedPair                  *Pair
	Timers                        []Timer
	FillLegacyRegistration        bool
	NextDue                       int64
	Replication                   string
	Lifetime                      string
	Revision                      uint64
	Receipt, LockETag, WakeDigest string
	LockGeneration                int64
	Sequence                      int64
}
type ImportResult uint8

const (
	ImportDeferred ImportResult = iota
	Imported
	ImportReplayed
)

type HAAdoption struct {
	DepartureRef, DepartureIID                     string
	Receipt, Lifetime, LockETag, WakeDigest, Phase string
	LockGeneration, AcquiredGeneration             int64
	Sequence                                       int64
	Binding                                        uint64
}

func (r *Registry) migrateHAAdoptions() error {
	ctx := context.Background()
	tx, err := r.beginClaimTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const schema = `CREATE TABLE IF NOT EXISTS ha_departure_hosts (
 departure_id TEXT NOT NULL,host TEXT NOT NULL,lifetime TEXT NOT NULL,
 departure_ref TEXT NOT NULL,departure_iid TEXT NOT NULL,lock_etag TEXT NOT NULL,lock_generation INTEGER NOT NULL,wake_digest TEXT NOT NULL,sequence INTEGER NOT NULL,
 binding INTEGER NOT NULL,phase TEXT NOT NULL,acquired_generation INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(departure_id,host,lifetime,binding));`
	if _, err = tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	var keyed int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('ha_departure_hosts') WHERE name='binding' AND pk>0`).Scan(&keyed); err != nil {
		return err
	}
	if keyed == 0 {
		if _, err = tx.ExecContext(ctx, `ALTER TABLE ha_departure_hosts RENAME TO ha_departure_hosts_unbound`); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, schema); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO ha_departure_hosts SELECT * FROM ha_departure_hosts_unbound; DROP TABLE ha_departure_hosts_unbound`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

var haTimerName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func wakeFieldError(host, field string, value any) error {
	return fmt.Errorf("%w host=%q field=%s value=%v", ErrHAWake, host, field, value)
}
func ValidateHAWake(host string, s HAWakeImport) error {
	if host == "" {
		return wakeFieldError(host, "host", host)
	}
	if s.NextDue < 0 {
		return wakeFieldError(host, "next_due", s.NextDue)
	}
	if !ValidReplication(s.Replication) {
		return wakeFieldError(host, "replication", s.Replication)
	}
	seen := map[string]bool{}
	for _, t := range s.Timers {
		field := "timers[" + t.Name + "]."
		if t.Host != host {
			return wakeFieldError(host, field+"host", t.Host)
		}
		if !haTimerName.MatchString(t.Name) || seen[t.Name] {
			return wakeFieldError(host, field+"name", t.Name)
		}
		seen[t.Name] = true
		if t.Registration == "" {
			return wakeFieldError(host, field+"registration", t.Registration)
		}
		spec, err := timerspec.ParseSpec(t.Spec)
		if err != nil {
			return wakeFieldError(host, field+"spec", t.Spec)
		}
		if spec.Kind != t.Kind {
			return wakeFieldError(host, field+"kind", t.Kind)
		}
		if t.ClaimOwnership.Valid() {
			return wakeFieldError(host, field+"claim_ownership", t.ClaimOwnership)
		}
		if t.NextAt < 0 {
			return wakeFieldError(host, field+"next_at", t.NextAt)
		}
		if t.DueAt < 0 {
			return wakeFieldError(host, field+"due_at", t.DueAt)
		}
		if t.LastAt < 0 {
			return wakeFieldError(host, field+"last_at", t.LastAt)
		}
		if t.Attempts < 0 {
			return wakeFieldError(host, field+"attempts", t.Attempts)
		}
		u, err := url.ParseRequestURI(t.Path)
		if err != nil || len(t.Path) > 256 || !strings.HasPrefix(t.Path, "/") || strings.HasPrefix(t.Path, "//") || strings.ContainsAny(t.Path, " \t\r\n") || u.Host != "" || u.Scheme != "" || u.User != nil {
			return wakeFieldError(host, field+"path", t.Path)
		}
		for _, seg := range strings.Split(u.Path, "/") {
			if seg == ".." {
				return wakeFieldError(host, field+"path", t.Path)
			}
		}
	}
	return nil
}
func replaceHAWake(ctx context.Context, tx *claimTransaction, host string, s HAWakeImport) error {
	if s.ExpectedPair != nil {
		var matches int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM routes r JOIN ha_duties d ON r.host=d.host WHERE r.host=? AND r.incarnation=? AND r.serving_seq=? AND r.hold_op='' AND d.active=1 AND d.lifetime=?`, host, s.ExpectedPair.Incarnation, s.ExpectedPair.ServingSeq, s.Lifetime).Scan(&matches)
		if err != nil {
			return err
		}
		if matches != 1 {
			return ErrHAChanged
		}
	}
	rt, err := scanRoute(tx.QueryRowContext(ctx, `SELECT `+routeCols+` FROM routes WHERE host=?`, host).Scan)
	if err != nil {
		return err
	}
	if rt.Kind == "forward" {
		return ErrForwardRow
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM timers WHERE host=?`, host); err != nil {
		return err
	}
	for _, t := range s.Timers {
		if t.Registration == "" && hostwrite.Enabled(os.Getenv) && rt.ClaimOwnership.Valid() {
			return ErrClaimOwnership
		}
		if t.Registration == "" && s.FillLegacyRegistration {
			var id [16]byte
			if _, err := rand.Read(id[:]); err != nil {
				return err
			}
			t.Registration = hex.EncodeToString(id[:])
		}
		if hostwrite.Enabled(os.Getenv) && rt.ClaimOwnership.Valid() {
			t.ClaimOwnership = rt.ClaimOwnership
			t.ClaimRowID = t.Registration
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO timers (`+timerCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, host, t.Name, t.Kind, t.Spec, t.Path, t.NextAt, t.LastAt, t.LastStatus, t.LastMs, t.Attempts, t.CreatedAt, t.DueAt, t.Registration, t.ClaimIncarnation, t.ClaimStamp, t.ClaimOwner, t.ClaimRowID); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE routes SET next_due=?,replication=? WHERE host=? AND kind <> 'forward'`, s.NextDue, s.Replication, host)
	return err
}
func (r *Registry) ReplaceHAWake(ctx context.Context, host string, s HAWakeImport) error {
	if r.remote != nil {
		_, err := r.remote.call(ctx, remoteRequest{Method: "ReplaceHAWake", Host: host, Wake: s}, nil)
		return err
	}
	if !ValidReplication(s.Replication) {
		return wakeFieldError(host, "replication", s.Replication)
	}
	for _, t := range s.Timers {
		if t.ClaimOwnership.Valid() {
			return wakeFieldError(host, "timers.claim_ownership", t.ClaimOwnership)
		}
		if t.Host != host {
			return wakeFieldError(host, "timers.host", t.Host)
		}
	}
	tx, err := r.beginClaimTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = replaceHAWake(ctx, tx, host, s); err != nil {
		return err
	}
	// Even an empty identical replacement invalidates adoption I/O.
	if _, err = tx.ExecContext(ctx, `UPDATE ha_duties SET revision=revision+1 WHERE host=?`, host); err != nil {
		return err
	}
	return tx.Commit()
}
func (r *Registry) ImportHAWake(ctx context.Context, host string, expected Pair, s HAWakeImport) (ImportResult, error) {
	if r.remote != nil {
		out, err := r.remote.call(ctx, remoteRequest{Method: "ImportHAWake", Host: host, Pair: expected, Wake: s}, nil)
		return out.Import, err
	}
	if err := ValidateHAWake(host, s); err != nil {
		return ImportDeferred, err
	}
	if s.DepartureRef == "" || s.DepartureIID == "" || s.Lifetime == "" || s.Receipt == "" || s.LockETag == "" || s.WakeDigest == "" || s.LockGeneration < 0 {
		return ImportDeferred, wakeFieldError(host, "adoption_receipt", s.Receipt)
	}
	tx, err := r.beginClaimTransaction(ctx, true)
	if err != nil {
		return ImportDeferred, err
	}
	defer tx.Rollback()
	var life string
	var revision uint64
	var active bool
	var binding uint64
	var pair Pair
	var hold string
	var supported bool
	err = tx.QueryRowContext(ctx, `SELECT d.lifetime,d.revision,d.active,d.binding,r.incarnation,r.serving_seq,r.hold_op,`+haDutyKindSQL+` FROM ha_duties d JOIN routes r ON r.host=d.host WHERE d.host=?`, host).Scan(&life, &revision, &active, &binding, &pair.Incarnation, &pair.ServingSeq, &hold, &supported)
	if errors.Is(err, sql.ErrNoRows) {
		return ImportDeferred, nil
	}
	if err != nil {
		return ImportDeferred, err
	}
	if !active || life != s.Lifetime || pair != expected || hold != "" || !supported {
		return ImportDeferred, nil
	}
	var etag string
	var generation int64
	var departureRef, departureIID string
	err = tx.QueryRowContext(ctx, `SELECT lock_etag,lock_generation,departure_ref,departure_iid FROM ha_departure_hosts WHERE departure_id=? AND host=? AND lifetime=? AND binding=?`, s.Receipt, host, s.Lifetime, binding).Scan(&etag, &generation, &departureRef, &departureIID)
	if err == nil {
		if etag != s.LockETag || generation != s.LockGeneration || departureRef != s.DepartureRef || departureIID != s.DepartureIID {
			return ImportDeferred, ErrHAChanged
		}
		return ImportReplayed, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ImportDeferred, err
	}
	if revision != s.Revision {
		return ImportDeferred, nil
	}
	if err = replaceHAWake(ctx, tx, host, s); err != nil {
		return ImportDeferred, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ha_departure_hosts(departure_id,host,lifetime,lock_etag,lock_generation,wake_digest,sequence,binding,departure_ref,departure_iid,phase) VALUES(?,?,?,?,?,?,?,?,?,?,'imported_pending_authority')`, s.Receipt, host, s.Lifetime, s.LockETag, s.LockGeneration, s.WakeDigest, s.Sequence, binding, s.DepartureRef, s.DepartureIID); err != nil {
		return ImportDeferred, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE ha_duties SET revision=revision+1,basis='' WHERE host=?`, host); err != nil {
		return ImportDeferred, err
	}
	if err = tx.Commit(); err != nil {
		return ImportDeferred, err
	}
	return Imported, nil
}
func (r *Registry) HAAdoption(ctx context.Context, host, life, receipt string) (HAAdoption, bool, error) {
	if r.remote != nil {
		out, err := r.remote.call(ctx, remoteRequest{Method: "HAAdoption", Host: host, Lifetime: life, Receipt: receipt}, nil)
		return out.Adoption, out.Changed, err
	}
	a := HAAdoption{Receipt: receipt, Lifetime: life}
	err := r.sql.QueryRowContext(ctx, `SELECT lock_etag,lock_generation,wake_digest,sequence,phase,acquired_generation,departure_ref,departure_iid,binding FROM ha_departure_hosts WHERE host=? AND lifetime=? AND departure_id=? AND binding=(SELECT binding FROM ha_duties WHERE host=? AND active=1 AND lifetime=?)`, host, life, receipt, host, life).Scan(&a.LockETag, &a.LockGeneration, &a.WakeDigest, &a.Sequence, &a.Phase, &a.AcquiredGeneration, &a.DepartureRef, &a.DepartureIID, &a.Binding)
	if errors.Is(err, sql.ErrNoRows) {
		return a, false, nil
	}
	return a, err == nil, err
}

// CompareHAAdoption records progress only for the same live route and receipt.
func (r *Registry) CompareHAAdoption(ctx context.Context, host string, pair Pair, revision uint64, oldPhase string, a HAAdoption) (bool, error) {
	if r.remote != nil {
		out, err := r.remote.call(ctx, remoteRequest{Method: "CompareHAAdoption", Host: host, Pair: pair, Revision: revision, Expected: oldPhase, Adoption: a}, nil)
		return out.Changed, err
	}
	valid := ValidHAAdoptionTransition(oldPhase, a)
	if !valid {
		return false, ErrHAChanged
	}
	tx, err := r.beginClaimTransaction(ctx, true)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE ha_duties SET revision=revision+1 WHERE host=? AND lifetime=? AND revision=? AND active=1 AND EXISTS(SELECT 1 FROM routes WHERE host=? AND incarnation=? AND serving_seq=? AND hold_op='')`, host, a.Lifetime, revision, host, pair.Incarnation, pair.ServingSeq)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	res, err = tx.ExecContext(ctx, `UPDATE ha_departure_hosts SET phase=?,acquired_generation=?,wake_digest=?,sequence=? WHERE host=? AND lifetime=? AND departure_id=? AND phase=? AND lock_etag=? AND lock_generation=? AND binding=? AND binding=(SELECT binding FROM ha_duties WHERE host=? AND active=1)`, a.Phase, a.AcquiredGeneration, a.WakeDigest, a.Sequence, host, a.Lifetime, a.Receipt, oldPhase, a.LockETag, a.LockGeneration, a.Binding, host)
	if err != nil {
		return false, err
	}
	n, err = res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	if a.Phase == "adopted" {
		if _, err = tx.ExecContext(ctx, `UPDATE ha_duties SET basis='adopted',holder_ref='',holder_iid='',view_key='',holder_epoch=0,not_before='' WHERE host=?`, host); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

func ValidHAAdoptionTransition(oldPhase string, a HAAdoption) bool {
	return a.AcquiredGeneration > a.LockGeneration && ((a.Phase == "acquiring" && (oldPhase == "imported_pending_authority" || oldPhase == "acquiring" || oldPhase == "acquired" || oldPhase == "marker_pending")) ||
		(a.Phase == "acquired" && oldPhase == "acquiring") ||
		(a.Phase == "marker_pending" && oldPhase == "acquired") ||
		(a.Phase == "adopted" && oldPhase == "marker_pending"))
}
