package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
)

func (s *Server) newDemoSpool() (*os.File, error) {
	if s.store.demoSpoolDir == "" {
		return nil, errDemoJob
	}
	if err := os.MkdirAll(s.store.demoSpoolDir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(s.store.demoSpoolDir, 0700); err != nil {
		return nil, err
	}
	return os.CreateTemp(s.store.demoSpoolDir, ".upload-*")
}

func demoSpoolDigest(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() || info.Size() > demobuild.BinaryMaxBytes {
		return "", 0, errDemoJob
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, demobuild.BinaryMaxBytes+1))
	if err != nil {
		return "", 0, err
	}
	if n > demobuild.BinaryMaxBytes {
		return "", 0, errDemoJob
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// acceptDemoResult accepts only a file created by the console upload door.
// The wire decoder cannot set BinaryPath. Hashing streams the bounded file;
// SQL stores its reference and metadata, never its executable bytes.
func (s *Server) acceptDemoResult(ctx context.Context, j demobuild.Job, result demobuild.Result) error {
	if result.JobID != j.ID || result.Attempt != j.Attempt || result.SourceSHA256 != j.SourceSHA256 || result.BundleSHA256 != j.BundleSHA256 || !demobuild.ValidJobID(j.ID) {
		return errDemoJob
	}
	if filepath.Dir(result.BinaryPath) != s.store.demoSpoolDir || !strings.HasPrefix(filepath.Base(result.BinaryPath), ".upload-") {
		return errDemoJob
	}
	digest, size, err := demoSpoolDigest(result.BinaryPath)
	if err != nil {
		return err
	}
	if digest != result.BinarySHA256 || size != result.BinarySize {
		return errDemoJob
	}
	raw, err := json.Marshal(result)
	if err != nil || len(raw) > 64*1024 {
		return errDemoJob
	}
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	err = s.withDemoLocked(ctx, j.DemoID, func(_ DemoRow, _ AppLife) error {
		tx, err := s.store.demoTx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		d, life, err := demoJobLife(ctx, tx, j.DemoID)
		if err != nil {
			return err
		}
		r, err := scanDemoJob(tx.QueryRowContext(ctx, `SELECT job,wire,state,result,result_hash,result_by FROM demo_jobs WHERE id=?`, j.ID))
		if err != nil {
			return err
		}
		if !demoJobMatches(d, life, j) || j != r.Job {
			return errDemoJob
		}
		if r.ResultHash != "" {
			if r.ResultHash == hash && r.State == "ready" {
				return nil
			}
			return errDemoJob
		}
		if r.State != "picked" || time.Now().UnixNano() >= r.ResultBy {
			return errDemoJob
		}
		state, path := "failed", ""
		committed := false
		defer func() {
			if !committed && path != "" {
				_ = os.Remove(path)
			}
		}()
		if size != 0 {
			f, err := os.OpenFile(result.BinaryPath, os.O_RDWR, 0)
			if err != nil {
				return err
			}
			err = f.Sync()
			closeErr := f.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
			path = filepath.Join(s.store.demoSpoolDir, j.ID+".bin")
			if err := os.Rename(result.BinaryPath, path); err != nil {
				return err
			}
			dir, err := os.Open(s.store.demoSpoolDir)
			if err != nil {
				return err
			}
			err = dir.Sync()
			closeErr = dir.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
			state = "ready"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE demo_jobs SET state=?,result=?,spool_path=?,binary_sha256=?,binary_size=?,result_hash=?,starting_until=CASE WHEN ?='ready' THEN ? ELSE 0 END WHERE id=?`, state, raw, path, digest, size, hash, state, min(time.Now().Add(demoStartWindow).UnixNano(), time.Unix(life.ExpiresAt, 0).UnixNano()), j.ID); err != nil {
			return err
		}
		if state == "failed" {
			if _, err := tx.ExecContext(ctx, `UPDATE demo_apps SET active_job_id='' WHERE demo_id=? AND active_job_id=?`, j.DemoID, j.ID); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		committed = true
		return nil
	})
	if err == nil {
		s.signalDemoJobs()
	}
	return err
}

const demoJobFailurePredicate = `(state='queued' AND deadline<=?) OR (state='picked' AND (? OR result_by<=?)) OR
 (state IN ('queued','picked','ready') AND NOT EXISTS (
 SELECT 1 FROM demo_apps d JOIN apps a ON a.account_id=d.account_id AND a.app=d.app
 WHERE d.demo_id=demo_jobs.demo_id AND d.generation=demo_jobs.generation AND d.active_job_id=demo_jobs.id
 AND d.state='anonymous' AND d.purged_at=0 AND a.demo_id=d.demo_id AND a.deleted_at=0 AND a.restoring=0 AND a.expires_at>?))`

func (s *Server) reconcileDemoJobState(ctx context.Context, restart bool) error {
	if restart {
		if err := s.recoverDemoSpools(ctx); err != nil {
			return err
		}
	}
	now := time.Now()
	args := []any{now.UnixNano(), restart, now.UnixNano(), now.Unix()}
	var pending int
	if err := s.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM demo_jobs WHERE `+demoJobFailurePredicate+`) OR EXISTS(SELECT 1 FROM demo_apps WHERE active_job_id IN (SELECT id FROM demo_jobs WHERE state='failed')) OR EXISTS(SELECT 1 FROM demo_job_outbox WHERE job_id IN (SELECT id FROM demo_jobs WHERE state='failed'))`, args...).Scan(&pending); err != nil {
		return err
	}
	if pending == 0 {
		return nil
	}
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE demo_jobs SET state='failed' WHERE `+demoJobFailurePredicate, args...); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_job_outbox WHERE job_id IN (SELECT id FROM demo_jobs WHERE state='failed')`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE demo_apps SET active_job_id='' WHERE active_job_id IN (SELECT id FROM demo_jobs WHERE state='failed')`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.cleanDemoSpools(ctx, false)
}

type demoSpoolRow struct {
	id, path, digest string
	size             int64
}

func (s *Server) demoSpools(ctx context.Context, where string) ([]demoSpoolRow, error) {
	rows, err := s.store.db.QueryContext(ctx, `SELECT id,spool_path,binary_sha256,binary_size FROM demo_jobs WHERE `+where)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []demoSpoolRow
	for rows.Next() {
		var r demoSpoolRow
		if err := rows.Scan(&r.id, &r.path, &r.digest, &r.size); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Called before serving requests, so startup can remove interrupted uploads.
func (s *Server) recoverDemoSpools(ctx context.Context) error {
	rows, err := s.demoSpools(ctx, `state='ready' AND publish_stage NOT LIKE 'settling:%' AND publish_stage NOT LIKE 'rollback:%' AND publish_stage NOT LIKE 'restoring:%'`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		valid := demobuild.ValidJobID(r.id) && r.path == filepath.Join(s.store.demoSpoolDir, r.id+".bin")
		if valid {
			digest, size, err := demoSpoolDigest(r.path)
			valid = err == nil && size > 0 && digest == r.digest && size == r.size
		}
		if !valid {
			// Publication may already have reached the channel, even when its
			// acknowledgment was lost. The publisher must settle that effect.
			if _, err := s.store.db.ExecContext(ctx, `UPDATE demo_jobs SET
 state=CASE WHEN publish_stage IN ('','policy') THEN 'failed' ELSE state END,
 publish_stage=CASE WHEN publish_stage IN ('','policy') THEN publish_stage ELSE 'settling:' || publish_stage END
 WHERE id=? AND state='ready'`, r.id); err != nil {
				return err
			}
			log.Printf("console: demo job %q: invalid spool %q; failed or pending publication settlement", r.id, r.path)
		}
	}
	return nil
}

func (s *Server) cleanDemoSpools(ctx context.Context, startup bool) error {
	rows, err := s.demoSpools(ctx, `state IN ('failed','published') AND spool_path!=''`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !demobuild.ValidJobID(r.id) || r.path != filepath.Join(s.store.demoSpoolDir, r.id+".bin") {
			log.Printf("console: demo job %q: non-canonical spool %q; clearing reference without accessing path", r.id, r.path)
		} else if err := os.Remove(r.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if _, err := s.store.db.ExecContext(ctx, `UPDATE demo_jobs SET spool_path='' WHERE id=? AND state IN ('failed','published') AND spool_path!=''`, r.id); err != nil {
			return err
		}
	}
	if !startup {
		return nil
	}
	rows, err = s.demoSpools(ctx, `state='ready'`)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, r := range rows {
		keep[r.path] = true
	}
	files, err := os.ReadDir(s.store.demoSpoolDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, f := range files {
		path := filepath.Join(s.store.demoSpoolDir, f.Name())
		if !keep[path] && !f.IsDir() {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}
