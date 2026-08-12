package console

import (
	"fmt"
	"net/url"
	"testing"

	"github.com/carlosframework/platform/internal/economics"
)

// econRowsFor builds n synthetic rows named acct-000..acct-(n-1), all
// "paying", for the pure pagination tests below — pageInstanceRows's own
// rowsFor helper (listquery_test.go), rewritten for econAccountRow.
func econRowsFor(n int) []econAccountRow {
	out := make([]econAccountRow, n)
	for i := range out {
		acct := fmt.Sprintf("acct-%03d", i)
		out[i] = econAccountRow{
			Account: acct,
			Meters:  map[string]float64{},
			Econ:    economics.AccountEconomics{Account: acct, FreeTierPos: "paying"},
		}
	}
	return out
}

func TestPageEconAccountsFirstAndSecondPage(t *testing.T) {
	rows := econRowsFor(120)
	p1 := pageEconAccounts(rows, econAccountQuery{}, econAccountPageSize)
	if len(p1.Rows) != 50 || p1.NextCursor == "" {
		t.Fatalf("page1: got %d rows, cursor %q", len(p1.Rows), p1.NextCursor)
	}
	if p1.Rows[0].Account != "acct-000" || p1.Rows[49].Account != "acct-049" {
		t.Fatalf("page1 bounds: first %q last %q", p1.Rows[0].Account, p1.Rows[49].Account)
	}
	if p1.Total != 120 {
		t.Fatalf("p1.Total = %d, want 120", p1.Total)
	}

	p2 := pageEconAccounts(rows, econAccountQuery{Cursor: p1.NextCursor}, econAccountPageSize)
	if len(p2.Rows) != 50 || p2.Rows[0].Account != "acct-050" {
		t.Fatalf("page2: got %d rows starting %q, want 50 starting acct-050", len(p2.Rows), p2.Rows[0].Account)
	}

	p3 := pageEconAccounts(rows, econAccountQuery{Cursor: p2.NextCursor}, econAccountPageSize)
	if len(p3.Rows) != 20 || p3.NextCursor != "" {
		t.Fatalf("page3: got %d rows, cursor %q, want 20 rows and no next cursor", len(p3.Rows), p3.NextCursor)
	}
	if p3.Rows[0].Account != "acct-100" || p3.Rows[19].Account != "acct-119" {
		t.Fatalf("page3 bounds: first %q last %q", p3.Rows[0].Account, p3.Rows[19].Account)
	}
}

func TestPageEconAccountsQFilter(t *testing.T) {
	rows := econRowsFor(120)
	// "acct-01" substring-matches acct-010..acct-019 (10 rows).
	p := pageEconAccounts(rows, econAccountQuery{Q: "acct-01"}, econAccountPageSize)
	if p.Total != 10 || len(p.Rows) != 10 {
		t.Fatalf("Q filter: Total=%d Rows=%d, want 10/10", p.Total, len(p.Rows))
	}
	for _, r := range p.Rows {
		if r.Account[:7] != "acct-01" {
			t.Fatalf("row %q does not match Q filter", r.Account)
		}
	}
}

func TestPageEconAccountsPosFilter(t *testing.T) {
	rows := econRowsFor(120)
	rows[0].Econ.FreeTierPos = "inside"
	rows[1].Econ.FreeTierPos = "inside"
	rows[2].Econ.FreeTierPos = "partial"

	p := pageEconAccounts(rows, econAccountQuery{Pos: "inside"}, econAccountPageSize)
	if p.Total != 2 {
		t.Fatalf("Pos=inside: Total = %d, want 2", p.Total)
	}
	for _, r := range p.Rows {
		if r.Econ.FreeTierPos != "inside" {
			t.Fatalf("row %q has FreeTierPos %q, want inside", r.Account, r.Econ.FreeTierPos)
		}
	}

	// Counts totals every position across ALL rows, filtered or not.
	if p.Counts["inside"] != 2 || p.Counts["partial"] != 1 || p.Counts["paying"] != 117 {
		t.Fatalf("Counts = %+v, want inside:2 partial:1 paying:117", p.Counts)
	}

	var insideLink, payingLink *econPosLink
	for i := range p.Links {
		switch p.Links[i].Word {
		case "inside":
			insideLink = &p.Links[i]
		case "paying":
			payingLink = &p.Links[i]
		}
	}
	if insideLink == nil || !insideLink.Active || insideLink.Count != 2 {
		t.Fatalf("inside link = %+v, want Active=true Count=2", insideLink)
	}
	if payingLink == nil || payingLink.Active || payingLink.Count != 117 {
		t.Fatalf("paying link = %+v, want Active=false Count=117", payingLink)
	}
}

func TestPageEconAccountsGarbageCursorStartsOver(t *testing.T) {
	rows := econRowsFor(5)
	p := pageEconAccounts(rows, econAccountQuery{Cursor: "!!not-base64!!"}, econAccountPageSize)
	if len(p.Rows) != 5 {
		t.Fatalf("bad cursor must degrade to page one: got %d rows", len(p.Rows))
	}
}

func TestParseEconAccountQuery(t *testing.T) {
	q := parseEconAccountQuery(url.Values{"q": {" acct-01 "}, "pos": {"inside"}, "cursor": {"abc"}})
	if q.Q != "acct-01" || q.Pos != "inside" || q.Cursor != "abc" {
		t.Fatalf("%+v", q)
	}
	// An unrecognized pos value is no filter, not an error.
	q2 := parseEconAccountQuery(url.Values{"pos": {"nonsense"}})
	if q2.Pos != "" {
		t.Fatalf("unknown pos = %q, want \"\" (no filter)", q2.Pos)
	}
}
