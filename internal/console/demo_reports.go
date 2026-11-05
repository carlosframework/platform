package console

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/demo"
)

var ErrDemoReportRefused = errors.New("demo report refused")
var ErrDemoReportLimit = errors.New("demo report limited")

// DemoReport is the operator view. Reporter hashes and resolution actors stay local.
type DemoReport struct {
	ID        string `json:"id"`
	Host      string `json:"host"`
	Category  string `json:"category"`
	Details   string `json:"details"`
	State     string `json:"state"`
	CreatedAt int64  `json:"createdAt"`
}

func (s *Store) migrateDemoReports() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS demo_reports (
 id TEXT PRIMARY KEY, demo_id TEXT NOT NULL, host TEXT NOT NULL,
 category TEXT NOT NULL CHECK(category IN ('phishing','harmful','other')),
 details TEXT NOT NULL, created_at INTEGER NOT NULL,
 state TEXT NOT NULL DEFAULT 'open' CHECK(state IN ('open','resolved')),
 resolved_at INTEGER NOT NULL DEFAULT 0, resolved_by TEXT NOT NULL DEFAULT '',
 ip_hash BLOB NOT NULL CHECK(length(ip_hash)=32));
 CREATE INDEX IF NOT EXISTS demo_reports_order ON demo_reports(created_at,id);
 CREATE INDEX IF NOT EXISTS demo_reports_host ON demo_reports(host,created_at);
 CREATE TABLE IF NOT EXISTS demo_report_attempts(ip_hash BLOB NOT NULL CHECK(length(ip_hash)=32), attempted_at INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS demo_report_attempts_time ON demo_report_attempts(attempted_at);
 CREATE INDEX IF NOT EXISTS demo_report_attempts_ip ON demo_report_attempts(ip_hash,attempted_at);`)
	return err
}

func (s *Store) spendDemoReport(ctx context.Context, ip string, now time.Time) ([]byte, error) {
	ip, err := demo.CanonicalIP(ip)
	if err != nil || now.Unix() <= 0 {
		return nil, ErrDemoReportRefused
	}
	tx, err := s.demoTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_report_attempts WHERE attempted_at<=?`, now.Add(-24*time.Hour).UnixNano()); err != nil {
		return nil, err
	}
	var salt []byte
	if err = tx.QueryRowContext(ctx, `SELECT ip_salt FROM demo_settings WHERE id=1`).Scan(&salt); err != nil {
		return nil, err
	}
	if len(salt) != 32 {
		return nil, ErrDemoReportRefused
	}
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte(ip))
	hash := mac.Sum(nil)
	var total, atIP int
	if err = tx.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(ip_hash=? AND attempted_at>?),0) FROM demo_report_attempts`, hash, now.Add(-time.Hour).UnixNano()).Scan(&total, &atIP); err != nil {
		return nil, err
	}
	if total >= 500 || atIP >= 10 {
		return nil, ErrDemoReportLimit
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO demo_report_attempts(ip_hash,attempted_at) VALUES(?,?)`, hash, now.UnixNano()); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return hash, nil
}

func reportHostID(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, host string, now time.Time) (string, error) {
	if !demoExactHost(host) {
		return "", ErrDemoReportRefused
	}
	var id string
	err := q.QueryRowContext(ctx, `SELECT demo_id FROM demo_apps WHERE host=? AND (purged_at=0 OR purged_at>?)`, host, now.Add(-7*24*time.Hour).Unix()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrDemoReportRefused
	}
	return id, err
}

func (s *Store) AddDemoReport(ctx context.Context, host, category, details, ip string, now time.Time) (string, error) {
	hash, err := s.spendDemoReport(ctx, ip, now)
	if err != nil {
		return "", err
	}
	return s.addDemoReportSpent(ctx, host, category, details, hash, now)
}

// The HTTP door spends before parsing or CSRF validation, then calls this once.
func (s *Store) addDemoReportSpent(ctx context.Context, host, category, details string, hash []byte, now time.Time) (string, error) {
	if (category != "phishing" && category != "harmful" && category != "other") || len(details) > 1000 || !utf8.ValidString(details) || strings.ContainsFunc(details, func(r rune) bool {
		return (unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r') || unicode.In(r, unicode.Cf)
	}) {
		return "", ErrDemoReportRefused
	}
	tx, err := s.demoTx(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	demoID, err := reportHostID(ctx, tx, host, now)
	if err != nil {
		return "", err
	}
	var total, atHost int
	if err = tx.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(host=? AND created_at>?),0) FROM demo_reports`, host, now.Add(-24*time.Hour).Unix()).Scan(&total, &atHost); err != nil {
		return "", err
	}
	if total >= 2000 || atHost >= 20 {
		return "", ErrDemoReportLimit
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return "", err
	}
	id := fmt.Sprintf("%016x-%s", now.Unix(), hex.EncodeToString(nonce[:]))
	if _, err = tx.ExecContext(ctx, `INSERT INTO demo_reports(id,demo_id,host,category,details,created_at,ip_hash) VALUES(?,?,?,?,?,?,?)`, id, demoID, host, category, details, now.Unix(), hash); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}

// The time embedded in the ID keeps a cursor usable after its row is pruned.
func demoReportCursor(id string) (int64, error) {
	if len(id) != 49 || id[16] != '-' || id != strings.ToLower(id) {
		return 0, ErrDemoReportRefused
	}
	stamp, err := strconv.ParseInt(id[:16], 16, 64)
	if err != nil || stamp <= 0 {
		return 0, ErrDemoReportRefused
	}
	if _, err = hex.DecodeString(id[17:]); err != nil {
		return 0, ErrDemoReportRefused
	}
	return stamp, nil
}
func (s *Store) ListDemoReports(ctx context.Context, after string, limit int) ([]DemoReport, string, error) {
	if s.claimGated() || limit < 1 || limit > 100 {
		return nil, "", ErrDemoReportRefused
	}
	var stamp int64
	if after != "" {
		var err error
		stamp, err = demoReportCursor(after)
		if err != nil {
			return nil, "", err
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,host,category,details,state,created_at FROM demo_reports WHERE created_at>? OR (created_at=? AND id>?) ORDER BY created_at,id LIMIT ?`, stamp, stamp, after, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := make([]DemoReport, 0)
	for rows.Next() {
		var r DemoReport
		if err = rows.Scan(&r.ID, &r.Host, &r.Category, &r.Details, &r.State, &r.CreatedAt); err != nil {
			return nil, "", err
		}
		out = append(out, r)
	}
	if err = rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[len(out)-1].ID
	}
	return out, next, nil
}
func (s *Store) ResolveDemoReport(ctx context.Context, id, actor string, now time.Time) error {
	if _, err := demoReportCursor(id); err != nil {
		return err
	}
	tx, err := s.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state string
	if err = tx.QueryRowContext(ctx, `SELECT state FROM demo_reports WHERE id=?`, id).Scan(&state); errors.Is(err, sql.ErrNoRows) {
		return ErrDemoReportRefused
	} else if err != nil {
		return err
	}
	if state == "open" {
		if _, err = tx.ExecContext(ctx, `UPDATE demo_reports SET state='resolved',resolved_at=?,resolved_by=? WHERE id=?`, now.Unix(), actor, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
