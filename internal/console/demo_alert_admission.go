package console

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"log"
	"net/netip"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

const demoAlertAdmissionWindow = 24 * time.Hour

// migrateDemoAlertAdmissions adds the alert-pass inputs to the admission
// tables. prefix_hash is a salted /24 (IPv4) or /48 (IPv6) hash, never an
// address; rows from before this migration keep NULL. Refusals are minute
// aggregates with no IP at all.
func (s *Store) migrateDemoAlertAdmissions() error {
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM pragma_table_info('demo_admissions') WHERE name='prefix_hash'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := s.db.Exec(`ALTER TABLE demo_admissions ADD COLUMN prefix_hash BLOB CHECK(prefix_hash IS NULL OR length(prefix_hash)=32)`); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS demo_admissions_prefix_time ON demo_admissions(prefix_hash, attempted_at);
CREATE TABLE IF NOT EXISTS demo_admission_refusals(minute INTEGER PRIMARY KEY, refusals INTEGER NOT NULL CHECK(refusals>0)) WITHOUT ROWID;`)
	return err
}

// demoAdmissionPrefixHash keys the same salt and HMAC as demoCreateBudget on
// the masked /24 or /48, so one actor cycling through /64 budgets still lands
// on one prefix.
func demoAdmissionPrefixHash(ctx context.Context, q demoQuery, ip string) ([]byte, error) {
	canon, err := demo.CanonicalIP(ip)
	if err != nil {
		return nil, err
	}
	addr, err := netip.ParseAddr(canon)
	if err != nil {
		return nil, err
	}
	bits := 48
	if addr.Is4() {
		bits = 24
	}
	prefix, err := addr.Prefix(bits)
	if err != nil {
		return nil, err
	}
	var salt []byte
	if err := q.QueryRowContext(ctx, `SELECT ip_salt FROM demo_settings WHERE id=1`).Scan(&salt); err != nil {
		return nil, err
	}
	if len(salt) != 32 {
		return nil, demo.ErrConfig
	}
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte(prefix.String()))
	return mac.Sum(nil), nil
}

// RecordDemoAdmissionRefusal counts one refused anonymous create in its UTC
// minute. No address is stored; at most 1440 buckets survive.
func (s *Store) RecordDemoAdmissionRefusal(ctx context.Context, now time.Time) error {
	tx, err := s.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_admission_refusals WHERE minute<=?`, now.Add(-demoAlertAdmissionWindow).Truncate(time.Minute).Unix()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO demo_admission_refusals(minute,refusals) VALUES(?,1) ON CONFLICT(minute) DO UPDATE SET refusals=refusals+1`, now.Truncate(time.Minute).Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// pruneDemoAlertAdmissions drops admissions and refusal buckets older than 24
// hours. The prefix hash lives and dies with its admission row.
func pruneDemoAlertAdmissions(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM demo_admissions WHERE attempted_at<=?`, now.Add(-demoAlertAdmissionWindow).UnixNano()); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM demo_admission_refusals WHERE minute<=?`, now.Add(-demoAlertAdmissionWindow).Truncate(time.Minute).Unix())
	return err
}

// recordDemoAdmissionRefusal is called once, at the return that refuses an
// anonymous create. A recording failure is logged and never changes the reply.
func (s *Server) recordDemoAdmissionRefusal(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.RecordDemoAdmissionRefusal(ctx, s.alertClockNow()); err != nil {
		log.Printf(demoAlertRefusalLog, err)
	}
}
