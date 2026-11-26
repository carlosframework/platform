package domains

// A randomized interleaving simulation of the import invariant
// (certimport_invariant.go). Every store call first lets a seeded RNG run
// one other operation to completion (nesting at most two deep), so writers,
// removers, the reconcile, attaches and detaches overlap at every point a
// real bucket would let them. The invariant's properties are checked at the
// instant each import mutation lands (S3, S5) and after every operation
// returns (S1, S2, S4, S7); S6 is checked when a writer withdraws. Claim
// reads (persistent and transient), entry reads, Puts, deletes and listings
// can fail, any operation's context can be cancelled mid-flight, and one
// seed in ten runs on a store without conditional delete. A failure prints
// its seed:
// go test ./internal/domains/ -run TestImportInvariantSim -sim.seed=<n>

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"math/big"
	mrand "math/rand"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

var (
	simSeed  = flag.Int64("sim.seed", -1, "TestImportInvariantSim: run only this seed")
	simSeeds = flag.Int("sim.seeds", 2000, "TestImportInvariantSim: seeds to run")
)

const (
	simHost  = "shop.example.com"
	simOps   = 50
	simDepth = 2
)

// ---- the in-memory bucket ---------------------------------------------------

type simObj struct {
	body []byte
	etag string
	seq  int // the Put that wrote it, in store order
}

var errSimInjected = errors.New("sim: injected read failure")

// simStore is a bucket with CAS Put, conditional delete and injectable
// claim-read and listing failures. Every call first runs w.beforeCall, and
// every import mutation is checked by w.onImportMutation at its instant.
type simStore struct {
	w            *simWorld
	objs         map[string]simObj
	n            int
	failGet      bool // every claim Get fails
	failNext     int  // the next n claim Gets fail (a transient failure)
	failEntryGet bool // import entry Gets fail
	failPut      bool // Puts fail without writing
	failDelete   bool // deletes fail without deleting
	failList     bool
}

func (s *simStore) anyFailure() bool {
	return s.failGet || s.failNext > 0 || s.failEntryGet || s.failPut || s.failDelete || s.failList
}

// enter is every call's prologue: the interleaving hook, then the
// caller's context.
func (s *simStore) enter(ctx context.Context) error {
	s.w.beforeCall()
	if err := ctx.Err(); err != nil {
		s.w.sawFailure = true
		return err
	}
	return nil
}

// simNoCond is the same bucket without conditional delete.
type simNoCond struct{ s *simStore }

func (n simNoCond) Get(ctx context.Context, key string) ([]byte, string, error) {
	return n.s.Get(ctx, key)
}
func (n simNoCond) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	return n.s.Put(ctx, key, body, ifMatch)
}
func (n simNoCond) Delete(ctx context.Context, key string) error { return n.s.Delete(ctx, key) }
func (n simNoCond) List(ctx context.Context, prefix string) ([]string, error) {
	return n.s.List(ctx, prefix)
}
func (n simNoCond) ListDirs(ctx context.Context, prefix string) ([]string, error) { return nil, nil }

var _ release.ConditionalDeleter = (*simStore)(nil)

func (s *simStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := s.enter(ctx); err != nil {
		s.w.noteClaimRead(key, nil, false, err)
		return nil, "", err
	}
	s.w.tracef("%*s  get %s", 2*len(s.w.stack), "", key)
	if strings.HasPrefix(key, ClaimsPrefix) && (s.failGet || s.failNext > 0) {
		if s.failNext > 0 {
			s.failNext--
		}
		s.w.sawFailure = true
		s.w.noteClaimRead(key, nil, false, errSimInjected)
		return nil, "", errSimInjected
	}
	if key == ImportKey(simHost) && s.failEntryGet {
		s.w.sawFailure = true
		return nil, "", errSimInjected
	}
	o, ok := s.objs[key]
	if !ok {
		s.w.noteClaimRead(key, nil, true, nil)
		return nil, "", fmt.Errorf("sim: %s: %w", key, os.ErrNotExist)
	}
	s.w.noteClaimRead(key, o.body, false, nil)
	return append([]byte(nil), o.body...), o.etag, nil
}

func (s *simStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if err := s.enter(ctx); err != nil {
		return "", err
	}
	s.w.tracef("%*s  put %s if-match %q", 2*len(s.w.stack), "", key, ifMatch)
	if s.failPut {
		s.w.sawFailure = true
		return "", errSimInjected
	}
	o, ok := s.objs[key]
	if (ifMatch == "" && ok) || (ifMatch != "" && (!ok || o.etag != ifMatch)) {
		return "", fmt.Errorf("sim: %s: %w", key, release.ErrCASConflict)
	}
	s.n++
	etag := fmt.Sprintf(`"e%d"`, s.n)
	s.w.onImportMutation(key, o, ok, body)
	if key == ClaimKey(simHost) && !ok {
		s.w.claimBorn = s.n
	}
	s.objs[key] = simObj{body: append([]byte(nil), body...), etag: etag, seq: s.n}
	return etag, nil
}

func (s *simStore) Delete(ctx context.Context, key string) error {
	if err := s.enter(ctx); err != nil {
		return err
	}
	if s.failDelete {
		s.w.sawFailure = true
		return errSimInjected
	}
	if o, ok := s.objs[key]; ok {
		s.w.onImportMutation(key, o, true, nil)
		delete(s.objs, key)
	}
	return nil
}

func (s *simStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	if err := s.enter(ctx); err != nil {
		return err
	}
	s.w.tracef("%*s  delete-if-match %s %s", 2*len(s.w.stack), "", key, etag)
	s.w.onWithdraw(key)
	if s.failDelete {
		s.w.sawFailure = true
		return errSimInjected
	}
	o, ok := s.objs[key]
	if !ok {
		return nil
	}
	if o.etag != etag {
		return fmt.Errorf("sim: %s: %w", key, release.ErrCASConflict)
	}
	s.w.onImportMutation(key, o, true, nil)
	delete(s.objs, key)
	return nil
}

func (s *simStore) List(ctx context.Context, prefix string) ([]string, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	if s.failList {
		s.w.sawFailure = true
		return nil, errSimInjected
	}
	var out []string
	for k := range s.objs {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (s *simStore) ListDirs(ctx context.Context, prefix string) ([]string, error) { return nil, nil }

// ---- the world ----------------------------------------------------------------

type simActor struct{ account, app string }

var simActors = []simActor{{"acca", "web"}, {"acca", "api"}, {"accb", "web"}}

type simOp struct {
	id    int
	kind  string // write, remove, reconcile, attach, detach, verify, toggle
	actor simActor
}

type simWorld struct {
	t          *testing.T
	seed       int64
	rng        *mrand.Rand
	st         *simStore
	clock      int
	depth      int
	nextID     int
	stack      []simOp
	pkcs8      []byte
	leaf       []byte
	sawFailure bool
	nested     int // ops started, for S4's "nothing ran during the pass"
	// lastPut is, per op id, the revision and mutation number of its last
	// import Put; importMuts numbers every import mutation and lastBy says
	// which op made the latest one.
	lastPut    map[int][2]int
	importMuts int
	lastBy     int
	failed     string
	trace      bool
	// claimBorn is the Put that created the current claim. An entry
	// written before it was confirmed against an earlier acquisition that
	// collided on all four binding fields: the same authority by
	// definition, served while it matches, but not protected from a
	// deleter that saw the claim gone in between.
	claimBorn int
	// noCond: this seed's store cannot delete conditionally.
	noCond bool
	// cancels are the running ops' context cancels, innermost last;
	// cancelled marks the ops whose context was cancelled.
	cancels   []context.CancelFunc
	cancelled map[int]bool
	// opBinding is each write op's binding (captured when it builds its
	// entry); confirm is its claim reads since: consecutive failures, and
	// whether the last good read matched the binding.
	opBinding map[int]ImportBinding
	confirm   map[int]*simConfirm
}

type simConfirm struct {
	fails   int
	read    bool
	matched bool
}

// noteClaimRead records a write op's claim reads for S6.
func (w *simWorld) noteClaimRead(key string, body []byte, absent bool, err error) {
	if key != ClaimKey(simHost) || len(w.stack) == 0 {
		return
	}
	op := w.stack[len(w.stack)-1]
	if op.kind != "write" {
		return
	}
	cf := w.confirm[op.id]
	if cf == nil {
		cf = &simConfirm{}
		w.confirm[op.id] = cf
	}
	if err != nil {
		cf.fails++
		cf.read = false
		return
	}
	cf.fails, cf.read, cf.matched = 0, true, false
	b, ok := w.opBinding[op.id]
	if !ok || absent {
		return
	}
	var c Claim
	if json.Unmarshal(body, &c) == nil && b.Matches(c) {
		cf.matched = true
	}
}

// onWithdraw is S6: a writer withdraws its entry only after a confirmed
// mismatch or absence, or once three confirm reads have failed.
func (w *simWorld) onWithdraw(key string) {
	if key != ImportKey(simHost) || len(w.stack) == 0 {
		return
	}
	op := w.stack[len(w.stack)-1]
	if op.kind != "write" {
		return
	}
	cf := w.confirm[op.id]
	switch {
	case cf == nil:
		w.fail("S6: op %d withdrew without reading the claim", op.id)
	case cf.read && cf.matched:
		w.fail("S6: op %d withdrew though its confirm read matched", op.id)
	case !cf.read && cf.fails < 3:
		w.fail("S6: op %d withdrew after %d failed confirm read(s), fewer than three", op.id, cf.fails)
	}
}

func (w *simWorld) store() release.Store {
	if w.noCond {
		return simNoCond{w.st}
	}
	return w.st
}

func (w *simWorld) tracef(format string, a ...any) {
	if w.trace {
		w.t.Logf(format, a...)
	}
}

func (w *simWorld) claimText() string {
	c := w.truthClaim()
	if c == nil {
		return "none"
	}
	return fmt.Sprintf("%s/%s %s pending=%v", c.Account, c.App, c.CreatedAt, c.Pending)
}

func (w *simWorld) importText() string {
	b, o, ok := w.truthImport()
	if !ok {
		return "none"
	}
	return fmt.Sprintf("%s/%s %s %s", b.Account, b.App, b.ClaimCreated, o.etag)
}

func (w *simWorld) fail(format string, a ...any) {
	if w.failed == "" {
		w.failed = fmt.Sprintf(format, a...)
	}
}

func (w *simWorld) beforeCall() {
	if w.failed != "" {
		return
	}
	if len(w.cancels) > 0 && w.rng.Intn(40) == 0 {
		w.cancels[len(w.cancels)-1]()
		w.cancelled[w.stack[len(w.stack)-1].id] = true
	}
	if w.depth >= simDepth || w.rng.Intn(3) != 0 {
		return
	}
	w.depth++
	w.runOp()
	w.depth--
}

// truthClaim reads the claim straight from the map: no hook, no failure.
func (w *simWorld) truthClaim() *Claim {
	o, ok := w.st.objs[ClaimKey(simHost)]
	if !ok {
		return nil
	}
	var c Claim
	if err := json.Unmarshal(o.body, &c); err != nil {
		w.fail("claim does not parse: %v", err)
		return nil
	}
	return &c
}

// bindingOf reads an entry's binding block alone.
func bindingOf(raw []byte) (ImportBinding, bool) {
	b, _ := pem.Decode(raw)
	if b == nil || b.Type != importBindingType {
		return ImportBinding{}, false
	}
	return ImportBinding{Host: b.Headers["Host"], Account: b.Headers["Account"], App: b.Headers["App"],
		ClaimCreated: b.Headers["Claim-Created"]}, true
}

func (w *simWorld) truthImport() (ImportBinding, simObj, bool) {
	o, ok := w.st.objs[ImportKey(simHost)]
	if !ok {
		return ImportBinding{}, simObj{}, false
	}
	b, ok2 := bindingOf(o.body)
	if !ok2 {
		w.fail("stored import has no binding")
	}
	return b, o, true
}

// onImportMutation is S5 (and S3 for the reconcile) at the instant a
// mutation lands: an entry bound to the current claim is replaced or
// deleted only by a WriteImport or RemoveImport of the current holder.
func (w *simWorld) onImportMutation(key string, before simObj, existed bool, after []byte) {
	if key != ImportKey(simHost) {
		return
	}
	op := w.stack[len(w.stack)-1]
	if w.noCond {
		w.fail("S7: op %d (%s) changed an import on a store without conditional delete", op.id, op.kind)
	}
	w.importMuts++
	w.lastBy = op.id
	if after != nil {
		w.lastPut[op.id] = [2]int{w.st.n, w.importMuts}
	}
	if !existed {
		return
	}
	b, _ := bindingOf(before.body)
	c := w.truthClaim()
	if c == nil || !b.Matches(*c) || before.seq < w.claimBorn {
		return
	}
	if (op.kind == "write" || op.kind == "remove") && op.actor.account == c.Account && op.actor.app == c.App {
		return
	}
	what := "replaced"
	if after == nil {
		what = "deleted"
	}
	label := "S5"
	if op.kind == "reconcile" {
		label = "S3"
	}
	w.fail("%s: op %d (%s by %v) %s an entry bound to the current claim %+v", label, op.id, op.kind, op.actor, what, b)
}

func (w *simWorld) entryFor(opID int, actor simActor) func(Claim) []byte {
	return func(c Claim) []byte {
		b := ImportBinding{Host: simHost, Account: actor.account, App: actor.app, ClaimCreated: c.CreatedAt}
		w.opBinding[opID] = b
		return EncodeImport(b, w.pkcs8, [][]byte{w.leaf})
	}
}

func (w *simWorld) runOp() {
	if w.failed != "" {
		return
	}
	actor := simActors[w.rng.Intn(len(simActors))]
	switch r := w.rng.Intn(22); {
	case r < 6:
		w.runKind("write", actor)
	case r < 8:
		w.runKind("detach", actor)
	case r < 11:
		w.runKind("attach", actor)
	case r < 12:
		w.runKind("verify", actor)
	case r < 14:
		w.runKind("remove", actor)
	case r < 18:
		w.runKind("reconcile", actor)
	case r < 20:
		// A takeover: the name is detached, a new owner attaches it and
		// imports at once. Each step is its own op with its own
		// interleaving points, so a takeover lands inside another
		// actor's window far more often than three independent picks.
		w.runKind("detach", actor)
		w.runKind("attach", actor)
		w.runKind("write", actor)
	default:
		w.runKind("toggle", actor)
	}
}

func (w *simWorld) runKind(kind string, actor simActor) {
	if w.failed != "" {
		return
	}
	w.nextID++
	w.nested++
	op := simOp{id: w.nextID, kind: kind, actor: actor}
	ctx, cancel := context.WithCancel(context.Background())
	w.stack = append(w.stack, op)
	w.cancels = append(w.cancels, cancel)
	defer func() {
		cancel()
		w.stack = w.stack[:len(w.stack)-1]
		w.cancels = w.cancels[:len(w.cancels)-1]
	}()
	st := w.store()
	w.tracef("%*sop %d %s %v (claim %s)", 2*len(w.stack), "", op.id, op.kind, op.actor, w.claimText())
	defer func() {
		w.tracef("%*send op %d (claim %s, import %s)", 2*len(w.stack), "", op.id, w.claimText(), w.importText())
	}()

	switch op.kind {
	case "write":
		got, err := WriteImport(ctx, st, simHost, op.actor.account, op.actor.app, w.entryFor(op.id, op.actor))
		w.checkWrite(op, got, err)
	case "detach":
		st.Delete(ctx, ClaimKey(simHost))
	case "attach":
		if w.rng.Intn(3) != 0 {
			w.clock++ // else deliberately the same second
		}
		c := Claim{Schema: 1, Host: simHost, Account: op.actor.account, App: op.actor.app, Route: "r.example.net",
			CreatedAt: time.Unix(1_800_000_000+int64(w.clock), 0).UTC().Format(time.RFC3339), Pending: w.rng.Intn(5) == 0}
		raw, _ := json.Marshal(c)
		st.Put(ctx, ClaimKey(simHost), raw, "")
	case "verify":
		raw, etag, err := st.Get(ctx, ClaimKey(simHost))
		if err != nil {
			return
		}
		var c Claim
		if json.Unmarshal(raw, &c) != nil || !c.Pending {
			return
		}
		c.Pending = false
		raw, _ = json.Marshal(c)
		st.Put(ctx, ClaimKey(simHost), raw, etag)
	case "remove":
		RemoveImport(ctx, st, simHost, op.actor.account, op.actor.app)
	case "reconcile":
		w.reconcile(ctx, st, op)
	case "toggle":
		switch w.rng.Intn(8) {
		case 0:
			w.st.failGet = !w.st.failGet
		case 1:
			w.st.failNext = 1 + w.rng.Intn(2)
		case 2:
			w.st.failEntryGet = !w.st.failEntryGet
		case 3:
			w.st.failPut = !w.st.failPut
		case 4:
			w.st.failDelete = !w.st.failDelete
		case 5:
			w.st.failList = !w.st.failList
		default:
			w.st.failGet, w.st.failNext, w.st.failEntryGet = false, 0, false
			w.st.failPut, w.st.failDelete, w.st.failList = false, false, false
		}
	}
}

// checkWrite is S1 and S2, the moment a WriteImport returns: nothing else
// runs between its last store call and here.
func (w *simWorld) checkWrite(op simOp, got Claim, err error) {
	c := w.truthClaim()
	ob, obj, present := w.truthImport()
	if err == nil {
		want := ImportBinding{Host: simHost, Account: op.actor.account, App: op.actor.app, ClaimCreated: got.CreatedAt}
		if c == nil || !want.Matches(*c) {
			w.fail("S1: op %d WriteImport returned nil but its binding %+v does not match the claim %+v", op.id, want, c)
			return
		}
		put, ok := w.lastPut[op.id]
		if !ok {
			w.fail("S1: op %d WriteImport returned nil with no Put", op.id)
			return
		}
		ours := present && obj.etag == fmt.Sprintf(`"e%d"`, put[0])
		if !ours && !(w.importMuts > put[1] && w.lastBy != op.id) {
			w.fail("S1: op %d WriteImport returned nil but its entry is gone and nobody else changed it", op.id)
		}
	}
	// S2: no write leaves a non-matching entry of its own behind unless
	// its withdraw failed (and then S4: the next clean reconcile removes
	// it). An equal binding written by another op of the same actor may be
	// stale until the reconcile; that is not this call's entry.
	if put, ok := w.lastPut[op.id]; ok && present && obj.etag == fmt.Sprintf(`"e%d"`, put[0]) &&
		(c == nil || !ob.Matches(*c)) && !errors.Is(err, ErrImportWithdrawFailed) {
		w.fail("S2: op %d WriteImport returned (%v) leaving its entry %+v beside claim %+v", op.id, err, ob, c)
	}
	if errors.Is(err, ErrImportWithdrawFailed) && errors.Is(err, ErrImportNoClaim) {
		w.fail("S2: op %d a failed withdraw reads as ErrImportNoClaim", op.id)
	}
	// S7: a store without conditional delete is refused before any write.
	if w.noCond && !errors.Is(err, ErrImportStoreUnsupported) {
		w.fail("S7: op %d WriteImport on a store without conditional delete returned %v", op.id, err)
	}
}

// reconcile is one pass: list the imports, then ReconcileImport each.
func (w *simWorld) reconcile(ctx context.Context, st release.Store, op simOp) {
	startNested, hadFailure := w.nested, w.st.anyFailure()
	w.sawFailure = false
	keys, err := st.List(ctx, "control/certs/")
	if err == nil {
		for _, k := range keys {
			host, ok := ImportHost(strings.TrimPrefix(k, "control/certs/"))
			if !ok {
				continue
			}
			ReconcileImport(ctx, st, host, time.Now(), 0)
		}
	}
	// S4: a pass with no failure and nothing interleaved leaves only an
	// entry that matches the claim.
	if err == nil && !hadFailure && !w.sawFailure && w.nested == startNested && !w.noCond && !w.cancelled[op.id] {
		if b, _, present := w.truthImport(); present {
			if c := w.truthClaim(); c == nil || !b.Matches(*c) {
				w.fail("S4: op %d reconcile left %+v beside claim %+v", op.id, b, c)
			}
		}
	}
}

func simMaterial(t *testing.T) (pkcs8, leaf []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: simHost},
		DNSNames: []string{simHost}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour)}
	leaf, err = x509.CreateCertificate(rand.Reader, tmpl, tmpl, k.Public(), k)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err = x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pkcs8, leaf
}

func runImportSim(t *testing.T, seed int64, pkcs8, leaf []byte, trace bool) (failure string, stats [3]int) {
	w := &simWorld{t: t, seed: seed, rng: mrand.New(mrand.NewSource(seed)), pkcs8: pkcs8, leaf: leaf,
		lastPut: map[int][2]int{}, trace: trace, noCond: seed%10 == 9, cancelled: map[int]bool{},
		opBinding: map[int]ImportBinding{}, confirm: map[int]*simConfirm{}}
	w.st = &simStore{w: w, objs: map[string]simObj{}}
	for i := 0; i < simOps && w.failed == ""; i++ {
		w.runOp()
	}
	if _, _, ok := w.truthImport(); ok {
		stats[0] = 1
	}
	return w.failed, stats
}

func TestImportInvariantSim(t *testing.T) {
	prev := importConfirmBackoff
	importConfirmBackoff = 0
	t.Cleanup(func() { importConfirmBackoff = prev })
	pkcs8, leaf := simMaterial(t)
	if *simSeed >= 0 {
		if f, _ := runImportSim(t, *simSeed, pkcs8, leaf, true); f != "" {
			t.Fatalf("seed %d: %s", *simSeed, f)
		}
		return
	}
	start := time.Now()
	withImport := 0
	for seed := int64(0); seed < int64(*simSeeds); seed++ {
		f, st := runImportSim(t, seed, pkcs8, leaf, false)
		if f != "" {
			t.Fatalf("seed %d: %s (rerun: -sim.seed=%d)", seed, f, seed)
		}
		withImport += st[0]
	}
	// Non-vacuity: imports must survive to the end of a good share of runs,
	// or the simulation is only exercising refusals.
	if withImport < *simSeeds/20 {
		t.Fatalf("only %d of %d runs ended with an import: the sim is not exercising writes", withImport, *simSeeds)
	}
	t.Logf("%d seeds x %d ops in %s; %d ended holding an import", *simSeeds, simOps, time.Since(start).Round(time.Millisecond), withImport)
}
