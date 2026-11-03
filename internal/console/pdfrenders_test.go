package console

import (
	"strings"
	"testing"
	"time"
)

func TestPDFRenderCounts(t *testing.T) {
	s := openTestStore(t)
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []pdfRenderRow{
		{Account: "acct1", App: "shop", Credential: "pdf", Route: pdfHTMLRoute, Outcome: pdfRendered, Status: 200, BytesIn: 123, BytesOut: 456, Duration: 1234*time.Millisecond + 567*time.Microsecond, At: month},
		{Account: "acct1", Outcome: pdfEngineError, At: now},
		{Account: "acct1", Outcome: pdfRefused, At: now},
		{Account: "acct1", Outcome: pdfAborted, At: now},
		{Account: "acct1", Outcome: pdfFailed, At: now},
		{Account: "acct1", Outcome: pdfRendered, At: month.Add(-time.Second)},
		{Account: "acct2", Outcome: pdfRendered, At: now},
	} {
		if err := s.RecordPDFRender(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	for account, want := range map[string]int64{"acct1": 1, "acct2": 1, "missing": 0} {
		got, err := s.AccountPDFRenders(t.Context(), account, month)
		if err != nil || got != want {
			t.Fatalf("%s count = %d, %v; want %d", account, got, err, want)
		}
	}
	var account, app, credential, route, outcome string
	var status int
	var in, out, ms, at int64
	if err := s.db.QueryRow(`SELECT account, app, credential, route, outcome, status, bytes_in, bytes_out, duration_ms, at FROM pdf_renders WHERE id = 1`).Scan(&account, &app, &credential, &route, &outcome, &status, &in, &out, &ms, &at); err != nil {
		t.Fatal(err)
	}
	if account != "acct1" || app != "shop" || credential != "pdf" || route != pdfHTMLRoute || outcome != "rendered" || status != 200 || in != 123 || out != 456 || ms != 1234 || at != month.Unix() {
		t.Fatalf("stored row = %q %q %q %q %q %d %d %d %d %d", account, app, credential, route, outcome, status, in, out, ms, at)
	}
}

func TestPDFRenderSummary(t *testing.T) {
	s := openTestStore(t)
	since := time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)
	check := func(wantRendered, wantRefused, wantFailed int64) {
		t.Helper()
		rendered, refused, failed, err := s.PDFRenderSummary(t.Context(), since)
		if err != nil || rendered != wantRendered || refused != wantRefused || failed != wantFailed {
			t.Fatalf("summary = %d, %d, %d, %v; want %d, %d, %d", rendered, refused, failed, err, wantRendered, wantRefused, wantFailed)
		}
	}
	check(0, 0, 0)
	for i, outcome := range []pdfOutcome{pdfRendered, pdfRendered, pdfRefused, pdfRefused, pdfRefused, pdfEngineError, pdfEngineError, pdfFailed, pdfAborted} {
		for _, at := range []time.Time{since.Add(time.Duration(i) * time.Second), since.Add(-time.Second)} {
			if err := s.RecordPDFRender(t.Context(), pdfRenderRow{Account: "acct1", App: "shop", Outcome: outcome, At: at}); err != nil {
				t.Fatal(err)
			}
		}
	}
	check(2, 3, 4)
}

func seedPDFRender(t *testing.T, s *Store, at time.Time) {
	t.Helper()
	_, err := s.db.Exec(`INSERT INTO pdf_renders (account, app, credential, route, outcome, status, bytes_in, bytes_out, duration_ms, at) VALUES ('bab', 'blog', 'pdf', ?, 'rendered', 200, 1, 2, 3, ?)`, pdfHTMLRoute, at.Unix())
	if err != nil {
		t.Fatal(err)
	}
}

func TestPDFRendersPrune(t *testing.T) {
	for _, gated := range []bool{false, true} {
		name := "plain"
		if gated {
			name = "gated"
		}
		t.Run(name, func(t *testing.T) {
			var s *Store
			if gated {
				s, _, _ = sqlIngestFixture(t)
			} else {
				s = openTestStore(t)
			}
			now := time.Now().UTC().Truncate(time.Second)
			seed := func(at time.Time) {
				t.Helper()
				if err := s.withMailAppSQL(t.Context(), "bab", "blog", "sql.TestPDFRendersPrune", func(v *Store) error {
					seedPDFRender(t, v, at)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			seed(now.Add(-91 * 24 * time.Hour))
			seed(now.Add(-89 * 24 * time.Hour))
			seed(now.Add(-90 * 24 * time.Hour))
			if err := s.prunePDFRenders(t.Context(), now); err != nil {
				t.Fatal(err)
			}
			if n := countWhere(t, s, "pdf_renders", "1 = 1"); n != 2 {
				t.Fatalf("after prune: %d rows, want 2", n)
			}
			if n := countWhere(t, s, "pdf_renders", "at < ?", now.Add(-90*24*time.Hour).Unix()); n != 0 {
				t.Fatalf("expired rows remain: %d", n)
			}
			seed(now.Add(-91 * 24 * time.Hour))
			if err := s.prunePDFRenders(t.Context(), now.Add(30*time.Minute)); err != nil {
				t.Fatal(err)
			}
			if n := countWhere(t, s, "pdf_renders", "1 = 1"); n != 3 {
				t.Fatalf("pruned twice within the interval: %d rows", n)
			}
			if err := s.prunePDFRenders(t.Context(), now.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			if n := countWhere(t, s, "pdf_renders", "1 = 1"); n != 1 {
				t.Fatalf("after next interval: %d rows, want 1", n)
			}
		})
	}
}

func TestPDFRenderRecordPrunes(t *testing.T) {
	s, _, _ := sqlIngestFixture(t)
	now := time.Now().UTC()
	if err := s.withMailAppSQL(t.Context(), "bab", "blog", "sql.TestPDFRenderRecordPrunes", func(v *Store) error {
		seedPDFRender(t, v, now.Add(-91*24*time.Hour))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordPDFRender(t.Context(), pdfRenderRow{Account: "bab", App: "blog", Outcome: pdfRendered, At: now}); err != nil {
		t.Fatal(err)
	}
	if n := countWhere(t, s, "pdf_renders", "1 = 1"); n != 1 {
		t.Fatalf("record did not prune: %d rows", n)
	}
}

func TestPDFRenderPruneFailureRetries(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.db.Exec(`DROP TABLE pdf_renders`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := s.prunePDFRenders(t.Context(), now); err == nil {
		t.Fatal("prune succeeded without its table")
	}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	seedPDFRender(t, s, now.Add(-91*24*time.Hour))
	if err := s.prunePDFRenders(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if n := countWhere(t, s, "pdf_renders", "1 = 1"); n != 0 {
		t.Fatalf("failed prune was not retried: %d rows", n)
	}
}

func TestPDFRenderRecordRequiresPermit(t *testing.T) {
	s := openGatedStore(t)
	if err := s.RecordPDFRender(t.Context(), pdfRenderRow{Account: "bab", App: "blog", Outcome: pdfRendered, At: time.Now()}); err == nil {
		t.Fatal("record succeeded without a permit")
	}
	if n := countWhere(t, s, "pdf_renders", "1 = 1"); n != 0 {
		t.Fatalf("record wrote without a permit: %d rows", n)
	}
}

func TestPDFRenderCountUsesCoveringIndex(t *testing.T) {
	s := openTestStore(t)
	// Migrations also run against stores whose table already exists.
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	var id, parent, unused int
	var detail string
	err := s.db.QueryRow(`EXPLAIN QUERY PLAN SELECT COUNT(*) FROM pdf_renders WHERE account = ? AND outcome = 'rendered' AND at >= ?`, "acct1", 0).Scan(&id, &parent, &unused, &detail)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "USING COVERING INDEX") || !strings.Contains(detail, "(account=? AND outcome=? AND at>?)") {
		t.Fatalf("monthly count must seek rendered rows by account and time using a covering index: %s", detail)
	}
}
