package console

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// migratePDFRendersReason adds pdf_renders.reason (#1870): why the door
// refused a request (pdfReason), "" on every other outcome and on rows from
// consoles before it. A constant default, so SQLite adds it without
// rewriting the table on a live console, and an older console's INSERT,
// which names its columns, still works after a rollback. Guarded like the
// ALTER list: a second start finds the column and carries on.
func (s *Store) migratePDFRendersReason() error {
	// Detached: migrations run at Open, before there is any request whose
	// context could be passed on.
	_, err := s.db.ExecContext(context.Background(), `ALTER TABLE pdf_renders ADD COLUMN reason TEXT NOT NULL DEFAULT '';`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	return nil
}

const pdfRendersRetention = 90 * 24 * time.Hour
const pdfRendersPruneEvery = time.Hour

func (s *Store) RecordPDFRender(ctx context.Context, row pdfRenderRow) error {
	err := s.withMailAppSQL(ctx, row.Account, row.App, "sql.RecordPDFRender", func(v *Store) error {
		_, err := v.db.ExecContext(ctx, `INSERT INTO pdf_renders
  (account, app, credential, route, outcome, reason, status, bytes_in, bytes_out, duration_ms, at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			row.Account, row.App, row.Credential, row.Route, row.Outcome, row.Reason, row.Status,
			row.BytesIn, row.BytesOut, row.Duration.Milliseconds(), row.At.Unix())
		return err
	})
	if err != nil {
		return err
	}
	return s.prunePDFRenders(ctx, time.Now())
}

func (s *Store) AccountPDFRenders(ctx context.Context, account string, monthStart time.Time) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pdf_renders WHERE account = ? AND outcome = 'rendered' AND at >= ?`, account, monthStart.Unix()).Scan(&n)
	return n, err
}

func (s *Store) PDFRenderSummary(ctx context.Context, since time.Time) (rendered, refused, failed int64, err error) {
	st, err := s.PDFRenderStats(ctx, since)
	return st.Rendered, st.Refused, st.Failed, err
}

// pdfRefusedSourcesMax is how many app, credential, reason and route
// groups the status breakdown lists, largest first.
const pdfRefusedSourcesMax = 10

// pdfReasonCount is one line of the refused-by-reason breakdown. Reason ""
// is a row from a console before #1870, which stored none.
type pdfReasonCount struct {
	Reason pdfReason `json:"reason"`
	Count  int64     `json:"count"`
}

// pdfRefusedSource is one line of the refused-by-app breakdown.
type pdfRefusedSource struct {
	Account    string    `json:"account"`
	App        string    `json:"app"`
	Credential string    `json:"credential"`
	Reason     pdfReason `json:"reason"`
	Route      string    `json:"route"`
	Count      int64     `json:"count"`
}

// pdfRenderStats is the status view of pdf_renders since a time: the
// outcome counts, and the refused rows by reason and by account, app,
// credential, reason and route (the largest pdfRefusedSourcesMax), each
// largest first (#1870). Both lists are non-nil.
type pdfRenderStats struct {
	Rendered, Refused, Failed int64
	ByReason                  []pdfReasonCount
	BySource                  []pdfRefusedSource
}

// PDFRenderStats reads pdfRenderStats in one read transaction, so the
// counts and both breakdowns describe the same rows.
func (s *Store) PDFRenderStats(ctx context.Context, since time.Time) (pdfRenderStats, error) {
	st := pdfRenderStats{ByReason: []pdfReasonCount{}, BySource: []pdfRefusedSource{}}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return pdfRenderStats{}, err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `SELECT
  COUNT(CASE WHEN outcome = 'rendered' THEN 1 END),
  COUNT(CASE WHEN outcome = 'refused' THEN 1 END),
  COUNT(CASE WHEN outcome IN ('engine_error', 'failed', 'aborted') THEN 1 END)
FROM pdf_renders WHERE at >= ?`, since.Unix()).Scan(&st.Rendered, &st.Refused, &st.Failed); err != nil {
		return pdfRenderStats{}, err
	}
	if err := pdfScanRows(ctx, tx, func(rows *sql.Rows) error {
		var c pdfReasonCount
		if err := rows.Scan(&c.Reason, &c.Count); err != nil {
			return err
		}
		st.ByReason = append(st.ByReason, c)
		return nil
	}, `SELECT reason, COUNT(*) AS n FROM pdf_renders
WHERE outcome = 'refused' AND at >= ? GROUP BY reason ORDER BY n DESC, reason`, since.Unix()); err != nil {
		return pdfRenderStats{}, err
	}
	if err := pdfScanRows(ctx, tx, func(rows *sql.Rows) error {
		var c pdfRefusedSource
		if err := rows.Scan(&c.Account, &c.App, &c.Credential, &c.Reason, &c.Route, &c.Count); err != nil {
			return err
		}
		st.BySource = append(st.BySource, c)
		return nil
	}, `SELECT account, app, credential, reason, route, COUNT(*) AS n FROM pdf_renders
WHERE outcome = 'refused' AND at >= ? GROUP BY account, app, credential, reason, route
ORDER BY n DESC, account, app, credential, reason, route LIMIT ?`, since.Unix(), pdfRefusedSourcesMax); err != nil {
		return pdfRenderStats{}, err
	}
	return st, tx.Commit()
}

func pdfScanRows(ctx context.Context, tx *sql.Tx, each func(*sql.Rows) error, query string, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := each(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *Store) prunePDFRenders(ctx context.Context, now time.Time) error {
	last := s.pdfRendersPruned.Load()
	if last != 0 && now.Unix()-last < int64(pdfRendersPruneEvery/time.Second) {
		return nil
	}
	if !s.pdfRendersPruned.CompareAndSwap(last, now.Unix()) {
		return nil
	}
	if s.gate != nil && s.bound == nil {
		return s.pruneMailAppRows(ctx, "pdf_renders", "at", now.Add(-pdfRendersRetention).Unix(), "sql.PrunePDFRenders")
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM pdf_renders WHERE at < ?`, now.Add(-pdfRendersRetention).Unix()); err != nil {
		s.pdfRendersPruned.CompareAndSwap(now.Unix(), last)
		return err
	}
	return nil
}
