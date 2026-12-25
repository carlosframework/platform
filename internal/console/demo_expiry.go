package console

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/release"
)

type demoRetirementRow struct {
	FencedAt                                           int64
	Wire                                               []byte
	Delivered, Acknowledged, Purging, InitializedClean bool
}

func (s *Server) demoRetirement(ctx context.Context, id string) (demoRetirementRow, error) {
	var r demoRetirementRow
	err := s.store.db.QueryRowContext(ctx, `SELECT wire,delivered,acknowledged,purging,initialized_clean,fenced_at FROM demo_retirements WHERE demo_id=?`, id).Scan(&r.Wire, &r.Delivered, &r.Acknowledged, &r.Purging, &r.InitializedClean, &r.FencedAt)
	return r, err
}

func (s *Server) expireDemos(ctx context.Context, now time.Time, evidence bool) {
	if s.cfg.Releases == nil || s.cfg.HostClaim {
		return
	}
	rows, err := s.store.db.QueryContext(ctx, `SELECT demo_id FROM demo_apps WHERE purged_at=0`)
	if err != nil {
		jobFailed(ctx, err)
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		jobFailed(ctx, err)
		return
	}
	if len(ids) == 0 {
		return
	}
	for _, id := range ids {
		func() {
			// The sign-in shape lock, shared, first (spec §4.3), per demo.
			h, unhold := s.holdSigninShape()
			defer unhold()
			d, err := s.store.demoByID(ctx, id)
			if err != nil {
				jobFailed(ctx, err)
				return
			}
			var pending string
			if e := s.store.db.QueryRowContext(ctx, `SELECT id FROM demo_claim_ops WHERE demo_id=? AND phase NOT IN ('done','committed','aborted') AND source_expires_at<=?`, d.ID, now.Unix()).Scan(&pending); e == nil {
				unlock, ok := s.acctLocks.tryLock("demo-claim:" + pending)
				if !ok {
					return
				}
				e = s.abortDemoClaimLocked(ctx, h, pending, "expired")
				unlock()
				if e != nil {
					jobFailed(ctx, e)
				}
			}
			func() {
				defer s.lockApp(d.AccountSqid, d.App)()
				if d.State == "anonymous" && !evidence {
					return
				}
				var retireErr error
				if d.State == "retiring" {
					retireErr = s.retireDemoLocked(ctx, h, d, now, "expired")
				} else {
					retireErr = s.expireDemoLocked(ctx, h, d, now)
				}
				if err := retireErr; err != nil {
					log.Printf("console: DEMO-EXPIRED: %s demo=%s host=%s box=%s: %v", demoCopy["DEMO-EXPIRED-CLEANUP"], d.ID, d.Host, d.AssignedBox, err)
					jobFailed(ctx, err)
				}
			}()
		}()
	}
}

// expireDemoLocked shares publication's app mutex. The SQL fence commits
// before any retirement object; retries retain its original signed lifetime.
func (s *Server) expireDemoLocked(ctx context.Context, h signinHold, d DemoRow, now time.Time) error {
	life, err := s.store.AppLife(d.AccountID, d.App)
	if err != nil {
		return err
	}
	if life == nil {
		current, err := s.store.demoByID(ctx, d.ID)
		if err != nil {
			return err
		}
		if current.PurgedAt != 0 {
			return nil
		}
		return demo.ErrPolicy
	}
	if now.Unix() < life.ExpiresAt {
		return nil
	}
	return s.retireDemoLocked(ctx, h, d, now, "expired")
}

// retireDemoLocked's reason is "expired", "operator" or "claimed". Any other
// reason must first be added to demo_spent_tokens' CHECK (demo_store.go), or
// the spent-token insert fails the whole retirement transaction.
func (s *Server) retireDemoLocked(ctx context.Context, h signinHold, d DemoRow, now time.Time, reason string) error {
	if reason != "expired" && reason != "operator" && reason != "claimed" {
		return demo.ErrPolicy
	}
	// Set refuses a demo app (sign-in spec §22), so no gate stands on one;
	// asked all the same, before the first write, so that every purge has
	// the one rule.
	if err := s.signinGuard(ctx, h, d.AccountSqid, d.App); err != nil {
		return err
	}
	var committed int
	if err := s.store.db.QueryRowContext(ctx, `SELECT count(*) FROM demo_claim_commits WHERE demo_id=?`, d.ID).Scan(&committed); err != nil {
		return err
	}
	if reason == "claimed" && committed != 1 {
		return demo.ErrPolicy
	}
	var pending int
	if err := s.store.db.QueryRowContext(ctx, `SELECT count(*) FROM demo_claim_ops o LEFT JOIN demo_claim_progress p ON p.operation_id=o.id WHERE o.demo_id=? AND o.phase NOT IN ('done','committed','aborted') AND coalesce(p.cleanup,0)=0`, d.ID).Scan(&pending); err != nil {
		return err
	}
	if pending != 0 {
		if reason == "operator" {
			tx, err := s.store.demoTx(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO demo_claim_progress(operation_id) SELECT id FROM demo_claim_ops WHERE demo_id=? AND phase NOT IN ('committed','done','aborted')`, d.ID); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE demo_claim_progress SET reason='operator',retry_at=0,retry_delay=0 WHERE operation_id IN (SELECT id FROM demo_claim_ops WHERE demo_id=? AND phase NOT IN ('committed','done','aborted'))`, d.ID); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE demo_claim_ops SET phase='aborting' WHERE demo_id=? AND phase NOT IN ('committed','done','aborted')`, d.ID); err != nil {
				return err
			}
			if err = tx.Commit(); err != nil {
				return err
			}
			s.signalDemoJobs()
		}
		return ErrDemoBusy
	}
	var err error
	d, err = s.store.demoByID(ctx, d.ID)
	if err != nil {
		return err
	}
	if d.PurgedAt != 0 {
		return nil
	}
	life, err := s.store.AppLife(d.AccountID, d.App)
	if err != nil {
		return err
	}
	if life == nil || life.DemoID != d.ID || life.ControlPlane || life.Restoring {
		return demo.ErrPolicy
	}
	if d.State != "retiring" && reason == "expired" && now.Unix() < life.ExpiresAt {
		return nil
	}
	s.demoControlMu.Lock()
	fenced := false
	defer func() {
		if !fenced {
			s.demoControlMu.Unlock()
		}
	}()
	r, err := s.demoRetirement(ctx, d.ID)
	if errors.Is(err, sql.ErrNoRows) {
		receipt := demobuild.Retirement{Demo: demo.Descriptor{ID: d.ID, Host: d.Host, Lifetime: life.Lifetime, ExpiresAt: life.ExpiresAt}, Account: d.AccountSqid, App: d.App, Fleet: d.Fleet, Box: d.AssignedBox, Tombstone: now.Unix()}
		if reason == "operator" || reason == "claimed" {
			receipt.Reason = reason
		}
		jobs, err := s.store.db.QueryContext(ctx, `SELECT id FROM demo_jobs WHERE demo_id=? ORDER BY id`, d.ID)
		if err != nil {
			return err
		}
		for jobs.Next() {
			var id string
			if err = jobs.Scan(&id); err != nil {
				break
			}
			receipt.Jobs = append(receipt.Jobs, id)
		}
		err = errors.Join(err, jobs.Err(), jobs.Close())
		if err != nil {
			return err
		}
		r.Wire, err = demobuild.SignRetirement(s.cfg.Key, receipt)
		if err != nil {
			return err
		}
		tx, err := s.store.demoTx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		r.FencedAt = max(now.UnixNano(), time.Now().UnixNano())
		if _, err = tx.ExecContext(ctx, `INSERT INTO demo_retirements(demo_id,wire,acknowledged,initialized_clean,fenced_at) VALUES(?,?,?,?,?)`, d.ID, r.Wire, d.AssignedBox == "", d.AssignedBox == "", r.FencedAt); err != nil {
			return err
		}
		if reason != "claimed" {
			if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO demo_spent_tokens(hash,reason,spent_at,kind) SELECT claim_token_hash,?,?,CASE claim_code_minted WHEN 1 THEN 'update' ELSE 'token' END FROM demo_apps WHERE demo_id=? AND state='anonymous' AND claim_token_hash IS NOT NULL`, reason, now.Unix(), d.ID); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO demo_spent_tokens(hash,reason,spent_at,kind) SELECT claim_code_hash,?,?,'code' FROM demo_apps WHERE demo_id=? AND state='anonymous' AND claim_code_hash IS NOT NULL`, reason, now.Unix(), d.ID); err != nil {
				return err
			}
		}
		// The claim code dies with the update bearer, whatever the reason.
		if _, err = tx.ExecContext(ctx, `UPDATE demo_apps SET state='retiring',generation=generation+1,claim_token_hash=NULL,claim_code_hash=NULL,active_job_id='' WHERE demo_id=? AND state='anonymous'`, d.ID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE demo_jobs SET state='failed',publish_stage='retired' WHERE demo_id=?`, d.ID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM demo_job_outbox WHERE job_id IN (SELECT id FROM demo_jobs WHERE demo_id=?)`, d.ID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE demo_serving SET revision=revision+1 WHERE id=1`); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		s.recordDemoStopFence(r.FencedAt)
		s.audit(&Account{ID: d.AccountID, Sqid: d.AccountSqid}, d.App, expiryActor, "demo-retire", demoCopy["DEMO-EXPIRED"])
		r.Acknowledged = d.AssignedBox == ""
		r.InitializedClean = r.Acknowledged
	} else if err != nil {
		return err
	}
	fenced = true
	s.demoControlMu.Unlock()
	s.wakeDemoBox(d.AssignedBox)
	receipt, err := demobuild.VerifyRetirement(s.cfg.ReleasePub, r.Wire)
	if err != nil {
		return err
	}
	if receipt.Demo.ExpiresAt != life.ExpiresAt || receipt.Account != d.AccountSqid || receipt.App != d.App || receipt.Fleet != d.Fleet || receipt.Box != d.AssignedBox || receipt.Demo.Lifetime != life.Lifetime || receipt.Demo.ID != d.ID || receipt.Demo.Host != d.Host {
		return demo.ErrPolicy
	}
	if err = s.cleanDemoSpools(ctx, false); err != nil {
		return err
	}
	tomb, err := release.ReadAppTombstone(ctx, s.cfg.Releases, d.AccountSqid, d.App)
	if err != nil {
		return err
	}
	if tomb == nil && r.Purging {
		// A committed deletion followed by an interrupted SQL write can finish,
		// after the contents-purged SQL checkpoint and a readable empty prefix.
		keys, err := s.cfg.Releases.List(ctx, release.AppPrefix(d.AccountSqid, d.App))
		if err != nil {
			return err
		}
		for _, key := range keys {
			path, ok := strings.CutPrefix(key, release.AppPrefix(d.AccountSqid, d.App))
			if !ok || !demoStrayPath(path) {
				return errNoMarker
			}
		}
		for _, key := range keys {
			if err := s.cfg.Releases.Delete(ctx, key); err != nil {
				return err
			}
		}
		return s.finishDemoPurge(ctx, d, now)
	}
	at := time.Unix(receipt.Tombstone, 0)
	if tomb == nil {
		if r.Delivered {
			return errNoMarker
		}
		if err = release.TrashApp(ctx, s.cfg.Releases, d.AccountSqid, d.App, expiryActor, at); err != nil {
			return err
		}
		tomb, err = release.ReadAppTombstone(ctx, s.cfg.Releases, d.AccountSqid, d.App)
		if err != nil {
			return err
		}
	}
	if tomb == nil || tomb.DeletedAt.Unix() != receipt.Tombstone {
		return release.ErrTrashClockMismatch
	}
	if _, err = s.store.ExpireAppRowContext(ctx, d.AccountID, d.App, at); err != nil {
		return err
	}
	if !r.Delivered {
		if err = s.putDemoObject(ctx, release.AppPrefix(d.AccountSqid, d.App)+"demo-retire.json", r.Wire, false); err != nil {
			return err
		}
		if _, err = s.store.db.ExecContext(ctx, `UPDATE demo_retirements SET delivered=1 WHERE demo_id=?`, d.ID); err != nil {
			return err
		}
		s.bumpSerial(ctx)
	}
	s.NotifyDemoBox(d.AssignedBox)
	if !r.Acknowledged || !r.InitializedClean {
		if now.Unix()-receipt.Tombstone >= 3600 {
			res, err := s.store.db.ExecContext(ctx, `UPDATE demo_retirements SET wait_logged_at=? WHERE demo_id=? AND wait_logged_at<=?`, now.Unix(), d.ID, now.Add(-time.Hour).Unix())
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n > 0 {
				log.Printf("console: DEMO-EXPIRED: %s demo=%s host=%s box=%s", demoCopy["DEMO-EXPIRED-WAITING"], d.ID, d.Host, d.AssignedBox)
			}
		}
		return nil
	}
	if estate, err := s.mailEstate(ctx, &Account{ID: d.AccountID, Sqid: d.AccountSqid}, d.App); err != nil {
		return err
	} else if estate {
		return demo.ErrPolicy
	}
	// The fleet seed hold's purge check, as every purge entrance asks it
	// (fleetSeedPurgeRefusal). A demo app cannot hold a fleet file seed
	// today (a file seed's begin refuses a demo record, seedPlacementRefusal),
	// so this never refuses; it is asked so the rule has no exception.
	if msg, err := s.fleetSeedPurgeRefusal(ctx, d.AccountSqid, d.App); err != nil {
		return err
	} else if msg != "" {
		return errors.New(msg)
	}
	if !r.Purging && s.keepsStoppedApp(ctx, d.AccountID, d.AccountSqid, d.App, "demo expiry") {
		return nil
	}
	if err = release.PurgeAppGuards(ctx, s.cfg.Releases, s.cfg.ReleasePub, d.AccountSqid, d.App, at, now); err != nil {
		return err
	}
	// The demo app's media jobs, before its content goes: while a task is
	// still stopping this run stops here and a later one resumes.
	if refusal, err := s.mediaPurgeRetire(ctx, d.AccountSqid, d.App); err != nil {
		return err
	} else if refusal != "" {
		return errors.New(refusal)
	}
	if !r.Purging {
		// Keep the matching marker until SQL records successful content removal.
		// No absence-based inference is needed if final row deletion then fails.
		if lifetimesUnit(ctx) {
			err = s.purgeAppWithLifetimes(ctx, h, d.AccountSqid, d.App, at, now, true)
		} else if err = s.beginRecordDeletion(ctx, d.AccountSqid, d.App); err == nil {
			err = release.PurgeAppExcept(ctx, s.cfg.Releases, s.cfg.ReleasePub, d.AccountSqid, d.App, at, now, func(key string) bool { return key == release.AppTombstoneKey(d.AccountSqid, d.App) })
		}
		if err != nil {
			return err
		}
		if _, err = s.store.db.ExecContext(ctx, `UPDATE demo_retirements SET purging=1 WHERE demo_id=? AND acknowledged=1 AND initialized_clean=1`, d.ID); err != nil {
			return err
		}
	}
	if err = s.cfg.Releases.Delete(ctx, release.AppTombstoneKey(d.AccountSqid, d.App)); err != nil {
		return err
	}
	return s.finishDemoPurge(ctx, d, now)
}

func (s *Server) finishDemoPurge(ctx context.Context, d DemoRow, now time.Time) error {
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// appGone: this run deleted the demo's apps row. Only then are the
	// app's per-app alert settings and its sign-in gate row its own to
	// forget; with no row deleted, they belong to whatever app holds the
	// name now.
	appGone := false
	for _, q := range []struct {
		sql  string
		args []any
		app  bool
	}{
		{`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES(?,?,?) ON CONFLICT(host) DO NOTHING`, []any{d.Host, d.ID, now.Unix()}, false},
		{`DELETE FROM apps WHERE account_id=? AND app=? AND demo_id=? AND deleted_at!=0 AND linked_link_id=''`, []any{d.AccountID, d.App, d.ID}, true},
		{`UPDATE demo_apps SET state='retired',purged_at=? WHERE demo_id=?`, []any{now.Unix(), d.ID}, false},
		{`DELETE FROM demo_retirements WHERE demo_id=?`, []any{d.ID}, false},
	} {
		res, err := tx.ExecContext(ctx, q.sql, q.args...)
		if err != nil {
			return err
		}
		if q.app {
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			appGone = n > 0
		}
	}
	// The demo app's lifetime ended with its row (interactivepolicy.go),
	// and its per-app alert settings go with it (alertappstore.go).
	if err = forgetDeadLifetimesTx(ctx, tx, now); err != nil {
		return err
	}
	if appGone {
		if err = forgetAppAlertRulesTx(ctx, tx, d.AccountSqid, d.App); err != nil {
			return err
		}
		// A demo app can hold no sign-in gate (set refuses it), but the
		// name's gate row goes with the row all the same (spec §5.2).
		if _, err = tx.ExecContext(ctx, `DELETE FROM signin_gates WHERE account_id=? AND app=?`, d.AccountID, d.App); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.audit(&Account{ID: d.AccountID, Sqid: d.AccountSqid}, d.App, expiryActor, "demo-purge", demoCopy["DEMO-EXPIRED-PURGED"])
	s.bumpSerial(ctx)
	return nil
}

func demoStrayPath(path string) bool {
	return strings.HasPrefix(path, "analytics/") || strings.HasPrefix(path, "logs/") || strings.HasPrefix(path, "errors/")
}

func (s *Server) sweepDemoStrays(ctx context.Context) error {
	if s.cfg.HostClaim || s.cfg.Releases == nil || s.cfg.Demo.Account == "" {
		return nil
	}
	acct, err := s.store.AccountBySqid(s.cfg.Demo.Account)
	if err != nil || acct == nil {
		return err
	}
	prefix := "apps/" + acct.Sqid + "/"
	keys, err := s.cfg.Releases.List(ctx, prefix)
	if err != nil {
		return err
	}
	byApp := map[string][]string{}
	for _, key := range keys {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		app, path, ok := strings.Cut(rest, "/")
		if ok && demoStrayPath(path) {
			byApp[app] = append(byApp[app], key)
		}
	}
	var errs error
	for app, keys := range byApp {
		err := func() error {
			defer s.lockApp(acct.Sqid, app)()
			life, err := s.store.AppLife(acct.ID, app)
			if err != nil || life != nil {
				return err
			}
			purged, err := s.store.purgedDemoApp(ctx, s.cfg.Demo, app)
			if err != nil || !purged {
				return err
			}
			for _, key := range keys {
				if err := s.cfg.Releases.Delete(ctx, key); err != nil {
					return err
				}
			}
			return nil
		}()
		errs = errors.Join(errs, err)
	}
	return errs
}

func (s *Server) ackDemoRetirement(ctx context.Context, name string, wire []byte) error {
	receipt, err := demobuild.VerifyRetirement(s.cfg.ReleasePub, wire)
	if err != nil {
		return err
	}
	if receipt.Box == "" || name != receipt.Fleet+"/"+receipt.Box {
		return demo.ErrPolicy
	}
	d, err := s.store.demoByID(ctx, receipt.Demo.ID)
	if err != nil {
		return err
	}
	// Match coordinator lock order so its retry write cannot overwrite this wake.
	var operation string
	err = s.store.db.QueryRowContext(ctx, `SELECT operation_id FROM demo_claim_commits WHERE demo_id=?`, d.ID).Scan(&operation)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if operation != "" {
		defer s.acctLocks.lock("demo-claim:" + operation)()
	}
	defer s.lockApp(d.AccountSqid, d.App)()
	r, err := s.demoRetirement(ctx, d.ID)
	if err != nil {
		return err
	}
	if !r.Delivered || !bytes.Equal(r.Wire, wire) || d.AssignedBox != receipt.Box {
		return demo.ErrPolicy
	}
	_, err = s.store.db.ExecContext(ctx, `UPDATE demo_retirements SET acknowledged=1 WHERE demo_id=?`, d.ID)
	if err != nil {
		return err
	}
	_, err = s.store.db.ExecContext(ctx, `UPDATE demo_claim_progress SET retry_at=0,retry_delay=0 WHERE operation_id IN (SELECT id FROM demo_claim_ops WHERE demo_id=? AND phase='committed')`, d.ID)
	if err == nil {
		s.signalDemoJobs()
	}
	return err
}
func (s *Server) handleDemoRetirementAck(w http.ResponseWriter, r *http.Request) {
	name, _, ok := s.demoBoxAuth(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, demobuild.MaxJobWire+1))
	if err != nil || len(b) > demobuild.MaxJobWire {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("complete") == "1" {
		err = s.completeDemoRetirement(r.Context(), name, b)
	} else {
		err = s.ackDemoRetirement(r.Context(), name, b)
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) pendingDemoRetirements(ctx context.Context, name string) ([][]byte, error) {
	fleet, box, ok := strings.Cut(name, "/")
	if !ok {
		return nil, demo.ErrPolicy
	}
	rows, err := s.store.db.QueryContext(ctx, `SELECT r.wire FROM demo_retirements r JOIN demo_apps d ON d.demo_id=r.demo_id WHERE d.fleet=? AND d.assigned_box=? AND r.delivered=1 AND r.initialized_clean=0 ORDER BY d.created_at`, fleet, box)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var b []byte
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Server) completeDemoRetirement(ctx context.Context, name string, wire []byte) error {
	if err := s.ackDemoRetirement(ctx, name, wire); err != nil {
		return err
	}
	r, err := demobuild.VerifyRetirement(s.cfg.ReleasePub, wire)
	if err != nil {
		return err
	}
	_, err = s.store.db.ExecContext(ctx, `UPDATE demo_retirements SET initialized_clean=1 WHERE demo_id=? AND acknowledged=1`, r.Demo.ID)
	return err
}
