package console

// TestInferencePublishObligationSim: stopping rule 2, the publication
// obligation, as a seeded simulation (plan 4 Task 4, R2 P1-1, R3 P1-3).
//
// The invariant: whenever the signed content the tables imply differs from
// published_hash, or a forced publication was asked for and has not
// succeeded, the next tick that is not behind attempts a publication, and
// no failure path clears that obligation.

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/lease"
)

// inferenceSimFixedSeeds are seeds that once failed, kept as fixed cases.
var inferenceSimFixedSeeds = []int64{20261201}

func TestInferencePublishObligationSim(t *testing.T) {
	seeds := append([]int64(nil), inferenceSimFixedSeeds...)
	if v := os.Getenv("INFERENCE_SIM_SEED"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("INFERENCE_SIM_SEED %q: %v", v, err)
		}
		seeds = []int64{n}
	} else {
		seeds = append(seeds, time.Now().UnixNano())
	}
	steps := 2000
	if testing.Short() {
		steps = 300
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			newInferenceSim(t, seed).run(steps)
		})
	}
}

// The faults a tick or forced publication may draw.
const (
	simFaultNone = iota
	simFaultGet
	simFaultPut
	simFaultCAS
	simFaultLeaseLost
	simFaultHookChange
	simFaultRefused
	simFaults
)

var simFaultNames = [...]string{"none", "failed Get", "failed Put", "CAS loss", "lease lost in Put", "table change in Put", "refused lease"}

type simApp struct {
	acct *Account
	name string
}

type inferenceSim struct {
	t       *testing.T
	f       *inferenceFx
	rng     *rand.Rand
	seed    int64
	step    int
	what    string
	servers [2]*Server
	leasers [2]*fakePolicyLeaser

	accounts []*Account
	currency map[string]string
	apps     []simApp
	aliases  []string
	priceVer int64

	// The model: explicitSeq counts explicit obligations at their commits
	// (a row moved to publish, a forced publication, recover's write
	// transaction); owedSeq is the last
	// one not yet met, 0 when none; putSeq is explicitSeq when the last
	// authority.Key Put began, after its attempt recorded.
	explicitSeq, owedSeq, putSeq int64
	failures                     []string

	// What the run exercised, so a simulation that stopped reaching its
	// cases fails rather than passes.
	stats struct{ puts, met, faults, settled, carried, rowFailures, recovers int }
}

func newInferenceSim(t *testing.T, seed int64) *inferenceSim {
	f := newInferenceFx(t, true)
	sim := &inferenceSim{t: t, f: f, rng: rand.New(rand.NewSource(seed)), seed: seed, currency: map[string]string{}}
	sim.servers[0], sim.leasers[0] = f.srv, f.leaser
	sim.servers[1], sim.leasers[1] = f.another(t, true)
	for i := range sim.servers {
		sim.watch(sim.servers[i])
	}
	for _, c := range []struct{ sqid, currency string }{{"simaa", "eur"}, {"simbb", "usd"}} {
		sim.accounts = append(sim.accounts, inferenceAccount(t, f.st, c.sqid))
		sim.currency[c.sqid] = c.currency
	}
	for _, a := range sim.accounts {
		for _, name := range []string{"shop", "blog", "api"} {
			inferenceApp(t, f.st, a, name, sim.rng.Intn(2) == 0, inferencePhaseDone)
			sim.apps = append(sim.apps, simApp{a, name})
		}
	}
	return sim
}

func (sim *inferenceSim) failf(format string, args ...any) {
	sim.failures = append(sim.failures, fmt.Sprintf("seed %d step %d (%s): ", sim.seed, sim.step, sim.what)+fmt.Sprintf(format, args...))
}

// watch installs invariant 3 on s: after the tick's detection transaction,
// a projection other than published_hash, or a published_at 15 minutes
// old, is owed.
func (sim *inferenceSim) watch(s *Server) {
	s.inferenceAfterDetect = func() {
		st := inferenceState(sim.t, sim.f.st)
		now := sim.f.clock.Now()
		hash := inferenceContentHash(inferenceProject(sim.t, sim.f.st, now))
		stale := now.Unix()-st.PublishedAt >= int64(inferenceResignEvery/time.Second)
		if (hash != st.PublishedHash || stale) && st.PublishDue <= 0 {
			sim.failf("invariant 3: after detection the content differs (%v) or is stale (%v), and publish_due is %d",
				hash != st.PublishedHash, stale, st.PublishDue)
		}
	}
}

func (sim *inferenceSim) run(steps int) {
	for sim.step = 1; sim.step <= steps; sim.step++ {
		sim.f.clock.add(time.Duration(1+sim.rng.Intn(120)) * time.Second)
		before := inferenceState(sim.t, sim.f.st)
		putsBefore := sim.f.bucket.okPuts()
		tick, fault, err := sim.act()
		after := inferenceState(sim.t, sim.f.st)
		putOK := sim.f.bucket.okPuts() > putsBefore
		sim.f.bucket.take()

		// The model: a Put the store took and the attempt recorded as
		// published meets every explicit obligation committed before it.
		if putOK {
			sim.stats.puts++
		}
		if inferenceHasRowError(err) {
			sim.stats.rowFailures++
		}
		if fault != simFaultNone {
			sim.stats.faults++
		}
		if putOK && !errors.Is(err, errInferenceLeaseLost) && sim.owedSeq != 0 {
			if sim.owedSeq <= sim.putSeq {
				sim.owedSeq = 0
				sim.stats.met++
			} else {
				sim.stats.carried++ // raised in the Put hook: it outlives this Put
			}
		}
		// 1: publish_due falls only in a step with a successful Put.
		if after.PublishDue < before.PublishDue && !putOK {
			sim.failf("invariant 1: publish_due fell %d -> %d with no successful authority.Key Put", before.PublishDue, after.PublishDue)
		}
		// 2: an explicit obligation not met is owed.
		if sim.owedSeq != 0 && after.PublishDue <= 0 {
			sim.failf("invariant 2: an explicit obligation (#%d) is unmet and publish_due is %d", sim.owedSeq, after.PublishDue)
		}
		if after.BehindSince != 0 {
			sim.failf("the console reads as behind (%d)", after.BehindSince)
		}
		// 4: a fault-free, held, not-behind tick ends owing nothing, with an
		// object that opens to the projection.
		if tick && fault == simFaultNone {
			sim.stats.settled++
			sim.settled(after, err)
		}
		if len(sim.failures) > 0 {
			for _, m := range sim.failures {
				sim.t.Error(m)
			}
			sim.t.FailNow()
		}
	}
	s := sim.stats
	sim.t.Logf("seed %d: %d steps, %d Puts, %d faults, %d explicit obligations met, %d carried past a Put, %d settled ticks, %d runs with a failing row, %d recovers written",
		sim.seed, steps, s.puts, s.faults, s.met, s.carried, s.settled, s.rowFailures, s.recovers)
	if floor := steps / 40; s.puts < floor || s.faults < floor || s.met < floor || s.settled < floor ||
		s.rowFailures < steps/400 || s.recovers < steps/400 {
		sim.t.Errorf("seed %d: the run reached too few cases (%+v, each at least %d, failing rows and recovers %d)", sim.seed, s, floor, steps/400)
	}
}

func (sim *inferenceSim) settled(after inferencePublishState, err error) {
	// A row whose resume fails fails the run, alone (R2 P1-2): the
	// publication still happens, so the rest of the invariant holds.
	if err != nil && !inferenceOnlyRowErrors(err) {
		sim.failf("invariant 4: a fault-free tick failed: %v", err)
		return
	}
	if after.PublishDue != 0 {
		sim.failf("invariant 4: a fault-free tick ended at publish_due %d", after.PublishDue)
	}
	got, _, ok := inferenceBucketObject(sim.t, sim.f)
	if !ok {
		sim.failf("invariant 4: no object in the bucket after a fault-free tick")
		return
	}
	want := inferenceProject(sim.t, sim.f.st, sim.f.clock.Now())
	if g, w := inferenceNormalized(got), inferenceNormalized(want); !reflect.DeepEqual(g, w) {
		sim.failf("invariant 4: the bucket's object is not the projection:\n got  %+v\n want %+v", g, w)
	}
}

// act runs one step: tick reports a publisher tick, fault the fault it
// drew, err its result.
func (sim *inferenceSim) act() (tick bool, fault int, err error) {
	switch r := sim.rng.Intn(100); {
	case r < 25:
		sim.what = "table change: " + sim.change()
	case r < 30:
		sim.what = "change and undo"
		sim.changeAndUndo()
	case r < 39:
		sim.what = "row moved to publish"
		sim.toPublish()
	case r < 42:
		sim.what = "failing row: " + sim.failingRow()
	case r < 45:
		sim.what = "jump past 15 minutes"
		sim.f.clock.add(16 * time.Minute)
	case r < 50:
		i := sim.rng.Intn(2)
		fault = sim.fault(i)
		sim.what = fmt.Sprintf("forced publish on %d, fault %s", i, simFaultNames[fault])
		err = sim.force(i)
		sim.clearFaults(i)
	case r < 95:
		i := sim.rng.Intn(2)
		fault = sim.fault(i)
		sim.what = fmt.Sprintf("tick on %d, fault %s", i, simFaultNames[fault])
		err = inferenceTickOn(sim.servers[i])
		sim.clearFaults(i)
		tick = true
	case r < 97:
		i := sim.rng.Intn(2)
		fault = sim.fault(i)
		sim.what = fmt.Sprintf("recover on %d, fault %s", i, simFaultNames[fault])
		err = sim.recover(i)
		sim.clearFaults(i)
	default:
		i := sim.rng.Intn(2)
		sim.what = fmt.Sprintf("restart %d", i)
		sim.servers[i], sim.leasers[i] = sim.f.another(sim.t, true)
		sim.watch(sim.servers[i])
	}
	return tick, fault, err
}

// force is recover's forced publication on server i: the obligation is
// committed as the publication begins (publishInference's first
// transaction), so the model records it there.
func (sim *inferenceSim) force(i int) error {
	ctx := context.Background()
	s := sim.servers[i]
	hold, ref := s.policyWriter(ctx)
	if ref != nil {
		return errors.New(ref.Msg)
	}
	sim.explicitSeq++
	sim.owedSeq = sim.explicitSeq
	_, err := s.publishInference(ctx, hold, true)
	return err
}

// recover is carlos inference authority recover on server i (Task 7). Its
// write transaction owes the publication (R2 P1-1), so the model records
// the explicit obligation at that commit (the inferenceAfterRecoverWrite
// seam), not before: a recover whose read fails writes nothing and owes
// nothing. Its forced publication and the second one that finishes the
// retired rows then run under the step's fault.
func (sim *inferenceSim) recover(i int) error {
	ctx := context.Background()
	s := sim.servers[i]
	hold, ref := s.policyWriter(ctx)
	if ref != nil {
		return errors.New(ref.Msg)
	}
	s.inferenceAfterRecoverWrite = func() {
		sim.explicitSeq++
		sim.owedSeq = sim.explicitSeq
		sim.stats.recovers++
	}
	defer func() { s.inferenceAfterRecoverWrite = nil }()
	p, err := s.inferenceRecover(ctx, hold, "sim@example.com")
	if err == nil && p.PublishErr != nil {
		return p.PublishErr
	}
	return err
}

// fault draws this step's fault for server i and installs it.
func (sim *inferenceSim) fault(i int) int {
	fault := simFaultNone
	if sim.rng.Intn(2) == 0 {
		fault = 1 + sim.rng.Intn(simFaults-1)
	}
	b := sim.f.bucket
	capture := func() { sim.putSeq = sim.explicitSeq }
	switch fault {
	case simFaultNone:
		b.hooks(nil, func(context.Context, []byte) error { capture(); return nil })
	case simFaultGet:
		b.hooks(func(context.Context) error { return errors.New("injected get failure") }, nil)
	case simFaultPut:
		b.hooks(nil, func(context.Context, []byte) error { capture(); return errors.New("injected put failure") })
	case simFaultCAS:
		first := true
		b.hooks(nil, func(context.Context, []byte) error {
			capture()
			if first {
				first = false
				inferencePlant(sim.t, sim.f, []byte(`{"payload":"","sig":""}`))
			}
			return nil
		})
	case simFaultLeaseLost:
		b.hooks(nil, func(ctx context.Context, _ []byte) error {
			capture()
			inferenceKillLease(inferenceLatestLease(sim.leasers[i]))
			<-ctx.Done()
			return nil
		})
	case simFaultHookChange:
		once := true
		b.hooks(nil, func(context.Context, []byte) error {
			capture()
			if once {
				once = false
				if sim.rng.Intn(2) == 0 {
					sim.toPublish()
				} else {
					sim.change()
				}
			}
			return nil
		})
	case simFaultRefused:
		b.hooks(nil, func(context.Context, []byte) error { capture(); return nil })
		l := sim.leasers[i]
		inferenceKillLease(inferenceLatestLease(l))
		l.mu.Lock()
		l.err = &lease.HeldError{Owner: "another-console", ExpiresAt: sim.f.clock.Now().Add(time.Hour)}
		l.mu.Unlock()
	}
	return fault
}

func (sim *inferenceSim) clearFaults(i int) {
	sim.f.bucket.hooks(nil, nil)
	l := sim.leasers[i]
	l.mu.Lock()
	l.err = nil
	l.mu.Unlock()
}

// toPublish moves a row to publish with the obligation in the same
// transaction, as enable's and disable's step 8 do (Task 5).
func (sim *inferenceSim) toPublish() {
	ctx := context.Background()
	st := sim.f.st
	var lifetime string
	if err := st.db.QueryRowContext(ctx, `SELECT lifetime FROM inference_apps ORDER BY lifetime LIMIT 1 OFFSET ?`,
		sim.rng.Intn(6)).Scan(&lifetime); err != nil {
		return // no such row this step
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		sim.t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE inference_apps SET phase = 'publish', op = op + 1 WHERE lifetime = ?`, lifetime); err != nil {
		sim.t.Fatal(err)
	}
	if err := inferenceOweTx(ctx, tx, "publish phase"); err != nil {
		sim.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		sim.t.Fatal(err)
	}
	sim.explicitSeq++
	sim.owedSeq = sim.explicitSeq
}

// change is one ordinary table change, recorded by no writer: only the
// tick's detection sees it. It names what it did.
func (sim *inferenceSim) change() string {
	t, st := sim.t, sim.f.st
	now := sim.f.clock.Now()
	switch sim.rng.Intn(6) {
	case 0:
		a := sim.accounts[sim.rng.Intn(len(sim.accounts))]
		amount := int64(1 + sim.rng.Intn(1_000_000_000))
		if sim.rng.Intn(4) == 0 {
			amount = -amount
		}
		inferenceCreditRow(t, st, a.Sqid, sim.currency[a.Sqid], amount, now)
		return "credit"
	case 1:
		name := []string{"fast", "slow", "deep"}[sim.rng.Intn(3)]
		inferenceAliasRow(t, st, name, int64(1+sim.rng.Intn(100_000)))
		if !slices.Contains(sim.aliases, name) {
			sim.aliases = append(sim.aliases, name)
		}
		return "alias " + name
	case 2:
		if len(sim.aliases) == 0 {
			return "price (no alias yet)"
		}
		sim.priceVer++
		alias := sim.aliases[sim.rng.Intn(len(sim.aliases))]
		cur := []string{inferenceVendorCurrency, "usd", "eur", "gbp"}[sim.rng.Intn(4)]
		inferencePriceRow(t, st, alias, cur, int64(sim.rng.Intn(5_000_000)), sim.priceVer)
		return "price " + alias + " " + cur
	case 3:
		return sim.toggle()
	case 4:
		app := sim.apps[sim.rng.Intn(len(sim.apps))]
		var deleted int64
		err := st.db.QueryRow(`SELECT deleted_at FROM apps WHERE account_id = ? AND app = ?`, app.acct.ID, app.name).Scan(&deleted)
		switch {
		case err != nil:
			return sim.recreate(app)
		case deleted == 0:
			if err := st.TrashAppRow(app.acct.ID, app.name, now); err != nil {
				t.Fatal(err)
			}
			return "trash " + app.name
		default:
			if err := st.RestoreAppRow(app.acct.ID, app.name); err != nil {
				t.Fatal(err)
			}
			return "restore " + app.name
		}
	default:
		app := sim.apps[sim.rng.Intn(len(sim.apps))]
		res, err := st.db.Exec(`DELETE FROM apps WHERE account_id = ? AND app = ?`, app.acct.ID, app.name)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sim.recreate(app)
		}
		return "orphaning delete " + app.name
	}
}

// recreate creates app again with a new lifetime and an inference row.
func (sim *inferenceSim) recreate(app simApp) string {
	inferenceApp(sim.t, sim.f.st, app.acct, app.name, sim.rng.Intn(2) == 0, inferencePhaseDone)
	return "recreate " + app.name
}

// toggle enables or disables a row by SQL: an enabled row always has one
// fresh credential, a disabled one none.
func (sim *inferenceSim) toggle() string {
	st := sim.f.st
	var lifetime string
	var enabled int
	if err := st.db.QueryRow(`SELECT lifetime, enabled FROM inference_apps ORDER BY lifetime LIMIT 1 OFFSET ?`,
		sim.rng.Intn(6)).Scan(&lifetime, &enabled); err != nil {
		return "toggle (no row)"
	}
	if enabled == 1 {
		inferenceExec(sim.t, st, `UPDATE inference_apps SET enabled = 0, credentials = '[]' WHERE lifetime = ?`, lifetime)
		return "disable"
	}
	g := fmt.Sprintf("%d-%d", sim.seed, sim.step)
	creds := fmt.Sprintf(`[{"generation":%q,"hash":%q,"issued_at":0,"retire_after":0}]`, inferenceHex("g"+g, 16), inferenceHex("h"+g, 64))
	inferenceExec(sim.t, st, `UPDATE inference_apps SET enabled = 1, credentials = ? WHERE lifetime = ?`, creds, lifetime)
	return "enable"
}

// changeAndUndo changes an alias and puts it back: two commits, the same
// content.
func (sim *inferenceSim) changeAndUndo() {
	st := sim.f.st
	if len(sim.aliases) == 0 {
		inferenceAliasRow(sim.t, st, "fast", 1000)
		sim.aliases = append(sim.aliases, "fast")
	}
	name := sim.aliases[sim.rng.Intn(len(sim.aliases))]
	var inputCap int64
	if err := st.db.QueryRow(`SELECT input_cap FROM inference_aliases WHERE name = ?`, name).Scan(&inputCap); err != nil {
		sim.t.Fatal(err)
	}
	inferenceAliasRow(sim.t, st, name, inputCap+1)
	inferenceAliasRow(sim.t, st, name, inputCap)
}

// failingRow is the failing-row draw (Task 5, R2 P1-2): an app's row left in
// config past disable's first transaction (its credential retired and the
// obligation committed) with a bundle that no longer parses, so every
// resume of it fails; or an app's bundle made readable again, so its next
// resume goes through.
func (sim *inferenceSim) failingRow() string {
	ctx := context.Background()
	app := sim.apps[sim.rng.Intn(len(sim.apps))]
	key := appconfig.Key(app.acct.Sqid, app.name)
	_, etag, err := sim.f.rel.Get(ctx, key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		sim.t.Fatal(err)
	}
	if sim.rng.Intn(2) == 0 {
		body := fmt.Sprintf(`{"schema":1,"app":%q,"vars":{}}`, app.name)
		if _, err := sim.f.rel.Put(ctx, key, []byte(body), etag); err != nil {
			sim.t.Fatal(err)
		}
		return "heal " + app.name
	}
	var lifetime string
	var op int64
	if err := sim.f.st.db.QueryRowContext(ctx, `SELECT ia.lifetime, ia.op FROM inference_apps ia
JOIN apps a ON a.lifetime = ia.lifetime WHERE a.account_id = ? AND a.app = ?`, app.acct.ID, app.name).Scan(&lifetime, &op); err != nil {
		return "break " + app.name + " (no row)"
	}
	if _, err := sim.f.rel.Put(ctx, key, []byte("{not json"), etag); err != nil {
		sim.t.Fatal(err)
	}
	if _, err := sim.servers[0].inferenceRetireTx(ctx, lifetime, op); err != nil {
		sim.t.Fatal(err)
	}
	sim.explicitSeq++
	sim.owedSeq = sim.explicitSeq
	return "break " + app.name
}

// inferenceOnlyRowErrors reports whether err is one or more resume row
// failures and nothing else.
func inferenceOnlyRowErrors(err error) bool {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range j.Unwrap() {
			if !inferenceOnlyRowErrors(e) {
				return false
			}
		}
		return true
	}
	var row *inferenceRowError
	return errors.As(err, &row)
}

// inferenceHasRowError reports whether err carries a resume row failure.
func inferenceHasRowError(err error) bool {
	var row *inferenceRowError
	return errors.As(err, &row)
}
