package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/creds"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// usageServer is newGrantServer with acme credited, a second app
// acme/other and a second account globex with an app also named shop,
// both in eur. key is acme/shop's.
type usageServer struct {
	*testServer
	key, otherKey, globexKey string
}

func newUsageServer(t *testing.T) *usageServer {
	t.Helper()
	ts, key := newGrantServer(t)
	ts.credit("acme", "eur", startBalance)
	ts.setCurrency("globex", "eur")
	ts.credit("globex", "eur", startBalance)
	return &usageServer{testServer: ts, key: key, otherKey: ts.addApp("acme", "other"), globexKey: ts.addApp("globex", "shop")}
}

var usageSeq atomic.Int64

// settleAt opens a hold for account/app on grant ("" for an app key) at
// at and settles it on u's figures at the same instant, straight in the
// store: a settlement row as the pump writes one.
func (us *usageServer) settleAt(account, app, grant string, u store.Usage, at time.Time) {
	us.t.Helper()
	id := fmt.Sprintf("usage-req-%d", usageSeq.Add(1))
	h := store.Hold{RequestID: id, Account: account, App: app, Grant: grant, Alias: "fast", Vendor: "v",
		VendorModel: "vendor-model-1", Currency: "eur", Amount: 1_000_000, EstInputTokens: 10, MaxOutputTokens: 10,
		Price: fastSnapshot(), OpenedAt: at, ExpiresAt: at.Add(30 * time.Minute)}
	ctx := us.t.Context()
	if err := us.st.OpenHold(ctx, h); err != nil {
		us.t.Fatalf("OpenHold: %v", err)
	}
	if _, _, err := us.st.Settle(ctx, store.Outcome{RequestID: id, Reason: store.ReasonUsage, Usage: &u, At: at}); err != nil {
		us.t.Fatalf("Settle: %v", err)
	}
}

func (us *usageServer) usageW(key, query string) *httptest.ResponseRecorder {
	return us.do(http.MethodGet, "/carlos/v1/usage?"+query, key)
}

// usage reads the usage answer, failing unless 200.
func (us *usageServer) usage(key, query string) usageReport {
	us.t.Helper()
	w := us.usageW(key, query)
	if w.Code != http.StatusOK {
		us.t.Fatalf("usage ?%s: %d %s", query, w.Code, w.Body)
	}
	var r usageReport
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		us.t.Fatalf("usage body: %v", err)
	}
	return r
}

func wantRows(t *testing.T, got usageReport, want ...usageRow) {
	t.Helper()
	if got.Currency != "eur" || len(got.Rows) != len(want) {
		t.Fatalf("usage %+v, want eur %+v", got, want)
	}
	for i := range want {
		if got.Rows[i] != want[i] {
			t.Fatalf("row %d: %+v, want %+v", i, got.Rows[i], want[i])
		}
	}
}

// The fixture's day: newFakeClock starts at 2026-11-30 12:00 UTC.
const usageDay = "from=2026-11-30&to=2026-11-30"

func TestUsageEndpointShape(t *testing.T) {
	us := newUsageServer(t)
	now := us.clock.Now()

	// No settlements: rows is [], never null.
	w := us.usageW(us.key, usageDay)
	if w.Code != http.StatusOK || w.Body.String() != `{"currency":"eur","rows":[]}` ||
		w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("empty usage: %d %q %s", w.Code, w.Header().Get("Content-Type"), w.Body)
	}

	g := us.mint(us.key, `{"cap":"5","labels":{"person":"alice","task":"build"}}`).Grant
	us.settleAt("acme", "shop", g, store.Usage{Input: 1000, CachedInput: 400, Output: 500}, now)
	us.settleAt("acme", "shop", "", store.Usage{Output: 100}, now)

	// group_by defaults to grant; app-key settlements group under "". The
	// charge is fast's prices: 600 uncached at 2, 400 cached at 1, 500
	// output at 4 micro a token.
	w = us.usageW(us.key, usageDay)
	want := `{"currency":"eur","rows":[` +
		`{"key":"","requests":1,"input_tokens":0,"cached_input_tokens":0,"output_tokens":100,"charge":"0.000400"},` +
		`{"key":"` + g + `","requests":1,"input_tokens":1000,"cached_input_tokens":400,"output_tokens":500,"charge":"0.003600"}]}`
	if w.Code != http.StatusOK || w.Body.String() != want {
		t.Fatalf("usage by grant:\n got %d %s\nwant 200 %s", w.Code, w.Body, want)
	}
	if got := us.usage(us.key, usageDay+"&group_by=grant"); len(got.Rows) != 2 || got.Rows[1].Key != g {
		t.Fatalf("group_by=grant %+v", got)
	}
	keyRow := usageRow{Key: "", Requests: 1, OutputTokens: 100, Charge: "0.000400"}
	labelled := usageRow{Requests: 1, InputTokens: 1000, CachedInputTokens: 400, OutputTokens: 500, Charge: "0.003600"}
	alice, build := labelled, labelled
	alice.Key, build.Key = "alice", "build"
	wantRows(t, us.usage(us.key, usageDay+"&group_by=person"), keyRow, alice)
	wantRows(t, us.usage(us.key, usageDay+"&group_by=task"), keyRow, build)
	// An empty group_by is the default.
	if got := us.usage(us.key, usageDay+"&group_by="); len(got.Rows) != 2 || got.Rows[1].Key != g {
		t.Fatalf("group_by= %+v", got)
	}

	// Both dates are inclusive, in UTC: the first and last instants of the
	// range count, the instants either side do not.
	first := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	last := time.Date(2026, 11, 3, 23, 59, 59, 999_999_999, time.UTC)
	us.settleAt("acme", "shop", "", store.Usage{Output: 1}, first)
	us.settleAt("acme", "shop", "", store.Usage{Output: 2}, last)
	us.settleAt("acme", "shop", "", store.Usage{Output: 4}, first.Add(-time.Nanosecond))
	us.settleAt("acme", "shop", "", store.Usage{Output: 8}, last.Add(time.Nanosecond))
	wantRows(t, us.usage(us.key, "from=2026-11-01&to=2026-11-03"),
		usageRow{Key: "", Requests: 2, OutputTokens: 3, Charge: "0.000012"})

	// The store failing is a 503 to retry, never an empty 200.
	us.ledger.fail("Usage", errors.New("disk on fire"))
	wantError(t, us.usageW(us.key, usageDay), wire.MsgRetry.Err(""))
	us.ledger.fail("Usage", nil)
	us.ledger.fail("Currency", errors.New("disk on fire"))
	us.s.curMu.Lock()
	delete(us.s.currency, "acme")
	us.s.curMu.Unlock()
	wantError(t, us.usageW(us.key, usageDay), wire.MsgRetry.Err(""))
}

// An account never credited has no currency and no settlements.
func TestUsageNoCurrency(t *testing.T) {
	us := newUsageServer(t)
	key := us.addApp("initech", "shop")
	w := us.usageW(key, usageDay)
	if w.Code != http.StatusOK || w.Body.String() != `{"currency":"","rows":[]}` {
		t.Fatalf("usage without a currency: %d %s", w.Code, w.Body)
	}
}

// currencyThen runs after once the first Currency read has returned:
// the interleaving of an account's first credit between the handler's
// currency read and its rows read.
type currencyThen struct {
	ledger
	after func()
}

func (l *currencyThen) Currency(ctx context.Context, account string) (string, bool, error) {
	cur, ok, err := l.ledger.Currency(ctx, account)
	if f := l.after; f != nil {
		l.after = nil
		f()
	}
	return cur, ok, err
}

// Astra r1: the currency and the rows come from one consistent read. An
// account whose first credit and first settlement land after the
// currency read found none answers the empty report as of that read,
// never charges with currency "".
func TestUsageFirstCreditBetweenReads(t *testing.T) {
	us := newUsageServer(t)
	key := us.addApp("initech", "shop")
	us.s.ledger = &currencyThen{ledger: us.s.ledger, after: func() {
		us.setCurrency("initech", "eur")
		us.credit("initech", "eur", startBalance)
		us.settleAt("initech", "shop", "", store.Usage{Output: 100}, us.clock.Now())
	}}
	w := us.usageW(key, usageDay)
	if w.Code != http.StatusOK || w.Body.String() != `{"currency":"","rows":[]}` {
		t.Fatalf("usage across the first credit: %d %s, want the empty report", w.Code, w.Body)
	}
	wantRows(t, us.usage(key, usageDay), usageRow{Key: "", Requests: 1, OutputTokens: 100, Charge: "0.000400"})
}

func TestUsageWindow(t *testing.T) {
	us := newUsageServer(t)
	us.settleAt("acme", "shop", "", store.Usage{Output: 1}, time.Date(2026, 12, 5, 23, 0, 0, 0, time.UTC))
	for _, q := range []string{"from=2026-11-01&to=2026-12-05", "from=2026-11-30&to=2026-11-30",
		"from=2026-02-27&to=2026-04-02", "from=2028-02-01&to=2028-03-06"} {
		if w := us.usageW(us.key, q); w.Code != http.StatusOK {
			t.Errorf("?%s: %d %s, want 200", q, w.Code, w.Body)
		}
	}
	// The 35th day is in the range.
	wantRows(t, us.usage(us.key, "from=2026-11-01&to=2026-12-05"),
		usageRow{Key: "", Requests: 1, OutputTokens: 1, Charge: "0.000004"})
	for _, q := range []string{"from=2026-11-01&to=2026-12-06", "from=2026-02-27&to=2026-04-03",
		"from=2026-01-01&to=2026-12-31", "from=2026-11-01&to=2027-12-05"} {
		wantError(t, us.usageW(us.key, q), wire.MsgUsageWindow.Err("to"))
	}
	if n := us.ledger.count("Usage"); n != 5 {
		t.Fatalf("Usage called %d times, want 5: a refused range never reaches the store", n)
	}
}

func TestUsageBadDates(t *testing.T) {
	us := newUsageServer(t)
	us.ledger.reset()
	cases := []struct {
		query string
		want  wire.Error
	}{
		{"", wire.MsgRequired.Err("from")},
		{"to=2026-11-30", wire.MsgRequired.Err("from")},
		{"from=&to=2026-11-30", wire.MsgRequired.Err("from")},
		{"from=2026-11-30", wire.MsgRequired.Err("to")},
		{"from=2026-11-30&to=", wire.MsgRequired.Err("to")},
		{"from=2026-13-01&to=2026-11-30", wire.MsgUsageDate.Err("from")},
		{"from=2026-11-30&to=2026-13-01", wire.MsgUsageDate.Err("to")},
		{"from=2026-02-29&to=2026-03-01", wire.MsgUsageDate.Err("from")},
		{"from=2026-11-30&to=2026-11-31", wire.MsgUsageDate.Err("to")},
		{"from=2026-11-00&to=2026-11-30", wire.MsgUsageDate.Err("from")},
		{"from=2026-1-01&to=2026-11-30", wire.MsgUsageDate.Err("from")},
		{"from=26-11-01&to=2026-11-30", wire.MsgUsageDate.Err("from")},
		{"from=+026-11-01&to=2026-11-30", wire.MsgUsageDate.Err("from")},
		{"from=2026/11/01&to=2026-11-30", wire.MsgUsageDate.Err("from")},
		{"from=20261101&to=2026-11-30", wire.MsgUsageDate.Err("from")},
		{"from=" + url.QueryEscape(" 2026-11-01") + "&to=2026-11-30", wire.MsgUsageDate.Err("from")},
		{"from=2026-11-01T00:00:00Z&to=2026-11-30", wire.MsgUsageDate.Err("from")},
		{"from=2026-11-01&to=2026-11-30x", wire.MsgUsageDate.Err("to")},
		{"from=yesterday&to=2026-11-30", wire.MsgUsageDate.Err("from")},
		// Outside what the store can hold in nanoseconds.
		{"from=1600-01-01&to=1600-01-02", wire.MsgUsageDate.Err("from")},
		{"from=2262-04-10&to=2262-04-11", wire.MsgUsageDate.Err("to")},
		// to before from.
		{"from=2026-11-30&to=2026-11-29", wire.MsgUsageOrder.Err("to")},
		{"from=2026-11-30&to=2025-11-30", wire.MsgUsageOrder.Err("to")},
	}
	for _, c := range cases {
		t.Run(c.query, func(t *testing.T) { wantError(t, us.usageW(us.key, c.query), c.want) })
	}
	if n := us.ledger.count("Usage"); n != 0 {
		t.Fatalf("Usage called %d times on refused dates, want 0", n)
	}
}

func TestUsageGroupByInvalid(t *testing.T) {
	us := newUsageServer(t)
	us.ledger.reset()
	for _, by := range []string{"label", "app", "account", "Person", "GRANT", "person,task", "grant ",
		"person; DROP TABLE grants", "labels.person", "model"} {
		wantError(t, us.usageW(us.key, usageDay+"&group_by="+url.QueryEscape(by)), wire.MsgUsageGroupBy.Err("group_by"))
	}
	if n := us.ledger.count("Usage"); n != 0 {
		t.Fatalf("Usage called %d times on a refused group_by, want 0", n)
	}
}

// The answer is the calling key's account and app only, whatever the
// query says: never a sibling app in the account, never the same app
// name in another account.
func TestUsageCallingAppOnly(t *testing.T) {
	us := newUsageServer(t)
	now := us.clock.Now()
	labels := `{"cap":"5","labels":{"person":"alice","task":"t"}}`
	mine := us.mint(us.key, labels).Grant
	sibling := us.mint(us.otherKey, labels).Grant
	namesake := us.mint(us.globexKey, labels).Grant
	us.settleAt("acme", "shop", mine, store.Usage{Input: 1000}, now)
	us.settleAt("acme", "shop", "", store.Usage{Output: 100}, now)
	us.settleAt("acme", "other", sibling, store.Usage{Input: 3000}, now)
	us.settleAt("acme", "other", "", store.Usage{Output: 300}, now)
	us.settleAt("globex", "shop", namesake, store.Usage{Input: 5000}, now)
	us.settleAt("globex", "shop", "", store.Usage{Output: 500}, now)

	keyRow := func(out int64, charge string) usageRow {
		return usageRow{Key: "", Requests: 1, OutputTokens: out, Charge: charge}
	}
	grantRow := func(key string, in int64, charge string) usageRow {
		return usageRow{Key: key, Requests: 1, InputTokens: in, Charge: charge}
	}
	for _, extra := range []string{"", "&account=globex", "&app=other", "&account=globex&app=shop", "&account=acme&app=other"} {
		wantRows(t, us.usage(us.key, usageDay+extra), keyRow(100, "0.000400"), grantRow(mine, 1000, "0.002000"))
		wantRows(t, us.usage(us.key, usageDay+"&group_by=person"+extra), keyRow(100, "0.000400"), grantRow("alice", 1000, "0.002000"))
	}
	wantRows(t, us.usage(us.otherKey, usageDay), keyRow(300, "0.001200"), grantRow(sibling, 3000, "0.006000"))
	wantRows(t, us.usage(us.globexKey, usageDay+"&group_by=task"), keyRow(500, "0.002000"), grantRow("t", 5000, "0.010000"))
}

// A task token is refused on the usage path before anything is read,
// whatever the query.
func TestUsageTaskToken403(t *testing.T) {
	us := newUsageServer(t)
	m := us.mint(us.key, `{"cap":"5"}`)
	forged, _, err := creds.NewTaskToken(m.Grant)
	if err != nil {
		t.Fatal(err)
	}
	us.ledger.reset()
	for _, tok := range []string{m.Token, forged} {
		for _, q := range []string{usageDay, "", "from=2026-13-01", usageDay + "&group_by=nope"} {
			wantError(t, us.usageW(tok, q), wire.MsgPermissionTaskToken.Err(""))
		}
	}
	if n := us.ledger.total(); n != 0 {
		t.Fatalf("%d ledger calls for a task token, want 0", n)
	}
}

// 91 days after the grant's deadline the sweep has nulled its labels: by
// person and by task everything reads "", by grant the id stays, and the
// totals are what they were.
func TestUsageAfterLabelRetention(t *testing.T) {
	us := newUsageServer(t)
	now := us.clock.Now()
	g := us.mint(us.key, `{"cap":"5","labels":{"person":"alice","task":"build"}}`).Grant
	us.settleAt("acme", "shop", g, store.Usage{Input: 1000, Output: 500}, now)
	us.settleAt("acme", "shop", "", store.Usage{Output: 100}, now)

	keyRow := usageRow{Key: "", Requests: 1, OutputTokens: 100, Charge: "0.000400"}
	labelled := usageRow{Requests: 1, InputTokens: 1000, OutputTokens: 500, Charge: "0.004000"}
	alice, byGrant := labelled, labelled
	alice.Key, byGrant.Key = "alice", g
	wantRows(t, us.usage(us.key, usageDay+"&group_by=person"), keyRow, alice)

	// The grant's deadline is a day after now (the default expires_in).
	us.clock.Advance(day + 91*day)
	us.s.sweepTick(t.Context())

	merged := usageRow{Key: "", Requests: 2, InputTokens: 1000, OutputTokens: 600, Charge: "0.004400"}
	wantRows(t, us.usage(us.key, usageDay+"&group_by=person"), merged)
	wantRows(t, us.usage(us.key, usageDay+"&group_by=task"), merged)
	wantRows(t, us.usage(us.key, usageDay), keyRow, byGrant)
}
