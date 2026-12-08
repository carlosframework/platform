package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- helpers ----

var grantAt = holdAt

// testMaxOpen is §4.2's 2,000, for tests that are not about the limit.
const testMaxOpen = 2000

// testHash is a well-formed token hash (lower-case hex SHA-256) from s.
func testHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// newGrant is an unlabelled grant on every alias, created at grantAt,
// open one hour.
func newGrant(id, account, app string, cap Micro) Grant {
	return Grant{ID: id, Account: account, App: app, Incarnation: "inc", Box: "box", Cap: cap,
		MaxInflight: 4, Deadline: grantAt.Add(time.Hour), CreatedAt: grantAt}
}

// grantOpen is g created at created with deadline deadline.
func grantOpen(g Grant, created, deadline time.Time) Grant {
	g.CreatedAt, g.Deadline = created, deadline
	return g
}

// tokenAt is a token of grant created at, living 15 minutes; n tells
// tokens of one grant apart.
func tokenAt(grant string, n int, at time.Time) Token {
	return Token{Grant: grant, Hash: testHash(fmt.Sprintf("%s/%d", grant, n)), CreatedAt: at, ExpiresAt: at.Add(15 * time.Minute)}
}

// firstToken is g's first token, created with it, cut at its deadline.
func firstToken(g Grant) Token {
	tok := tokenAt(g.ID, 0, g.CreatedAt)
	if tok.ExpiresAt.After(g.Deadline) {
		tok.ExpiresAt = g.Deadline
	}
	return tok
}

func mustCreateGrant(t *testing.T, s *Store, g Grant) Token {
	t.Helper()
	tok := firstToken(g)
	if err := s.CreateGrant(context.Background(), g, tok, testMaxOpen); err != nil {
		t.Fatalf("CreateGrant(%s): %v", g.ID, err)
	}
	return tok
}

func mustGrant(t *testing.T, s *Store, id string) (Grant, Micro) {
	t.Helper()
	g, open, ok, err := s.Grant(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("Grant(%s) = %v, %v", id, ok, err)
	}
	return g.Grant, open.Sum
}

func tokenHashes(t *testing.T, s *Store, grant string) []string {
	t.Helper()
	rows, err := s.db.QueryContext(context.Background(),
		`SELECT hash FROM grant_tokens WHERE grant_id = ? ORDER BY created_at, hash`, grant)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func mustUsage(t *testing.T, s *Store, q UsageQuery) []UsageRow {
	t.Helper()
	rows, err := s.Usage(context.Background(), q)
	if err != nil {
		t.Fatalf("Usage(%+v): %v", q, err)
	}
	return rows
}

func wantUsage(t *testing.T, got, want []UsageRow) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage rows\n got %+v\nwant %+v", got, want)
	}
}

// settleUsageAt opens a hold of amount on account (grant "" for the app
// key) and settles it with u at at.
func settleUsageAt(t *testing.T, s *Store, id, account, app, grant string, amount Micro, u Usage, at time.Time) Settlement {
	t.Helper()
	h := grantHold(id, account, grant, amount)
	h.App = app
	mustHold(t, s, h)
	o := usageOutcome(id, u)
	o.At = at
	st, _ := mustSettle(t, s, o)
	return st
}

// settleReasonAt opens a hold of amount and settles it with reason at at.
func settleReasonAt(t *testing.T, s *Store, id, account string, amount Micro, reason string, at time.Time) Settlement {
	t.Helper()
	mustHold(t, s, newHold(id, account, amount))
	o := reasonOutcome(id, reason)
	o.At = at
	st, _ := mustSettle(t, s, o)
	return st
}

// ---- creating grants ----

func TestCreateGrantWithToken(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	g := newGrant("g1", "acct", "app", 5_000_000)
	g.Labels = Labels{Person: "alice", Task: "build-1"}
	g.Models = []string{"fast", "smart"}
	g.MaxInflight = 3
	tok := firstToken(g)
	if err := s.CreateGrant(ctx, g, tok, testMaxOpen); err != nil {
		t.Fatal(err)
	}
	got, held := mustGrant(t, s, "g1")
	if !reflect.DeepEqual(got, g) || held != 0 {
		t.Fatalf("Grant = %+v held %d\nwant %+v held 0", got, held, g)
	}
	live, err := s.LiveGrants(ctx, grantAt)
	if err != nil {
		t.Fatal(err)
	}
	if want := []GrantState{{Grant: g, Tokens: []Token{tok}}}; !reflect.DeepEqual(live, want) {
		t.Fatalf("LiveGrants = %+v\nwant %+v", live, want)
	}
	if _, _, ok, err := s.Grant(ctx, "nope"); ok || err != nil {
		t.Fatalf("Grant(unknown) = %v, %v; want false, nil", ok, err)
	}

	// An unlabelled grant on every alias stores NULLs and reads back nil.
	bare := newGrant("g2", "acct", "app", 1)
	bare.Models = []string{}
	mustCreateGrant(t, s, bare)
	var nulls int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM grants WHERE id = 'g2'
		AND label_person IS NULL AND label_task IS NULL AND models IS NULL`).Scan(&nulls); err != nil || nulls != 1 {
		t.Fatalf("unlabelled grant columns: %d, %v; want NULLs", nulls, err)
	}
	if got, _ := mustGrant(t, s, "g2"); got.Models != nil || got.Labels != (Labels{}) {
		t.Fatalf("unlabelled grant = %+v; want no labels and nil models", got)
	}
}

// TestGrantHeldSumsItsOpenHolds: Grant's held is the sum of that grant's
// open holds only (not a sibling grant's, not the account's app-key
// holds, not its settlements), and a settlement moves its hold into spent.
func TestGrantHeldSumsItsOpenHolds(t *testing.T) {
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 100_000_000)
	mustCreateGrant(t, s, newGrant("g", "acct", "app", 50_000_000))
	mustCreateGrant(t, s, newGrant("sibling", "acct", "app", 50_000_000))
	mustHold(t, s, grantHold("h1", "acct", "g", 1_000_000))
	mustHold(t, s, grantHold("h2", "acct", "g", 250_000))
	mustHold(t, s, grantHold("h-sibling", "acct", "sibling", 4_000_000))
	mustHold(t, s, newHold("h-key", "acct", 8_000_000))
	if g, held := mustGrant(t, s, "g"); held != 1_250_000 || g.Spent != 0 {
		t.Fatalf("g: held %d spent %d, want 1250000 and 0", held, g.Spent)
	}
	if _, held := mustGrant(t, s, "sibling"); held != 4_000_000 {
		t.Fatalf("sibling: held %d, want 4000000", held)
	}
	st, _ := mustSettle(t, s, usageOutcome("h1", Usage{Input: 1000, Output: 100}))
	if st.Charge != 3_500 {
		t.Fatalf("h1 charged %d, want 3500", st.Charge)
	}
	if g, held := mustGrant(t, s, "g"); held != 250_000 || g.Spent != 3_500 {
		t.Fatalf("g after settling h1: held %d spent %d, want 250000 and 3500", held, g.Spent)
	}
	if g, held := mustGrant(t, s, "sibling"); held != 4_000_000 || g.Spent != 0 {
		t.Fatalf("sibling after settling h1: held %d spent %d, want 4000000 and 0", held, g.Spent)
	}
	// Count, read with Spent, is that grant's open holds only; 0 comes
	// with the final spend (rereview N1).
	openCount := func(id string) (int, Micro) {
		g, open, ok, err := s.Grant(context.Background(), id)
		if err != nil || !ok {
			t.Fatalf("Grant(%s) = %v, %v", id, ok, err)
		}
		return open.Count, g.Grant.Spent
	}
	if n, _ := openCount("g"); n != 1 {
		t.Fatalf("g: %d open holds, want 1", n)
	}
	if n, _ := openCount("sibling"); n != 1 {
		t.Fatalf("sibling: %d open holds, want 1", n)
	}
	mustSettle(t, s, usageOutcome("h2", Usage{Input: 1000, Output: 100}))
	if n, spent := openCount("g"); n != 0 || spent != 7_000 {
		t.Fatalf("g after settling h2: %d open holds, spent %d, want 0 and 7000", n, spent)
	}
}

func TestCreateGrantRefusesMalformed(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	mustCreateGrant(t, s, newGrant("dup", "acct", "app", 1_000_000))
	edit := func(f func(g *Grant, tok *Token)) func() (Grant, Token) {
		return func() (Grant, Token) {
			g := newGrant("g", "acct", "app", 1_000_000)
			tok := firstToken(g)
			f(&g, &tok)
			return g, tok
		}
	}
	cases := map[string]func() (Grant, Token){
		"empty id":          edit(func(g *Grant, tok *Token) { g.ID, tok.Grant = "", "" }),
		"empty account":     edit(func(g *Grant, _ *Token) { g.Account = "" }),
		"empty app":         edit(func(g *Grant, _ *Token) { g.App = "" }),
		"empty incarnation": edit(func(g *Grant, _ *Token) { g.Incarnation = "" }),
		"empty box":         edit(func(g *Grant, _ *Token) { g.Box = "" }),
		"cap zero":          edit(func(g *Grant, _ *Token) { g.Cap = 0 }),
		"cap over max":      edit(func(g *Grant, _ *Token) { g.Cap = MaxAmount + 1 }),
		"spent set":         edit(func(g *Grant, _ *Token) { g.Spent = 1 }),
		"already revoked":   edit(func(g *Grant, _ *Token) { g.RevokedAt = grantAt }),
		"max_inflight 0":    edit(func(g *Grant, _ *Token) { g.MaxInflight = 0 }),
		"max_inflight 17":   edit(func(g *Grant, _ *Token) { g.MaxInflight = 17 }),
		"deadline at creation": edit(func(g *Grant, tok *Token) {
			g.Deadline = g.CreatedAt
			tok.ExpiresAt = g.CreatedAt
		}),
		"zero creation time": edit(func(g *Grant, _ *Token) { g.CreatedAt = time.Time{} }),
		"label with @":       edit(func(g *Grant, _ *Token) { g.Labels.Person = "a@b.example" }),
		"label 65 bytes":     edit(func(g *Grant, _ *Token) { g.Labels.Task = strings.Repeat("a", 65) }),
		"empty model":        edit(func(g *Grant, _ *Token) { g.Models = []string{"fast", ""} }),
		"token of another":   edit(func(_ *Grant, tok *Token) { tok.Grant = "dup" }),
		"token past deadline": edit(func(g *Grant, tok *Token) {
			tok.ExpiresAt = g.Deadline.Add(time.Nanosecond)
		}),
		"token expiring at creation": edit(func(_ *Grant, tok *Token) { tok.ExpiresAt = tok.CreatedAt }),
		"secret not hash":            edit(func(_ *Grant, tok *Token) { tok.Hash = "plain-secret" }),
		"upper-case hash":            edit(func(_ *Grant, tok *Token) { tok.Hash = strings.ToUpper(tok.Hash) }),
		"duplicate id":               edit(func(g *Grant, tok *Token) { g.ID, tok.Grant = "dup", "dup" }),
		"duplicate token hash": edit(func(_ *Grant, tok *Token) {
			tok.Hash = firstToken(newGrant("dup", "acct", "app", 1)).Hash
		}),
	}
	seq := home(t, s).seq
	for name, build := range cases {
		g, tok := build()
		if err := s.CreateGrant(ctx, g, tok, testMaxOpen); err == nil {
			t.Errorf("%s: CreateGrant = nil, want an error", name)
		}
	}
	g, tok := edit(func(*Grant, *Token) {})()
	if err := s.CreateGrant(ctx, g, tok, 0); err == nil {
		t.Errorf("maxOpen 0: CreateGrant = nil, want an error")
	}
	if n, m := countRows(t, s, "grants"), countRows(t, s, "grant_tokens"); n != 1 || m != 1 {
		t.Fatalf("after refusals: %d grants, %d tokens; want 1, 1", n, m)
	}
	if got := home(t, s).seq; got != seq {
		t.Fatalf("write_seq %d -> %d after refusals; want nothing committed", seq, got)
	}
}

// TestCreateGrantLimitCounts: open means not revoked and deadline after
// the new grant's creation, per app.
func TestCreateGrantLimitCounts(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	create := func(g Grant) error { return s.CreateGrant(ctx, g, firstToken(g), 2) }
	for _, id := range []string{"a", "b"} {
		if err := create(newGrant(id, "acct", "app", 1)); err != nil {
			t.Fatal(err)
		}
	}
	if err := create(newGrant("c", "acct", "app", 1)); !errors.Is(err, ErrOpenGrantLimit) {
		t.Fatalf("third grant = %v, want ErrOpenGrantLimit", err)
	}
	// Another app, and the same app name in another account, have their own count.
	if err := create(newGrant("other-app", "acct", "app2", 1)); err != nil {
		t.Fatal(err)
	}
	if err := create(newGrant("other-acct", "acct2", "app", 1)); err != nil {
		t.Fatal(err)
	}
	// A revoked grant frees a place.
	if _, err := s.RevokeGrant(ctx, "a", grantAt); err != nil {
		t.Fatal(err)
	}
	if err := create(newGrant("c", "acct", "app", 1)); err != nil {
		t.Fatalf("after a revoke = %v, want nil", err)
	}
	// At b's and c's deadline exactly neither is open any more.
	at := grantAt.Add(time.Hour)
	if err := create(grantOpen(newGrant("d", "acct", "app", 1), at.Add(-time.Nanosecond), at.Add(time.Hour))); !errors.Is(err, ErrOpenGrantLimit) {
		t.Fatalf("1 ns before the deadlines = %v, want ErrOpenGrantLimit", err)
	}
	for _, id := range []string{"d", "e"} {
		if err := create(grantOpen(newGrant(id, "acct", "app", 1), at, at.Add(time.Hour))); err != nil {
			t.Fatalf("at the deadlines, %s = %v; want nil", id, err)
		}
	}
}

// TestCreateGrantLimitConcurrent: the count is read inside the insert's
// transaction. All 16 callers reach write's beforeBegin together, so any
// count read before it would see 2 for every caller.
func TestCreateGrantLimitConcurrent(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	for _, id := range []string{"open-1", "open-2"} {
		mustCreateGrant(t, s, newGrant(id, "acct", "app", 1))
	}
	const n = 16
	var arrived sync.WaitGroup
	arrived.Add(n)
	s.beforeBegin = func() {
		arrived.Done()
		arrived.Wait()
	}
	start := make(chan struct{})
	errs := make([]error, n)
	var done sync.WaitGroup
	for i := range n {
		done.Add(1)
		go func() {
			defer done.Done()
			<-start
			g := newGrant(fmt.Sprintf("c%02d", i), "acct", "app", 1)
			errs[i] = s.CreateGrant(ctx, g, firstToken(g), 3)
		}()
	}
	close(start)
	done.Wait()
	s.beforeBegin = nil
	ok, limited := 0, 0
	for i, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrOpenGrantLimit):
			limited++
		default:
			t.Errorf("caller %d: %v", i, err)
		}
	}
	if ok != 1 || limited != n-1 {
		t.Fatalf("%d created, %d ErrOpenGrantLimit; want 1, %d", ok, limited, n-1)
	}
	var open int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM grants WHERE account = 'acct' AND app = 'app'
		AND revoked_at IS NULL AND deadline > ?`, grantAt.UnixNano()).Scan(&open); err != nil || open != 3 {
		t.Fatalf("open grants = %d, %v; want 3", open, err)
	}
	if got := countRows(t, s, "grant_tokens"); got != 3 {
		t.Fatalf("token rows = %d, want 3", got)
	}
}

// ---- tokens ----

func TestAddTokenRetiresInSameTx(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	g := newGrant("g", "acct", "app", 1)
	t0 := mustCreateGrant(t, s, g)
	other := mustCreateGrant(t, s, newGrant("other", "acct", "app", 1))
	t1 := tokenAt("g", 1, grantAt.Add(5*time.Minute))
	if err := s.AddToken(ctx, t1, ""); err != nil {
		t.Fatal(err)
	}
	// A third mint retires the oldest, in the same transaction.
	t2 := tokenAt("g", 2, grantAt.Add(10*time.Minute))
	if err := s.AddToken(ctx, t2, t0.Hash); err != nil {
		t.Fatal(err)
	}
	if got, want := tokenHashes(t, s, "g"), []string{t1.Hash, t2.Hash}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tokens after retiring the oldest = %v, want %v", got, want)
	}

	whole := func(label string) {
		t.Helper()
		if got, want := tokenHashes(t, s, "g"), []string{t1.Hash, t2.Hash}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: tokens = %v, want the old state %v", label, got, want)
		}
		if got := tokenHashes(t, s, "other"); !reflect.DeepEqual(got, []string{other.Hash}) {
			t.Fatalf("%s: the other grant's tokens = %v", label, got)
		}
	}
	seq := home(t, s).seq
	t3 := tokenAt("g", 3, grantAt.Add(11*time.Minute))

	// A failure after the insert rolls the insert back.
	boom := errors.New("boom")
	s.afterTokenInsert = func() error { return boom }
	if err := s.AddToken(ctx, t3, t1.Hash); !errors.Is(err, boom) {
		t.Fatalf("AddToken with a failure after the insert = %v, want boom", err)
	}
	s.afterTokenInsert = nil
	whole("failure after the insert")

	refusals := []struct {
		name   string
		tok    Token
		retire string
		is     error
	}{
		{"unknown retire hash", t3, testHash("nobody"), nil},
		{"retiring another grant's token", t3, other.Hash, nil},
		{"a third live token", t3, "", nil},
		{"retiring itself", t3, t3.Hash, nil},
		{"unknown grant", tokenAt("nope", 1, grantAt), "", ErrNoGrant},
		{"token past the deadline", func() Token {
			tk := tokenAt("g", 4, grantAt.Add(50*time.Minute))
			tk.ExpiresAt = g.Deadline.Add(time.Nanosecond)
			return tk
		}(), t1.Hash, nil},
		{"created at the deadline", func() Token {
			tk := tokenAt("g", 5, g.Deadline)
			return tk
		}(), t1.Hash, nil},
		{"a secret, not a hash", Token{Grant: "g", Hash: "secret", CreatedAt: grantAt, ExpiresAt: grantAt.Add(time.Minute)}, "", nil},
	}
	for _, r := range refusals {
		err := s.AddToken(ctx, r.tok, r.retire)
		if err == nil || (r.is != nil && !errors.Is(err, r.is)) {
			t.Fatalf("%s: AddToken = %v, want an error (%v)", r.name, err, r.is)
		}
		whole(r.name)
	}
	if got := home(t, s).seq; got != seq {
		t.Fatalf("write_seq %d -> %d after failed AddTokens; want nothing committed", seq, got)
	}

	// A token past its expiry is not live: at t1's expiry exactly, a new
	// token needs no retirement.
	t5 := tokenAt("g", 6, t1.ExpiresAt)
	if err := s.AddToken(ctx, t5, ""); err != nil {
		t.Fatalf("AddToken at t1's expiry = %v, want nil", err)
	}

	// A revoked grant takes no token.
	if _, err := s.RevokeGrant(ctx, "other", grantAt.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.AddToken(ctx, tokenAt("other", 1, grantAt.Add(31*time.Minute)), ""); err == nil {
		t.Fatal("AddToken on a revoked grant = nil, want an error")
	}
}

func TestRevokeGrantIdempotentKeepsFirst(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	mustCreateGrant(t, s, newGrant("g", "acct", "app", 1))
	first := grantAt.Add(5 * time.Minute)
	got, err := s.RevokeGrant(ctx, "g", first)
	if err != nil || !got.Equal(first) {
		t.Fatalf("RevokeGrant = %v, %v; want %v", got, err, first)
	}
	seq := home(t, s).seq
	got, err = s.RevokeGrant(ctx, "g", first.Add(time.Minute))
	if err != nil || !got.Equal(first) {
		t.Fatalf("second RevokeGrant = %v, %v; want the first %v", got, err, first)
	}
	if g, _ := mustGrant(t, s, "g"); !g.RevokedAt.Equal(first) {
		t.Fatalf("revoked_at = %v, want the first %v", g.RevokedAt, first)
	}
	if after := home(t, s).seq; after != seq {
		t.Fatalf("a repeat revoke committed (write_seq %d -> %d)", seq, after)
	}
	if _, err := s.RevokeGrant(ctx, "nope", first); !errors.Is(err, ErrNoGrant) {
		t.Fatalf("RevokeGrant(unknown) = %v, want ErrNoGrant", err)
	}
}

func TestLiveGrantsExcludesRevokedAndExpired(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	now := grantAt.Add(30 * time.Minute)
	open := newGrant("a-open", "acct", "app", 1)
	t0 := mustCreateGrant(t, s, open)
	t1 := tokenAt("a-open", 1, grantAt.Add(time.Minute))
	if err := s.AddToken(ctx, t1, ""); err != nil {
		t.Fatal(err)
	}
	after := grantOpen(newGrant("b-after", "acct", "app", 1), grantAt, now.Add(time.Nanosecond))
	ta := mustCreateGrant(t, s, after)
	mustCreateGrant(t, s, grantOpen(newGrant("c-at", "acct", "app", 1), grantAt, now))
	mustCreateGrant(t, s, newGrant("d-revoked", "acct", "app", 1))
	if _, err := s.RevokeGrant(ctx, "d-revoked", grantAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	live, err := s.LiveGrants(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []GrantState{
		{Grant: open, Tokens: []Token{t0, t1}},
		{Grant: after, Tokens: []Token{ta}},
	}
	if !reflect.DeepEqual(live, want) {
		t.Fatalf("LiveGrants = %+v\nwant %+v", live, want)
	}
}

// ---- usage ----

// usageFixture: grants ga {alice, build}, gb {alice, test}, gc {bob} and
// app-key requests, with charges at testPrice:
//
//	r1 ga 1000 in, 100 out           3,500
//	r2 ga 1000 in (200 cached), 100   3,250
//	r3 gb 2000 in                     5,000
//	r4 gc 1000 out                   10,000
//	r5 app key 400 in, 10 out         1,100
//	r6 app key no_usage, hold 7,000   7,000
func usageFixture(t *testing.T, s *Store) {
	t.Helper()
	fund(t, s, "acct", 100_000_000)
	for _, g := range []struct {
		id     string
		labels Labels
	}{{"ga", Labels{"alice", "build"}}, {"gb", Labels{"alice", "test"}}, {"gc", Labels{Person: "bob"}}} {
		gr := newGrant(g.id, "acct", "app", 50_000_000)
		gr.Labels = g.labels
		mustCreateGrant(t, s, gr)
	}
	at := holdAt.Add(time.Minute)
	for _, r := range []struct {
		id, grant string
		u         Usage
		charge    Micro
	}{
		{"r1", "ga", Usage{Input: 1000, Output: 100}, 3_500},
		{"r2", "ga", Usage{Input: 1000, CachedInput: 200, Output: 100}, 3_250},
		{"r3", "gb", Usage{Input: 2000}, 5_000},
		{"r4", "gc", Usage{Output: 1000}, 10_000},
		{"r5", "", Usage{Input: 400, Output: 10}, 1_100},
	} {
		if st := settleUsageAt(t, s, r.id, "acct", "app", r.grant, 1_000_000, r.u, at); st.Charge != r.charge {
			t.Fatalf("%s charged %d, want %d", r.id, st.Charge, r.charge)
		}
	}
	if st := settleReasonAt(t, s, "r6", "acct", 7_000, ReasonNoUsage, at); st.Charge != 7_000 {
		t.Fatalf("r6 charged %d, want 7000", st.Charge)
	}
}

func TestUsageGroupsByLabel(t *testing.T) {
	s := openStore(t, dbPath(t), OpenOptions{})
	usageFixture(t, s)
	q := UsageQuery{Account: "acct", App: "app", From: holdAt, To: holdAt.Add(24 * time.Hour)}
	q.GroupBy = "person"
	wantUsage(t, mustUsage(t, s, q), []UsageRow{
		{Key: "", Requests: 2, Input: 400, Output: 10, Charge: 8_100},
		{Key: "alice", Requests: 3, Input: 4000, CachedInput: 200, Output: 200, Charge: 11_750},
		{Key: "bob", Requests: 1, Output: 1000, Charge: 10_000},
	})
	q.GroupBy = "task"
	wantUsage(t, mustUsage(t, s, q), []UsageRow{
		{Key: "", Requests: 3, Input: 400, Output: 1010, Charge: 18_100},
		{Key: "build", Requests: 2, Input: 2000, CachedInput: 200, Output: 200, Charge: 6_750},
		{Key: "test", Requests: 1, Input: 2000, Charge: 5_000},
	})
	q.GroupBy = "grant"
	wantUsage(t, mustUsage(t, s, q), []UsageRow{
		{Key: "", Requests: 2, Input: 400, Output: 10, Charge: 8_100},
		{Key: "ga", Requests: 2, Input: 2000, CachedInput: 200, Output: 200, Charge: 6_750},
		{Key: "gb", Requests: 1, Input: 2000, Charge: 5_000},
		{Key: "gc", Requests: 1, Output: 1000, Charge: 10_000},
	})
	for _, by := range []string{"", "label", "app", "person; DROP TABLE grants"} {
		q.GroupBy = by
		if _, err := s.Usage(context.Background(), q); err == nil {
			t.Errorf("GroupBy %q = nil error, want a refusal", by)
		}
	}
}

func TestUsageOnlyCallingApp(t *testing.T) {
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 100_000_000)
	fund(t, s, "acct2", 100_000_000)
	at := holdAt.Add(time.Minute)
	for _, g := range []Grant{newGrant("mine", "acct", "app", 50_000_000),
		newGrant("sibling", "acct", "other", 50_000_000), newGrant("namesake", "acct2", "app", 50_000_000)} {
		g.Labels = Labels{Person: "alice", Task: "t"}
		mustCreateGrant(t, s, g)
	}
	settleUsageAt(t, s, "r-mine", "acct", "app", "mine", 1_000_000, Usage{Input: 1000}, at)
	settleUsageAt(t, s, "r-mine-key", "acct", "app", "", 1_000_000, Usage{Output: 100}, at)
	settleUsageAt(t, s, "r-sibling", "acct", "other", "sibling", 1_000_000, Usage{Input: 3000}, at)
	settleUsageAt(t, s, "r-sibling-key", "acct", "other", "", 1_000_000, Usage{Output: 300}, at)
	settleUsageAt(t, s, "r-namesake", "acct2", "app", "namesake", 1_000_000, Usage{Input: 5000}, at)
	settleUsageAt(t, s, "r-namesake-key", "acct2", "app", "", 1_000_000, Usage{Output: 500}, at)
	q := UsageQuery{Account: "acct", App: "app", From: holdAt, To: holdAt.Add(time.Hour), GroupBy: "grant"}
	wantUsage(t, mustUsage(t, s, q), []UsageRow{
		{Key: "", Requests: 1, Output: 100, Charge: 1_000},
		{Key: "mine", Requests: 1, Input: 1000, Charge: 2_500},
	})
	q.GroupBy = "person"
	wantUsage(t, mustUsage(t, s, q), []UsageRow{
		{Key: "", Requests: 1, Output: 100, Charge: 1_000},
		{Key: "alice", Requests: 1, Input: 1000, Charge: 2_500},
	})
	q = UsageQuery{Account: "acct2", App: "app", From: holdAt, To: holdAt.Add(time.Hour), GroupBy: "task"}
	wantUsage(t, mustUsage(t, s, q), []UsageRow{
		{Key: "", Requests: 1, Output: 500, Charge: 5_000},
		{Key: "t", Requests: 1, Input: 5000, Charge: 12_500},
	})
}

func TestUsageWindowMax35Days(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 100_000_000)
	from := holdAt.Add(time.Hour)
	settleUsageAt(t, s, "before", "acct", "app", "", 1_000_000, Usage{Input: 1}, from.Add(-time.Nanosecond))
	settleUsageAt(t, s, "at-from", "acct", "app", "", 1_000_000, Usage{Input: 10}, from)
	settleUsageAt(t, s, "inside", "acct", "app", "", 1_000_000, Usage{Input: 100}, from.Add(34*24*time.Hour))
	to := from.Add(35 * 24 * time.Hour)
	settleUsageAt(t, s, "at-to", "acct", "app", "", 1_000_000, Usage{Input: 1000}, to)

	q := UsageQuery{Account: "acct", App: "app", From: from, To: to, GroupBy: "grant"}
	wantUsage(t, mustUsage(t, s, q), []UsageRow{{Key: "", Requests: 2, Input: 110, Charge: 275}})

	q.To = to.Add(time.Nanosecond)
	if _, err := s.Usage(ctx, q); !errors.Is(err, ErrUsageWindow) {
		t.Fatalf("35 days and 1 ns = %v, want ErrUsageWindow", err)
	}
	for name, q := range map[string]UsageQuery{
		"from at to":     {Account: "acct", App: "app", From: from, To: from, GroupBy: "grant"},
		"from after to":  {Account: "acct", App: "app", From: to, To: from, GroupBy: "grant"},
		"zero times":     {Account: "acct", App: "app", GroupBy: "grant"},
		"empty account":  {App: "app", From: from, To: to, GroupBy: "grant"},
		"empty app":      {Account: "acct", From: from, To: to, GroupBy: "grant"},
		"empty group by": {Account: "acct", App: "app", From: from, To: to},
	} {
		if _, err := s.Usage(ctx, q); err == nil || errors.Is(err, ErrUsageWindow) {
			t.Errorf("%s: Usage = %v, want a plain refusal", name, err)
		}
	}
}

// ---- retention ----

func TestLabelsNulledAfter90Days(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 100_000_000)
	old := newGrant("old", "acct", "app", 50_000_000)
	old.Labels, old.Models = Labels{Person: "alice", Task: "build"}, []string{"fast"}
	mustCreateGrant(t, s, old)
	st := settleUsageAt(t, s, "r1", "acct", "app", "old", 1_000_000, Usage{Input: 1000, Output: 100}, holdAt.Add(time.Minute))
	limit := old.Deadline.Add(90 * 24 * time.Hour)
	// A grant whose deadline is later keeps its labels throughout.
	young := grantOpen(newGrant("young", "acct", "app", 1), old.Deadline, old.Deadline.Add(time.Hour))
	young.Labels, young.Models = Labels{Person: "bob"}, []string{"smart"}
	mustCreateGrant(t, s, young)

	q := UsageQuery{Account: "acct", App: "app", From: holdAt, To: holdAt.Add(time.Hour)}
	q.GroupBy = "grant"
	byGrant := mustUsage(t, s, q)
	wantUsage(t, byGrant, []UsageRow{{Key: "old", Requests: 1, Input: 1000, Output: 100, Charge: 3_500}})

	sweep := func(now time.Time) SweepCounts {
		t.Helper()
		c, err := s.SweepGrants(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := sweep(limit); c.LabelsNulled != 0 {
		t.Fatalf("at deadline + 90 days: %+v, want no labels nulled", c)
	}
	if g, _ := mustGrant(t, s, "old"); g.Labels != old.Labels || !reflect.DeepEqual(g.Models, old.Models) {
		t.Fatalf("at deadline + 90 days: grant %+v, want labels and models kept", g)
	}
	q.GroupBy = "person"
	wantUsage(t, mustUsage(t, s, q), []UsageRow{{Key: "alice", Requests: 1, Input: 1000, Output: 100, Charge: 3_500}})

	if c := sweep(limit.Add(time.Second)); c != (SweepCounts{LabelsNulled: 1}) {
		t.Fatalf("one second later: %+v, want one grant's labels nulled", c)
	}
	g, _ := mustGrant(t, s, "old")
	if g.Labels != (Labels{}) || g.Models != nil {
		t.Fatalf("after nulling: labels %+v models %v, want none", g.Labels, g.Models)
	}
	if g.Spent != st.Charge || g.Cap != old.Cap {
		t.Fatalf("after nulling: spent %d cap %d, want %d and %d kept", g.Spent, g.Cap, st.Charge, old.Cap)
	}
	if y, _ := mustGrant(t, s, "young"); y.Labels != young.Labels || !reflect.DeepEqual(y.Models, young.Models) {
		t.Fatalf("the younger grant = %+v, want its labels kept", y)
	}
	q.GroupBy = "grant"
	wantUsage(t, mustUsage(t, s, q), byGrant)
	q.GroupBy = "person"
	wantUsage(t, mustUsage(t, s, q), []UsageRow{{Key: "", Requests: 1, Input: 1000, Output: 100, Charge: 3_500}})

	seq := home(t, s).seq
	if c := sweep(limit.Add(2 * time.Second)); c != (SweepCounts{}) {
		t.Fatalf("a sweep with nothing to do = %+v", c)
	}
	if after := home(t, s).seq; after != seq {
		t.Fatalf("an empty sweep committed (write_seq %d -> %d)", seq, after)
	}
}

func TestTokenRowsDeletedAfterGrace(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	t0 := mustCreateGrant(t, s, newGrant("g", "acct", "app", 1))
	t1 := tokenAt("g", 1, grantAt.Add(5*time.Minute))
	if err := s.AddToken(ctx, t1, ""); err != nil {
		t.Fatal(err)
	}
	limit := t0.ExpiresAt.Add(15 * time.Minute)
	c, err := s.SweepGrants(ctx, limit)
	if err != nil || c != (SweepCounts{}) {
		t.Fatalf("at expiry + 15 min: %+v, %v; want nothing deleted", c, err)
	}
	if got := tokenHashes(t, s, "g"); len(got) != 2 {
		t.Fatalf("tokens at expiry + 15 min = %v, want both", got)
	}
	c, err = s.SweepGrants(ctx, limit.Add(time.Second))
	if err != nil || c != (SweepCounts{TokensDeleted: 1}) {
		t.Fatalf("one second later: %+v, %v; want one token deleted", c, err)
	}
	if got := tokenHashes(t, s, "g"); !reflect.DeepEqual(got, []string{t1.Hash}) {
		t.Fatalf("tokens = %v, want only the newer", got)
	}
	if n := countRows(t, s, "grants"); n != 1 {
		t.Fatalf("grants = %d, want the row kept", n)
	}
}

// ---- heartbeat and restore facts ----

func TestHeartbeatFacts(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	now := holdAt.Add(30 * time.Hour)
	day := 24 * time.Hour
	entry := func(n int, account, currency string, amount Micro, at time.Time) CreditEntry {
		e := credit(n, account, currency, amount)
		e.At = at
		return e
	}
	recent := mustApply(t, s, entry(1, "acct", "eur", 10_000_000, now.Add(-day)))
	old := mustApply(t, s, entry(2, "acct", "eur", 5_000_000, now.Add(-91*day)))
	edge := mustApply(t, s, entry(3, "acct", "eur", 1, now.Add(-90*day)))
	refused := mustApply(t, s, entry(4, "acct", "usd", 1_000_000, now.Add(-2*day)))
	oldRefused := mustApply(t, s, entry(5, "acct", "usd", 1_000_000, now.Add(-91*day)))
	other := mustApply(t, s, entry(6, "acct2", "gbp", 3_000_000, now.Add(-time.Hour)))
	if !recent.applied || !old.applied || !edge.applied || refused.refused == "" || oldRefused.refused == "" || !other.applied {
		t.Fatal("credit fixture did not apply as planned")
	}

	// Settlements, each from its own hold on acct.
	settleReasonAt(t, s, "s-no-usage", "acct", 1_000_000, ReasonNoUsage, now.Add(-time.Hour))             // counted
	settleReasonAt(t, s, "s-vendor-error", "acct", 250_000, ReasonVendorError, now.Add(-day+time.Second)) // counted
	settleReasonAt(t, s, "s-idle-old", "acct", 500_000, ReasonIdle, now.Add(-day-time.Second))            // outside 24 h
	settleReasonAt(t, s, "s-restart-zero", "acct", 0, ReasonRestart, now.Add(-time.Hour))                 // charge 0
	settleReasonAt(t, s, "s-release", "acct", 400_000, ReasonSweepRelease, now.Add(-time.Hour))           // a release
	// A release row carrying a charge (no Settle writes one) is still not
	// counted: the count is by reason, not by charge alone.
	rawExec(t, s, `UPDATE settlements SET charge = 1 WHERE request_id = 's-release'`)
	settleUsageAt(t, s, "s-usage", "acct", "app", "", 1_000_000, Usage{Input: 1000, Output: 100}, now.Add(-time.Hour)) // 3,500
	mustHold(t, s, newHold("open", "acct", 2_000_000))

	// Grants at now: one open per account; a revoked one and one at its
	// deadline exactly are not open.
	mustCreateGrant(t, s, grantOpen(newGrant("g-open", "acct", "app", 1), now.Add(-time.Hour), now.Add(time.Hour)))
	mustCreateGrant(t, s, grantOpen(newGrant("g-revoked", "acct", "app", 1), now.Add(-time.Hour), now.Add(time.Hour)))
	if _, err := s.RevokeGrant(ctx, "g-revoked", now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	mustCreateGrant(t, s, grantOpen(newGrant("g-expired", "acct", "app", 1), now.Add(-time.Hour), now))
	mustCreateGrant(t, s, grantOpen(newGrant("g-other", "acct2", "app", 1), now.Add(-time.Hour), now.Add(time.Hour)))

	f, err := s.HeartbeatFacts(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	// 15,000,001 credited, less 1,000,000 + 250,000 + 500,000 + 0 + 0 +
	// 3,500 charged, less the 2,000,000 open hold.
	want := HeartbeatFacts{
		Balances: map[string]Balance{
			"acct":  {Currency: "eur", Available: 11_246_501},
			"acct2": {Currency: "gbp", Available: 3_000_000},
		},
		CreditsApplied: map[string][]string{
			"acct":  {creditID(1), creditID(3)},
			"acct2": {creditID(6)},
		},
		CreditsRefused:       map[string][]string{"acct": {creditID(4)}},
		OpenGrants:           map[string]int{"acct": 1, "acct2": 1},
		AtHoldSettlements24h: 2,
	}
	if !reflect.DeepEqual(f, want) {
		t.Fatalf("HeartbeatFacts =\n %+v\nwant\n %+v", f, want)
	}
	if b, _, err := s.Available(ctx, "acct"); err != nil || b != want.Balances["acct"] {
		t.Fatalf("Available = %+v, %v; want the heartbeat's balance", b, err)
	}

	// An empty database reports empty maps, never nil.
	empty := openStore(t, dbPath(t), OpenOptions{})
	f, err = empty.HeartbeatFacts(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if f.Balances == nil || f.CreditsApplied == nil || f.CreditsRefused == nil || f.OpenGrants == nil ||
		len(f.Balances)+len(f.CreditsApplied)+len(f.CreditsRefused)+len(f.OpenGrants)+f.AtHoldSettlements24h != 0 {
		t.Fatalf("empty HeartbeatFacts = %+v, want empty non-nil maps", f)
	}
}

func TestRestoreFacts(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	f, err := s.RestoreFacts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := (RestoreFacts{Balances: map[string]Balance{}, CreditsApplied: map[string][]string{}}); !reflect.DeepEqual(f, want) {
		t.Fatalf("empty RestoreFacts = %+v, want %+v", f, want)
	}

	ancient := credit(1, "acct", "eur", 10_000_000)
	ancient.At = holdAt.Add(-400 * 24 * time.Hour)
	mustApply(t, s, ancient)
	mustApply(t, s, credit(2, "acct", "eur", 5_000_000))
	if r := mustApply(t, s, credit(3, "acct", "usd", 1)); r.refused == "" {
		t.Fatal("the usd entry was not refused")
	}
	mustApply(t, s, credit(4, "acct2", "gbp", 2_000_000))
	last := holdAt.Add(2 * time.Hour)
	settleReasonAt(t, s, "late", "acct", 1_000_000, ReasonMaxStream, last)
	settleReasonAt(t, s, "early", "acct", 500_000, ReasonIdle, last.Add(-time.Hour))
	mustHold(t, s, newHold("open", "acct", 3_000_000))
	if err := s.RecordRevision(ctx, 7); err != nil {
		t.Fatal(err)
	}
	want := RestoreFacts{
		LastSettlementAt: last,
		Balances: map[string]Balance{
			"acct":  {Currency: "eur", Available: 15_000_000 - 1_500_000 - 3_000_000},
			"acct2": {Currency: "gbp", Available: 2_000_000},
		},
		CreditsApplied: map[string][]string{
			"acct":  {creditID(1), creditID(2)},
			"acct2": {creditID(4)},
		},
		SeenRevision: 7,
	}
	f, err = s.RestoreFacts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f, want) {
		t.Fatalf("RestoreFacts =\n %+v\nwant\n %+v", f, want)
	}
	// Read while restore-pending: that is when the operator needs it.
	if err := s.SetRestorePending(ctx); err != nil {
		t.Fatal(err)
	}
	if f, err = s.RestoreFacts(ctx); err != nil || !reflect.DeepEqual(f, want) {
		t.Fatalf("RestoreFacts while pending = %+v, %v; want %+v", f, err, want)
	}
	if _, err := s.HeartbeatFacts(ctx, last); err != nil {
		t.Fatalf("HeartbeatFacts while pending = %v, want a read", err)
	}
}

// TestHotQueriesUseIndexes: the queries that run per mint, per recovery,
// per heartbeat tick or per sweep tick, over grants and settlements (never pruned), read an
// index, never a whole table, on the single connection every hold and
// settlement waits for.
func TestHotQueriesUseIndexes(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	// want is the index search each query must make: an equality or range
	// on an index that holds only what the query can return, so its cost
	// does not grow with every grant or settlement ever written.
	for name, q := range map[string]struct {
		sql  string
		args []any
		want string
	}{
		"CreateGrant open count":  {qOpenGrantsOfApp, []any{"acct", "app", 0}, "INDEX grants_open (account=? AND app=? AND deadline>?)"},
		"LiveGrants":              {qLiveGrants, []any{0}, "INDEX grants_deadline (deadline>?)"},
		"heartbeat open grants":   {qOpenGrantsByAccount, []any{0}, "INDEX grants_deadline (deadline>?)"},
		"heartbeat at-hold count": {qChargedByReasonSince, []any{0}, "INDEX settlements_settled (settled_at>?)"},
		"restore last settlement": {qLastSettlement, nil, "INDEX settlements_settled"},
		"sweep token delete":      {qDeleteExpiredTokens, []any{0}, "INDEX grant_tokens_expires (expires_at<?)"},
		"sweep label nulling":     {qNullOldLabels, []any{0}, "INDEX grants_labelled (deadline<?)"},
	} {
		rows, err := s.db.QueryContext(ctx, `EXPLAIN QUERY PLAN `+q.sql, q.args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		if len(plan) == 0 {
			t.Fatalf("%s: empty plan", name)
		}
		searched := false
		for _, d := range plan {
			// SQLite names a table by its alias, so any SCAN is a full scan
			// (of a table or a whole index) of grants (g), settlements or
			// grant_tokens (t).
			if strings.HasPrefix(d, "SCAN ") {
				t.Errorf("%s: plan %q has a full scan", name, plan)
			}
			if strings.HasPrefix(d, "SEARCH ") && strings.Contains(d, q.want) {
				searched = true
			}
		}
		if !searched {
			t.Errorf("%s: plan %q does not search %s", name, plan, q.want)
		}
	}
}
