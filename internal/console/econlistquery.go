// The economics accounts page's list controls (Task 14) — listquery.go's
// shape (instanceQuery/pageInstanceRows/cursor rules), applied to a
// []economics.AccountEconomics-backed row instead of an InstanceRow: a
// substring match on the account, a free-tier-position filter, and an
// opaque after-this-account cursor. See listquery.go's own package comment
// for why filters live server-side.
package console

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/economics"
)

// econAccountPageSize is /fleet/economics/accounts's page length — the same
// 50 the Running tab uses (instancePageSize).
const econAccountPageSize = 50

// econPosWords is every economics.AccountEconomics.FreeTierPos value, in the
// order the header lists them. A new position joins PriceAccount
// (internal/economics/compute.go), this list, and nothing else.
var econPosWords = []string{"inside", "partial", "paying"}

// econAccountRow is one priced account joined with its own meter readings —
// EconomicsView.Accounts and EconomicsView.Meters, keyed by the same
// account (release.RouteAccount universe).
type econAccountRow struct {
	Account string
	Meters  map[string]float64
	Econ    economics.AccountEconomics
}

// econAccountQuery is one request's list controls. Zero value = everything,
// first page.
type econAccountQuery struct {
	Q      string // substring match on account, trimmed
	Pos    string // FreeTierPos filter ("" = all)
	Cursor string // opaque; list resumes after the account inside it
}

func parseEconAccountQuery(v url.Values) econAccountQuery {
	return econAccountQuery{
		Q:      strings.TrimSpace(v.Get("q")),
		Pos:    econPosFromParam(v.Get("pos")),
		Cursor: v.Get("cursor"),
	}
}

// econPosFromParam validates a "pos" query param against econPosWords. An
// unrecognized value returns "" — no filter, exactly healthFromSlug's rule
// for a mistyped URL: show everything rather than a mysteriously empty list.
func econPosFromParam(v string) string {
	for _, w := range econPosWords {
		if w == v {
			return w
		}
	}
	return ""
}

type econAccountCursor struct {
	Account string `json:"account"`
}

func encodeEconAccountCursor(account string) string {
	b, _ := json.Marshal(econAccountCursor{Account: account})
	return base64.RawURLEncoding.EncodeToString(b)
}

// decodeEconAccountCursor degrades on any malformed input to "no cursor" —
// page one, never an error page (decodeInstanceCursor's rule).
func decodeEconAccountCursor(s string) (string, bool) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return "", false
	}
	var c econAccountCursor
	if json.Unmarshal(b, &c) != nil || c.Account == "" {
		return "", false
	}
	return c.Account, true
}

// econPosLink is one header chip: a free-tier position, its count over ALL
// the page's rows, and the link that filters to it — healthLink's shape.
type econPosLink struct {
	Word   string
	Count  int
	Active bool
}

// econAccountsPage is one screen of the accounts list: the rows to render
// plus the numbers and links the header states.
type econAccountsPage struct {
	Rows       []econAccountRow
	Counts     map[string]int // free-tier position -> count over ALL rows
	Total      int            // rows matching Q+Pos, across all pages
	Links      []econPosLink  // non-zero positions, econPosWords order
	NextCursor string         // "" on the last page
	NextURL    string         // the whole next-page href; "" on the last page
}

// pageEconAccounts sorts rows by account name ASC (a stable cursor order
// independent of EconomicsView.Accounts's own CostUSD-desc ordering — see
// economicsview.go's doc comment on that sort), applies q, and cuts one
// page. Counts cover every row regardless of filter, exactly like
// pageInstanceRows's Counts.
func pageEconAccounts(rows []econAccountRow, q econAccountQuery, limit int) econAccountsPage {
	sorted := append([]econAccountRow(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Account < sorted[j].Account })

	p := econAccountsPage{Counts: map[string]int{}}
	var matched []econAccountRow
	for _, r := range sorted {
		p.Counts[r.Econ.FreeTierPos]++
		if q.Q != "" && !strings.Contains(r.Account, q.Q) {
			continue
		}
		if q.Pos != "" && r.Econ.FreeTierPos != q.Pos {
			continue
		}
		matched = append(matched, r)
	}
	p.Total = len(matched)
	start := 0
	if after, ok := decodeEconAccountCursor(q.Cursor); ok {
		for i, r := range matched {
			if r.Account > after {
				start = i
				break
			}
			start = i + 1
		}
	}
	end := start + limit
	if end < len(matched) {
		p.NextCursor = encodeEconAccountCursor(matched[end-1].Account)
	} else {
		end = len(matched)
	}
	p.Rows = matched[start:end]
	for _, w := range econPosWords {
		if p.Counts[w] == 0 {
			continue
		}
		p.Links = append(p.Links, econPosLink{Word: w, Count: p.Counts[w], Active: q.Pos == w})
	}
	if p.NextCursor != "" {
		v := url.Values{}
		if q.Q != "" {
			v.Set("q", q.Q)
		}
		if q.Pos != "" {
			v.Set("pos", q.Pos)
		}
		v.Set("cursor", p.NextCursor)
		p.NextURL = "?" + v.Encode()
	}
	return p
}
