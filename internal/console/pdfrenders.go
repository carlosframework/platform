package console

import (
	"context"
	"time"
)

const pdfRendersRetention = 90 * 24 * time.Hour
const pdfRendersPruneEvery = time.Hour

func (s *Store) RecordPDFRender(ctx context.Context, row pdfRenderRow) error {
	err := s.withMailAppSQL(ctx, row.Account, row.App, "sql.RecordPDFRender", func(v *Store) error {
		_, err := v.db.ExecContext(ctx, `INSERT INTO pdf_renders
  (account, app, credential, route, outcome, status, bytes_in, bytes_out, duration_ms, at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			row.Account, row.App, row.Credential, row.Route, row.Outcome, row.Status,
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
	err = s.db.QueryRowContext(ctx, `SELECT
  COUNT(CASE WHEN outcome = 'rendered' THEN 1 END),
  COUNT(CASE WHEN outcome = 'refused' THEN 1 END),
  COUNT(CASE WHEN outcome IN ('engine_error', 'failed', 'aborted') THEN 1 END)
FROM pdf_renders WHERE at >= ?`, since.Unix()).Scan(&rendered, &refused, &failed)
	return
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
