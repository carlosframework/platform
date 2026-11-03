package console

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/release"
)

func (s *Store) migrateDemoRetirement() error {
	// SQLite cannot drop a NOT NULL constraint. Preserve the complete existing
	// schema and rows while permitting a retired credential to become NULL.
	var ddl string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE name='demo_apps'`).Scan(&ddl); err != nil {
		return err
	}
	if strings.Contains(ddl, "claim_token_hash BLOB NOT NULL") {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		ddl = strings.Replace(ddl, "demo_apps", "demo_apps_nullable", 1)
		ddl = strings.Replace(ddl, "claim_token_hash BLOB NOT NULL", "claim_token_hash BLOB", 1)
		for _, q := range []string{ddl, `INSERT INTO demo_apps_nullable SELECT * FROM demo_apps`, `DROP TABLE demo_apps`, `ALTER TABLE demo_apps_nullable RENAME TO demo_apps`} {
			if _, err = tx.Exec(q); err != nil {
				return err
			}
		}
		if err = tx.Commit(); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS demo_host_tombstones(host TEXT PRIMARY KEY, demo_id TEXT NOT NULL, purged_at INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS demo_retirements(demo_id TEXT PRIMARY KEY, wire BLOB NOT NULL, delivered INTEGER NOT NULL DEFAULT 0, acknowledged INTEGER NOT NULL DEFAULT 0, purging INTEGER NOT NULL DEFAULT 0, initialized_clean INTEGER NOT NULL DEFAULT 0);`)
	return err
}

type demoRetirementRow struct {
	Wire                                               []byte
	Delivered, Acknowledged, Purging, InitializedClean bool
}

func (s *Server) demoRetirement(ctx context.Context, id string) (demoRetirementRow, error) {
	var r demoRetirementRow
	err := s.store.db.QueryRowContext(ctx, `SELECT wire,delivered,acknowledged,purging,initialized_clean FROM demo_retirements WHERE demo_id=?`, id).Scan(&r.Wire, &r.Delivered, &r.Acknowledged, &r.Purging, &r.InitializedClean)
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
		d, err := s.store.demoByID(ctx, id)
		if err != nil {
			jobFailed(ctx, err)
			continue
		}
		func() {
			defer s.lockApp(d.AccountSqid, d.App)()
			if d.State == "anonymous" && !evidence {
				return
			}
			if err := s.expireDemoLocked(ctx, d, now); err != nil {
				jobFailed(ctx, err)
			}
		}()
	}
}

// expireDemoLocked shares publication's app mutex. The SQL fence commits
// before any retirement object; retries retain its original signed lifetime.
func (s *Server) expireDemoLocked(ctx context.Context, d DemoRow, now time.Time) error {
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
	if now.Unix() < life.ExpiresAt {
		return nil
	}
	r, err := s.demoRetirement(ctx, d.ID)
	if errors.Is(err, sql.ErrNoRows) {
		receipt := demobuild.Retirement{Demo: demo.Descriptor{ID: d.ID, Host: d.Host, Lifetime: life.Lifetime, ExpiresAt: life.ExpiresAt}, Account: d.AccountSqid, App: d.App, Fleet: d.Fleet, Box: d.AssignedBox, Tombstone: now.Unix()}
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
		if _, err = tx.ExecContext(ctx, `INSERT INTO demo_retirements(demo_id,wire,acknowledged,initialized_clean) VALUES(?,?,?,?)`, d.ID, r.Wire, d.AssignedBox == "", d.AssignedBox == ""); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE demo_apps SET state='retiring',generation=generation+1,claim_token_hash=NULL,active_job_id='' WHERE demo_id=? AND state='anonymous'`, d.ID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE demo_jobs SET state='failed',publish_stage='retired' WHERE demo_id=?`, d.ID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM demo_job_outbox WHERE job_id IN (SELECT id FROM demo_jobs WHERE demo_id=?)`, d.ID); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		r.Acknowledged = d.AssignedBox == ""
		r.InitializedClean = r.Acknowledged
	} else if err != nil {
		return err
	}
	receipt, err := demobuild.VerifyRetirement(s.cfg.ReleasePub, r.Wire)
	if err != nil {
		return err
	}
	if receipt.Demo.Lifetime != life.Lifetime || receipt.Demo.ID != d.ID || receipt.Demo.Host != d.Host {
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
		if len(keys) != 0 {
			return errNoMarker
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
	}
	s.bumpSerial(ctx)
	s.NotifyDemoBox(d.AssignedBox)
	if !r.Acknowledged || !r.InitializedClean {
		return nil
	}
	if estate, err := s.mailEstate(ctx, &Account{ID: d.AccountID, Sqid: d.AccountSqid}, d.App); err != nil {
		return err
	} else if estate {
		return demo.ErrPolicy
	}
	if err = release.PurgeAppGuards(ctx, s.cfg.Releases, s.cfg.ReleasePub, d.AccountSqid, d.App, at, now); err != nil {
		return err
	}
	if !r.Purging {
		// Keep the matching marker until SQL records successful content removal.
		// No absence-based inference is needed if final row deletion then fails.
		if lifetimesUnit(ctx) {
			err = s.purgeAppWithLifetimes(ctx, d.AccountSqid, d.App, at, now, true)
		} else {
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
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES(?,?,?) ON CONFLICT(host) DO NOTHING`, []any{d.Host, d.ID, now.Unix()}},
		{`DELETE FROM apps WHERE account_id=? AND app=? AND demo_id=? AND deleted_at!=0`, []any{d.AccountID, d.App, d.ID}},
		{`UPDATE demo_apps SET state='retired',purged_at=? WHERE demo_id=?`, []any{now.Unix(), d.ID}},
		{`DELETE FROM demo_retirements WHERE demo_id=?`, []any{d.ID}},
	} {
		if _, err = tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			return err
		}
	}
	return tx.Commit()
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
	defer s.lockApp(d.AccountSqid, d.App)()
	r, err := s.demoRetirement(ctx, d.ID)
	if err != nil {
		return err
	}
	if !r.Delivered || !bytes.Equal(r.Wire, wire) || d.AssignedBox != receipt.Box {
		return demo.ErrPolicy
	}
	_, err = s.store.db.ExecContext(ctx, `UPDATE demo_retirements SET acknowledged=1 WHERE demo_id=?`, d.ID)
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
	if err != nil || s.ackDemoRetirement(r.Context(), name, b) != nil {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("complete") == "1" {
		if err = s.completeDemoRetirement(r.Context(), name, b); err != nil {
			http.NotFound(w, r)
			return
		}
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
