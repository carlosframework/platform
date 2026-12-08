package console

// Plan 4 Task 7: carlos inference authority recover. A "restore" is a
// second Server on a VACUUM INTO copy of console.db, sharing the bucket and
// the clock, as a console.db restore or move leaves things.

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/inference/authority"
	inferencestore "github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/release"
)

const inferenceRecoverPath = "/api/cli/system/inference/authority/recover"

// inferenceSnapshot copies st as a backup would (VACUUM INTO) and returns
// the copy's path.
func inferenceSnapshot(t *testing.T, st *Store) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snapshot.db")
	if _, err := st.db.Exec(`VACUUM INTO ?`, path); err != nil {
		t.Fatal(err)
	}
	return path
}

// restored is a console started on its own copy of snapshot: a console.db
// restore, sharing f's bucket, key, settings and clock. The system
// operators and the write budget are f's console's.
func (f *inferenceFx) restored(t *testing.T, snapshot string, leased bool) (*Server, *Store) {
	t.Helper()
	raw, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "console.db")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return f.on(t, st, leased), st
}

// on is a console process on st, wired to f's bucket and clock: a restart
// of a restored console when st is a restored store.
func (f *inferenceFx) on(t *testing.T, st *Store, leased bool) *Server {
	t.Helper()
	s, err := NewServer(f.srv.cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.replicaKicks.Wait)
	f.wire(s, leased)
	s.cli.write = newRateLimiter(1<<20, time.Minute)
	return s
}

// inferenceRecoverCall calls s's recover door as the test operator and
// decodes the answer.
func inferenceRecoverCall(t *testing.T, s *Server, body string) (int, inferenceRecoverAnswer, string) {
	t.Helper()
	status, out := inferenceDoorCall(t, s.handleAPIInferenceRecover, Principal{Kind: PrincipalUser, Address: inferenceTestOperator},
		http.MethodPost, inferenceRecoverPath, nil, body)
	var a inferenceRecoverAnswer
	if status == http.StatusOK || status == http.StatusConflict {
		if err := json.Unmarshal([]byte(out), &a); err != nil {
			t.Fatalf("recover answer %q: %v", out, err)
		}
	}
	return status, a, out
}

// inferenceCreditOn is the credit door on s, as the test operator.
func inferenceCreditOn(t *testing.T, s *Server, body string) (int, string) {
	t.Helper()
	return inferenceDoorCall(t, s.handleAPIInferenceCredit, Principal{Kind: PrincipalUser, Address: inferenceTestOperator},
		http.MethodPost, "/api/cli/system/inference/credits", nil, body)
}

// inferenceMustCredit credits sqid through s's door and returns the id.
func inferenceMustCredit(t *testing.T, s *Server, body string) string {
	t.Helper()
	status, out := inferenceCreditOn(t, s, body)
	if status != http.StatusCreated {
		t.Fatalf("credit %s = %d %s", body, status, out)
	}
	return inferenceJSON(t, out)["id"].(string)
}

// inferenceTablesBytes is every inference table, byte for byte.
func inferenceTablesBytes(t *testing.T, st *Store) string {
	t.Helper()
	var b strings.Builder
	for _, q := range []string{
		`SELECT * FROM inference_apps ORDER BY lifetime`,
		`SELECT * FROM inference_aliases ORDER BY name`,
		`SELECT * FROM inference_prices ORDER BY alias, currency`,
		`SELECT * FROM inference_credits ORDER BY id`,
		`SELECT * FROM inference_accounts ORDER BY account_sqid`,
		`SELECT * FROM inference_publish`,
	} {
		b.WriteString(inferenceRowBytes(t, st, q))
		b.WriteString("--\n")
	}
	return b.String()
}

// inferenceBucketWire is the bucket's authority object as stored.
func inferenceBucketWire(t *testing.T, f *inferenceFx) []byte {
	t.Helper()
	wire, _, err := f.rel.Get(context.Background(), authority.Key)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// inferenceBehind makes s find the bucket ahead: one tick, which must
// fail with the D line and leave behind_since set.
func inferenceBehind(t *testing.T, f *inferenceFx, s *Server, st *Store) {
	t.Helper()
	if _, err := s.publishInference(context.Background(), soleInferenceHold, true); !errors.Is(err, errInferenceBehind) {
		t.Fatalf("the restored console's publication = %v, want behind", err)
	}
	if inferenceState(t, st).BehindSince == 0 {
		t.Fatal("the restored console is not behind")
	}
	f.bucket.take()
}

// inferenceGateway is a gateway's authority reader on f's bucket with its
// own inference.db, on f's clock.
func inferenceGateway(t *testing.T, f *inferenceFx) *authority.Reader {
	t.Helper()
	st, err := inferencestore.Open(context.Background(), filepath.Join(t.TempDir(), "inference.db"), inferencestore.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r, err := authority.NewReader(authority.ReaderConfig{Store: inferenceGatewayBucket{f.rel}, Pub: f.srv.cfg.Key.Public().(ed25519.PublicKey),
		BoxLabel: inferenceTestBox, State: st, Now: f.clock.Now, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// inferenceGatewayBucket is plan 2's authority.Bucket over the fixture's
// own store (no bucket events), as plan 3's deployBucket adapts it: an
// unconditional read compared by ETag, and a lost Put wrapping
// authority.ErrConflict.
type inferenceGatewayBucket struct{ release.Store }

func (b inferenceGatewayBucket) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	body, tag, err := b.Get(ctx, key)
	if err != nil {
		return nil, "", false, err
	}
	if etag != "" && tag == etag {
		return nil, etag, false, nil
	}
	return body, tag, true, nil
}

func (b inferenceGatewayBucket) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	tag, err := b.Store.Put(ctx, key, body, ifMatch)
	if errors.Is(err, release.ErrCASConflict) {
		err = fmt.Errorf("%w: %w", authority.ErrConflict, err)
	}
	return tag, err
}

// inferenceKey is one app key as the tables held it.
type inferenceKey struct{ app, incarnation, generation, hash string }

func inferenceKeyOf(t *testing.T, row inferenceAppRow) inferenceKey {
	t.Helper()
	if len(row.Credentials) != 1 {
		t.Fatalf("%s holds %d credentials, want 1", row.App, len(row.Credentials))
	}
	return inferenceKey{row.App, row.Incarnation, row.Credentials[0].Generation, row.Credentials[0].Hash}
}

// TestInferenceRecoverDryRunWritesNothing: the dry run reads the object
// with a plain Get and no holding (preflight F22), answers the plan, and
// writes nothing: no lease, no Put, every inference table byte-identical.
func TestInferenceRecoverDryRunWritesNothing(t *testing.T) {
	f := newInferenceDoorFx(t)
	f.wire(f.srv, true)
	acct := inferenceAccount(t, f.st, "acme")
	inferenceBilling(t, f.st, acct, "eur")
	inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
	f.mustAlias(t, "fast")
	inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"10"}`)
	snap := inferenceSnapshot(t, f.st)
	second := inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"5"}`)

	s2, st2 := f.restored(t, snap, true)
	before := inferenceTablesBytes(t, st2)
	f.bucket.take()
	status, a, out := inferenceRecoverCall(t, s2, `{}`)
	if status != http.StatusOK {
		t.Fatalf("dry run = %d %s", status, out)
	}
	inferenceWantEvents(t, f.inferenceFx, "the dry run", "get")
	if after := inferenceTablesBytes(t, st2); after != before {
		t.Fatalf("the dry run changed the tables:\n before %s\n after  %s", before, after)
	}
	if a.Confirmed || a.PublishedRevision != 0 || !a.ObjectFound || a.BucketRevision != 3 || a.DatabaseRevision != 2 ||
		a.PublishRevision != 4 {
		t.Fatalf("plan %+v, want unconfirmed, bucket 3, database 2, publishing as 4", a)
	}
	if len(a.Retire) != 1 || a.Retire[0].Account != "acme" || a.Retire[0].App != "shop" || !a.Retire[0].Enabled {
		t.Fatalf("retire %+v, want acme/shop", a.Retire)
	}
	if len(a.Import) != 1 || a.Import[0].ID != second || a.Import[0].Amount != "5.000000" ||
		len(a.ImportTotals) != 1 || a.ImportTotals[0].Credits != 1 || a.ImportTotals[0].Amount != "5.000000" {
		t.Fatalf("import %+v totals %+v, want the one credit after the snapshot", a.Import, a.ImportTotals)
	}
	if len(a.Aliases) != 1 || a.Aliases[0].Name != "fast" || a.Aliases[0].MaxTokensCap != 16384 {
		t.Fatalf("aliases %+v, want fast as the tables hold it", a.Aliases)
	}
	if n := inferenceCount(t, st2, `SELECT COUNT(*) FROM audit WHERE action = 'inference-recover'`); n != 0 {
		t.Fatalf("the dry run audited %d recovers", n)
	}
}

// TestInferenceRecoverRetiresEveryCredential (signing test 2, R3-1, R3
// P1-1): A and B enabled and a disabled row still in config, snapshot, C
// enabled and a credit; the restored console is behind; recover. The
// answer lists A and B; every retired row ends done with its var gone; no
// later object holds A's, B's or C's hashes; a gateway that read the
// pre-restore object refuses every pre-restore key after recover, also
// after the older objects are replayed into the bucket; re-enabling A
// mints a new incarnation.
func TestInferenceRecoverRetiresEveryCredential(t *testing.T) {
	ctx := context.Background()
	o := newInferenceOpsFx(t, false)
	o.srv.cfg.SystemOperators = []string{inferenceTestOperator}
	o.app(t, "blog")
	o.app(t, "api")
	o.app(t, "old")
	keyA := inferenceKeyOf(t, o.enable(t, o.acct, "shop"))
	keyB := inferenceKeyOf(t, o.enable(t, o.acct, "blog"))
	o.enable(t, o.acct, "old")
	// old's disable cannot remove its var (the bundle does not parse), so
	// its row stays in config: a disabled row that is not done.
	oldKey := appconfig.Key("opsco", "old")
	inferencePutKey(t, o.inferenceFx, oldKey, []byte("{not json"))
	if _, err := o.srv.inferenceDisable(ctx, o.acct, "old", inferenceOpsBy); !errors.Is(err, errInferenceAccepted) {
		t.Fatalf("disable old = %v, want the cleanup answer", err)
	}
	if ph := inferencePhaseOf(t, o.st, inferenceAppLifetime(t, o.st, o.acct.ID, "old")); ph != inferencePhaseConfig {
		t.Fatalf("old is %s, want config", ph)
	}
	snap := inferenceSnapshot(t, o.st)
	preSnapshot := inferenceBucketWire(t, o.inferenceFx)

	keyC := inferenceKeyOf(t, o.enable(t, o.acct, "api"))
	inferenceCreditRow(t, o.st, "opsco", "eur", 5_000_000, o.clock.Now())
	if err := inferenceTickOn(o.srv); err != nil {
		t.Fatal(err)
	}
	preRestore := inferenceBucketWire(t, o.inferenceFx)
	preObj, _, _ := inferenceBucketObject(t, o.inferenceFx)

	gw := inferenceGateway(t, o.inferenceFx)
	if err := gw.ReadOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, k := range []inferenceKey{keyA, keyB, keyC} {
		if _, ok := gw.AppCredential("opsco", k.app, k.generation); !ok {
			t.Fatalf("before the restore the gateway refuses %s's key", k.app)
		}
	}

	// The bundle is readable again, so old's var removal can finish.
	inferencePutKey(t, o.inferenceFx, oldKey, []byte(`{"schema":1,"app":"old","vars":{}}`))
	o.clock.add(time.Minute)
	s2, st2 := o.restored(t, snap, false)
	inferenceBehind(t, o.inferenceFx, s2, st2)
	putsBefore := len(o.bucket.bodies)

	status, a, out := inferenceRecoverCall(t, s2, `{"confirm":true}`)
	if status != http.StatusOK || !a.Confirmed || a.PublishError != "" {
		t.Fatalf("recover = %d %s", status, out)
	}
	if a.PublishedRevision <= preObj.Revision || a.PublishedRevision != a.PublishRevision {
		t.Fatalf("published revision %d, planned %d; the pre-restore object was %d", a.PublishedRevision, a.PublishRevision, preObj.Revision)
	}
	var listed []string
	for _, r := range a.Retire {
		listed = append(listed, fmt.Sprintf("%s/%s enabled=%v", r.Account, r.App, r.Enabled))
	}
	if want := []string{"opsco/blog enabled=true", "opsco/old enabled=false", "opsco/shop enabled=true"}; !slices.Equal(listed, want) {
		t.Fatalf("retired %q, want %q", listed, want)
	}

	// Every retired row ends done, off, with no key and no var (R3 P1-1).
	rows, err := st2.inferenceAppsWhere(ctx, `1 = 1 ORDER BY ia.app`)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("%d rows on the restored console, want 3", len(rows))
	}
	for _, row := range rows {
		if row.Enabled || row.Phase != inferencePhaseDone || len(row.Credentials) != 0 || row.ResumeError != "" {
			t.Errorf("%s after recover: enabled %v, phase %s, %d credentials, error %q; want off, done, no key",
				row.App, row.Enabled, row.Phase, len(row.Credentials), row.ResumeError)
		}
		if _, _, there := inferenceDelivered(t, o.rel, o.priv, "opsco", row.App); there {
			t.Errorf("%s still has %s in its bundle", row.App, inferenceVar)
		}
	}
	st := inferenceState(t, st2)
	if st.BehindSince != 0 || st.RecoveredAt != o.clock.Now().Unix() || st.PublishDue != 0 {
		t.Fatalf("publish state %+v, want not behind, recovered now, nothing owed", st)
	}
	if n := inferenceCount(t, st2, `SELECT COUNT(*) FROM audit WHERE action = 'inference-recover' AND address = ?`, inferenceTestOperator); n != 1 {
		t.Fatalf("%d inference-recover audit rows by the operator, want 1", n)
	}

	// No object written since carries a pre-restore key.
	if len(o.bucket.bodies) == putsBefore {
		t.Fatal("recover wrote no object")
	}
	for i, body := range o.bucket.bodies[putsBefore:] {
		payload := inferenceWirePayload(t, body)
		for _, k := range []inferenceKey{keyA, keyB, keyC} {
			if strings.Contains(payload, k.hash) {
				t.Fatalf("object %d after recover carries %s's pre-restore hash", i, k.app)
			}
		}
	}

	// The gateway refuses every pre-restore key, and an older object
	// replayed into the bucket brings none back.
	if err := gw.ReadOnce(ctx); err != nil {
		t.Fatalf("the gateway's read of the recovered object: %v", err)
	}
	for _, replay := range []struct {
		name string
		wire []byte
	}{{"the recovered object", nil}, {"the snapshot's object", preSnapshot}, {"the last pre-restore object", preRestore}} {
		if replay.wire != nil {
			inferencePlant(t, o.inferenceFx, replay.wire)
			if err := gw.ReadOnce(ctx); !errors.Is(err, authority.ErrRollback) {
				t.Fatalf("%s replayed: the gateway's read = %v, want a rollback refusal", replay.name, err)
			}
		}
		for _, k := range []inferenceKey{keyA, keyB, keyC} {
			if _, ok := gw.AppCredential("opsco", k.app, k.generation); ok {
				t.Fatalf("with %s in the bucket the gateway accepts %s's pre-restore key", replay.name, k.app)
			}
		}
	}

	// Re-enabling A mints a new incarnation, which the gateway accepts.
	o.clock.add(time.Minute)
	row, err := s2.inferenceEnable(ctx, o.acct, "shop", inferenceOpsBy)
	if err != nil {
		t.Fatalf("re-enable shop on the recovered console: %v", err)
	}
	if row.Incarnation == keyA.incarnation || row.Credentials[0].Hash == keyA.hash {
		t.Fatal("re-enabling shop reused its pre-restore incarnation or key")
	}
	if err := gw.ReadOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := gw.AppCredential("opsco", "shop", row.Credentials[0].Generation); !ok {
		t.Fatal("the gateway refuses shop's new key")
	}
}

// TestInferenceRecoverForcedPutFails (R2 P1-1, through real worker ticks):
// an empty app set published, snapshot, shop enabled and published; on the
// restored console, within 15 minutes of the snapshot's publication, the
// recovered content equals the snapshot's published_hash, so only recover's
// own obligation makes the next tick Put. Three ways recover's publication
// can fail: the Put fails; the Get fails (recover's own read succeeds);
// the console stops right after recover's write (step 4 alone). Each time
// the next tick, on a restarted console, is exactly lease, get, put, and
// its object, above the post-snapshot revision, lacks shop.
func TestInferenceRecoverForcedPutFails(t *testing.T) {
	failPut := func(f *inferenceFx) {
		f.bucket.hooks(nil, func(context.Context, []byte) error { return errors.New("injected put failure") })
	}
	failLaterGets := func(f *inferenceFx) {
		n := 0
		f.bucket.hooks(func(context.Context) error {
			if n++; n > 1 {
				return errors.New("injected get failure")
			}
			return nil
		}, nil)
	}
	for _, tc := range []struct {
		name  string
		fault func(*inferenceFx)
		cut   bool
	}{{"put fails", failPut, false}, {"get fails", failLaterGets, false}, {"stopped after the write", nil, true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newInferenceFx(t, true)
			acct := inferenceAccount(t, f.st, "shopco")
			if err := inferenceTickOn(f.srv); err != nil {
				t.Fatal(err)
			}
			snap := inferenceSnapshot(t, f.st)
			inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
			f.clock.add(time.Minute)
			if err := inferenceTickOn(f.srv); err != nil {
				t.Fatal(err)
			}
			post, _, _ := inferenceBucketObject(t, f)
			if len(post.Apps) != 1 || post.Revision != 2 {
				t.Fatalf("after shop's enable the object is revision %d with %v", post.Revision, inferenceAppNames(post))
			}

			f.clock.add(time.Minute) // within 15 minutes of the snapshot's publication
			s2, st2 := f.restored(t, snap, true)
			hold, ref := s2.policyWriter(ctx)
			if ref != nil {
				t.Fatal(ref.Msg)
			}
			f.bucket.take()
			if tc.fault != nil {
				tc.fault(f)
			}
			var p inferenceRecoverPlan
			var err error
			if tc.cut {
				p, err = s2.inferenceRecoverCommit(ctx, hold, inferenceTestOperator)
			} else {
				p, err = s2.inferenceRecover(ctx, hold, inferenceTestOperator)
				if err == nil && p.PublishErr == nil {
					t.Fatal("recover reports no publication failure")
				}
			}
			if err != nil {
				t.Fatalf("recover: %v", err)
			}
			f.bucket.hooks(nil, nil)
			if len(p.Retire) != 0 || p.Published != 0 {
				t.Fatalf("retired %+v, published %d; want nothing retired and nothing published", p.Retire, p.Published)
			}
			st := inferenceState(t, st2)
			if hash := inferenceContentHash(inferenceProject(t, st2, f.clock.Now())); hash != st.PublishedHash {
				t.Fatal("the recovered content differs from the snapshot's published_hash; the case needs them equal")
			}
			if st.PublishDue <= 0 || st.BehindSince != 0 {
				t.Fatalf("after the failed recover publish_due %d, behind %d; want owed and not behind", st.PublishDue, st.BehindSince)
			}

			f.bucket.take()
			s3 := f.on(t, st2, true)
			if err := inferenceTickOn(s3); err != nil {
				t.Fatalf("the next tick: %v", err)
			}
			inferenceWantEvents(t, f, "the next tick", "lease", "get", "put")
			got, _, _ := inferenceBucketObject(t, f)
			if got.Revision <= post.Revision || len(got.Apps) != 0 {
				t.Fatalf("the object is revision %d with %v; want above %d with no shop", got.Revision, inferenceAppNames(got), post.Revision)
			}
			if st := inferenceState(t, st2); st.PublishDue != 0 {
				t.Fatalf("publish_due %d after the tick", st.PublishDue)
			}
		})
	}
}

// TestInferenceRecoverImportsCreditsById: the credits written after the
// snapshot are imported once, by id, with imported_from and their exact
// time; a second recover imports nothing and finds no clash (preflight
// F21); a new credit gets a fresh id and the next object carries both sets.
func TestInferenceRecoverImportsCreditsById(t *testing.T) {
	f := newInferenceDoorFx(t)
	acct := inferenceAccount(t, f.st, "acme")
	inferenceBilling(t, f.st, acct, "eur")
	first := inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"10"}`)
	snap := inferenceSnapshot(t, f.st)
	f.clock.add(time.Second + 123*time.Nanosecond)
	second := inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"2.5"}`)
	f.clock.add(time.Second)
	third := inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"-1"}`)

	s2, st2 := f.restored(t, snap, false)
	inferenceBehind(t, f.inferenceFx, s2, st2)
	status, a, out := inferenceRecoverCall(t, s2, `{"confirm":true}`)
	if status != http.StatusOK || a.PublishError != "" {
		t.Fatalf("recover = %d %s", status, out)
	}
	var ids []string
	for _, c := range a.Import {
		ids = append(ids, c.ID)
	}
	if !slices.Equal(ids, []string{second, third}) || len(a.Accounts) != 0 {
		t.Fatalf("imported %v and accounts %v, want %v and none", ids, a.Accounts, []string{second, third})
	}
	if len(a.ImportTotals) != 1 || a.ImportTotals[0].Credits != 2 || a.ImportTotals[0].Amount != "1.500000" || a.ImportTotals[0].Currency != "eur" {
		t.Fatalf("totals %+v, want acme: 2 credits, 1.500000 eur", a.ImportTotals)
	}
	for _, id := range []string{second, third} {
		var operator, note string
		var from, at, want int64
		if err := st2.db.QueryRow(`SELECT operator, note, imported_from, created_at FROM inference_credits WHERE id = ?`, id).
			Scan(&operator, &note, &from, &at); err != nil {
			t.Fatal(err)
		}
		if err := f.st.db.QueryRow(`SELECT created_at FROM inference_credits WHERE id = ?`, id).Scan(&want); err != nil {
			t.Fatal(err)
		}
		if operator != "recover" || note != fmt.Sprintf("imported from revision %d", a.BucketRevision) ||
			from != int64(a.BucketRevision) || at != want {
			t.Fatalf("imported %s: operator %q, note %q, from %d, created_at %d; want recover, imported from %d, at %d",
				id, operator, note, from, at, a.BucketRevision, want)
		}
	}

	for _, body := range []string{`{}`, `{"confirm":true}`} {
		status, again, out := inferenceRecoverCall(t, s2, body)
		if status != http.StatusOK || len(again.Import) != 0 || len(again.Clashes) != 0 || len(again.Accounts) != 0 {
			t.Fatalf("second recover %s = %d %s, want nothing to import and no clash", body, status, out)
		}
	}
	if n := inferenceCount(t, st2, `SELECT COUNT(*) FROM inference_credits`); n != 3 {
		t.Fatalf("%d credits after the second recover, want 3", n)
	}

	fourth := inferenceMustCredit(t, s2, `{"account":"acme","amount":"7"}`)
	if slices.Contains([]string{first, second, third}, fourth) {
		t.Fatal("the new credit reused an id")
	}
	o, _, _ := inferenceBucketObject(t, f.inferenceFx)
	var signed []string
	for _, c := range o.Credits {
		signed = append(signed, c.ID)
	}
	slices.Sort(signed)
	want := []string{first, second, third, fourth}
	slices.Sort(want)
	if !slices.Equal(signed, want) {
		t.Fatalf("the object carries %v, want %v", signed, want)
	}
}

// TestInferenceRecoverCurrencyFromObject: an account first credited after
// the snapshot takes the signed object's currency at recover, so the next
// credit is in it and another currency is refused.
func TestInferenceRecoverCurrencyFromObject(t *testing.T) {
	f := newInferenceDoorFx(t)
	inferenceAccount(t, f.st, "newco")
	snap := inferenceSnapshot(t, f.st)
	inferenceMustCredit(t, f.srv, `{"account":"newco","amount":"3","currency":"usd"}`)

	s2, st2 := f.restored(t, snap, false)
	inferenceBehind(t, f.inferenceFx, s2, st2)
	status, a, out := inferenceRecoverCall(t, s2, `{"confirm":true}`)
	if status != http.StatusOK || a.Accounts["newco"] != "usd" || len(a.Import) != 1 {
		t.Fatalf("recover = %d %s, want newco's usd and one credit imported", status, out)
	}
	var cur string
	if err := st2.db.QueryRow(`SELECT currency FROM inference_accounts WHERE account_sqid = 'newco'`).Scan(&cur); err != nil || cur != "usd" {
		t.Fatalf("newco's currency on the recovered console = %q, %v; want usd", cur, err)
	}
	status, body := inferenceCreditOn(t, s2, `{"account":"newco","amount":"1"}`)
	if status != http.StatusCreated || inferenceJSON(t, body)["currency"] != "usd" {
		t.Fatalf("credit = %d %s, want 201 in usd", status, body)
	}
	status, body = inferenceCreditOn(t, s2, `{"account":"newco","amount":"1","currency":"eur"}`)
	inferenceErrorIs(t, "a eur credit", status, body, http.StatusConflict, fmt.Sprintf(inferenceCurrencyFixedText, "usd"))
}

// TestInferenceRecoverConflictRefuses: tables eur, object usd: 409, both
// currencies in the plan, the approved line, nothing written, still behind,
// no Put; the dry run says the same. The same for a credit id whose content
// differs between the two.
func TestInferenceRecoverConflictRefuses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tamper func(t *testing.T, st *Store, first string)
		want   func(a inferenceRecoverAnswer, first string) (bool, string)
	}{
		{"currency", func(t *testing.T, st *Store, _ string) {
			inferenceExec(t, st, `UPDATE inference_accounts SET currency = 'eur' WHERE account_sqid = 'acme'`)
		}, func(a inferenceRecoverAnswer, _ string) (bool, string) {
			ok := len(a.Conflicts) == 1 && a.Conflicts[0] == (inferenceCurrencyConflict{Account: "acme", Tables: "eur", Object: "usd"}) &&
				len(a.Clashes) == 0
			return ok, fmt.Sprintf(inferenceRecoverConflictText, "acme", "eur", "usd")
		}},
		{"credit clash", func(t *testing.T, st *Store, first string) {
			inferenceExec(t, st, `UPDATE inference_credits SET amount = amount + 1 WHERE id = ?`, first)
		}, func(a inferenceRecoverAnswer, first string) (bool, string) {
			return len(a.Clashes) == 1 && a.Clashes[0] == first && len(a.Conflicts) == 0,
				fmt.Sprintf(inferenceRecoverClashText, first)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInferenceDoorFx(t)
			inferenceAccount(t, f.st, "acme")
			first := inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"10","currency":"usd"}`)
			snap := inferenceSnapshot(t, f.st)
			inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"1"}`)
			s2, st2 := f.restored(t, snap, false)
			inferenceBehind(t, f.inferenceFx, s2, st2)
			tc.tamper(t, st2, first)
			before := inferenceTablesBytes(t, st2)
			puts := f.bucket.okPuts()
			for _, body := range []string{`{}`, `{"confirm":true}`} {
				status, a, out := inferenceRecoverCall(t, s2, body)
				if status != http.StatusConflict {
					t.Fatalf("recover %s = %d %s, want 409", body, status, out)
				}
				ok, line := tc.want(a, first)
				if !ok || a.Error != line {
					t.Fatalf("recover %s: plan %+v error %q, want the difference and %q", body, a, a.Error, line)
				}
				if a.Confirmed || a.PublishedRevision != 0 {
					t.Fatalf("a refused recover reports %+v", a)
				}
			}
			if after := inferenceTablesBytes(t, st2); after != before {
				t.Fatalf("a refused recover changed the tables:\n before %s\n after  %s", before, after)
			}
			if inferenceState(t, st2).BehindSince == 0 {
				t.Fatal("a refused recover cleared behind")
			}
			if f.bucket.okPuts() != puts {
				t.Fatal("a refused recover wrote an object")
			}
			if n := inferenceCount(t, st2, `SELECT COUNT(*) FROM audit WHERE action = 'inference-recover'`); n != 0 {
				t.Fatalf("a refused recover audited %d recovers", n)
			}
		})
	}
}

// TestInferenceRecoverExpiredObject: the bucket's newest object was signed
// 3 hours ago and has expired; recover verifies it all the same, imports
// from it and publishes past it.
func TestInferenceRecoverExpiredObject(t *testing.T) {
	f := newInferenceDoorFx(t)
	acct := inferenceAccount(t, f.st, "acme")
	inferenceBilling(t, f.st, acct, "eur")
	snap := inferenceSnapshot(t, f.st)
	id := inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"4"}`)
	old := inferenceBucketWire(t, f.inferenceFx)
	f.clock.add(3 * time.Hour)
	pub := f.srv.cfg.Key.Public().(ed25519.PublicKey)
	if _, err := authority.Verify(pub, old, f.clock.Now()); !errors.Is(err, authority.ErrExpired) {
		t.Fatalf("the bucket's object verifies as %v, want expired", err)
	}

	s2, st2 := f.restored(t, snap, false)
	inferenceBehind(t, f.inferenceFx, s2, st2)
	status, a, out := inferenceRecoverCall(t, s2, `{"confirm":true}`)
	if status != http.StatusOK || !a.ObjectFound || a.BucketRevision != 1 || len(a.Import) != 1 || a.Import[0].ID != id ||
		a.Accounts["acme"] != "eur" || a.PublishedRevision != 2 {
		t.Fatalf("recover = %d %s, want the expired revision 1 imported from and revision 2 published", status, out)
	}
	o, err := authority.Verify(pub, inferenceBucketWire(t, f.inferenceFx), f.clock.Now())
	if err != nil || o.Revision != 2 || len(o.Credits) != 1 || o.Credits[0].ID != id {
		t.Fatalf("the new object = revision %d, %d credits, %v; want revision 2 with the imported credit", o.Revision, len(o.Credits), err)
	}
}

// TestInferenceRecoverUnverifiable: an object signed with another key gives
// ObjectFound false and the reason; nothing of it is imported, and the
// publication overwrites it at the database's revision + 1.
func TestInferenceRecoverUnverifiable(t *testing.T) {
	f := newInferenceDoorFx(t)
	acct := inferenceAccount(t, f.st, "acme")
	inferenceBilling(t, f.st, acct, "eur")
	mine := inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"4"}`)
	_, other, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	inferencePlant(t, f.inferenceFx, inferencePlanted(t, other, 1000))
	status, a, out := inferenceRecoverCall(t, f.srv, `{"confirm":true}`)
	if status != http.StatusOK || a.ObjectFound || a.ObjectError == "" || a.BucketRevision != 0 || len(a.Import) != 0 ||
		len(a.Accounts) != 0 || a.DatabaseRevision != 1 || a.PublishedRevision != 2 {
		t.Fatalf("recover = %d %s, want no object, nothing imported, revision 2 published", status, out)
	}
	if n := inferenceCount(t, f.st, `SELECT COUNT(*) FROM inference_credits WHERE account_sqid = 'ghost'`) +
		inferenceCount(t, f.st, `SELECT COUNT(*) FROM inference_accounts WHERE account_sqid = 'ghost'`); n != 0 {
		t.Fatalf("recover imported %d ghost rows from an object that does not verify", n)
	}
	o, _, _ := inferenceBucketObject(t, f.inferenceFx)
	if o.Revision != 2 || len(o.Credits) != 1 || o.Credits[0].ID != mine || len(o.Apps) != 0 {
		t.Fatalf("the object is revision %d with credits %+v apps %v; want ours at 2", o.Revision, o.Credits, inferenceAppNames(o))
	}
	if _, ghost := o.Accounts["ghost"]; ghost {
		t.Fatal("the object signs the ghost account")
	}
}

// TestInferenceCreditsFrozenUntilRecover: a restored console that found the
// bucket ahead refuses credits (409 d.behind, nothing written); after
// recover, a credit lands and is published.
func TestInferenceCreditsFrozenUntilRecover(t *testing.T) {
	f := newInferenceDoorFx(t)
	acct := inferenceAccount(t, f.st, "acme")
	inferenceBilling(t, f.st, acct, "eur")
	inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"1"}`)
	snap := inferenceSnapshot(t, f.st)
	inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"2"}`)

	s2, st2 := f.restored(t, snap, false)
	inferenceBehind(t, f.inferenceFx, s2, st2)
	before := inferenceTablesBytes(t, st2)
	status, body := inferenceCreditOn(t, s2, `{"account":"acme","amount":"3"}`)
	inferenceErrorIs(t, "a credit while behind", status, body, http.StatusConflict, inferenceBehindText)
	if after := inferenceTablesBytes(t, st2); after != before {
		t.Fatal("a refused credit changed the tables")
	}
	if status, _, out := inferenceRecoverCall(t, s2, `{"confirm":true}`); status != http.StatusOK {
		t.Fatalf("recover = %d %s", status, out)
	}
	id := inferenceMustCredit(t, s2, `{"account":"acme","amount":"3"}`)
	o, _, _ := inferenceBucketObject(t, f.inferenceFx)
	if !slices.ContainsFunc(o.Credits, func(c authority.Credit) bool { return c.ID == id }) {
		t.Fatal("the credit after recover is not published")
	}
}

// TestInferenceRecoverDoorGate: the door is a closed door (the zero Set)
// under /api/cli/system/, in inferenceClosedDoors (so
// TestInferenceDoorsOffOnHostClaim and the host-claim role rows cover it,
// and TestEveryCLIDoorNamesItsRoles checks its gateNoHostClaim); a service
// principal meets the stranger's 404 and a person off
// CARLOS_SYSTEM_OPERATORS b.not_operator; a body with no confirm is the dry
// run; an unknown field is refused. Nothing is written by any of them.
func TestInferenceRecoverDoorGate(t *testing.T) {
	const pattern = "POST " + inferenceRecoverPath
	if !slices.Contains(closedDoors, pattern) || !slices.Contains(inferenceClosedDoors, pattern) {
		t.Fatalf("%s is not in closedDoors and inferenceClosedDoors", pattern)
	}
	f := newInferenceDoorFx(t)
	if set, ok := f.srv.cliRoles[pattern]; !ok || !set.Empty() {
		t.Fatalf("%s: registered %v, want the zero Set", pattern, ok)
	}
	acct := inferenceAccount(t, f.st, "acme")
	inferenceBilling(t, f.st, acct, "eur")
	inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
	inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"1"}`)
	before := inferenceTablesBytes(t, f.st)
	f.bucket.take()

	svc := Principal{Kind: PrincipalService, Address: "svc:inf-admin", AccountID: OpsAccountID, Name: "inf-admin"}
	if status, body := inferenceDoorCall(t, f.srv.handleAPIInferenceRecover, svc, http.MethodPost, inferenceRecoverPath, nil,
		`{"confirm":true}`); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("a service principal = %d %q, want the plain 404", status, body)
	}
	stranger := Principal{Kind: PrincipalUser, Address: "member@example.com"}
	status, body := inferenceDoorCall(t, f.srv.handleAPIInferenceRecover, stranger, http.MethodPost, inferenceRecoverPath, nil,
		`{"confirm":true}`)
	inferenceErrorIs(t, "a person who is not an operator", status, body, http.StatusForbidden, inferenceNotOperatorText)
	if status, _, out := inferenceRecoverCall(t, f.srv, `{"confirm":true,"force":true}`); status != http.StatusBadRequest {
		t.Fatalf("an unknown field = %d %s, want 400", status, out)
	}
	status, a, out := inferenceRecoverCall(t, f.srv, `{}`)
	if status != http.StatusOK || a.Confirmed || len(a.Retire) != 1 {
		t.Fatalf("no confirm = %d %s, want the dry run", status, out)
	}
	inferenceWantEvents(t, f.inferenceFx, "the refusals and the dry run", "get")
	if after := inferenceTablesBytes(t, f.st); after != before {
		t.Fatal("a refusal or the dry run changed the tables")
	}
}

// inferenceRecoverDoor calls s's recover door as the test operator, for
// inferenceWithin.
func inferenceRecoverDoor(t *testing.T, s *Server, body string) func() (int, string) {
	return func() (int, string) {
		return inferenceDoorCall(t, s.handleAPIInferenceRecover, Principal{Kind: PrincipalUser, Address: inferenceTestOperator},
			http.MethodPost, inferenceRecoverPath, nil, body)
	}
}

// TestInferenceRecoverReadBounded (Astra Task 7 r1 I1): a store that never
// answers recover's read of the object holds neither the dry run nor a
// confirmed recover under a sole holding past the door's budget. The read
// carries a deadline and ends with it; the answer comes back within the
// bound, 503 b.recover_timeout; nothing is written or published.
func TestInferenceRecoverReadBounded(t *testing.T) {
	for _, body := range []string{`{}`, `{"confirm":true}`} {
		t.Run(body, func(t *testing.T) {
			f := newInferenceDoorFx(t)
			acct := inferenceAccount(t, f.st, "acme")
			inferenceBilling(t, f.st, acct, "eur")
			inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
			inferenceMustCredit(t, f.srv, `{"account":"acme","amount":"1"}`)
			f.srv.inferenceDoorBudget = 100 * time.Millisecond
			before := inferenceTablesBytes(t, f.st)
			puts := f.bucket.okPuts()
			read := make(chan error, 1)
			f.bucket.hooks(func(ctx context.Context) error {
				if _, ok := ctx.Deadline(); !ok {
					read <- errors.New("the read carries no deadline")
				}
				<-ctx.Done()
				read <- ctx.Err()
				return ctx.Err()
			}, nil)
			status, out := inferenceWithin(t, "recover "+body+" over a hung store", inferenceRecoverDoor(t, f.srv, body))
			f.bucket.hooks(nil, nil)
			if err := <-read; !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the hung read ended with %v, want its deadline", err)
			}
			inferenceErrorIs(t, "recover "+body+" over a hung store", status, out, http.StatusServiceUnavailable, inferenceRecoverTimeoutText)
			if after := inferenceTablesBytes(t, f.st); after != before {
				t.Fatal("recover over a hung store changed the tables")
			}
			if f.bucket.okPuts() != puts {
				t.Fatal("recover over a hung store published")
			}
		})
	}
}

// TestInferenceRecoverLeaseBounded (Astra final P2-3): a confirmed recover
// whose policy writer acquisition cannot finish (the acquisition lock held
// by another caller, or a lease request that never answers) answers 503
// within the door's budget, which starts before the acquisition, and
// changes nothing.
func TestInferenceRecoverLeaseBounded(t *testing.T) {
	for _, tc := range []string{"acquisition lock held", "lease request hangs"} {
		t.Run(tc, func(t *testing.T) {
			f := &inferenceDoorFx{inferenceFx: newInferenceFx(t, true), op: Principal{Kind: PrincipalUser, Address: inferenceTestOperator}}
			f.srv.cfg.SystemOperators = []string{inferenceTestOperator}
			f.srv.cli.write = newRateLimiter(1<<20, time.Minute)
			inferenceApp(t, f.st, inferenceAccount(t, f.st, "acme"), "shop", true, inferencePhaseDone)
			f.srv.inferenceDoorBudget = 100 * time.Millisecond
			if tc == "acquisition lock held" {
				mu := &f.srv.policyLeaseMu
				if err := mu.Lock(context.Background()); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(mu.Unlock)
			} else {
				f.srv.cfg.PolicyLease = func(ctx context.Context, _, _ string, _ time.Duration) (PolicyLease, error) {
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(10 * time.Second):
						return nil, errors.New("the lease request was never cut off")
					}
				}
			}
			before := inferenceTablesBytes(t, f.st)
			f.bucket.take()
			status, out := inferenceWithin(t, "recover with "+tc, inferenceRecoverDoor(t, f.srv, `{"confirm":true}`))
			inferenceErrorIs(t, "recover with "+tc, status, out, http.StatusServiceUnavailable, inferenceLeaseUnavailableText)
			if after := inferenceTablesBytes(t, f.st); after != before {
				t.Fatal("a recover that never held the lease changed the tables")
			}
			if ev := inferenceOps(f.bucket.take()); len(ev) != 0 {
				t.Fatalf("a recover that never held the lease reached the bucket: %v", ev)
			}
		})
	}
}

// TestInferenceRecoverLockBounded (Fable Task 7 r1 I1): a retiree's account
// lock, or its app lock, held elsewhere past recover's budget: recover
// answers 503 b.recover_busy within the bound, has released every lock
// it took first (aaco's account lock is free at once), and has changed
// nothing. Once the lock is free, recover goes through.
func TestInferenceRecoverLockBounded(t *testing.T) {
	for _, tc := range []string{"account lock", "app lock"} {
		t.Run(tc, func(t *testing.T) {
			f := newInferenceDoorFx(t)
			first, last := inferenceAccount(t, f.st, "aaco"), inferenceAccount(t, f.st, "zzco")
			inferenceApp(t, f.st, first, "shop", true, inferencePhaseDone)
			lt := inferenceApp(t, f.st, last, "blog", true, inferencePhaseDone)
			f.srv.inferenceDoorBudget = 200 * time.Millisecond
			var unlock func()
			if tc == "account lock" {
				unlock = f.srv.lockAccount("zzco")
			} else {
				mu := f.srv.inferenceAppLock(lt)
				mu.Lock()
				unlock = mu.Unlock
			}
			before := inferenceTablesBytes(t, f.st)
			f.bucket.take()
			status, out := inferenceWithin(t, "recover with "+tc+" held", inferenceRecoverDoor(t, f.srv, `{"confirm":true}`))
			inferenceErrorIs(t, "recover with "+tc+" held", status, out, http.StatusServiceUnavailable, inferenceRecoverBusyText)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			release, err := inferenceLockWithin(ctx, func() func() { return f.srv.lockAccount("aaco") })
			cancel()
			if err != nil {
				t.Fatal("recover still holds aaco's account lock after giving up")
			}
			release()
			if after := inferenceTablesBytes(t, f.st); after != before {
				t.Fatal("a recover that gave up changed the tables")
			}
			inferenceWantEvents(t, f.inferenceFx, "the recover that gave up", "get")
			if n := inferenceCount(t, f.st, `SELECT COUNT(*) FROM audit WHERE action = 'inference-recover'`); n != 0 {
				t.Fatalf("a recover that gave up audited %d recovers", n)
			}

			unlock()
			f.srv.inferenceDoorBudget = 0
			status, a, out := inferenceRecoverCall(t, f.srv, `{"confirm":true}`)
			if status != http.StatusOK || len(a.Retire) != 2 || a.PublishError != "" {
				t.Fatalf("recover with the lock free = %d %s", status, out)
			}
		})
	}
}

// TestInferenceRecoverReplans (Fable Task 7 r1 I2): a row enabled in an
// account recover did not lock, after it planned and took its locks,
// makes it plan again; the second round locks and retires that row too,
// and it ends done with no key. A row appearing in every round stops
// recover after three rounds with 503 b.recover_busy and nothing
// changed.
func TestInferenceRecoverReplans(t *testing.T) {
	t.Run("one late row", func(t *testing.T) {
		f := newInferenceDoorFx(t)
		inferenceApp(t, f.st, inferenceAccount(t, f.st, "aaco"), "shop", true, inferencePhaseDone)
		late := inferenceAccount(t, f.st, "zzco")
		if ok, err := f.st.CreateAppIn(late.ID, "late", "owner@example.com", inferenceT0); err != nil || !ok {
			t.Fatalf("CreateAppIn = %v, %v", ok, err)
		}
		lt := inferenceAppLifetime(t, f.st, late.ID, "late")
		rounds := 0
		f.srv.inferenceRecoverLocked = func() {
			if rounds++; rounds == 1 {
				inferenceRow(t, f.st, lt, late.ID, "late", true, inferencePhaseDone)
			}
		}
		status, a, out := inferenceRecoverCall(t, f.srv, `{"confirm":true}`)
		if status != http.StatusOK || a.PublishError != "" {
			t.Fatalf("recover = %d %s", status, out)
		}
		if rounds != 2 {
			t.Fatalf("recover took its locks %d times, want 2 (one plan again)", rounds)
		}
		var listed []string
		for _, r := range a.Retire {
			listed = append(listed, r.Account+"/"+r.App)
		}
		if !slices.Equal(listed, []string{"aaco/shop", "zzco/late"}) {
			t.Fatalf("retired %v, want aaco/shop and zzco/late", listed)
		}
		row := inferenceRowAt(t, f.st, lt)
		if row.Enabled || row.Phase != inferencePhaseDone || len(row.Credentials) != 0 {
			t.Fatalf("the late row after recover: %+v, want off, done, no key", row)
		}
		o, _, _ := inferenceBucketObject(t, f.inferenceFx)
		if len(o.Apps) != 0 {
			t.Fatalf("the object still signs %v", inferenceAppNames(o))
		}
	})

	t.Run("a late row every round", func(t *testing.T) {
		f := newInferenceDoorFx(t)
		inferenceApp(t, f.st, inferenceAccount(t, f.st, "aaco"), "shop", true, inferencePhaseDone)
		type late struct {
			acct     *Account
			lifetime string
		}
		var lates []late
		for _, name := range []string{"zzaa", "zzbb", "zzcc", "zzdd"} {
			a := inferenceAccount(t, f.st, name)
			if ok, err := f.st.CreateAppIn(a.ID, "late", "owner@example.com", inferenceT0); err != nil || !ok {
				t.Fatalf("CreateAppIn = %v, %v", ok, err)
			}
			lates = append(lates, late{a, inferenceAppLifetime(t, f.st, a.ID, "late")})
		}
		pub := inferenceRowBytes(t, f.st, `SELECT * FROM inference_publish`)
		puts := f.bucket.okPuts()
		rounds := 0
		f.srv.inferenceRecoverLocked = func() {
			l := lates[rounds]
			rounds++
			inferenceRow(t, f.st, l.lifetime, l.acct.ID, "late", true, inferencePhaseDone)
		}
		status, out := inferenceRecoverDoor(t, f.srv, `{"confirm":true}`)()
		inferenceErrorIs(t, "recover with a late row every round", status, out, http.StatusServiceUnavailable, inferenceRecoverBusyText)
		if rounds != inferenceRecoverAttempts {
			t.Fatalf("recover planned %d rounds, want %d", rounds, inferenceRecoverAttempts)
		}
		rows, err := f.st.inferenceAppsWhere(context.Background(), `1 = 1`)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if !r.Enabled || r.Phase != inferencePhaseDone || r.Op != 1 || len(r.Credentials) != 1 {
				t.Errorf("%s/%s after the refused recover: %+v, want untouched", r.Sqid, r.App, r)
			}
		}
		if got := inferenceRowBytes(t, f.st, `SELECT * FROM inference_publish`); got != pub {
			t.Fatal("the refused recover changed inference_publish")
		}
		if f.bucket.okPuts() != puts {
			t.Fatal("the refused recover published")
		}
		if n := inferenceCount(t, f.st, `SELECT COUNT(*) FROM audit WHERE action = 'inference-recover'`); n != 0 {
			t.Fatalf("the refused recover audited %d recovers", n)
		}
	})
}
