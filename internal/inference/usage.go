package inference

import (
	"errors"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// maxUsageDays is the longest usage range, in inclusive days (§4.2,
// reading 14). The store's window is the same span: To is the day after
// the last.
const maxUsageDays = 35

const day = 24 * time.Hour

// usageGroups are the group_by values; absent or empty is grant.
var usageGroups = map[string]bool{"person": true, "task": true, "grant": true}

// usageRow is one group in the usage answer.
type usageRow struct {
	Key               string `json:"key"`
	Requests          int64  `json:"requests"`
	InputTokens       int64  `json:"input_tokens"`
	CachedInputTokens int64  `json:"cached_input_tokens"`
	OutputTokens      int64  `json:"output_tokens"`
	Charge            string `json:"charge"`
}

type usageReport struct {
	Currency string     `json:"currency"`
	Rows     []usageRow `json:"rows"`
}

// serveUsage is GET /carlos/v1/usage (§4.2, reading 14): the calling
// app's settlements from from to to, both inclusive YYYY-MM-DD dates in
// UTC, at most 35 days, grouped by person, task or grant (the default).
// Only an app key reaches here; the account and app are always the key's,
// never the query's.
//
// The currency and the rows are one consistent read (Astra r1). A set
// currency never changes (§8.1), so rows read after it are in it. An
// account with no currency has no settlements, since a hold needs one, so
// it answers currency "" with no rows as of that read, and the rows are
// never read: a first credit and settlement landing between the two reads
// would otherwise put charges under currency "".
func (s *Server) serveUsage(w http.ResponseWriter, r *http.Request, c caller) {
	q, e := usageQuery(r)
	if e != nil {
		wire.WriteError(w, *e)
		return
	}
	q.Account, q.App = c.parent.Account, c.parent.App
	ctx := r.Context()
	cur, ok, err := s.accountCurrency(ctx, q.Account)
	if err != nil {
		s.logf("inference: usage: account %s: currency: %v", q.Account, err)
		wire.WriteError(w, wire.MsgRetry.Err(""))
		return
	}
	if !ok {
		writeJSON(w, http.StatusOK, usageReport{Rows: []usageRow{}})
		return
	}
	rows, err := s.ledger.Usage(ctx, q)
	if errors.Is(err, store.ErrUsageWindow) {
		wire.WriteError(w, wire.MsgUsageWindow.Err("to"))
		return
	}
	if err != nil {
		s.logf("inference: usage: account %s app %s: %v", q.Account, q.App, err)
		wire.WriteError(w, wire.MsgRetry.Err(""))
		return
	}
	out := usageReport{Currency: cur, Rows: make([]usageRow, 0, len(rows))}
	for _, u := range rows {
		out.Rows = append(out.Rows, usageRow{Key: u.Key, Requests: u.Requests, InputTokens: u.Input,
			CachedInputTokens: u.CachedInput, OutputTokens: u.Output, Charge: u.Charge.Decimal()})
	}
	writeJSON(w, http.StatusOK, out)
}

// usageQuery reads from, to and group_by into a store query, To the day
// after to, so the store's [From, To) is the inclusive range. Each
// refusal names its field: a missing date is required, a malformed one or
// one the store cannot hold usage_date, to before from usage_order, more
// than 35 days usage_window on to, and any other group_by usage_group_by.
func usageQuery(r *http.Request) (store.UsageQuery, *wire.Error) {
	v := r.URL.Query()
	from, e := usageDate(v.Get("from"), "from", 0)
	if e != nil {
		return store.UsageQuery{}, e
	}
	to, e := usageDate(v.Get("to"), "to", day)
	if e != nil {
		return store.UsageQuery{}, e
	}
	if !from.Before(to) {
		e := wire.MsgUsageOrder.Err("to")
		return store.UsageQuery{}, &e
	}
	if to.Sub(from) > maxUsageDays*day {
		e := wire.MsgUsageWindow.Err("to")
		return store.UsageQuery{}, &e
	}
	by := v.Get("group_by")
	if by == "" {
		by = "grant"
	}
	if !usageGroups[by] {
		e := wire.MsgUsageGroupBy.Err("group_by")
		return store.UsageQuery{}, &e
	}
	return store.UsageQuery{From: from, To: to, GroupBy: by}, nil
}

// usageDate parses s, field's value, as a YYYY-MM-DD date at UTC midnight
// and adds shift. Anything else, including a date whose shifted instant
// the store cannot hold in nanoseconds, is usage_date; "" is required.
// time.Parse wants two-digit months and days, a real day and nothing
// after it; the one laxity it has, a signed year ("+026"), is at most 999
// and so outside the store's range.
func usageDate(s, field string, shift time.Duration) (time.Time, *wire.Error) {
	if s == "" {
		e := wire.MsgRequired.Err(field)
		return time.Time{}, &e
	}
	t, err := time.Parse(time.DateOnly, s)
	if err == nil {
		t = t.Add(shift)
		if time.Unix(0, t.UnixNano()).Equal(t) {
			return t, nil
		}
	}
	e := wire.MsgUsageDate.Err(field)
	return time.Time{}, &e
}
