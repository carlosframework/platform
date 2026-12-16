package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// The create protocol and its recovery (lifetimes_create.go,
// lifetimes_recovery.go), driven through the real server, store and doors
// of a claims-off console with lifetimes on, over a bucket that can fail,
// pause or record any call.

// ---- fixtures -------------------------------------------------------------

// ltStore wraps the fixture's bucket: every call is recorded, and hook (when
// set) runs before it; a non-nil error fails the call without running it.
// after runs once a call returns.
type ltStore struct {
	release.Store
	mu    sync.Mutex
	ops   []string
	hook  func(op, key string) error
	after func(op, key string, err error)
}

func (s *ltStore) do(op, key string) error {
	s.mu.Lock()
	s.ops = append(s.ops, op+" "+key)
	h := s.hook
	s.mu.Unlock()
	if h != nil {
		return h(op, key)
	}
	return nil
}

func (s *ltStore) done(op, key string, err error) {
	s.mu.Lock()
	a := s.after
	s.mu.Unlock()
	if a != nil {
		a(op, key, err)
	}
}

func (s *ltStore) setHook(h func(op, key string) error) {
	s.mu.Lock()
	s.hook = h
	s.mu.Unlock()
}

func (s *ltStore) setAfter(a func(op, key string, err error)) {
	s.mu.Lock()
	s.after = a
	s.mu.Unlock()
}

func (s *ltStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := s.do("get", key); err != nil {
		return nil, "", err
	}
	b, e, err := s.Store.Get(ctx, key)
	s.done("get", key, err)
	return b, e, err
}

func (s *ltStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if err := s.do("put", key); err != nil {
		return "", err
	}
	e, err := s.Store.Put(ctx, key, body, ifMatch)
	s.done("put", key, err)
	return e, err
}

func (s *ltStore) Delete(ctx context.Context, key string) error {
	if err := s.do("delete", key); err != nil {
		return err
	}
	err := s.Store.Delete(ctx, key)
	s.done("delete", key, err)
	return err
}

func (s *ltStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	if err := s.do("delete-if-match", key); err != nil {
		return err
	}
	err := release.DeleteIfMatch(ctx, s.Store, key, etag)
	s.done("delete-if-match", key, err)
	return err
}

// opsOf is every recorded call on key, in order.
func (s *ltStore) opsOf(key string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, op := range s.ops {
		if strings.HasSuffix(op, " "+key) {
			out = append(out, strings.TrimSuffix(op, " "+key))
		}
	}
	return out
}

// index is where op first appears in the log, or -1.
func (s *ltStore) index(op string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, o := range s.ops {
		if o == op {
			return i
		}
	}
	return -1
}

var errBucketDown = errors.New("the bucket did not answer")

// failNth fails the nth (1-based) call of op on key, every later one too
// when sticky.
func failNth(op, key string, nth int32, sticky bool) func(string, string) error {
	var n atomic.Int32
	return func(o, k string) error {
		if o != op || k != key {
			return nil
		}
		got := n.Add(1)
		if got == nth || (sticky && got > nth) {
			return errBucketDown
		}
		return nil
	}
}

// pauseNth holds the nth call of op on key until released.
type pauseGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newPauseGate() *pauseGate {
	return &pauseGate{entered: make(chan struct{}), release: make(chan struct{})}
}

func (p *pauseGate) open() { p.once.Do(func() { close(p.release) }) }

func pauseNth(t *testing.T, op, key string, nth int32) (*pauseGate, func(string, string) error) {
	t.Helper()
	p := newPauseGate()
	t.Cleanup(p.open)
	var n atomic.Int32
	return p, func(o, k string) error {
		if o != op || k != key || n.Add(1) != nth {
			return nil
		}
		close(p.entered)
		select {
		case <-p.release:
			return nil
		case <-time.After(10 * time.Second):
			t.Errorf("timed out releasing paused %s on %s", op, key)
			return errors.New("paused bucket operation timed out")
		}
	}
}

// chain runs hooks in order; the first error wins.
func chain(hooks ...func(string, string) error) func(string, string) error {
	return func(op, key string) error {
		for _, h := range hooks {
			if err := h(op, key); err != nil {
				return err
			}
		}
		return nil
	}
}

// ltOn is a claims-off console with lifetimes on: account bab, app shop on
// shop.example.com, a member's token, and its bucket behind an ltStore.
type ltOn struct {
	lifetimesFx
	bucket *ltStore
}

func newLtOn(t *testing.T) ltOn {
	t.Helper()
	l := newLifetimesFx(t)
	bucket := &ltStore{Store: l.fx.rel}
	l.fx.srv.cfg.Releases = bucket
	turnLifetimesOn(t, l.fx.srv, l.clock)
	return ltOn{lifetimesFx: l, bucket: bucket}
}

// turnLifetimesOn writes the cutover marker and lets the settle pass.
func turnLifetimesOn(t *testing.T, srv *Server, clock *lifetimesClock) {
	t.Helper()
	ctx := context.Background()
	body, _ := json.Marshal(cutoverMarker{At: clock.Now(), By: "paul@keymail.dev"})
	if _, err := srv.cfg.Releases.Put(ctx, lifetimesCutoverKey, body, ""); err != nil && !errors.Is(err, release.ErrCASConflict) {
		t.Fatal(err)
	}
	srv.lifetimesWatchOnce(ctx)
	clock.Advance(lifetimeSettle)
	srv.lifetimesWatchOnce(ctx)
	if !srv.lifetimesOn() {
		t.Fatalf("lifetimes are %s, want on", srv.cutover.status().State)
	}
}

// restart is a second console process over the same SQLite and bucket: it
// shares no memory with the first (no locks, no in-flight state) and turns
// lifetimes on from its own start.
func (l ltOn) restart(t *testing.T) *Server {
	t.Helper()
	var path string
	if err := l.fx.st.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv, err := NewServer(l.fx.srv.cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	witnessServer(t, l.fx.rel, srv) // its deletion notes count too (#415)
	ctx := context.Background()
	srv.lifetimesWatchOnce(ctx)
	l.clock.Advance(lifetimeSettle)
	srv.lifetimesWatchOnce(ctx)
	if !srv.lifetimesOn() {
		t.Fatalf("the restarted console is %s, want on", srv.cutover.status().State)
	}
	return srv
}

// recover runs one recovery pass on srv as its worker does.
func recoverOn(t *testing.T, srv *Server) {
	t.Helper()
	if !srv.lifetimeRecoveryIteration(context.Background()) {
		t.Fatal("the recovery pass did not run with lifetimes on")
	}
}

// onCtx is a unit of record work admitted on srv, for the cores the doors
// call.
func onCtx(t *testing.T, srv *Server) context.Context {
	t.Helper()
	u, ok, why := srv.lifetimesAdmit(context.Background(), true)
	if !ok || u.mode != cutoverOn {
		t.Fatalf("admitted %v %q, want a unit on", ok, why)
	}
	t.Cleanup(u.done)
	return context.WithValue(srv.recordCtx(context.Background(), u), admittedUnitKey{}, u)
}

func (l ltOn) create(t *testing.T, host string) (int, string) {
	t.Helper()
	code, _, body := rawReq(t, http.MethodPost, instancesURL(l.fx, "bab", ltApp), l.member, `{"host":"`+host+`"}`)
	return code, body
}

func recKey(app, host string) string { return provision.RecordKey("bab", app, host) }

func slotOf(t *testing.T, st release.Store, host string) (*provision.HostIncarnation, string) {
	t.Helper()
	slot, etag, err := provision.ReadHostIncarnation(context.Background(), st, host)
	if err != nil {
		t.Fatalf("slot of %s: %v", host, err)
	}
	return slot, etag
}

// rawOf is the record body under bab/app/host and its ETag; nil when absent.
func rawOf(t *testing.T, st release.Store, app, host string) ([]byte, string) {
	t.Helper()
	b, e, err := st.Get(context.Background(), recKey(app, host))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return b, e
}

func decodeRec(t *testing.T, raw []byte) provision.Record {
	t.Helper()
	rec, err := provision.DecodeRecord(raw)
	if err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return rec
}

type allocRow struct {
	OpID, App, State string
	Incarnation      int64
	Pred, Stale      string
}

func allocRows(t *testing.T, st *Store, host string) []allocRow {
	t.Helper()
	rows, err := st.db.Query(`SELECT op_id, app, state, incarnation, predecessor_etag, stale_etag FROM host_allocations WHERE host = ? ORDER BY rowid`, host)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []allocRow
	for rows.Next() {
		var a allocRow
		if err := rows.Scan(&a.OpID, &a.App, &a.State, &a.Incarnation, &a.Pred, &a.Stale); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

type retireRow struct {
	OpID, Kind, App, State, Cancels, SlotETag string
	Incarnation                               int64
}

func retireRows(t *testing.T, st *Store, host string) []retireRow {
	t.Helper()
	rows, err := st.db.Query(`SELECT op_id, kind, app, state, cancels, slot_etag, incarnation FROM record_retirements WHERE host = ? ORDER BY rowid`, host)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []retireRow
	for rows.Next() {
		var r retireRow
		if err := rows.Scan(&r.OpID, &r.Kind, &r.App, &r.State, &r.Cancels, &r.SlotETag, &r.Incarnation); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// oneAlloc is the host's only allocation row, required in state.
func oneAlloc(t *testing.T, st *Store, host, state string) allocRow {
	t.Helper()
	rows := allocRows(t, st, host)
	if len(rows) != 1 || rows[0].State != state {
		t.Fatalf("allocations of %s = %+v, want one %s", host, rows, state)
	}
	return rows[0]
}

// requireServing: a record of shop at host at incarnation n, record_seq
// present, under the live slot {n, this key, "create " + op}.
func requireServing(t *testing.T, st release.Store, app, host string, n uint64, op string) provision.Record {
	t.Helper()
	raw, _ := rawOf(t, st, app, host)
	if raw == nil {
		t.Fatalf("no record of %s/%s", app, host)
	}
	rec := decodeRec(t, raw)
	if rec.Incarnation != n || rec.RecordSeq == 0 || rec.Retired {
		t.Fatalf("record = %s, want incarnation %d with a record_seq", raw, n)
	}
	slot, _ := slotOf(t, st, host)
	want := provision.HostIncarnation{Incarnation: n, State: provision.SlotLive, Account: "bab", App: app, Intent: "create " + op}
	if slot == nil || (op != "" && *slot != want) || slot.Incarnation != n || slot.State != provision.SlotLive || slot.App != app {
		t.Fatalf("slot = %+v, want %+v", slot, want)
	}
	return rec
}

// sqlFail makes every move of host_allocations to committed fail until the
// returned func drops the trigger.
func sqlFailCommit(t *testing.T, st *Store) func() {
	t.Helper()
	if _, err := st.db.Exec(`CREATE TRIGGER lt_fail_commit BEFORE UPDATE OF state ON host_allocations WHEN NEW.state = 'committed'
BEGIN SELECT RAISE(ABORT, 'test: the commit is refused'); END`); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	drop := func() {
		once.Do(func() {
			if _, err := st.db.Exec(`DROP TRIGGER lt_fail_commit`); err != nil {
				t.Fatal(err)
			}
		})
	}
	return drop
}

// legacyBody writes a fieldless record of app at host straight to the
// bucket, as main's create does.
func legacyBody(t *testing.T, st release.Store, app, host, channel string) string {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: app,
		Account: "bab", Channel: channel, CreatedAt: time.Now().UTC()}
	body, _ := json.Marshal(rec)
	etag, err := st.Put(context.Background(), recKey(app, host), body, "")
	if err != nil {
		t.Fatal(err)
	}
	return etag
}

func writeSlot(t *testing.T, st release.Store, host string, slot provision.HostIncarnation) string {
	t.Helper()
	_, cur, err := provision.ReadHostIncarnation(context.Background(), st, host)
	if err != nil {
		t.Fatal(err)
	}
	etag, err := provision.WriteHostIncarnation(context.Background(), st, host, slot, cur)
	if err != nil {
		t.Fatal(err)
	}
	return etag
}

// ---- the create -------------------------------------------------------------

func TestCreateAllocatesSlotThenRecord(t *testing.T) {
	l := newLtOn(t)
	code, body := l.create(t, ltOne)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	a := oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	if a.Incarnation != 1 || a.Pred != "" || a.Stale != "" {
		t.Fatalf("allocation = %+v, want incarnation 1 with no predecessor", a)
	}
	rec := requireServing(t, l.fx.rel, ltApp, ltOne, 1, a.OpID)
	if rec.RecordSeq != 1 {
		t.Fatalf("record_seq = %d, want 1", rec.RecordSeq)
	}
	slotPut := l.bucket.index("put " + provision.HostIncarnationKey(ltOne))
	recPut := l.bucket.index("put " + recKey(ltApp, ltOne))
	if slotPut < 0 || recPut < 0 || slotPut > recPut {
		t.Fatalf("slot put at %d, record put at %d: want the slot first", slotPut, recPut)
	}
	var out map[string]any
	_ = json.Unmarshal([]byte(body), &out)
	if out["incarnation"] != float64(1) || out["record_seq"] != float64(1) {
		t.Fatalf("201 body = %s, want the record as written", body)
	}
}

func TestCreatedRecordsCarryARecordSeq(t *testing.T) {
	l := newLtOn(t)
	for i, host := range []string{ltOne, ltOld} {
		if code, body := l.create(t, host); code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", host, code, body)
		}
		raw, _ := rawOf(t, l.fx.rel, ltApp, host)
		if !bytes.Contains(raw, []byte(`"record_seq":1`)) || !bytes.Contains(raw, []byte(`"incarnation":1`)) {
			t.Fatalf("record %d = %s, want incarnation 1 and record_seq 1", i, raw)
		}
	}
}

func TestEveryClaimsOffWriteAdvancesTheSequence(t *testing.T) {
	l := newLtOn(t)
	legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	_, e0 := rawOf(t, l.fx.rel, ltApp, ltOne)
	ctx := onCtx(t, l.fx.srv)
	etags := []string{e0}
	for _, region := range []string{"uk", "", "uk"} {
		if err := provision.SetRecordRegion(ctx, l.fx.srv.cfg.Releases, "bab", ltApp, ltOne, region); err != nil {
			t.Fatal(err)
		}
		_, e := rawOf(t, l.fx.rel, ltApp, ltOne)
		etags = append(etags, e)
	}
	raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
	if rec := decodeRec(t, raw); rec.RecordSeq != 3 {
		t.Fatalf("record_seq = %d after three judged writes of a legacy record, want 3 (introduced, then advanced)", rec.RecordSeq)
	}
	seen := map[string]bool{}
	for _, e := range etags {
		if seen[e] {
			t.Fatalf("etags %v: the region A→B→A writes repeat an ETag", etags)
		}
		seen[e] = true
	}
}

func TestCreateAfterRetirementGetsNextIncarnation(t *testing.T) {
	l := newLtOn(t)
	pred := writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 1, State: provision.SlotRetired, Account: "bab", App: ltApp, Intent: "retire x"})
	if code, body := l.create(t, ltOne); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	a := oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	if a.Incarnation != 2 || a.Pred != pred {
		t.Fatalf("allocation = %+v, want incarnation 2 replacing the retired slot %s", a, pred)
	}
	requireServing(t, l.fx.rel, ltApp, ltOne, 2, a.OpID)

	// The console's own counter wins over a lower slot: an earlier
	// allocation of the hostname at 5 makes the next one 6.
	if err := l.fx.st.BeginAllocation(Allocation{OpID: "earlier", Account: "bab", App: ltApp, Host: ltOld, Incarnation: 5, Body: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := l.fx.st.SetAllocationState("earlier", lifetimeCommitted); err != nil {
		t.Fatal(err)
	}
	writeSlot(t, l.fx.rel, ltOld, provision.HostIncarnation{Incarnation: 1, State: provision.SlotRetired, Account: "bab", App: ltApp})
	if code, body := l.create(t, ltOld); code != http.StatusCreated {
		t.Fatalf("create %s = %d %s", ltOld, code, body)
	}
	requireServing(t, l.fx.rel, ltApp, ltOld, 6, "")
}

func TestCreateReplacesStaleRecord(t *testing.T) {
	l := newLtOn(t)
	retiredSlot(t, l.fx.rel, ltOne)
	stale := legacyBody(t, l.fx.rel, ltApp, ltOne, "edge") // an old console's late create
	if code, body := l.create(t, ltOne); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	a := oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	if a.Stale != stale {
		t.Fatalf("allocation stale etag = %q, want the legacy body's %q", a.Stale, stale)
	}
	rec := requireServing(t, l.fx.rel, ltApp, ltOne, 2, a.OpID)
	if rec.Channel != "stable" {
		t.Fatalf("record = %+v, want the new create's, not the legacy body", rec)
	}
	if ops := l.bucket.opsOf(recKey(ltApp, ltOne)); strings.Join(ops, ",") == "" || !contains(ops, "delete-if-match") {
		t.Fatalf("record ops = %v, want the stale body deleted on its ETag", ops)
	}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func TestCreateOfALiveInstanceIsTheExistingConflict(t *testing.T) {
	l := newLtOn(t)
	if code, body := l.create(t, ltOne); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	_, slotETag := slotOf(t, l.fx.rel, ltOne)
	_, recETag := rawOf(t, l.fx.rel, ltApp, ltOne)
	code, body := l.create(t, ltOne)
	if code != http.StatusConflict || ltErr(body) != "instance "+ltOne+" already exists" {
		t.Fatalf("second create = %d %s, want the existing 409", code, body)
	}
	if _, e := slotOf(t, l.fx.rel, ltOne); e != slotETag {
		t.Fatal("the refused create touched the slot")
	}
	if _, e := rawOf(t, l.fx.rel, ltApp, ltOne); e != recETag {
		t.Fatal("the refused create touched the record")
	}
	if rows := allocRows(t, l.fx.st, ltOne); len(rows) != 1 {
		t.Fatalf("allocations = %+v, want only the first", rows)
	}
}

func TestCreateRefusesWhileAnOperationIsPending(t *testing.T) {
	for name, begin := range map[string]func(st *Store) error{
		"an allocation": func(st *Store) error {
			return st.BeginAllocation(Allocation{OpID: "other", Account: "bab", App: ltApp, Host: ltOne, Incarnation: 1, Body: []byte(`{}`)})
		},
		"a retirement": func(st *Store) error {
			return st.BeginRetirement(Retirement{OpID: "other", Kind: retireOrphan, Account: "bab", App: ltApp, Host: ltOne, Incarnation: 1})
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLtOn(t)
			if err := begin(l.fx.st); err != nil {
				t.Fatal(err)
			}
			before := cutoverBucket(t, l.fx.rel)
			code, body := l.create(t, ltOne)
			if code != http.StatusConflict || ltErr(body) != msgLifetimeSettling {
				t.Fatalf("create = %d %s, want 409 settling", code, body)
			}
			if after := cutoverBucket(t, l.fx.rel); len(after) != len(before) {
				t.Fatalf("the refused create wrote to the bucket: %v", after)
			}
		})
	}
}

func TestCreateRefusesALiveSlotOfAnotherApp(t *testing.T) {
	ctx := context.Background()
	t.Run("another app of the account", func(t *testing.T) {
		l := newLtOn(t)
		writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: "web", Intent: "create x"})
		body, _ := json.Marshal(provision.Record{Schema: 1, Host: ltOne, App: "web", Account: "bab", Channel: "stable", Incarnation: 1, CreatedAt: time.Now().UTC()})
		if _, err := l.fx.rel.Put(ctx, recKey("web", ltOne), body, ""); err != nil {
			t.Fatal(err)
		}
		_, slotETag := slotOf(t, l.fx.rel, ltOne)
		// The door's own pre-lock check does not list web (no apps row);
		// the slot is what refuses it.
		code, out := l.create(t, ltOne)
		if code != http.StatusConflict || ltErr(out) != hostHeldSentence(ltOne, &apexHold{Holder: "web"}) {
			t.Fatalf("create = %d %s, want 409 held by web", code, out)
		}
		if _, e := slotOf(t, l.fx.rel, ltOne); e != slotETag || len(allocRows(t, l.fx.st, ltOne)) != 0 {
			t.Fatal("the refused create wrote the slot or an allocation")
		}
	})
	t.Run("an app of another account", func(t *testing.T) {
		l := newLtOn(t)
		writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 3, State: provision.SlotLive, Account: "acme", App: "web", Intent: "create x"})
		body, _ := json.Marshal(provision.Record{Schema: 1, Host: ltOne, App: "web", Account: "acme", Channel: "stable", Incarnation: 3, CreatedAt: time.Now().UTC()})
		if _, err := l.fx.rel.Put(ctx, provision.RecordKey("acme", "web", ltOne), body, ""); err != nil {
			t.Fatal(err)
		}
		code, out := l.create(t, ltOne)
		if code != http.StatusConflict || ltErr(out) != hostHeldSentence(ltOne, &apexHold{Holder: "web", OtherAccount: "acme"}) {
			t.Fatalf("create = %d %s, want 409 routed for acme", code, out)
		}
	})
	// A present body of any verdict under another owner's live slot is not
	// an orphan: only an absent record is (final review F2). The create is
	// refused and touches nothing.
	for name, body := range map[string][]byte{
		"a malformed record of another account": []byte("{not a record"),
		"a stale-looking record of another account": func() []byte {
			b, _ := json.Marshal(provision.Record{Schema: 1, Host: ltOne, App: "web", Account: "acme", Channel: "stable", Incarnation: 2, CreatedAt: time.Now().UTC()})
			return b
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			l := newLtOn(t)
			writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 3, State: provision.SlotLive, Account: "acme", App: "web", Intent: "create x"})
			key := provision.RecordKey("acme", "web", ltOne)
			if _, err := l.fx.rel.Put(ctx, key, body, ""); err != nil {
				t.Fatal(err)
			}
			_, recETag, err := l.fx.rel.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			_, slotETag := slotOf(t, l.fx.rel, ltOne)
			bucket := cutoverBucket(t, l.fx.rel)
			code, out := l.create(t, ltOne)
			if code != http.StatusConflict || ltErr(out) != hostHeldSentence(ltOne, &apexHold{Holder: "web", OtherAccount: "acme"}) {
				t.Fatalf("create = %d %s, want 409 routed for acme", code, out)
			}
			got, gotETag, err := l.fx.rel.Get(ctx, key)
			if err != nil || !bytes.Equal(got, body) || gotETag != recETag {
				t.Fatalf("acme's record after the refusal = %q %s (%v), want its bytes on %s", got, gotETag, err, recETag)
			}
			if _, e := slotOf(t, l.fx.rel, ltOne); e != slotETag {
				t.Fatal("the refused create wrote the slot")
			}
			if n, a := len(retireRows(t, l.fx.st, ltOne)), len(allocRows(t, l.fx.st, ltOne)); n != 0 || a != 0 {
				t.Fatalf("the refused create left %d retirement and %d allocation rows", n, a)
			}
			after := cutoverBucket(t, l.fx.rel)
			for k, e := range bucket {
				if after[k] != e {
					t.Fatalf("the refused create changed %s", k)
				}
			}
			if len(after) != len(bucket) {
				t.Fatalf("the refused create changed the bucket: %d keys, was %d", len(after), len(bucket))
			}
		})
	}
}

func TestCreateReclaimsAnOrphanSlot(t *testing.T) {
	ctx := context.Background()
	l := newLtOn(t)
	// A live slot of web with no record of web (a lost allocation row), and
	// a stale body under shop from shop's earlier, retired lifetime.
	orphan := writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 4, State: provision.SlotLive, Account: "bab", App: "web", Intent: "create lost"})
	code, body := l.create(t, ltOne)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	rets := retireRows(t, l.fx.st, ltOne)
	if len(rets) != 1 || rets[0].Kind != retireOrphan || rets[0].State != lifetimeCommitted || rets[0].SlotETag != orphan || rets[0].App != "web" {
		t.Fatalf("retirements = %+v, want one committed orphan of web's slot", rets)
	}
	a := oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	requireServing(t, l.fx.rel, ltApp, ltOne, 5, a.OpID)

	// A stale body under the retired slot's previous owner is removed by the
	// next create under another key.
	m := newLtOn(t)
	writeSlot(t, m.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 2, State: provision.SlotRetired, Account: "bab", App: "web", Intent: "retire y"})
	webBody, _ := json.Marshal(provision.Record{Schema: 1, Host: ltOne, App: "web", Account: "bab", Channel: "stable", Incarnation: 2, CreatedAt: time.Now().UTC()})
	if _, err := m.fx.rel.Put(ctx, recKey("web", ltOne), webBody, ""); err != nil {
		t.Fatal(err)
	}
	if code, body := m.create(t, ltOne); code != http.StatusCreated {
		t.Fatalf("create over a stale body of web = %d %s", code, body)
	}
	if raw, _ := rawOf(t, m.fx.rel, "web", ltOne); raw != nil {
		t.Fatalf("web's stale body survived the create: %s", raw)
	}
	requireServing(t, m.fx.rel, ltApp, ltOne, 3, "")
}

func TestCreateRefusesWhenTheAccountIsUnknown(t *testing.T) {
	l := newLtOn(t)
	before := cutoverBucket(t, l.fx.rel)
	rec := provision.Record{Schema: 1, Host: ltOne, App: ltApp, Account: "nobody", Channel: "stable", CreatedAt: time.Now().UTC()}
	_, err := l.fx.srv.createRecordWithLifetime(onCtx(t, l.fx.srv), testSigninHold(l.fx.srv), rec, "")
	if err == nil || errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("create for an unknown account = %v, want a read error", err)
	}
	if _, ok := lifetimeCreateRefusal(ltOne, err, msgLifetimeCreatePending); ok {
		t.Fatalf("an unknown account is %v, want an ordinary read error (the door's 502)", err)
	}
	if after := cutoverBucket(t, l.fx.rel); len(after) != len(before) || len(allocRows(t, l.fx.st, ltOne)) != 0 {
		t.Fatal("the refused create persisted something")
	}
}

func TestTwoAppsCreatingOneHostnameSerialise(t *testing.T) {
	l := newLtOn(t)
	if err := l.fx.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	bob := cliToken(t, l.fx, "bob@keymail.dev", "code-host-lock-bob")
	if _, err := l.fx.st.CreateAppIn(42, "shop2", "bob@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(context.Background(), l.fx.rel, "cdef", "shop2", provision.Manifest{Schema: 1, App: "shop2", Domain: "shop.example.com", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	gate, hook := pauseNth(t, "put", provision.HostIncarnationKey(ltOne), 1)
	l.bucket.setHook(hook)

	first := make(chan int, 1)
	go func() { code, _ := l.create(t, ltOne); first <- code }()
	waitForSignal(t, gate.entered, "shop's slot write")
	second := make(chan string, 1)
	go func() {
		code, _, body := rawReq(t, http.MethodPost, instancesURL(l.fx, "cdef", "shop2"), bob, `{"host":"`+ltOne+`"}`)
		second <- fmt.Sprintf("%d %s", code, ltErr(body))
	}()
	// Different accounts reach the shared hostname lock independently.
	waitForWaiter(t, &l.fx.srv.hostLocks, ltOne)
	select {
	case got := <-second:
		t.Fatalf("shop2's create answered %s while shop held the hostname lock", got)
	default:
	}
	gate.open()
	if code := <-first; code != http.StatusCreated {
		t.Fatalf("shop's create = %d", code)
	}
	if got, want := <-second, fmt.Sprintf("%d %s", http.StatusConflict, hostHeldSentence(ltOne, &apexHold{Holder: ltApp, OtherAccount: l.fx.sqid})); got != want {
		t.Fatalf("shop2's create = %q, want %q", got, want)
	}
	if rows := allocRows(t, l.fx.st, ltOne); len(rows) != 1 || rows[0].App != ltApp {
		t.Fatalf("allocations = %+v, want only shop's", rows)
	}
}

func TestExhaustionIsRefusedBeforeAnyWrite(t *testing.T) {
	ctx := context.Background()
	t.Run("an allocation at the top", func(t *testing.T) {
		l := newLtOn(t)
		if err := l.fx.st.BeginAllocation(Allocation{OpID: "top", Account: "bab", App: ltApp, Host: ltOne, Incarnation: math.MaxInt64, Body: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
		if err := l.fx.st.SetAllocationState("top", lifetimeVoid); err != nil {
			t.Fatal(err)
		}
		// void does not count: a committed one does.
		if err := l.fx.st.BeginAllocation(Allocation{OpID: "top2", Account: "bab", App: ltApp, Host: ltOne, Incarnation: math.MaxInt64, Body: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
		if err := l.fx.st.SetAllocationState("top2", lifetimeCommitted); err != nil {
			t.Fatal(err)
		}
		rec := provision.Record{Schema: 1, Host: ltOne, App: ltApp, Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()}
		life, _ := l.fx.st.AppLife(OpsAccountID, ltApp)
		_, err := l.fx.srv.createRecordWithLifetime(onCtx(t, l.fx.srv), testSigninHold(l.fx.srv), rec, life.Lifetime)
		if !errors.Is(err, provision.ErrLifetimeExhausted) {
			t.Fatalf("create = %v, want ErrLifetimeExhausted", err)
		}
		if rows := allocRows(t, l.fx.st, ltOne); len(rows) != 2 {
			t.Fatalf("allocations = %+v, want no new row", rows)
		}
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot != nil {
			t.Fatal("the refused create wrote a slot")
		}
		if code, body := l.create(t, ltOne); code != http.StatusInternalServerError || ltErr(body) != msgLifetimeExhausted {
			t.Fatalf("the door = %d %s, want 500 %q", code, body, msgLifetimeExhausted)
		}
	})
	t.Run("a slot above the counter", func(t *testing.T) {
		l := newLtOn(t)
		if _, err := l.fx.rel.Put(ctx, provision.HostIncarnationKey(ltOne),
			[]byte(`{"incarnation":9223372036854775808,"state":"retired","account":"bab","app":"shop"}`), ""); err != nil {
			t.Fatal(err)
		}
		// The door's pre-lock holder check meets the unreadable slot first
		// and answers its own failure; either way nothing is written.
		if code, body := l.create(t, ltOne); code < 500 {
			t.Fatalf("create = %d %s, want a 5xx (unreadable)", code, body)
		}
		if rows := allocRows(t, l.fx.st, ltOne); len(rows) != 0 {
			t.Fatalf("allocations = %+v, want none", rows)
		}
		// And under the locks, the protocol's own classification refuses it.
		life, _ := l.fx.st.AppLife(OpsAccountID, ltApp)
		rec := provision.Record{Schema: 1, Host: ltOne, App: ltApp, Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()}
		if _, err := l.fx.srv.createRecordWithLifetime(onCtx(t, l.fx.srv), testSigninHold(l.fx.srv), rec, life.Lifetime); !errors.Is(err, provision.ErrLifetimeExhausted) {
			t.Fatalf("the protocol = %v, want the unreadable slot's ErrLifetimeExhausted", err)
		}
		if rows := allocRows(t, l.fx.st, ltOne); len(rows) != 0 {
			t.Fatalf("allocations = %+v, want none", rows)
		}
	})
	t.Run("a record above the counter", func(t *testing.T) {
		for _, field := range []string{"incarnation", "move_seq"} {
			l := newLtOn(t)
			body := `{"schema":1,"host":"` + ltOne + `","app":"shop","account":"bab","channel":"stable","` + field + `":9223372036854775808}`
			if _, err := l.fx.rel.Put(ctx, recKey(ltApp, ltOne), []byte(body), ""); err != nil {
				t.Fatal(err)
			}
			if code, out := l.create(t, ltOne); code != http.StatusInternalServerError || ltErr(out) != msgLifetimeExhausted {
				t.Fatalf("%s: create = %d %s, want 500 %q", field, code, out, msgLifetimeExhausted)
			}
			code, _, _ := rawReq(t, http.MethodGet, instancesURL(l.fx, "bab", ltApp)+"/"+ltOne, l.member, "")
			if code != http.StatusBadGateway {
				t.Fatalf("%s: GET = %d, want 502 (unreadable)", field, code)
			}
			if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); string(raw) != body {
				t.Fatalf("%s: the record changed: %s", field, raw)
			}
		}
	})
}

func ltErr(body string) string { return cutoverErrorOf(body) }

// ---- failures after the allocation, and recovery ----------------------------

// pendingCreate makes the create of host fail at the step named, through the
// door, and requires the 502 and a pending allocation.
func (l ltOn) pendingCreate(t *testing.T, host, step string) allocRow {
	t.Helper()
	slotKey, key := provision.HostIncarnationKey(host), recKey(ltApp, host)
	var drop func()
	switch step {
	case "slot":
		l.bucket.setHook(failNth("put", slotKey, 1, false))
	case "stale":
		l.bucket.setHook(failNth("delete-if-match", key, 1, false))
	case "record":
		l.bucket.setHook(failNth("put", key, 1, false))
	case "commit":
		drop = sqlFailCommit(t, l.fx.st)
	default:
		t.Fatalf("no step %q", step)
	}
	code, body := l.create(t, host)
	l.bucket.setHook(nil)
	if drop != nil {
		drop()
	}
	if code != http.StatusBadGateway || ltErr(body) != msgLifetimeCreatePending {
		t.Fatalf("create failing at %s = %d %s, want 502 %q", step, code, body, msgLifetimeCreatePending)
	}
	return oneAlloc(t, l.fx.st, host, lifetimePending)
}

func TestEveryPostAllocationFailureIsPending(t *testing.T) {
	for _, step := range []string{"slot", "stale", "record", "commit"} {
		t.Run(step, func(t *testing.T) {
			l := newLtOn(t)
			if step == "stale" {
				retiredSlot(t, l.fx.rel, ltOne)
				legacyBody(t, l.fx.rel, ltApp, ltOne, "edge")
			}
			a := l.pendingCreate(t, ltOne, step)
			// No retry from the door: a second create is refused while
			// the first is settling.
			if code, body := l.create(t, ltOne); code != http.StatusConflict || ltErr(body) != msgLifetimeSettling {
				t.Fatalf("a create while pending = %d %s, want 409 settling", code, body)
			}
			recoverOn(t, l.fx.srv)
			oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
			requireServing(t, l.fx.rel, ltApp, ltOne, uint64(a.Incarnation), a.OpID)
		})
	}
}

func TestRecoveryWritesTheSlotWhenMissing(t *testing.T) {
	l := newLtOn(t)
	a := l.pendingCreate(t, ltOne, "slot")
	if slot, _ := slotOf(t, l.fx.rel, ltOne); slot != nil {
		t.Fatalf("slot = %+v after a failed slot write", slot)
	}
	recoverOn(t, l.restart(t))
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	requireServing(t, l.fx.rel, ltApp, ltOne, 1, a.OpID)
}

func TestRecoveryContinuesFromAPredecessorSlot(t *testing.T) {
	l := newLtOn(t)
	pred := writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 1, State: provision.SlotRetired, Account: "bab", App: ltApp, Intent: "retire x"})
	a := l.pendingCreate(t, ltOne, "slot")
	if a.Pred != pred || a.Incarnation != 2 {
		t.Fatalf("allocation = %+v, want 2 over %s", a, pred)
	}
	recoverOn(t, l.restart(t))
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	requireServing(t, l.fx.rel, ltApp, ltOne, 2, a.OpID)
}

func TestRecoveryLeavesALandedCreateServing(t *testing.T) {
	l := newLtOn(t)
	a := l.pendingCreate(t, ltOne, "commit")
	raw, etag := rawOf(t, l.fx.rel, ltApp, ltOne)
	if raw == nil {
		t.Fatal("the record did not land before the commit failed")
	}
	recoverOn(t, l.restart(t))
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	requireServing(t, l.fx.rel, ltApp, ltOne, 1, a.OpID)
	if _, now := rawOf(t, l.fx.rel, ltApp, ltOne); now != etag {
		t.Fatal("recovery rewrote a record that had landed")
	}
}

func TestRecoveryRemovesAStaleRecordThenWrites(t *testing.T) {
	l := newLtOn(t)
	retiredSlot(t, l.fx.rel, ltOne)
	first := legacyBody(t, l.fx.rel, ltApp, ltOne, "edge")
	a := l.pendingCreate(t, ltOne, "stale")
	if a.Stale != first {
		t.Fatalf("allocation stale = %q, want %q", a.Stale, first)
	}
	// Another stale body replaces it before recovery (an old console's
	// late write): recovery deletes what is there now, on its own ETag.
	_, cur := rawOf(t, l.fx.rel, ltApp, ltOne)
	body, _ := json.Marshal(provision.Record{Schema: 1, Host: ltOne, App: ltApp, Account: "bab", Channel: "beta", CreatedAt: time.Now().UTC()})
	if _, err := l.fx.rel.Put(context.Background(), recKey(ltApp, ltOne), body, cur); err != nil {
		t.Fatal(err)
	}
	recoverOn(t, l.restart(t))
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	rec := requireServing(t, l.fx.rel, ltApp, ltOne, 2, a.OpID)
	if rec.Channel != "stable" {
		t.Fatalf("record = %+v, want the allocation's body", rec)
	}
}

func TestRecoverySupersedesOnlyOnSuccessorEvidence(t *testing.T) {
	cases := []struct {
		name  string
		slot  func(a allocRow) *provision.HostIncarnation
		state string
	}{
		{"a later incarnation", func(a allocRow) *provision.HostIncarnation {
			return &provision.HostIncarnation{Incarnation: 2, State: provision.SlotLive, Account: "bab", App: "web", Intent: "create y"}
		}, lifetimeSuperseded},
		{"its incarnation under another key", func(a allocRow) *provision.HostIncarnation {
			return &provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: "web", Intent: "create y"}
		}, lifetimeSuperseded},
		{"its incarnation and key with another intent", func(a allocRow) *provision.HostIncarnation {
			return &provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: ltApp, Intent: "create someone-else"}
		}, lifetimeSuperseded},
		{"no slot: the predecessor still", nil, lifetimeCommitted},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newLtOn(t)
			a := l.pendingCreate(t, ltOne, "slot")
			if c.slot != nil {
				writeSlot(t, l.fx.rel, ltOne, *c.slot(a))
			}
			recoverOn(t, l.restart(t))
			oneAlloc(t, l.fx.st, ltOne, c.state)
			if c.state == lifetimeSuperseded {
				if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); raw != nil {
					t.Fatalf("a superseded allocation wrote its record: %s", raw)
				}
			}
		})
	}
	t.Run("an unrelated earlier slot is no successor", func(t *testing.T) {
		l := newLtOn(t)
		pred := writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 1, State: provision.SlotRetired, Account: "bab", App: ltApp, Intent: "retire x"})
		a := l.pendingCreate(t, ltOne, "slot")
		if a.Pred != pred {
			t.Fatal("no predecessor recorded")
		}
		// The slot moved on to another retired state below N: neither the
		// predecessor nor a successor.
		writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 1, State: provision.SlotRetired, Account: "bab", App: ltApp, Intent: "retire z"})
		recoverOn(t, l.restart(t))
		oneAlloc(t, l.fx.st, ltOne, lifetimePending)
	})
}

func TestRecoveryLeavesPendingWhenUnreadable(t *testing.T) {
	t.Run("a failing slot read", func(t *testing.T) {
		l := newLtOn(t)
		l.pendingCreate(t, ltOne, "record")
		l.bucket.setHook(failNth("get", provision.HostIncarnationKey(ltOne), 1, true))
		recoverOn(t, l.fx.srv)
		oneAlloc(t, l.fx.st, ltOne, lifetimePending)
		if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); raw != nil {
			t.Fatal("recovery wrote the record on an unreadable observation")
		}
		l.bucket.setHook(nil)
		recoverOn(t, l.fx.srv)
		oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	})
	t.Run("a malformed slot body", func(t *testing.T) {
		l := newLtOn(t)
		a := l.pendingCreate(t, ltOne, "record")
		_, etag := slotOf(t, l.fx.rel, ltOne)
		if _, err := l.fx.rel.Put(context.Background(), provision.HostIncarnationKey(ltOne), []byte(`{"incarnation":`), etag); err != nil {
			t.Fatal(err)
		}
		recoverOn(t, l.fx.srv)
		oneAlloc(t, l.fx.st, ltOne, lifetimePending)
		if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); raw != nil {
			t.Fatal("recovery wrote the record beside a malformed slot")
		}
		_, bad, _ := l.fx.rel.Get(context.Background(), provision.HostIncarnationKey(ltOne))
		good, _ := json.Marshal(allocationSlot(Allocation{OpID: a.OpID, Account: "bab", App: ltApp, Host: ltOne, Incarnation: 1}))
		if _, err := l.fx.rel.Put(context.Background(), provision.HostIncarnationKey(ltOne), good, bad); err != nil {
			t.Fatal(err)
		}
		recoverOn(t, l.fx.srv)
		oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	})
}

func TestRecoverySurvivesASecondCrash(t *testing.T) {
	l := newLtOn(t)
	a := l.pendingCreate(t, ltOne, "slot")
	// The first recovery writes the slot and dies at the record.
	second := l.restart(t)
	l.bucket.setHook(failNth("put", recKey(ltApp, ltOne), 1, false))
	recoverOn(t, second)
	l.bucket.setHook(nil)
	oneAlloc(t, l.fx.st, ltOne, lifetimePending)
	if slot, _ := slotOf(t, l.fx.rel, ltOne); slot == nil {
		t.Fatal("the first recovery did not write the slot")
	}
	recoverOn(t, l.restart(t))
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	requireServing(t, l.fx.rel, ltApp, ltOne, 1, a.OpID)
}

func TestRecoveryUsesOnlyPersistedState(t *testing.T) {
	l := newLtOn(t)
	a := l.pendingCreate(t, ltOne, "record")
	var body []byte
	if err := l.fx.st.db.QueryRow(`SELECT body FROM host_allocations WHERE op_id = ?`, a.OpID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	// A console that never saw the request: only SQLite and the bucket.
	recoverOn(t, l.restart(t))
	raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
	want, err := provision.AdvanceRecordSequence([]byte(`{}`), body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("record = %s, want the allocation's body with its record_seq: %s", raw, want)
	}
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
}

// ---- late writes ------------------------------------------------------------

func TestRecoveryReplaysCreateAndTheLateWriteIsHarmless(t *testing.T) {
	l := newLtOn(t)
	gate, hook := pauseNth(t, "put", recKey(ltApp, ltOne), 1)
	l.bucket.setHook(hook)
	type answer struct {
		code int
		body string
	}
	answered := make(chan answer, 1)
	go func() { code, body := l.create(t, ltOne); answered <- answer{code, body} }()
	waitForSignal(t, gate.entered, "the first console's record write")
	// The first console is gone; the second recovers from SQLite.
	recoverOn(t, l.restart(t))
	a := oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	_, etag := rawOf(t, l.fx.rel, ltApp, ltOne)
	_, slotETag := slotOf(t, l.fx.rel, ltOne)
	// Now the first console's create-only write arrives. It loses to the
	// replay, which recovery committed: the create is a known success, and
	// the door answers it as a first-time create does.
	gate.open()
	late := <-answered
	if late.code != http.StatusCreated {
		t.Fatalf("the late request answered %d %s, want 201", late.code, late.body)
	}
	var view struct {
		Host        string `json:"host"`
		Incarnation uint64 `json:"incarnation"`
	}
	if err := json.Unmarshal([]byte(late.body), &view); err != nil || view.Host != ltOne || view.Incarnation != 1 {
		t.Fatalf("the late 201 body = %s (%v), want the record of %s at 1", late.body, err, ltOne)
	}
	requireServing(t, l.fx.rel, ltApp, ltOne, 1, a.OpID)
	if _, now := rawOf(t, l.fx.rel, ltApp, ltOne); now != etag {
		t.Fatal("the late record write changed the record")
	}
	if _, now := slotOf(t, l.fx.rel, ltOne); now != slotETag {
		t.Fatal("the late write changed the slot")
	}
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
}

func TestLateSlotWriteDoesNotAbandonTheAllocation(t *testing.T) {
	slotKey := provision.HostIncarnationKey(ltOne)
	t.Run("the late write after recovery", func(t *testing.T) {
		l := newLtOn(t)
		gate, hook := pauseNth(t, "put", slotKey, 1)
		l.bucket.setHook(hook)
		answered := make(chan int, 1)
		go func() { code, _ := l.create(t, ltOne); answered <- code }()
		waitForSignal(t, gate.entered, "the first console's slot write")
		recoverOn(t, l.restart(t))
		a := oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
		gate.open()
		<-answered
		oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
		requireServing(t, l.fx.rel, ltApp, ltOne, 1, a.OpID)
	})
	t.Run("the late write lands after recovery read the predecessor", func(t *testing.T) {
		l := newLtOn(t)
		gate, hook := pauseNth(t, "put", slotKey, 1)
		landed := make(chan struct{})
		var once sync.Once
		l.bucket.setAfter(func(op, key string, err error) {
			if op == "put" && key == slotKey {
				once.Do(func() { close(landed) })
			}
		})
		// The first console, once its slot write lands, is held again
		// before its record write: recovery alone must finish.
		recGate, recHook := pauseNth(t, "put", recKey(ltApp, ltOne), 1)
		var puts atomic.Int32
		l.bucket.setHook(chain(func(op, key string) error {
			if op == "put" && key == slotKey && puts.Add(1) == 2 {
				// Recovery classified the predecessor (no slot) and is
				// about to write: the original write lands first.
				gate.open()
				waitForSignal(t, landed, "the original slot write")
				// Let the original writer claim the record pause before
				// recovery can reach that same hook.
				waitForSignal(t, recGate.entered, "the original record write")
			}
			return nil
		}, hook, recHook))
		answered := make(chan int, 1)
		go func() { code, _ := l.create(t, ltOne); answered <- code }()
		waitForSignal(t, gate.entered, "the first console's slot write")
		second := l.restart(t)
		recoverOn(t, second)
		waitForSignal(t, recGate.entered, "the first console's record write")
		a := oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
		requireServing(t, l.fx.rel, ltApp, ltOne, 1, a.OpID)
		_, etag := rawOf(t, l.fx.rel, ltApp, ltOne)
		recGate.open() // the first console's create-only record write, late
		<-answered
		oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
		if _, now := rawOf(t, l.fx.rel, ltApp, ltOne); now != etag {
			t.Fatal("the late record write changed the record")
		}
	})
}

func TestDeleteDuringCreateRecoveryIsRefused(t *testing.T) {
	l := newLtOn(t)
	l.pendingCreate(t, ltOne, "record")
	code, _, body := rawReq(t, http.MethodDelete, instancesURL(l.fx, "bab", ltApp)+"/"+ltOne, l.member, "")
	if code != http.StatusConflict || ltErr(body) != msgLifetimeSettling {
		t.Fatalf("delete while the create is pending = %d %s, want 409 settling", code, body)
	}
	recoverOn(t, l.fx.srv)
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	requireServing(t, l.fx.rel, ltApp, ltOne, 1, "")
}

func TestSeedCreatePendingIsOwnedByTheSweep(t *testing.T) {
	t.Run("copy from", testFromCreatePendingIsOwnedByTheSweep)
	t.Run("import", func(t *testing.T) {
		clock := useLifetimesClock(t)
		f := newImportFixture(t)
		bucket := &ltStore{Store: f.fx.rel}
		f.fx.srv.cfg.Releases = bucket
		turnLifetimesOn(t, f.fx.srv, clock)
		bucket.setHook(failNth("put", provision.RecordKey("bab", fromApp, importHost), 1, false))
		code, out := beginImport(t, f, importHost, importSHA, 4096)
		bucket.setHook(nil)
		if code != http.StatusBadGateway || out["error"] != msgLifetimeUploadPending {
			t.Fatalf("an import whose record write failed = %d %v, want 502 %q", code, out, msgLifetimeUploadPending)
		}
		recoverOn(t, f.fx.srv)
		rec, err := f.record(t, importHost)
		if err != nil || rec.Seed == nil || rec.Seed.Kind != seeds.KindImport || rec.Seed.State != seeds.StateAwaitingUpload {
			t.Fatalf("recovered record = %+v %v, want the import awaiting its upload", rec, err)
		}
		// Nobody holds its token; the sweep abandons it once it is stale.
		f.fx.srv.seedsPass(onCtx(t, f.fx.srv), time.Now().Add(2*seedImportTTL))
		rec, err = f.record(t, importHost)
		if err != nil || rec.Seed == nil || rec.Seed.State == seeds.StateAwaitingUpload {
			t.Fatalf("after the sweep = %+v %v, want the import abandoned", rec, err)
		}
	})
}

func testFromCreatePendingIsOwnedByTheSweep(t *testing.T) {
	clock := useLifetimesClock(t)
	f := newFromFixture(t, 3)
	bucket := &ltStore{Store: f.fx.rel}
	f.fx.srv.cfg.Releases = bucket
	turnLifetimesOn(t, f.fx.srv, clock)
	const host = "copy.shop.example.com"
	bucket.setHook(failNth("put", provision.RecordKey("bab", fromApp, host), 1, false))
	code, out := f.create(t, `{"host":"`+host+`","from":{"host":"`+fromSource+`"}}`)
	bucket.setHook(nil)
	f.fx.srv.seedCopies.Wait()
	if code != http.StatusBadGateway || out["error"] != msgLifetimeCopyPending {
		t.Fatalf("a --from create whose record write failed = %d %v, want 502 %q", code, out, msgLifetimeCopyPending)
	}
	if _, err := f.record(t, host); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("record after the failed write: %v, want none yet", err)
	}
	recoverOn(t, f.fx.srv)
	rec, err := f.record(t, host)
	if err != nil || rec.Seed == nil || rec.Seed.State != seeds.StateReserving || rec.Incarnation != 1 {
		t.Fatalf("recovered record = %+v %v, want the reserving seed the body carried", rec, err)
	}
	// No copy ever started; the seeds sweep abandons the reservation once it
	// is stale.
	f.fx.srv.seedsPass(onCtx(t, f.fx.srv), time.Now().Add(2*seedReserveTTL))
	rec, err = f.record(t, host)
	if err != nil || rec.Seed == nil || rec.Seed.State != seeds.StateAborted {
		t.Fatalf("after the sweep = %+v %v, want the seed aborted", rec, err)
	}
}

// ---- an allocation is replayed only for the app lifetime that made it -------

// trashShop puts shop in the trash, as the trash door does: the store's
// marker, then the row.
func trashShop(t *testing.T, l ltOn) {
	t.Helper()
	if err := release.TrashApp(context.Background(), l.fx.rel, "bab", ltApp, "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := l.fx.st.TrashAppRow(OpsAccountID, ltApp, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// purgeShop is a trash and a purge: the row and the store's marker gone.
func purgeShop(t *testing.T, l ltOn) {
	t.Helper()
	trashShop(t, l)
	if err := l.fx.st.PurgeAppRow(OpsAccountID, ltApp); err != nil {
		t.Fatal(err)
	}
	if err := l.fx.rel.Delete(context.Background(), release.AppTombstoneKey("bab", ltApp)); err != nil {
		t.Fatal(err)
	}
}

// recreateShop is a purge and a create under the same name: a new lifetime.
func recreateShop(t *testing.T, l ltOn) {
	t.Helper()
	before, _ := l.fx.st.AppLife(OpsAccountID, ltApp)
	purgeShop(t, l)
	if _, err := l.fx.st.CreateAppIn(OpsAccountID, ltApp, "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if after, _ := l.fx.st.AppLife(OpsAccountID, ltApp); after == nil || after.Lifetime == before.Lifetime {
		t.Fatalf("the recreated app has lifetime %+v, want a new one", after)
	}
}

func TestAllocationBoundToAppLifetime(t *testing.T) {
	requireCancelled := func(t *testing.T, l ltOn, host string, wantSlot bool) {
		t.Helper()
		oneAlloc(t, l.fx.st, host, lifetimeVoid)
		slot, _ := slotOf(t, l.fx.rel, host)
		if !wantSlot {
			if slot != nil {
				t.Fatalf("slot = %+v, want none written", slot)
			}
			return
		}
		if slot == nil || slot.State != provision.SlotRetired || slot.Incarnation != 1 {
			t.Fatalf("slot = %+v, want {1, retired}", slot)
		}
		rets := retireRows(t, l.fx.st, host)
		a := allocRows(t, l.fx.st, host)[0]
		if len(rets) != 1 || rets[0].Kind != retireOrphan || rets[0].Cancels != a.OpID || rets[0].State != lifetimeCommitted {
			t.Fatalf("retirements = %+v, want one committed orphan cancelling %s", rets, a.OpID)
		}
		if raw, _ := rawOf(t, l.fx.rel, ltApp, host); raw != nil {
			t.Fatalf("a body survived the cancellation: %s", raw)
		}
	}
	t.Run("a live slot and no record, the app trashed", func(t *testing.T) {
		l := newLtOn(t)
		l.pendingCreate(t, ltOne, "record")
		trashShop(t, l)
		recoverOn(t, l.restart(t))
		requireCancelled(t, l, ltOne, true)
	})
	t.Run("a slot and a record that landed late, the app trashed", func(t *testing.T) {
		l := newLtOn(t)
		l.pendingCreate(t, ltOne, "commit")
		trashShop(t, l)
		recoverOn(t, l.restart(t))
		requireCancelled(t, l, ltOne, true)
	})
	t.Run("no slot", func(t *testing.T) {
		l := newLtOn(t)
		l.pendingCreate(t, ltOne, "slot")
		trashShop(t, l)
		recoverOn(t, l.restart(t))
		requireCancelled(t, l, ltOne, false)
	})
	t.Run("the app purged and recreated under the same name", func(t *testing.T) {
		l := newLtOn(t)
		l.pendingCreate(t, ltOne, "record")
		recreateShop(t, l)
		recoverOn(t, l.restart(t))
		requireCancelled(t, l, ltOne, true)
	})
	t.Run("a record write after the void is stale, and the next create removes it", func(t *testing.T) {
		l := newLtOn(t)
		gate, hook := pauseNth(t, "put", recKey(ltApp, ltOne), 1)
		l.bucket.setHook(hook)
		answered := make(chan int, 1)
		go func() { code, _ := l.create(t, ltOne); answered <- code }()
		waitForSignal(t, gate.entered, "the first console's record write")
		second := l.restart(t)
		// The other process has its own name locks over the same database.
		other := l
		fx := *l.fx
		fx.st = second.store
		other.fx = &fx
		recreateShop(t, other)
		recoverOn(t, second)
		requireCancelled(t, l, ltOne, true)
		gate.open() // the outstanding record write lands under the retired slot
		select {
		case <-answered:
		case <-time.After(10 * time.Second):
			t.Fatal("the outstanding create did not finish")
		}
		raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if raw == nil {
			t.Fatal("the late write did not land")
		}
		if obs := l.fx.srv.judge.Observe(context.Background(), l.fx.rel, "bab", ltApp, ltOne); obs.Verdict != provision.LifetimeStale {
			t.Fatalf("the late body is %v, want stale", obs.Verdict)
		}
		// The next create of the recreated app replaces it.
		code, _, body := rawReq(t, http.MethodPost, instancesURL(l.fx, "bab", ltApp), l.member, `{"host":"`+ltOne+`"}`)
		if code != http.StatusCreated {
			t.Fatalf("the next create = %d %s", code, body)
		}
		requireServing(t, l.fx.rel, ltApp, ltOne, 2, "")
	})
}

func TestCreateChecksTheAppUnderTheLock(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, l ltOn)
		code   int
		msg    string
	}{
		{"trashed", trashShop, http.StatusConflict, msgLifetimeAppTrashed},
		{"trashed, the row update failed after the marker landed", func(t *testing.T, l ltOn) {
			if err := release.TrashApp(context.Background(), l.fx.rel, "bab", ltApp, "paul@keymail.dev", time.Now()); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict, msgLifetimeAppTrashed},
		{"recreated", recreateShop, http.StatusConflict, msgLifetimeAppChanged},
		{"recreated by the temporary constructor", func(t *testing.T, l ltOn) {
			purgeShop(t, l)
			if _, err := l.fx.st.CreateTemporaryAppIn(OpsAccountID, ltApp, "paul@keymail.dev", time.Now(), time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict, msgLifetimeAppChanged},
		{"purged", purgeShop, http.StatusNotFound, "404 page not found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newLtOn(t)
			life, _ := l.fx.st.AppLife(OpsAccountID, ltApp)
			// The door read the lifetime, then the app changed before it
			// took the lock.
			c.change(t, l)
			rec := provision.Record{Schema: 1, Host: ltOne, App: ltApp, Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()}
			_, err := l.fx.srv.createRecordWithLifetime(onCtx(t, l.fx.srv), testSigninHold(l.fx.srv), rec, life.Lifetime)
			ref, ok := lifetimeCreateRefusal(ltOne, err, msgLifetimeCreatePending)
			if !ok || ref.Status != c.code || ref.Msg != c.msg {
				t.Fatalf("create = %v (%+v), want %d %q", err, ref, c.code, c.msg)
			}
			if rows := allocRows(t, l.fx.st, ltOne); len(rows) != 0 {
				t.Fatalf("allocations = %+v, want none", rows)
			}
			if slot, _ := slotOf(t, l.fx.rel, ltOne); slot != nil {
				t.Fatal("a slot was written")
			}
		})
	}
	t.Run("attach: the app gone is the family's 404", func(t *testing.T) {
		l := newLtOn(t)
		// The door read the lifetime; the app is purged after the claim
		// lands, before the lifetime create's step 0.
		var once sync.Once
		l.bucket.setAfter(func(op, key string, err error) {
			if op == "put" && key == domains.ClaimKey(ltDomain) && err == nil {
				once.Do(func() { purgeShop(t, l) })
			}
		})
		status, h, body := rawReq(t, http.MethodPost, domainsURL(l.fx, "bab", ltApp), l.operator,
			`{"host":"`+ltDomain+`","kind":"static","channel":"stable"}`)
		assertNotFound(t, "attach with the app gone under the lock", canonicalNotFound(t), status, h, body)
		if got := claimHolder(t, l.fx.rel, ltDomain); got != "" {
			t.Fatalf("claim = %q, want the minted claim released", got)
		}
		if rows := allocRows(t, l.fx.st, ltDomain); len(rows) != 0 {
			t.Fatalf("allocations = %+v, want none", rows)
		}
	})
	t.Run("an unreadable marker", func(t *testing.T) {
		l := newLtOn(t)
		if _, err := l.fx.rel.Put(context.Background(), release.AppTombstoneKey("bab", ltApp), []byte("{"), ""); err != nil {
			t.Fatal(err)
		}
		life, _ := l.fx.st.AppLife(OpsAccountID, ltApp)
		rec := provision.Record{Schema: 1, Host: ltOne, App: ltApp, Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()}
		_, err := l.fx.srv.createRecordWithLifetime(onCtx(t, l.fx.srv), testSigninHold(l.fx.srv), rec, life.Lifetime)
		if ref, ok := lifetimeCreateRefusal(ltOne, err, ""); !ok || ref.Status != http.StatusBadGateway || ref.Msg != msgLifetimeAppUnreadable {
			t.Fatalf("create = %v, want 502 %q", err, msgLifetimeAppUnreadable)
		}
		if rows := allocRows(t, l.fx.st, ltOne); len(rows) != 0 {
			t.Fatalf("allocations = %+v, want none", rows)
		}
	})
}

// ---- orphan retirements and their recovery ------------------------------------

func TestOrphanRetirementRecoveryBranches(t *testing.T) {
	ctx := context.Background()
	// begin persists an orphan retirement of web's live slot at 1 and
	// leaves it pending (O1 never ran).
	begin := func(t *testing.T, l ltOn) Retirement {
		t.Helper()
		etag := writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: "web", Intent: "create lost"})
		r := Retirement{OpID: "orphan-1", Kind: retireOrphan, Account: "bab", App: "web", Host: ltOne, Incarnation: 1, SlotETag: etag, SlotIntent: "create lost"}
		if err := l.fx.st.BeginRetirement(r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	state := func(t *testing.T, l ltOn) string {
		t.Helper()
		rows := retireRows(t, l.fx.st, ltOne)
		if len(rows) != 1 {
			t.Fatalf("retirements = %+v", rows)
		}
		return rows[0].State
	}
	t.Run("pred: O1 then committed", func(t *testing.T) {
		l := newLtOn(t)
		begin(t, l)
		recoverOn(t, l.restart(t))
		if got := state(t, l); got != lifetimeCommitted {
			t.Fatalf("state = %s", got)
		}
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot.State != provision.SlotRetired || slot.Incarnation != 1 || slot.Intent != "retire orphan-1" {
			t.Fatalf("slot = %+v, want {1, retired, retire orphan-1}", slot)
		}
	})
	t.Run("pred with a late body: the body goes too", func(t *testing.T) {
		l := newLtOn(t)
		begin(t, l)
		body, _ := json.Marshal(provision.Record{Schema: 1, Host: ltOne, App: "web", Account: "bab", Channel: "stable", Incarnation: 1, CreatedAt: time.Now().UTC()})
		if _, err := l.fx.rel.Put(ctx, recKey("web", ltOne), body, ""); err != nil {
			t.Fatal(err)
		}
		recoverOn(t, l.restart(t))
		if got := state(t, l); got != lifetimeCommitted {
			t.Fatalf("state = %s", got)
		}
		if raw, _ := rawOf(t, l.fx.rel, "web", ltOne); raw != nil {
			t.Fatalf("the body under the retired slot survived: %s", raw)
		}
	})
	t.Run("succ: void", func(t *testing.T) {
		l := newLtOn(t)
		begin(t, l)
		writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 2, State: provision.SlotLive, Account: "bab", App: ltApp, Intent: "create next"})
		recoverOn(t, l.restart(t))
		if got := state(t, l); got != lifetimeVoid {
			t.Fatalf("state = %s, want void", got)
		}
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot.Incarnation != 2 || slot.State != provision.SlotLive {
			t.Fatalf("the successor slot moved: %+v", slot)
		}
	})
	t.Run("retired: the body deleted, committed", func(t *testing.T) {
		l := newLtOn(t)
		r := begin(t, l)
		writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 1, State: provision.SlotRetired, Account: "bab", App: "web", Intent: "retire " + r.OpID})
		legacyBody(t, l.fx.rel, "web", ltOne, "stable")
		recoverOn(t, l.restart(t))
		if got := state(t, l); got != lifetimeCommitted {
			t.Fatalf("state = %s", got)
		}
		if raw, _ := rawOf(t, l.fx.rel, "web", ltOne); raw != nil {
			t.Fatalf("the body survived: %s", raw)
		}
	})
	t.Run("unreadable: pending, and a create stays refused", func(t *testing.T) {
		l := newLtOn(t)
		begin(t, l)
		l.bucket.setHook(failNth("get", provision.HostIncarnationKey(ltOne), 1, true))
		recoverOn(t, l.fx.srv)
		l.bucket.setHook(nil)
		if got := state(t, l); got != lifetimePending {
			t.Fatalf("state = %s, want pending", got)
		}
		if code, body := l.create(t, ltOne); code != http.StatusConflict || ltErr(body) != msgLifetimeSettling {
			t.Fatalf("create = %d %s, want 409 settling", code, body)
		}
		recoverOn(t, l.fx.srv)
		if got := state(t, l); got != lifetimeCommitted {
			t.Fatalf("state = %s once readable", got)
		}
	})
	t.Run("a cancelling retirement is recovered before its host's allocations", func(t *testing.T) {
		l := newLtOn(t)
		l.pendingCreate(t, ltOne, "record")
		a := allocRows(t, l.fx.st, ltOne)[0]
		slot, etag := slotOf(t, l.fx.rel, ltOne)
		r := Retirement{OpID: "cancel-1", Kind: retireOrphan, Account: "bab", App: ltApp, Host: ltOne, Incarnation: 1, SlotETag: etag, SlotIntent: slot.Intent}
		if err := l.fx.st.BeginCancellingRetirement(r, a.OpID); err != nil {
			t.Fatal(err)
		}
		recoverOn(t, l.restart(t))
		oneAlloc(t, l.fx.st, ltOne, lifetimeVoid)
		if rows := retireRows(t, l.fx.st, ltOne); len(rows) != 1 || rows[0].State != lifetimeCommitted {
			t.Fatalf("retirements = %+v, want the cancellation committed", rows)
		}
		if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); raw != nil {
			t.Fatal("the cancelled allocation's record was written")
		}
	})
}

// ---- the claims-off first-route attach ----------------------------------------

const ltDomain = "docs.example.com"

func (l ltOn) acct(t *testing.T) *Account {
	t.Helper()
	acct, err := l.fx.st.AccountBySqid("bab")
	if err != nil || acct == nil {
		t.Fatalf("account bab: %v", err)
	}
	return acct
}

func (l ltOn) attach(t *testing.T, ctx context.Context, app string) (attachResult, *doorRefusal) {
	t.Helper()
	return l.fx.srv.attachDomain(ctx, testSigninHold(l.fx.srv), l.acct(t), app, ltDomain, "", "stable", "paul@keymail.dev")
}

func claimHolder(t *testing.T, st release.Store, host string) string {
	t.Helper()
	c, err := domains.GetClaim(context.Background(), st, host)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return c.Account + "/" + c.App
}

func TestAttachKeepsItsClaimOverAPendingAllocation(t *testing.T) {
	for _, step := range []string{"record", "commit"} {
		t.Run(step, func(t *testing.T) {
			l := newLtOn(t)
			var drop func()
			if step == "record" {
				l.bucket.setHook(failNth("put", recKey(ltApp, ltDomain), 1, false))
			} else {
				drop = sqlFailCommit(t, l.fx.st)
			}
			_, ref := l.attach(t, onCtx(t, l.fx.srv), ltApp)
			l.bucket.setHook(nil)
			if drop != nil {
				drop()
			}
			if ref == nil || ref.Status != http.StatusBadGateway || ref.Msg != msgLifetimeAttachPending {
				t.Fatalf("attach = %+v, want 502 %q", ref, msgLifetimeAttachPending)
			}
			oneAlloc(t, l.fx.st, ltDomain, lifetimePending)
			if got := claimHolder(t, l.fx.rel, ltDomain); got != "bab/shop" {
				t.Fatalf("claim = %q after a pending allocation, want it kept", got)
			}
			recoverOn(t, l.fx.srv)
			oneAlloc(t, l.fx.st, ltDomain, lifetimeCommitted)
			requireServing(t, l.fx.rel, ltApp, ltDomain, 1, "")
			if got := claimHolder(t, l.fx.rel, ltDomain); got != "bab/shop" {
				t.Fatalf("claim = %q once the record stands, want it", got)
			}
		})
	}
}

func TestAttachNeverRetiresOverALifetimeFailure(t *testing.T) {
	slotKey, key := provision.HostIncarnationKey(ltDomain), recKey(ltApp, ltDomain)
	cases := []struct {
		name      string
		arrange   func(t *testing.T, l ltOn) func()
		status    int
		keepClaim bool
		msg       string
	}{
		{"the slot write", func(t *testing.T, l ltOn) func() {
			l.bucket.setHook(failNth("put", slotKey, 1, false))
			return func() { l.bucket.setHook(nil) }
		}, http.StatusBadGateway, true, msgLifetimeAttachPending},
		{"the record write", func(t *testing.T, l ltOn) func() {
			l.bucket.setHook(failNth("put", key, 1, false))
			return func() { l.bucket.setHook(nil) }
		}, http.StatusBadGateway, true, msgLifetimeAttachPending},
		{"the commit", func(t *testing.T, l ltOn) func() { return sqlFailCommit(t, l.fx.st) }, http.StatusBadGateway, true, msgLifetimeAttachPending},
		{"another operation settling", func(t *testing.T, l ltOn) func() {
			if err := l.fx.st.BeginRetirement(Retirement{OpID: "other", Kind: retireOrphan, Account: "bab", App: "web", Host: ltDomain, Incarnation: 1}); err != nil {
				t.Fatal(err)
			}
			return func() {}
		}, http.StatusConflict, true, msgLifetimeSettling},
		{"a live slot of another app", func(t *testing.T, l ltOn) func() {
			writeSlot(t, l.fx.rel, ltDomain, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: "web", Intent: "create x"})
			body, _ := json.Marshal(provision.Record{Schema: 1, Host: ltDomain, App: "web", Account: "bab", Channel: "stable", Incarnation: 1, CreatedAt: time.Now().UTC()})
			if _, err := l.fx.rel.Put(context.Background(), recKey("web", ltDomain), body, ""); err != nil {
				t.Fatal(err)
			}
			return func() {}
		}, http.StatusConflict, false, hostUnavailableMsg}, // neutral: never web's name
		{"an unreadable slot", func(t *testing.T, l ltOn) func() {
			l.bucket.setHook(failNth("get", slotKey, 1, false))
			return func() { l.bucket.setHook(nil) }
		}, http.StatusInternalServerError, false, "could not declare the route for this domain — nothing was attached, try again"},
		{"the app trashed under the lock", func(t *testing.T, l ltOn) func() {
			if err := release.TrashApp(context.Background(), l.fx.rel, "bab", ltApp, "paul@keymail.dev", time.Now()); err != nil {
				t.Fatal(err)
			}
			return func() {}
		}, http.StatusConflict, false, msgLifetimeAppTrashed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newLtOn(t)
			done := c.arrange(t, l)
			_, ref := l.attach(t, onCtx(t, l.fx.srv), ltApp)
			done()
			if ref == nil || ref.Status != c.status || ref.Msg != c.msg {
				t.Fatalf("attach = %+v, want %d %q", ref, c.status, c.msg)
			}
			for _, op := range l.bucket.opsOf(key) {
				if op == "delete" || op == "delete-if-match" {
					t.Fatalf("record ops %v: a failed attach removed a record", l.bucket.opsOf(key))
				}
			}
			for _, r := range retireRows(t, l.fx.st, ltDomain) {
				if r.OpID != "other" {
					t.Fatalf("retirements = %+v: a failed attach began one", r)
				}
			}
			if got := claimHolder(t, l.fx.rel, ltDomain); (got == "bab/shop") != c.keepClaim {
				t.Fatalf("claim = %q, want kept %v", got, c.keepClaim)
			}
		})
	}
}

// hostWaiters counts the goroutines that have waited on host's exclusion.
func hostWaiters(t *testing.T, host string) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	h := func(kind, key, event string) {
		if kind == "host" && key == host && event == lockWaiting {
			n.Add(1)
		}
	}
	lifetimeLockHook.Store(&h)
	t.Cleanup(func() { lifetimeLockHook.Store(nil) })
	return &n
}

func waitCount(t *testing.T, n *atomic.Int32, want int32, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for n.Load() < want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n.Load() < want {
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestCompetingAttachCannotReleaseAnotherAttachsClaim(t *testing.T) {
	claimKey := domains.ClaimKey(ltDomain)
	setup := func(t *testing.T) ltOn {
		l := newLtOn(t)
		if _, err := l.fx.st.CreateAppIn(OpsAccountID, "shop2", "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
		return l
	}
	// race runs shop's attach paused after its claim landed, starts shop2's
	// attach behind it, then lets shop go on with fail armed.
	race := func(t *testing.T, l ltOn, fail func(string, string) error) (*doorRefusal, *doorRefusal) {
		t.Helper()
		waiters := hostWaiters(t, ltDomain)
		landed, cont := make(chan struct{}), make(chan struct{})
		var once sync.Once
		l.bucket.setAfter(func(op, key string, err error) {
			if op == "put" && key == claimKey && err == nil {
				once.Do(func() { close(landed); <-cont })
			}
		})
		var failing atomic.Bool
		l.bucket.setHook(func(op, key string) error {
			if failing.Load() && fail != nil {
				return fail(op, key)
			}
			return nil
		})
		ctxA, ctxB := onCtx(t, l.fx.srv), onCtx(t, l.fx.srv)
		refA := make(chan *doorRefusal, 1)
		go func() { _, ref := l.attach(t, ctxA, ltApp); refA <- ref }()
		waitForSignal(t, landed, "shop's claim")
		refB := make(chan *doorRefusal, 1)
		go func() { _, ref := l.attach(t, ctxB, "shop2"); refB <- ref }()
		waitCount(t, waiters, 2, "shop2's attach to wait on the hostname")
		select {
		case ref := <-refB:
			t.Fatalf("shop2's attach answered %+v while shop held the hostname", ref)
		case <-time.After(50 * time.Millisecond):
		}
		failing.Store(true)
		close(cont)
		a := <-refA
		failing.Store(false)
		return a, <-refB
	}
	t.Run("shop fails before its allocation", func(t *testing.T) {
		l := setup(t)
		a, b := race(t, l, failNth("get", provision.HostIncarnationKey(ltDomain), 1, false))
		if a == nil || b != nil {
			t.Fatalf("shop = %+v, shop2 = %+v: want shop refused and shop2 attached", a, b)
		}
		if got := claimHolder(t, l.fx.rel, ltDomain); got != "bab/shop2" {
			t.Fatalf("claim = %q, want shop2's", got)
		}
		requireServing(t, l.fx.rel, "shop2", ltDomain, 1, "")
		if raw, _ := rawOf(t, l.fx.rel, ltApp, ltDomain); raw != nil {
			t.Fatal("shop left a record")
		}
		release := l.bucket.index("delete-if-match " + claimKey)
		if release < 0 {
			release = l.bucket.index("delete " + claimKey)
		}
		if release < 0 || release > l.bucket.index("put "+recKey("shop2", ltDomain)) {
			t.Fatalf("shop's claim release at %d: want it before shop2's record", release)
		}
	})
	t.Run("shop's allocation is pending", func(t *testing.T) {
		l := setup(t)
		a, b := race(t, l, failNth("put", recKey(ltApp, ltDomain), 1, false))
		if a == nil || b == nil || b.Status != http.StatusConflict {
			t.Fatalf("shop = %+v, shop2 = %+v: want both refused, shop2 by the claim", a, b)
		}
		if got := claimHolder(t, l.fx.rel, ltDomain); got != "bab/shop" {
			t.Fatalf("claim = %q, want shop's kept over its pending record", got)
		}
		recoverOn(t, l.fx.srv)
		requireServing(t, l.fx.rel, ltApp, ltDomain, 1, "")
	})
	t.Run("shop's record completes", func(t *testing.T) {
		l := setup(t)
		a, b := race(t, l, nil)
		if a != nil || b == nil || b.Status != http.StatusConflict {
			t.Fatalf("shop = %+v, shop2 = %+v: want shop attached and shop2 refused", a, b)
		}
		if got := claimHolder(t, l.fx.rel, ltDomain); got != "bab/shop" {
			t.Fatalf("claim = %q", got)
		}
	})
	t.Run("a detach in place of the rollback", func(t *testing.T) {
		l := setup(t)
		if _, ref := l.attach(t, onCtx(t, l.fx.srv), ltApp); ref != nil {
			t.Fatalf("attach = %+v", ref)
		}
		waiters := hostWaiters(t, ltDomain)
		gate := newPauseGate()
		t.Cleanup(gate.open)
		var once sync.Once
		l.bucket.setHook(func(op, key string) error {
			if key == claimKey && (op == "delete" || op == "delete-if-match") {
				once.Do(func() { close(gate.entered); <-gate.release })
			}
			return nil
		})
		detached := make(chan *doorRefusal, 1)
		ctxA, ctxB := onCtx(t, l.fx.srv), onCtx(t, l.fx.srv)
		go func() {
			detached <- l.fx.srv.detachDomain(ctxA, testSigninHold(l.fx.srv), l.acct(t), ltApp, ltDomain, "paul@keymail.dev")
		}()
		waitForSignal(t, gate.entered, "shop's claim release")
		refB := make(chan *doorRefusal, 1)
		go func() { _, ref := l.attach(t, ctxB, "shop2"); refB <- ref }()
		waitCount(t, waiters, 2, "shop2's attach to wait on the hostname")
		gate.open()
		if ref := <-detached; ref != nil {
			t.Fatalf("detach = %+v", ref)
		}
		if ref := <-refB; ref != nil {
			t.Fatalf("shop2's attach after the detach = %+v", ref)
		}
		if got := claimHolder(t, l.fx.rel, ltDomain); got != "bab/shop2" {
			t.Fatalf("claim = %q, want shop2's", got)
		}
		recDel := l.bucket.index("delete-if-match " + recKey(ltApp, ltDomain)) // the tombstone's removal
		claimPut := l.bucket.index("put " + recKey("shop2", ltDomain))
		if recDel < 0 || claimPut < recDel {
			t.Fatalf("shop's record removal at %d, shop2's record at %d: want the removal first", recDel, claimPut)
		}
	})
}

func TestDetachCompletesThroughTheRealHandlers(t *testing.T) {
	for _, door := range []string{"api", "browser"} {
		t.Run(door, func(t *testing.T) {
			l := newLtOn(t)
			code, _, body := rawReq(t, http.MethodPost, domainsURL(l.fx, "bab", ltApp), l.operator,
				`{"host":"`+ltDomain+`","kind":"static","channel":"stable"}`)
			if code != http.StatusOK {
				t.Fatalf("attach = %d %s", code, body)
			}
			requireServing(t, l.fx.rel, ltApp, ltDomain, 1, "")
			done := make(chan int, 1)
			go func() {
				if door == "api" {
					code, _, _ := rawReq(t, http.MethodDelete, domainsURL(l.fx, "bab", ltApp)+"/"+ltDomain, l.operator, "")
					done <- code
					return
				}
				c := signInPaul(t, l.fx)
				csrf := sessionToken(t, l.fx, c)
				code, _, _ := postForm(t, c, l.fx.u("/apps/shop/domains/detach"),
					url.Values{"csrf": {csrf}, "host": {ltDomain}, "confirm": {ltDomain}})
				done <- code
			}()
			select {
			case code := <-done:
				if want := map[string]int{"api": http.StatusOK, "browser": http.StatusSeeOther}[door]; code != want {
					t.Fatalf("detach = %d, want %d", code, want)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the detach deadlocked")
			}
			if got := claimHolder(t, l.fx.rel, ltDomain); got != "" {
				t.Fatalf("claim = %q after the detach", got)
			}
			if raw, _ := rawOf(t, l.fx.rel, ltApp, ltDomain); raw != nil {
				t.Fatal("the record outlived its claim")
			}
			recDel := l.bucket.index("delete-if-match " + recKey(ltApp, ltDomain)) // the tombstone's removal
			claimDel := l.bucket.index("delete-if-match " + domains.ClaimKey(ltDomain))
			if claimDel < 0 {
				claimDel = l.bucket.index("delete " + domains.ClaimKey(ltDomain))
			}
			if recDel < 0 || claimDel < 0 || recDel > claimDel {
				t.Fatalf("record removal at %d, claim release at %d: want the record first", recDel, claimDel)
			}
		})
	}
}

// ---- the fence ----------------------------------------------------------------

// outstanding starts a conditional record write of body against etag (an
// operation's tombstone or marker PUT) held before it reaches the bucket;
// the returned channel answers its outcome once released.
func outstanding(t *testing.T, l ltOn, gate *pauseGate, before, body []byte, etag string) <-chan error {
	t.Helper()
	out := make(chan error, 1)
	go func() {
		_, _, err := provision.WriteRecord(context.Background(), l.bucket, recKey(ltApp, ltOne), before, body, etag)
		out <- err
	}()
	waitForSignal(t, gate.entered, "the outstanding write")
	return out
}

func TestFenceMakesAnOutstandingWriteHarmless(t *testing.T) {
	ctx := context.Background()
	// setup: a legacy body A without record_seq at ETag E, an outstanding
	// tombstone PUT against E, and a classification that saw B.
	setup := func(t *testing.T) (ltOn, []byte, string, <-chan error, *pauseGate) {
		l := newLtOn(t)
		e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		a, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		tomb, err := provision.TombstoneBody(a)
		if err != nil {
			t.Fatal(err)
		}
		gate, hook := pauseNth(t, "put", recKey(ltApp, ltOne), 1)
		l.bucket.setHook(hook)
		late := outstanding(t, l, gate, a, tomb, e)
		l.bucket.setHook(nil)
		b := bytes.Replace(a, []byte(`"channel":"stable"`), []byte(`"channel":"beta"`), 1)
		eb, err := l.fx.rel.Put(ctx, recKey(ltApp, ltOne), b, e)
		if err != nil {
			t.Fatal(err)
		}
		if obs, err := l.fx.srv.classifyLocked(ctx, "bab", ltApp, ltOne); err != nil || obs.ETag != eb {
			t.Fatalf("classification = %+v %v, want the record at B", obs, err)
		}
		// A comes back: the bytes and the ETag recur.
		if again, err := l.fx.rel.Put(ctx, recKey(ltApp, ltOne), a, eb); err != nil || again != e {
			t.Fatalf("restoring A = %q %v, want the ETag %q again", again, err, e)
		}
		return l, a, e, late, gate
	}
	t.Run("the fence closes it", func(t *testing.T) {
		l, _, e, late, gate := setup(t)
		terminated := 0
		obs, redispatch, err := l.fx.srv.terminateFenced(ctx, "bab", ltApp, ltOne, fenceOwner{Tombstone: true}, func() error { terminated++; return nil })
		if err != nil || redispatch || terminated != 1 {
			t.Fatalf("terminateFenced = %v %v, terminated %d: want terminated once", redispatch, err, terminated)
		}
		if obs.ETag == e {
			t.Fatal("the fence left the ETag the outstanding write names")
		}
		gate.open()
		if err := <-late; !errors.Is(err, release.ErrCASConflict) {
			t.Fatalf("the late tombstone PUT = %v, want a CAS conflict", err)
		}
		raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if rec := decodeRec(t, raw); rec.Retired || rec.RecordSeq != 1 {
			t.Fatalf("record = %s, want A fenced with record_seq 1", raw)
		}
	})
	t.Run("without the fence the late write lands", func(t *testing.T) {
		l, _, _, late, gate := setup(t)
		lifetimesFenceDisabled = true
		t.Cleanup(func() { lifetimesFenceDisabled = false })
		if _, _, err := l.fx.srv.terminateFenced(ctx, "bab", ltApp, ltOne, fenceOwner{Tombstone: true}, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		gate.open()
		if err := <-late; err != nil {
			t.Fatalf("the late tombstone PUT = %v; with the fence off it lands (the defect)", err)
		}
		raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if rec := decodeRec(t, raw); !rec.Retired {
			t.Fatalf("record = %s, want the late tombstone (the defect the fence closes)", raw)
		}
	})
	t.Run("released during the fence: the fence wins", func(t *testing.T) {
		l, _, _, late, gate := setup(t)
		var once sync.Once
		l.bucket.setAfter(func(op, key string, err error) {
			if op == "put" && key == recKey(ltApp, ltOne) && err == nil {
				once.Do(func() {
					gate.open()
					if err := <-late; !errors.Is(err, release.ErrCASConflict) {
						t.Errorf("the late PUT after the fence = %v, want a CAS conflict", err)
					}
				})
			}
		})
		terminated := 0
		if _, redispatch, err := l.fx.srv.terminateFenced(ctx, "bab", ltApp, ltOne, fenceOwner{Tombstone: true}, func() error { terminated++; return nil }); err != nil || redispatch || terminated != 1 {
			t.Fatalf("terminateFenced = %v %v, terminated %d", redispatch, err, terminated)
		}
	})
	for _, own := range []string{"tombstone", "marker"} {
		t.Run("released during the fence: the operation's "+own+" wins", func(t *testing.T) {
			l := newLtOn(t)
			e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
			a, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
			body, op := a, fenceOwner{}
			if own == "tombstone" {
				body, _ = provision.TombstoneBody(a)
				op.Tombstone = true
			} else {
				body = bytes.Replace(a, []byte(`{`), []byte(`{"incarnation_migrating":"m1",`), 1)
				op.MarkerID = "m1"
			}
			gate, hook := pauseNth(t, "put", recKey(ltApp, ltOne), 1)
			l.bucket.setHook(hook)
			late := outstanding(t, l, gate, a, body, e)
			// The fence is about to write: the operation's own write is
			// released and lands first.
			var once sync.Once
			l.bucket.setHook(func(o, k string) error {
				if o == "put" && k == recKey(ltApp, ltOne) {
					once.Do(func() {
						gate.open()
						if err := <-late; err != nil {
							t.Errorf("the operation's write = %v, want it to land", err)
						}
					})
				}
				return nil
			})
			terminated := 0
			obs, redispatch, err := l.fx.srv.terminateFenced(ctx, "bab", ltApp, ltOne, op, func() error { terminated++; return nil })
			if err != nil || !redispatch || terminated != 0 {
				t.Fatalf("terminateFenced = %v %v, terminated %d: want a redispatch, never a termination", redispatch, err, terminated)
			}
			if own == "tombstone" && (obs.Rec == nil || !obs.Rec.Retired) {
				t.Fatalf("observation = %+v, want the tombstone", obs)
			}
			if own == "marker" && (obs.Rec == nil || obs.Rec.IncarnationMigrating != "m1") {
				t.Fatalf("observation = %+v, want the marked record", obs)
			}
		})
	}
}

func TestFenceResultsDriveTheCaller(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name       string
		arrange    func(t *testing.T, l ltOn)
		op         fenceOwner
		redispatch bool
		terminated int
		pending    bool
	}{
		{"fenced", func(t *testing.T, l ltOn) { legacyBody(t, l.fx.rel, ltApp, ltOne, "stable") }, fenceOwner{Tombstone: true}, false, 1, false},
		{"own tombstone", func(t *testing.T, l ltOn) {
			legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
			raw, e := rawOf(t, l.fx.rel, ltApp, ltOne)
			tomb, _ := provision.TombstoneBody(raw)
			if _, err := l.fx.rel.Put(ctx, recKey(ltApp, ltOne), tomb, e); err != nil {
				t.Fatal(err)
			}
		}, fenceOwner{Tombstone: true}, true, 0, false},
		{"own marker", func(t *testing.T, l ltOn) {
			body, _ := json.Marshal(provision.Record{Schema: 1, Host: ltOne, App: ltApp, Account: "bab", Channel: "stable", IncarnationMigrating: "m1", CreatedAt: time.Now().UTC()})
			if _, err := l.fx.rel.Put(ctx, recKey(ltApp, ltOne), body, ""); err != nil {
				t.Fatal(err)
			}
		}, fenceOwner{MarkerID: "m1"}, true, 0, false},
		{"absent", func(t *testing.T, l ltOn) {}, fenceOwner{Tombstone: true}, true, 0, false},
		{"a fence that cannot be written", func(t *testing.T, l ltOn) {
			legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
			l.bucket.setHook(failNth("put", recKey(ltApp, ltOne), 1, true))
		}, fenceOwner{Tombstone: true}, false, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newLtOn(t)
			c.arrange(t, l)
			_, beforeETag := rawOf(t, l.fx.rel, ltApp, ltOne)
			// A real pending row the termination ends.
			if err := l.fx.st.BeginRetirement(Retirement{OpID: "r1", Kind: retireNormal, Account: "bab", App: ltApp, Host: ltOne, Incarnation: 1}); err != nil {
				t.Fatal(err)
			}
			terminated := 0
			obs, redispatch, err := l.fx.srv.terminateFenced(ctx, "bab", ltApp, ltOne, c.op, func() error {
				terminated++
				return l.fx.st.SetRetirementState("r1", lifetimeVoid)
			})
			l.bucket.setHook(nil)
			if redispatch != c.redispatch || terminated != c.terminated || errors.Is(err, errLifetimePending) != c.pending {
				t.Fatalf("terminateFenced = redispatch %v, terminated %d, %v; want %v, %d, pending %v", redispatch, terminated, err, c.redispatch, c.terminated, c.pending)
			}
			want := lifetimePending
			if c.terminated == 1 {
				want = lifetimeVoid
				raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
				if rec := decodeRec(t, raw); rec.RecordSeq != 1 || obs.ETag == beforeETag {
					t.Fatalf("fenced record = %s, want record_seq introduced and a new ETag", raw)
				}
			}
			if rows := retireRows(t, l.fx.st, ltOne); rows[0].State != want {
				t.Fatalf("row = %s, want %s", rows[0].State, want)
			}
		})
	}
}

// ---- the cutover gates the protocol -------------------------------------------

func TestCutoverGatesLifetimes(t *testing.T) {
	ctx := context.Background()
	l := newLifetimesFx(t)
	s := l.fx.srv
	// No marker: the create door writes a plain record, as main; the
	// recovery pass idles.
	if code, _, body := rawReq(t, http.MethodPost, instancesURL(l.fx, "bab", ltApp), l.member, `{"host":"`+ltOne+`"}`); code != http.StatusCreated {
		t.Fatalf("create before the marker = %d %s", code, body)
	}
	if raw := rawRecord(t, l.fx.rel, ltOne); bytes.Contains(raw, []byte("record_seq")) || bytes.Contains(raw, []byte("incarnation")) {
		t.Fatalf("record before the marker = %s, want main's plain record", raw)
	}
	if slot, _ := slotOf(t, l.fx.rel, ltOne); slot != nil || len(allocRows(t, l.fx.st, ltOne)) != 0 {
		t.Fatal("a create before the marker wrote a slot or an allocation")
	}
	if s.lifetimeRecoveryIteration(ctx) {
		t.Fatal("the recovery pass ran before the marker")
	}
	// A marker younger than the settle: every mutation 503, reads judged,
	// the pass idle.
	if code, _, body := l.cutover(t, l.operator); code != http.StatusOK {
		t.Fatalf("cutover = %d %s", code, body)
	}
	if code, _, body := rawReq(t, http.MethodPost, instancesURL(l.fx, "bab", ltApp), l.member, `{"host":"`+ltOld+`"}`); code != http.StatusServiceUnavailable || ltErr(body) != msgLifetimesDraining {
		t.Fatalf("create while draining = %d %s", code, body)
	}
	retiredSlot(t, l.fx.rel, ltFresh)
	legacyRecord(t, l.fx.rel, ltFresh, "stable")
	if code, _, _ := rawReq(t, http.MethodGet, instancesURL(l.fx, "bab", ltApp)+"/"+ltFresh, l.member, ""); code != http.StatusNotFound {
		t.Fatalf("a judged GET of an obsolete body while draining = %d, want 404", code)
	}
	if s.lifetimeRecoveryIteration(ctx) {
		t.Fatal("the recovery pass ran while draining")
	}
	// Drained and settled: the lifetime protocol.
	l.clock.Advance(lifetimeSettle)
	s.lifetimesWatchOnce(ctx)
	if !s.lifetimesOn() {
		t.Fatal("not on after the settle")
	}
	if code, _, body := rawReq(t, http.MethodPost, instancesURL(l.fx, "bab", ltApp), l.member, `{"host":"`+ltOld+`"}`); code != http.StatusCreated {
		t.Fatalf("create once on = %d %s", code, body)
	}
	a := oneAlloc(t, l.fx.st, ltOld, lifetimeCommitted)
	requireServing(t, l.fx.rel, ltApp, ltOld, 1, a.OpID)
	if !s.lifetimeRecoveryIteration(ctx) {
		t.Fatal("the recovery pass idled once on")
	}
}

// ---- dispatch by the admitted unit --------------------------------------------

// testActivationWaitsForTheCreateDoor is the create door's half of
// TestActivationWaitsForAdmittedWork: a real create admitted before the
// marker, held before its record write across it; its legacy write lands,
// and lifetimes turn on only after it ends and the settle passes.
func testActivationWaitsForTheCreateDoor(t *testing.T) {
	l := newLifetimesFx(t)
	pauses := map[string]*putPause{recKey(ltApp, ltOne): {nth: 1}}
	pausePuts(t, l.fx, pauses)
	created := make(chan int, 1)
	go func() {
		code, _, _ := rawReq(t, http.MethodPost, instancesURL(l.fx, "bab", ltApp), l.member, `{"host":"`+ltOne+`"}`)
		created <- code
	}()
	waitForSignal(t, pauses[recKey(ltApp, ltOne)].entered, "the create's record write")
	if code, st, body := l.cutover(t, l.operator); code != http.StatusOK || st.State != "draining" || st.Pending != 1 {
		t.Fatalf("cutover = %d %s, want draining with the create pending", code, body)
	}
	l.clock.Advance(lifetimeSettle + time.Second)
	l.fx.srv.lifetimesWatchOnce(context.Background())
	if l.fx.srv.lifetimesOn() {
		t.Fatal("on while a create admitted before the marker runs")
	}
	close(pauses[recKey(ltApp, ltOne)].release)
	if code := <-created; code != http.StatusCreated {
		t.Fatalf("the held create = %d", code)
	}
	raw := rawRecord(t, l.fx.rel, ltOne)
	if bytes.Contains(raw, []byte("record_seq")) || bytes.Contains(raw, []byte("incarnation")) {
		t.Fatalf("the before create wrote %s, want its legacy record", raw)
	}
	if slot, _ := slotOf(t, l.fx.rel, ltOne); slot != nil || len(allocRows(t, l.fx.st, ltOne)) != 0 {
		t.Fatal("the before create allocated a lifetime")
	}
	last := l.clock.Now()
	l.clock.Advance(lifetimeSettle - time.Second)
	l.fx.srv.lifetimesWatchOnce(context.Background())
	if l.fx.srv.lifetimesOn() {
		t.Fatal("on before the settle after the create ended")
	}
	l.clock.Advance(time.Second)
	l.fx.srv.lifetimesWatchOnce(context.Background())
	if st := l.fx.srv.cutover.status(); st.State != "on" || !st.At.Equal(last.Add(lifetimeSettle)) {
		t.Fatalf("after the settle = %+v, want on", st)
	}
}

func TestDispatchFollowsTheUnit(t *testing.T) {
	ctx := context.Background()
	l := newLifetimesFx(t)
	acct, _ := l.fx.st.AccountBySqid("bab")
	// The domain is attached before the app has an instance, so it is a
	// first-route (static) record for the detach to delete: attached after,
	// it would alias the instance and leave no record at its key.
	if _, ref := l.fx.srv.attachDomain(ctx, testSigninHold(l.fx.srv), acct, ltApp, ltDomain, "", "stable", "paul@keymail.dev"); ref != nil {
		t.Fatalf("attach = %+v", ref)
	}
	legacyRecord(t, l.fx.rel, ltOld, "stable")
	bucket := &ltStore{Store: l.fx.rel}
	l.fx.srv.cfg.Releases = bucket
	createGate, createHook := pauseNth(t, "put", recKey(ltApp, ltOne), 1)
	deleteGate, deleteHook := pauseNth(t, "delete-if-match", recKey(ltApp, ltOld), 1) // deleteRead's conditional delete
	// The legacy detach's delete is bound to its read (the fleet seed hold,
	// retireLegacyInstanceRecord), so it is a conditional delete too.
	detachGate, detachHook := pauseNth(t, "delete-if-match", recKey(ltApp, ltDomain), 1)
	bucket.setHook(chain(createHook, deleteHook, detachHook))
	// Three units admitted before the marker, each held inside its door.
	answers := make(chan string, 3)
	go func() {
		code, _, _ := rawReq(t, http.MethodPost, instancesURL(l.fx, "bab", ltApp), l.member, `{"host":"`+ltOne+`"}`)
		answers <- fmt.Sprintf("create %d", code)
	}()
	go func() {
		code, _, _ := rawReq(t, http.MethodDelete, instancesURL(l.fx, "bab", ltApp)+"/"+ltOld, l.member, "")
		answers <- fmt.Sprintf("delete %d", code)
	}()
	go func() {
		code, _, _ := rawReq(t, http.MethodDelete, domainsURL(l.fx, "bab", ltApp)+"/"+ltDomain, l.operator, "")
		answers <- fmt.Sprintf("detach %d", code)
	}()
	for what, g := range map[string]*pauseGate{"create": createGate, "delete": deleteGate, "detach": detachGate} {
		waitForSignal(t, g.entered, "the "+what)
	}
	if code, st, body := l.cutover(t, l.operator); code != http.StatusOK || st.Pending != 3 {
		t.Fatalf("cutover = %d %s, want draining with three units", code, body)
	}
	createGate.open()
	deleteGate.open()
	detachGate.open()
	got := map[string]bool{}
	for i := 0; i < 3; i++ {
		got[<-answers] = true
	}
	for _, want := range []string{"create 201", "delete 200", "detach 200"} {
		if !got[want] {
			t.Fatalf("answers = %v, want %s", got, want)
		}
	}
	// Each took the legacy path: a plain record, no slot, no intent, and
	// deletes with no retirement.
	if raw := rawRecord(t, l.fx.rel, ltOne); bytes.Contains(raw, []byte("incarnation")) || bytes.Contains(raw, []byte("record_seq")) {
		t.Fatalf("the before create wrote %s", raw)
	}
	for _, host := range []string{ltOne, ltOld, ltDomain} {
		if slot, _ := slotOf(t, l.fx.rel, host); slot != nil || len(allocRows(t, l.fx.st, host)) != 0 || len(retireRows(t, l.fx.st, host)) != 0 {
			t.Fatalf("%s: a before unit wrote a slot or an intent", host)
		}
	}
	bucket.setHook(nil)
	l.clock.Advance(lifetimeSettle)
	l.fx.srv.lifetimesWatchOnce(ctx)
	if !l.fx.srv.lifetimesOn() {
		t.Fatal("not on")
	}
	// An on unit's create takes createRecordWithLifetime.
	if code, _, body := rawReq(t, http.MethodPost, instancesURL(l.fx, "bab", ltApp), l.member, `{"host":"`+ltFresh+`"}`); code != http.StatusCreated {
		t.Fatalf("create once on = %d %s", code, body)
	}
	a := oneAlloc(t, l.fx.st, ltFresh, lifetimeCommitted)
	requireServing(t, l.fx.rel, ltApp, ltFresh, 1, a.OpID)
	// An on unit's delete retires through the tombstone (Task 4): the slot
	// retires before the key is gone, and a retirement row commits.
	if code, _, body := rawReq(t, http.MethodDelete, instancesURL(l.fx, "bab", ltApp)+"/"+ltFresh, l.member, ""); code != http.StatusOK {
		t.Fatalf("delete once on = %d %s", code, body)
	}
	if slot, _ := slotOf(t, l.fx.rel, ltFresh); slot == nil || slot.State != provision.SlotRetired || len(retireRows(t, l.fx.st, ltFresh)) != 1 {
		t.Fatalf("slot = %+v: the on delete retires through the tombstone", slot)
	}
	// And an on unit's readDeletedRecord is the judge's: a body under a
	// retired slot is stale.
	retiredSlot(t, l.fx.rel, ltOld)
	legacyRecord(t, l.fx.rel, ltOld, "stable")
	if obs, err := l.fx.srv.readDeletedRecord(onCtx(t, l.fx.srv), "bab", ltApp, ltOld); err != nil || !obs.Present || obs.Verdict != provision.LifetimeStale {
		t.Fatalf("readDeletedRecord of a stale body = %+v %v: want the judged stale observation", obs, err)
	}
}

// ---- the lock order -------------------------------------------------------------

// lockChecker sees every lock through lifetimeLockHook and records an
// inversion: any lock waited for under a hostname lock, or a lock earlier in
// hostLockRank waited for under a later one (an account lock under an app
// lock, say).
type lockChecker struct {
	mu   sync.Mutex
	held map[string][]string // goroutine -> held locks, in order
	seq  []string            // every lock as it is held: "<goroutine> <kind> <key>"
	errs []string
}

// hostLockRank is the documented order down to the hostname: platform
// lifecycle, then account/plan (lockPlatformLifecycle, lockAccount), then
// the app lock, then the hostname (lockApp, withHostname). Nothing may wait
// for a lock of a lower rank while it holds one of a higher rank. (lockRank,
// TestLockOrderLifecycleAccountBilling's, is the order down to billing.)
var hostLockRank = map[string]int{"platform": 0, "account": 1, "app": 2, "host": 3}

func lockKind(lock string) string { return strings.SplitN(lock, " ", 2)[0] }

func ltGoroutine() string {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	return strings.Fields(string(buf[:n]))[1]
}

func installLockChecker(t *testing.T) *lockChecker {
	t.Helper()
	c := &lockChecker{held: map[string][]string{}}
	h := func(kind, key, event string) {
		g := ltGoroutine()
		c.mu.Lock()
		defer c.mu.Unlock()
		lock := kind + " " + key
		switch event {
		case lockWaiting:
			for _, h := range c.held[g] {
				hr, hok := hostLockRank[lockKind(h)]
				wr, wok := hostLockRank[kind]
				if strings.HasPrefix(h, "host ") || (hok && wok && hr > wr) {
					c.errs = append(c.errs, fmt.Sprintf("%s waited for while %s is held", lock, h))
				}
			}
		case lockHeld:
			c.held[g] = append(c.held[g], lock)
			c.seq = append(c.seq, g+" "+lock)
		case lockReleased:
			hs := c.held[g]
			for i := len(hs) - 1; i >= 0; i-- {
				if hs[i] == lock {
					c.held[g] = append(hs[:i], hs[i+1:]...)
					break
				}
			}
		}
	}
	lifetimeLockHook.Store(&h)
	t.Cleanup(func() { lifetimeLockHook.Store(nil) })
	return c
}

// taken is every lock held whose "<kind> <key>" starts with prefix, in
// the order they were taken.
func (c *lockChecker) taken(prefix string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, s := range c.seq {
		f := strings.SplitN(s, " ", 2)
		if strings.HasPrefix(f[1], prefix) {
			out = append(out, f[1])
		}
	}
	return out
}

// appAndHost is the app and hostname locks taken, in order. A capped door
// takes the account lock (planLock) before the app lock, as hostLockRank
// allows; check catches it taken out of order.
func (c *lockChecker) appAndHost() []string {
	var out []string
	for _, l := range c.taken("") {
		if k := lockKind(l); k == "app" || k == "host" {
			out = append(out, l)
		}
	}
	return out
}

func (c *lockChecker) check(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.errs) > 0 {
		t.Fatalf("lock order violated:\n%s", strings.Join(c.errs, "\n"))
	}
}

func TestLockOrderIsRespected(t *testing.T) {
	t.Run("console doors and recovery", testLockOrderOfTheDoors)
	t.Run("seed and import doors", func(t *testing.T) {
		clock := useLifetimesClock(t)
		f := newFromFixture(t, 3)
		turnLifetimesOn(t, f.fx.srv, clock)
		c := installLockChecker(t)
		const host = "copy.shop.example.com"
		if code, out := f.create(t, `{"host":"`+host+`","from":{"host":"`+fromSource+`"}}`); code != http.StatusAccepted {
			t.Fatalf("--from create = %d %v", code, out)
		}
		f.fx.srv.seedCopies.Wait()
		if got := c.appAndHost(); len(got) < 2 || got[0] != "app bab/"+fromApp || got[1] != "host "+host {
			t.Fatalf("the --from create took %v, want the app lock then the hostname", got)
		}
		code, out := beginImport(t, f, importHost, importSHA, 4096)
		f.requireBegun(t, code, out, importHost)
		if got := c.taken("host " + importHost); len(got) != 1 {
			t.Fatalf("the import took the hostname %v, want once", got)
		}
		c.check(t)
	})
}

func testLockOrderOfTheDoors(t *testing.T) {
	l := newLtOn(t)
	c := installLockChecker(t)
	// The create door: the app lock, then the hostname.
	if code, body := l.create(t, ltOne); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	if got := c.appAndHost(); len(got) < 2 || got[0] != "app bab/shop" || got[1] != "host "+ltOne {
		t.Fatalf("the create took %v, want the app lock then the hostname", got)
	}
	// A create under shop retiring web's orphan slot takes no lock of web.
	writeSlot(t, l.fx.rel, ltOld, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: "web", Intent: "create lost"})
	if code, body := l.create(t, ltOld); code != http.StatusCreated {
		t.Fatalf("create over an orphan = %d %s", code, body)
	}
	if got := c.taken("app bab/web"); len(got) != 0 {
		t.Fatalf("the orphan retirement took %v", got)
	}
	// Attach and detach, through the API and the browser.
	if code, _, body := rawReq(t, http.MethodPost, domainsURL(l.fx, "bab", ltApp), l.operator, `{"host":"`+ltDomain+`","kind":"static","channel":"stable"}`); code != http.StatusOK {
		t.Fatalf("attach = %d %s", code, body)
	}
	if code, _, body := rawReq(t, http.MethodDelete, domainsURL(l.fx, "bab", ltApp)+"/"+ltDomain, l.operator, ""); code != http.StatusOK {
		t.Fatalf("detach = %d %s", code, body)
	}
	if _, ref := l.attach(t, onCtx(t, l.fx.srv), ltApp); ref != nil {
		t.Fatalf("attach = %+v", ref)
	}
	b := signInPaul(t, l.fx)
	if code, _, body := postForm(t, b, l.fx.u("/apps/shop/domains/detach"),
		url.Values{"csrf": {sessionToken(t, l.fx, b)}, "host": {ltDomain}, "confirm": {ltDomain}}); code != http.StatusSeeOther {
		t.Fatalf("browser detach = %d %s", code, body)
	}
	// The delete door's admission.
	if code, _, body := rawReq(t, http.MethodDelete, instancesURL(l.fx, "bab", ltApp)+"/"+ltOne, l.member, ""); code != http.StatusOK {
		t.Fatalf("delete = %d %s", code, body)
	}
	// Recovery: an allocation, an allocation cancelled with its slot, and an
	// orphan retirement.
	l.pendingCreate(t, ltFresh, "record")
	recoverOn(t, l.fx.srv)
	l.pendingCreate(t, "two.shop.example.com", "record")
	etag := writeSlot(t, l.fx.rel, "three.shop.example.com", provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: "web", Intent: "create lost"})
	if err := l.fx.st.BeginRetirement(Retirement{OpID: "orphan-3", Kind: retireOrphan, Account: "bab", App: "web", Host: "three.shop.example.com", Incarnation: 1, SlotETag: etag, SlotIntent: "create lost"}); err != nil {
		t.Fatal(err)
	}
	trashShop(t, l)
	recoverOn(t, l.fx.srv)
	oneAlloc(t, l.fx.st, "two.shop.example.com", lifetimeVoid)
	if rows := retireRows(t, l.fx.st, "three.shop.example.com"); len(rows) != 1 || rows[0].State != lifetimeCommitted {
		t.Fatalf("orphan retirement = %+v", rows)
	}
	// The purge with lifetimes (Task 4): the app lock, then each hostname.
	if err := purgeCore(t, l.fx.srv, onCtx(t, l.fx.srv), time.Time{}); err != nil {
		t.Fatalf("purge = %v", err)
	}
	c.check(t)
}

func TestRecoveryWaitsForAnotherPendingOperation(t *testing.T) {
	l := newLtOn(t)
	l.pendingCreate(t, ltOne, "record")
	// Another operation's intent for the hostname (a retirement with no
	// captured slot, which recovery cannot settle): the allocation is not
	// touched while it is pending.
	if err := l.fx.st.BeginRetirement(Retirement{OpID: "other", Kind: retireNormal, Account: "bab", App: ltApp, Host: ltOne, Incarnation: 1}); err != nil {
		t.Fatal(err)
	}
	recoverOn(t, l.fx.srv)
	oneAlloc(t, l.fx.st, ltOne, lifetimePending)
	if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); raw != nil {
		t.Fatal("recovery wrote the record while another operation was pending")
	}
	if err := l.fx.st.SetRetirementState("other", lifetimeVoid); err != nil {
		t.Fatal(err)
	}
	recoverOn(t, l.fx.srv)
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
}

// hostLockEntries is how many hostnames withHostname holds state for.
func hostLockEntries(s *Server) int {
	s.hostLocks.mu.Lock()
	defer s.hostLocks.mu.Unlock()
	return len(s.hostLocks.m)
}

func lifetimeLoggedEntries(s *Server) map[string]time.Time {
	out := map[string]time.Time{}
	s.lifetimeLogged.Range(func(k, v any) bool { out[k.(string)] = v.(time.Time); return true })
	return out
}

// The hostname exclusion and the hourly log throttle keep bounded state:
// a hostname's entry goes when its last holder or waiter is done, and log
// keys older than two hours are pruned when a line is logged (final review
// F7). Two requests on one hostname still exclude each other.
func TestLifetimeLockAndLogStateIsBounded(t *testing.T) {
	l := newLtOn(t)
	for i := 0; i < 40; i++ {
		host := "gone" + strconv.Itoa(i) + ".shop.example.com"
		if code, body := l.del(t, host); code != http.StatusOK {
			t.Fatalf("delete of an absent %s = %d %s, want its idempotent 200", host, code, body)
		}
	}
	for i := 0; i < 200; i++ {
		_ = l.fx.srv.withHostname("h"+strconv.Itoa(i)+".shop.example.com", func() error { return nil })
	}
	if n := hostLockEntries(l.fx.srv); n != 0 {
		t.Fatalf("%d hostname lock entries after every request completed, want 0", n)
	}

	// Exclusion: a second request on the hostname waits for the first, and
	// the entry stays while either holds or waits for it.
	held, release, second := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		_ = l.fx.srv.withHostname(ltOne, func() error { close(held); <-release; return nil })
	}()
	waitForSignal(t, held, "the first holder")
	done := make(chan struct{})
	go func() {
		_ = l.fx.srv.withHostname(ltOne, func() error { close(second); return nil })
		close(done)
	}()
	select {
	case <-second:
		t.Fatal("the second request ran while the first held the hostname")
	case <-time.After(100 * time.Millisecond):
	}
	if n := hostLockEntries(l.fx.srv); n != 1 {
		t.Fatalf("%d entries while one holds and one waits, want 1", n)
	}
	close(release)
	waitForSignal(t, done, "the second request")
	if n := hostLockEntries(l.fx.srv); n != 0 {
		t.Fatalf("%d entries after both, want 0", n)
	}

	// The log throttle: completed operations' keys older than two hours go
	// when the next line is logged; a recent key and its throttle stay.
	now := time.Now()
	for i := 0; i < 300; i++ {
		l.fx.srv.lifetimeLogged.Store("retirement done"+strconv.Itoa(i), now.Add(-3*time.Hour))
	}
	l.fx.srv.lifetimeLogged.Store("retirement recent", now.Add(-time.Hour+time.Minute))
	l.fx.srv.lifetimeLogHourly("retirement new", "console: test line %d", 1)
	got := lifetimeLoggedEntries(l.fx.srv)
	if _, ok := got["retirement new"]; !ok || len(got) != 2 {
		t.Fatalf("after a logged line the throttle holds %d keys, want the recent one and the new one", len(got))
	}
	at := got["retirement recent"]
	l.fx.srv.lifetimeLogHourly("retirement recent", "console: test line %d", 2)
	if again := lifetimeLoggedEntries(l.fx.srv)["retirement recent"]; !again.Equal(at) {
		t.Fatal("a key logged within the hour was logged again")
	}
}

// A live slot of this key with a present body it does not vouch for (corrupt
// or stale) is not an orphan: the create cleans it up as Task 4's cases (d)
// and (g) do, the corrupt bytes copied aside first, the slot retired before
// the body leaves, and only then the successor allocated. A quarantine copy
// that fails touches nothing (final review 2, R1).
func TestCreateCleansUpAPresentBodyUnderItsOwnLiveSlot(t *testing.T) {
	ctx := context.Background()
	const malformed = `{"schema":1,"host":`
	quarantineKey := regexp.MustCompile(`^control/quarantine/bab/` + ltApp + `/` + regexp.QuoteMeta(ltOne) + `\.[0-9]+\.json$`)
	arrange := func(t *testing.T, body []byte) (ltOn, string, string) {
		t.Helper()
		l := newLtOn(t)
		slotETag := writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 2, State: provision.SlotLive, Account: "bab", App: ltApp, Intent: "create lost"})
		etag, err := l.fx.rel.Put(ctx, recKey(ltApp, ltOne), body, "")
		if err != nil {
			t.Fatal(err)
		}
		return l, slotETag, etag
	}
	// atDelete checks, when the body is deleted, that the slot is already
	// retired and no allocation has begun.
	atDelete := func(t *testing.T, l ltOn, seen *bool) func(string, string) error {
		return func(op, key string) error {
			if op != "delete-if-match" || key != recKey(ltApp, ltOne) {
				return nil
			}
			*seen = true
			slot, _, err := provision.ReadHostIncarnation(ctx, l.fx.rel, ltOne)
			if err != nil || slot == nil || slot.State != provision.SlotRetired || slot.Incarnation != 2 || !slotOwnedBy(slot, "bab", ltApp) {
				t.Errorf("at the body's delete the slot is %+v (%v), want shop's incarnation 2 retired", slot, err)
			}
			if rows := allocRows(t, l.fx.st, ltOne); len(rows) != 0 {
				t.Errorf("an allocation began before the body left: %+v", rows)
			}
			return nil
		}
	}
	for name, c := range map[string]struct {
		body       []byte
		quarantine bool
	}{
		"a corrupt body": {[]byte(malformed), true},
		"a stale body": {func() []byte {
			b, _ := json.Marshal(provision.Record{Schema: 1, Host: ltOne, Slug: "one", App: ltApp, Account: "bab", Channel: "stable", Incarnation: 1, CreatedAt: time.Now().UTC()})
			return b
		}(), false},
	} {
		t.Run(name, func(t *testing.T) {
			l, _, _ := arrange(t, c.body)
			var seen bool
			l.bucket.setHook(atDelete(t, l, &seen))
			code, out := l.create(t, ltOne)
			if code != http.StatusCreated {
				t.Fatalf("create = %d %s, want 201", code, out)
			}
			if !seen {
				t.Fatal("the body was never deleted on its ETag")
			}
			keys, err := l.fx.rel.List(ctx, "control/quarantine/")
			if err != nil {
				t.Fatal(err)
			}
			if !c.quarantine {
				if len(keys) != 0 {
					t.Fatalf("a stale body was quarantined: %v", keys)
				}
			} else {
				if len(keys) != 1 || !quarantineKey.MatchString(keys[0]) {
					t.Fatalf("quarantine keys = %v, want one control/quarantine/bab/%s/%s.<nanos>.json", keys, ltApp, ltOne)
				}
				if got, _, err := l.fx.rel.Get(ctx, keys[0]); err != nil || string(got) != malformed {
					t.Fatalf("quarantined bytes = %q (%v), want the corrupt body exactly", got, err)
				}
			}
			rets := retireRows(t, l.fx.st, ltOne)
			if len(rets) != 1 || rets[0].Kind != retireCleanup || rets[0].State != lifetimeCommitted || rets[0].Incarnation != 2 {
				t.Fatalf("retirements = %+v, want one committed cleanup at 2", rets)
			}
			a := oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
			requireServing(t, l.fx.rel, ltApp, ltOne, 3, a.OpID)
			// The order in the bucket: copy aside, slot retired, body
			// removed, then the successor's slot.
			var order []string
			slotPuts := 0
			l.bucket.mu.Lock()
			ops := append([]string(nil), l.bucket.ops...)
			l.bucket.mu.Unlock()
			for _, op := range ops {
				switch {
				case strings.HasPrefix(op, "put control/quarantine/"):
					order = append(order, "quarantine")
				case op == "put "+provision.HostIncarnationKey(ltOne):
					slotPuts++
					order = append(order, "slot"+strconv.Itoa(slotPuts))
				case op == "delete-if-match "+recKey(ltApp, ltOne):
					order = append(order, "delete")
				}
			}
			want := "slot1,delete,slot2"
			if c.quarantine {
				want = "quarantine," + want
			}
			if strings.Join(order, ",") != want {
				t.Fatalf("bucket order = %v, want %s", order, want)
			}
		})
	}
	t.Run("a quarantine copy that fails", func(t *testing.T) {
		l, slotETag, etag := arrange(t, []byte(malformed))
		l.bucket.setHook(func(op, key string) error {
			if op == "put" && strings.HasPrefix(key, "control/quarantine/") {
				return errBucketDown
			}
			return nil
		})
		code, out := l.create(t, ltOne)
		if code != http.StatusBadGateway || ltErr(out) != msgLifetimeCreatePending {
			t.Fatalf("create = %d %s, want the pending 502", code, out)
		}
		if raw, e := rawOf(t, l.fx.rel, ltApp, ltOne); string(raw) != malformed || e != etag {
			t.Fatalf("the record after a failed copy = %q %s, want its bytes on %s", raw, e, etag)
		}
		if _, e := slotOf(t, l.fx.rel, ltOne); e != slotETag {
			t.Fatal("the slot moved after a failed copy")
		}
		if r, a := retireRows(t, l.fx.st, ltOne), allocRows(t, l.fx.st, ltOne); len(r) != 0 || len(a) != 0 {
			t.Fatalf("a failed copy left retirements %+v and allocations %+v", r, a)
		}
	})
}

// A create over a retired slot of another owner advances the slot, then
// fails removing that owner's stale body. Recovery, after a restart, finishes
// the removal before it commits (merge review 5): the previous owner's
// record is gone from the bucket, and a removal that fails again keeps the
// allocation pending until it succeeds.
func TestRecoveryRemovesThePreviousOwnersStaleRecord(t *testing.T) {
	for _, recoveryFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("recovery's removal fails first: %v", recoveryFails), func(t *testing.T) {
			ctx := context.Background()
			l := newLtOn(t)
			writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 2, State: provision.SlotRetired, Account: "bab", App: "web", Intent: "retire y"})
			webBody, _ := json.Marshal(provision.Record{Schema: 1, Host: ltOne, App: "web", Account: "bab", Channel: "stable", Incarnation: 2, CreatedAt: time.Now().UTC()})
			if _, err := l.fx.rel.Put(ctx, recKey("web", ltOne), webBody, ""); err != nil {
				t.Fatal(err)
			}
			l.bucket.setHook(failNth("delete-if-match", recKey("web", ltOne), 1, false))
			code, body := l.create(t, ltOne)
			l.bucket.setHook(nil)
			if code != http.StatusBadGateway || ltErr(body) != msgLifetimeCreatePending {
				t.Fatalf("create failing the previous owner's removal = %d %s, want 502 pending", code, body)
			}
			oneAlloc(t, l.fx.st, ltOne, lifetimePending)
			pending, err := l.fx.st.PendingAllocations()
			if err != nil || len(pending) != 1 || pending[0].PrevOwnerKey != recKey("web", ltOne) {
				t.Fatalf("pending = %+v %v, want the previous owner's key persisted", pending, err)
			}
			if slot, _ := slotOf(t, l.fx.rel, ltOne); slot == nil || slot.State != provision.SlotLive || slot.App != ltApp {
				t.Fatalf("slot = %+v, want shop's live slot", slot)
			}
			if raw, _ := rawOf(t, l.fx.rel, "web", ltOne); raw == nil {
				t.Fatal("fixture: web's stale body is already gone")
			}
			srv := l.restart(t)
			if recoveryFails {
				l.bucket.setHook(failNth("delete-if-match", recKey("web", ltOne), 1, false))
				recoverOn(t, srv)
				l.bucket.setHook(nil)
				oneAlloc(t, l.fx.st, ltOne, lifetimePending)
				if raw, _ := rawOf(t, l.fx.rel, "web", ltOne); raw == nil {
					t.Fatal("the failed removal removed the body")
				}
			}
			recoverOn(t, srv)
			oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
			if raw, _ := rawOf(t, l.fx.rel, "web", ltOne); raw != nil {
				t.Fatalf("web's stale body survived recovery: %s", raw)
			}
			requireServing(t, l.fx.rel, ltApp, ltOne, 3, "")
		})
	}
}

// With lifetimes off, the recovery and migration passes are Waiting, not
// Not run yet, and the operator's jobs table says so (O1.4).
func TestLifetimeRecoveryWaitingIsRecorded(t *testing.T) {
	l := newLifetimesFx(t)
	l.fx.srv.cfg.LifetimesMigrate = true
	if l.fx.srv.lifetimeRecoveryIteration(context.Background()) {
		t.Fatal("recovery ran with the cutover off")
	}
	if ran, _ := l.fx.srv.incarnationMigrationPass(context.Background()); ran {
		t.Fatal("migration ran with the cutover off")
	}
	for _, name := range []string{"StartLifetimeRecoveryPass", "StartIncarnationMigrationPass"} {
		st, ok := jobStatusOf(l.fx.srv, name)
		if !ok || st.Skip != JobSkipWaiting || st.SkipNote != jobNoteLifetimesOff {
			t.Fatalf("%s = %+v (present %v), want Waiting with its note", name, st, ok)
		}
	}
	c := signInOperator(t, l.fx)
	status, _, body := get(t, c, l.fx.ts.URL+"/fleet/boxes")
	if status != 200 {
		t.Fatalf("/fleet/boxes = %d", status)
	}
	jobs := body[strings.Index(body, `id="jobs"`):]
	for _, name := range []string{"StartLifetimeRecoveryPass", "StartIncarnationMigrationPass"} {
		row := jobs[strings.Index(jobs, ">"+jobLabels[name]+"<"):]
		row = row[:strings.Index(row, "</div>")]
		if !strings.Contains(row, ">"+jobWordWaiting+"</span>") || !strings.Contains(row, jobNoteLifetimesOff) {
			t.Errorf("%s row lacks Waiting and its note: %s", name, row)
		}
	}
}
