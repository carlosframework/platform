package console

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/termfence"
)

// With the host claim and the Phase 1 switch both on but no claim runtime
// (no ProductionAuthority to admit the move), every move mutation is
// refused before any write: the request door would otherwise CAS the claim
// to moving with no app admission (claim Plan 5 Task 7).
func TestMoveDoorPhase1RefusedUnderHostClaim(t *testing.T) {
	fx, token := operatorInstanceFixture(t, "code-inst-move-claim")
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	u := instancesURL(fx, "bab", "titogo")
	if code, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"acme.go.tito.io","region":"ie"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	armMoveFleet(t, fx, ieBox("ie-box"), ukBox("uk-box"))
	claimFor(t, fx, "acme.go.tito.io", "ie-box", "ie")
	fx.srv.cfg.HostClaim = true
	moveURL := u + "/acme.go.tito.io/move"
	claim := claimBytes(t, fx, "acme.go.tito.io")
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, moveURL, `{"region":"uk"}`},
		{http.MethodPost, moveURL + "/cut", ""},
		{http.MethodDelete, moveURL, ""},
	} {
		code, _, out := rawReq(t, c.method, c.path, token, c.body)
		if code != http.StatusConflict || errorText(out) != claimMoveUnsupportedMsg {
			t.Fatalf("%s %s under the host claim = %d %s", c.method, c.path, code, out)
		}
	}
	if claimBytes(t, fx, "acme.go.tito.io") != claim {
		t.Fatal("a refused move door wrote the claim")
	}
	rec, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Move != nil {
		t.Fatalf("a refused move door journaled a move: %+v", rec.Move)
	}
}

// Ruling J17 (Plan 4 Task 7): under the host claim the resolve door's
// {"retry": true} record write answers HC5-N1 like the other console move
// writes, before any write, even on a stuck move. Claim Plan 10 adds the
// console move grant that covers resolve --retry.
func TestResolveRetryRefusedUnderHostClaim(t *testing.T) {
	fx, token := operatorInstanceFixture(t, "code-inst-move-claim-retry")
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	u := instancesURL(fx, "bab", "titogo")
	if code, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"acme.go.tito.io","region":"ie"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	stuckMove(t, fx, func(m *provision.MoveState) {
		m.State, m.Rollback = provision.MoveRollingBack, &provision.MoveRollback{ID: "rb_abcdefghijklmnopqrstuvwxyz", SourcePhase: provision.RbSourceVerified}
	}, provision.StuckBaselineMismatch)
	ctx := context.Background()
	rec, err := provision.GetRecord(ctx, fx.rel, "bab", "titogo", "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(rec.Move)
	fx.srv.cfg.HostClaim = true
	code, _, out := rawReq(t, http.MethodPost, u+"/acme.go.tito.io/move/resolve", token, `{"retry":true}`)
	if code != http.StatusConflict || errorText(out) != claimMoveUnsupportedMsg {
		t.Fatalf("resolve --retry under the host claim = %d %s", code, out)
	}
	rec, err = provision.GetRecord(ctx, fx.rel, "bab", "titogo", "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := json.Marshal(rec.Move); string(after) != string(before) {
		t.Fatalf("a refused retry wrote the record:\n%s\n%s", before, after)
	}
	if rec.Move.State != provision.MoveStuck {
		t.Fatalf("the move is %s, want stuck", rec.Move.State)
	}
}

// claimMoveAppID is the canonical app id armClaimMoves binds titogo to.
const claimMoveAppID = "titogo-canonical"

// claimMoveWorld is a moveDoorWithClaim fixture switched to a host-claim
// console the way ConfigureClaimRuntime wires one: Config.Releases is the
// production data boundary (the conditional record store under the
// production mutation check, with the typed control writer over the raw
// bucket), and the authority the door uses is Config.ClaimAuthority over
// that boundary. The SQL gate and the remaining runtime fields are not
// needed by the move door and are not built.
type claimMoveWorld struct {
	fx      *consoleFixture
	control *hostops.ControlWriter
	data    release.Store
}

// armClaimMoves switches fx to a host-claim console. bind binds the app's
// canonical id in SQL; admission writes the app's open admission object.
// raw is the bucket under the record store (fx.rel unless a test injects
// a failure); every other part of the runtime reads fx.rel.
func armClaimMoves(t *testing.T, fx *consoleFixture, bind, admission bool, raw release.Store) *claimMoveWorld {
	t.Helper()
	ctx := context.Background()
	if err := fx.st.migrateClaimAppIdentity(); err != nil {
		t.Fatal(err)
	}
	if bind {
		if err := fx.st.BindClaimAppIdentity(OpsAccountID, "titogo", claimMoveAppID); err != nil {
			t.Fatal(err)
		}
	}
	if admission {
		a := hostops.AppAdmission{V: 1, AppID: claimMoveAppID, Revision: 1, Epoch: 1, State: "open", Registrations: map[string]hostops.Registration{}, Effects: map[string]hostops.Effect{}}
		body, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.rel.Put(ctx, "apps/bab/titogo/admission.json", body, ""); err != nil {
			t.Fatal(err)
		}
	}
	if raw == nil {
		raw = fx.rel
	}
	cfg := fx.srv.cfg
	cfg.HostClaim = true
	control, err := hostops.NewControlWriter(fx.rel, fx.pub, time.Now, cfg.dbClaimHomeRegion())
	if err != nil {
		t.Fatal(err)
	}
	check, err := hostops.NewProductionMutationCheck(fx.rel, control)
	if err != nil {
		t.Fatal(err)
	}
	records, err := hostops.NewConditionalRecordStore(raw, fx.pub, cfg.dbClaimHomeRegion())
	if err != nil {
		t.Fatal(err)
	}
	data, err := hostops.NewMutationBoundary(true, records, check)
	if err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.HostClaim = true
	fx.srv.cfg.Releases = data
	fx.srv.cfg.ClaimAuthority = &hostops.ProductionAuthority{Store: data, Control: control,
		Directory: hostactors.Directory{Store: data, PublicKey: fx.pub, Bucket: moveTestBucket},
		ConsoleID: "console-a", Enrollment: strings.Repeat("e", 32), Now: time.Now}
	return &claimMoveWorld{fx: fx, control: control, data: data}
}

// On a host-claim console the request door starts the move under the app's
// admission: the op carries the move's own keys plus the app id, the
// registration (the move id) and both boxes' roster enrollments, the record
// journals the move as one effect of that registration, and the door built
// no authority of its own. Cut and abort keep main's refusal: their record
// writes have no move effect yet.
func TestMoveDoorAdmitsTheMoveUnderTheHostClaim(t *testing.T) {
	ctx := context.Background()
	fx, token, moveURL := moveDoorWithClaim(t, "code-inst-move-admit")
	armClaimMoves(t, fx, true, true, nil)
	if c, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk","cut":"manual"}`); c != http.StatusAccepted {
		t.Fatalf("request = %d %s", c, out)
	}
	rec, err := provision.GetRecord(ctx, fx.rel, "bab", "titogo", "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Move == nil || rec.Move.State != provision.MovePreparing || rec.Move.To != "uk" {
		t.Fatalf("record move = %+v", rec.Move)
	}
	id := rec.Move.ID
	obs, err := hostclaim.Read(ctx, fx.rel, "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	op := obs.Claim.Op
	if op.Kind != hostclaim.KindMoving || op.ID != id || op.Exec != "ie-box" {
		t.Fatalf("claim op = %+v", op)
	}
	want := map[string]string{"to": "uk", "source": "ie-box", "target": "uk-box", "app_id": claimMoveAppID, "admission_id": id,
		"source_enrollment": moveTestEnrollment("ie-box"), "target_enrollment": moveTestEnrollment("uk-box")}
	if !reflect.DeepEqual(op.Intent, want) {
		t.Fatalf("claim intent = %v, want %v", op.Intent, want)
	}
	a, err := hostops.ReadAdmission(ctx, fx.rel, "bab", "titogo", claimMoveAppID)
	if err != nil {
		t.Fatal(err)
	}
	if reg, ok := a.Value.Registrations[id]; !ok || reg.Kind != hostops.RegistrationMove || reg.Host != "acme.go.tito.io" || reg.AppID != claimMoveAppID {
		t.Fatalf("move registration = %+v (present %v)", reg, ok)
	}
	if e := a.Value.Effects[id]; e.State != "complete" || e.OperationID != id {
		t.Fatalf("record start effect = %+v", e)
	}
	// Claim Plan 10 (J17): cut and abort are the typed console move
	// transitions now. A cut of a preparing move is the transition's own
	// refusal; the abort is written. Neither writes the claim.
	claim := claimBytes(t, fx, "acme.go.tito.io")
	if code, _, out := rawReq(t, http.MethodPost, moveURL+"/cut", token, ""); code != http.StatusConflict || errorText(out) != "cut is only legal from ready" {
		t.Fatalf("cut of a preparing move under the host claim = %d %s", code, out)
	}
	if code, _, out := rawReq(t, http.MethodDelete, moveURL, token, ""); code != http.StatusAccepted {
		t.Fatalf("abort under the host claim = %d %s", code, out)
	}
	if claimBytes(t, fx, "acme.go.tito.io") != claim {
		t.Fatal("a cut or abort wrote the claim")
	}
}

// c7MoveAuthority binds every fence to the record's region, as the real
// roster authority would for the source box's own roster entry.
type c7MoveAuthority struct{ region string }

func (a c7MoveAuthority) ValidateFence(context.Context, termfence.Record) (hostclaim.FenceBinding, error) {
	return hostclaim.FenceBinding{Region: a.region, RosterRevision: 1, RosterETag: "roster-etag"}, nil
}

// c7MoveGuard stands in for the record's durable relocation decision: it
// answers the record's region for this op and the source's enrollment.
type c7MoveGuard struct{ rel release.Store }

func (g c7MoveGuard) CheckMovingBeforeFlip(ctx context.Context, o hostclaim.Observed, id string, ref hostclaim.FenceRef) (string, error) {
	if o.Claim == nil || o.Claim.Op.ID != id || ref.Enrollment != o.Claim.Op.Intent["source_enrollment"] {
		return "", hostclaim.ErrFence
	}
	rec, err := provision.GetRecord(ctx, g.rel, "bab", "titogo", o.Host)
	if err != nil {
		return "", err
	}
	return rec.Region, nil
}

// terminatedSourceFence writes the regional worker's termination fence for
// box and returns its reference.
func terminatedSourceFence(t *testing.T, fx *consoleFixture, box, worker string) hostclaim.FenceRef {
	t.Helper()
	f := termfence.Record{V: 1, Box: box, Enrollment: moveTestEnrollment(box), Cloud: boxid.Cloud{Provider: "aws", Account: moveTestAccount, Region: "eu-west-1", InstanceID: "i-" + box},
		State: "terminated", ObservedAt: time.Now().UTC().Format(time.RFC3339), Via: "describe", RequestID: "request",
		WrittenBy: termfence.WrittenBy{Box: worker, Enrollment: moveTestEnrollment(worker)}}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	ref := hostclaim.FenceRef{Enrollment: f.Enrollment, Key: "control/box-fences/" + f.Enrollment + ".json", SHA256: hex.EncodeToString(sum[:])}
	if _, err := fx.rel.Put(context.Background(), ref.Key, raw, ""); err != nil {
		t.Fatal(err)
	}
	return ref
}

// The C7 contract, end to end from the door: a claim the host-claim door
// started converts through ConvertMovingToRelocating when its source is
// terminated before the flip. A claim the plain door started (main's
// BeginMove, no admission) does not, and the refusal writes nothing.
func TestMoveDoorStartIsWhatC7Converts(t *testing.T) {
	for _, admitted := range []bool{true, false} {
		t.Run(map[bool]string{true: "host-claim", false: "plain"}[admitted], func(t *testing.T) {
			ctx := context.Background()
			fx, token, moveURL := moveDoorWithClaim(t, "code-inst-move-c7")
			if admitted {
				armClaimMoves(t, fx, true, true, nil)
			}
			if c, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk","cut":"manual"}`); c != http.StatusAccepted {
				t.Fatalf("request = %d %s", c, out)
			}
			obs, err := hostclaim.Read(ctx, fx.rel, "acme.go.tito.io")
			if err != nil {
				t.Fatal(err)
			}
			id := obs.Claim.Op.ID
			rec, err := provision.GetRecord(ctx, fx.rel, "bab", "titogo", "acme.go.tito.io")
			if err != nil {
				t.Fatal(err)
			}
			if rec.Region != "ie" {
				t.Fatalf("record region = %q", rec.Region)
			}
			ref := terminatedSourceFence(t, fx, "ie-box", "uk-box")
			before := claimBytes(t, fx, "acme.go.tito.io")
			after, err := hostclaim.ConvertMovingToRelocating(ctx, fx.rel, obs, id, ref, c7MoveAuthority{region: rec.Region}, c7MoveGuard{rel: fx.rel})
			if !admitted {
				if !errors.Is(err, hostclaim.ErrWrongState) {
					t.Fatalf("a plain door start converted: %v", err)
				}
				if claimBytes(t, fx, "acme.go.tito.io") != before {
					t.Fatal("the refused conversion wrote the claim")
				}
				return
			}
			if err != nil {
				t.Fatalf("the door's admitted start did not convert: %v", err)
			}
			op := after.Claim.Op
			if op.Kind != hostclaim.KindRelocating || op.Phase != "pinning" || op.ID != id || op.Intent["source_box"] != "ie-box" || op.Intent["region"] != "ie" ||
				op.Journal["admission_id"] != id || op.Journal["app_id"] != claimMoveAppID {
				t.Fatalf("converted op = %+v", op)
			}
		})
	}
}

// claimMoveHeldSentence is MV-N179: on a host-claim console a failed record
// start leaves its admission effect uncertain (the KNOWN GAP below), so the
// 502 promises no retry.
const claimMoveHeldSentence = "the move could not be recorded and is held until an operator checks the record"

// failRecordPut refuses writes of one record key; reads pass. With fails
// > 0 it refuses that many writes and then passes; 0 refuses every write.
type failRecordPut struct {
	release.Store
	key   string
	fails *int
}

func (f failRecordPut) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	if key == f.key && (f.fails == nil || *f.fails > 0) {
		if f.fails != nil {
			*f.fails--
		}
		return "", errors.New("secret-detail: record put failed")
	}
	return f.Store.Put(ctx, key, body, match)
}

// hookFirstGet runs hook once, on the first read of key, before the read.
type hookFirstGet struct {
	release.Store
	key  string
	hook *func()
}

func (h hookFirstGet) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == h.key && *h.hook != nil {
		f := *h.hook
		*h.hook = nil
		f()
	}
	return h.Store.Get(ctx, key)
}

// Every host-claim refusal answers its recorded sentence before the claim
// CAS: the claim and the record are as they were. A roster that does not
// place both boxes is refused from the door's own roster observation, before
// any registration is written.
func TestMoveDoorHostClaimRefusals(t *testing.T) {
	const roster = "the host roster does not allow this move. the source and target must be active boxes in ie and uk"
	for _, tc := range []struct {
		name            string
		bind, admission bool
		setup           func(t *testing.T, fx *consoleFixture, w *claimMoveWorld)
		status          int
		msg             string
		registered      bool // the refusal comes after RegisterMove
	}{
		{name: "app-not-bound", admission: true, status: http.StatusConflict, msg: "this app has no host-claim admission yet. try again shortly"},
		{name: "no-admission", bind: true, status: http.StatusConflict, msg: "this app has no host-claim admission yet. try again shortly"},
		{name: "app-busy", bind: true, admission: true, status: http.StatusConflict, msg: "another operation holds this app. try again when it finishes",
			setup: func(t *testing.T, fx *consoleFixture, w *claimMoveWorld) {
				owner := hostops.RegistrationOwner{Console: "console-a", Enrollment: strings.Repeat("e", 32), Controller: "controller"}
				if _, err := w.control.BeginExclusive(context.Background(), "bab", "titogo", claimMoveAppID, hostops.AppOperation{ID: "delete", Kind: hostops.OpDeleting, AppID: claimMoveAppID}, owner); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "target-quarantined", bind: true, admission: true, status: http.StatusConflict, msg: roster,
			setup: func(t *testing.T, fx *consoleFixture, _ *claimMoveWorld) {
				uk := moveRosterBox(ukBox("uk-box"))
				uk.State, uk.QuarantineRevision, uk.LossIDs = "quarantined", 1, []string{"loss"}
				putMoveRoster(t, fx, hostactors.Roster{Boxes: map[string]hostactors.Box{"ie-box": moveRosterBox(ieBox("ie-box")), "uk-box": uk}})
			}},
		{name: "target-not-in-roster", bind: true, admission: true, status: http.StatusConflict, msg: roster,
			setup: func(t *testing.T, fx *consoleFixture, _ *claimMoveWorld) {
				putMoveRoster(t, fx, hostactors.Roster{Boxes: map[string]hostactors.Box{"ie-box": moveRosterBox(ieBox("ie-box"))}})
			}},
		{name: "target-in-another-region", bind: true, admission: true, status: http.StatusConflict, msg: roster,
			setup: func(t *testing.T, fx *consoleFixture, _ *claimMoveWorld) {
				uk := moveRosterBox(ukBox("uk-box"))
				uk.Region = "fr"
				putMoveRoster(t, fx, hostactors.Roster{Boxes: map[string]hostactors.Box{"ie-box": moveRosterBox(ieBox("ie-box")), "uk-box": uk}})
			}},
		{name: "target-fenced", bind: true, admission: true, status: http.StatusConflict, msg: roster,
			setup: func(t *testing.T, fx *consoleFixture, _ *claimMoveWorld) {
				writeMoveFence(t, fx, moveRosterBox(ukBox("uk-box")), nil)
			}},
		// A box never witnesses its own termination: a fence the target wrote
		// about itself is not evidence, and an unusable own fence refuses as
		// an unreadable roster rather than passing as an absent one.
		{name: "target-self-fenced", bind: true, admission: true, status: http.StatusServiceUnavailable, msg: "could not read the host roster. try again",
			setup: func(t *testing.T, fx *consoleFixture, _ *claimMoveWorld) {
				uk := moveRosterBox(ukBox("uk-box"))
				writeMoveFence(t, fx, uk, map[string]any{"written_by": map[string]string{"box": uk.BoxID, "enrollment": uk.Enrollment}})
			}},
		// The door's roster observation placed both boxes; the roster changed
		// before BeginClaimMove's own read (here: the target quarantined while
		// the move registered). The refusal does not guess which part of the
		// world changed.
		{name: "changed-under-the-request", bind: true, admission: true, status: http.StatusConflict, registered: true,
			msg: "the instance or its boxes changed under this request. read its state and try again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, token, moveURL := moveDoorWithClaim(t, "code-inst-move-refuse")
			var raw release.Store
			if tc.name == "changed-under-the-request" {
				var hook func()
				hook = func() {
					uk := moveRosterBox(ukBox("uk-box"))
					uk.State, uk.QuarantineRevision, uk.LossIDs = "quarantined", 1, []string{"loss"}
					putMoveRoster(t, fx, hostactors.Roster{Boxes: map[string]hostactors.Box{"ie-box": moveRosterBox(ieBox("ie-box")), "uk-box": uk}})
				}
				// RegisterMove reads the admission through the data handle,
				// after the door's own roster checks and before BeginClaimMove.
				raw = hookFirstGet{Store: fx.rel, key: "apps/bab/titogo/admission.json", hook: &hook}
			}
			w := armClaimMoves(t, fx, tc.bind, tc.admission, raw)
			if tc.setup != nil {
				tc.setup(t, fx, w)
			}
			claim := claimBytes(t, fx, "acme.go.tito.io")
			code, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`)
			if code != tc.status || errorText(out) != tc.msg {
				t.Fatalf("request = %d %s, want %d %q", code, out, tc.status, tc.msg)
			}
			if claimBytes(t, fx, "acme.go.tito.io") != claim {
				t.Fatal("a refused request wrote the claim")
			}
			rec, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io")
			if err != nil {
				t.Fatal(err)
			}
			if rec.Move != nil {
				t.Fatalf("a refused request journaled a move: %+v", rec.Move)
			}
			if !tc.admission {
				return
			}
			a, err := hostops.ReadAdmission(context.Background(), fx.rel, "bab", "titogo", claimMoveAppID)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(a.Value.Registrations) > 0; got != tc.registered {
				t.Fatalf("registrations after the refusal = %+v, want registered=%v", a.Value.Registrations, tc.registered)
			}
		})
	}
}

// A record start that fails after the admitted claim CAS is settled like
// the plain door's: the record has no move, so the claim goes back to
// serving under the source, and the release is written under the move
// registration's lifecycle grant (the data boundary refuses an unbound
// claim CAS). The error text never reaches the caller.
func TestMoveDoorHostClaimFailedRecordStartReleasesTheClaim(t *testing.T) {
	ctx := context.Background()
	fx, token, moveURL := moveDoorWithClaim(t, "code-inst-move-release")
	armClaimMoves(t, fx, true, true, failRecordPut{Store: fx.rel, key: provision.RecordKey("bab", "titogo", "acme.go.tito.io")})
	code, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`)
	if code != http.StatusBadGateway || errorText(out) != claimMoveHeldSentence || strings.Contains(out, "secret-detail") {
		t.Fatalf("request = %d %s", code, out)
	}
	obs, err := hostclaim.Read(ctx, fx.rel, "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	a, err := hostops.ReadAdmission(ctx, fx.rel, "bab", "titogo", claimMoveAppID)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Value.Registrations) != 1 {
		t.Fatalf("registrations = %+v", a.Value.Registrations)
	}
	var id string
	for k := range a.Value.Registrations {
		id = k
	}
	if obs.Claim.Op.Kind != hostclaim.KindServing || obs.Claim.Op.Exec != "ie-box" || obs.Claim.Op.Journal["released_move"] != id {
		t.Fatalf("claim after the failed start = %+v", obs.Claim.Op)
	}
	rec, err := provision.GetRecord(ctx, fx.rel, "bab", "titogo", "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Move != nil {
		t.Fatalf("record move = %+v", rec.Move)
	}
}

// The failed record start's "try again" must be true: after the storage
// failure clears, a retry starts the move, and once the moves settle and the
// registrations pass their TTL, the failed attempt's registration drains
// (its effect does not stay unsettled).
//
// KNOWN GAP (task E-switch fix round 1, NEEDS_CONTEXT): this fails today. The
// failed attempt's move-start effect is left "uncertain" (the Put was issued),
// the retry's effect on the same record is refused by prepareEffect, and the
// registration cannot drain while its effect is unsettled. hostops has no
// API that resolves an uncertain record effect; the claim code owns that,
// and the resolver has been requested from the claim session (fix round 2).
// Until it lands the door answers MV-N179, which promises no retry. When it
// lands: the compensation calls it, the door answers a retryable sentence
// again on a "not-applied" outcome, and this skip goes.
func TestMoveDoorHostClaimRetryAfterAFailedRecordStart(t *testing.T) {
	t.Skip("KNOWN GAP: no hostops API resolves an uncertain move-start effect; the resolver is requested from the claim session (task E-switch fix rounds 1-2)")
	ctx := context.Background()
	fx, token, moveURL := moveDoorWithClaim(t, "code-inst-move-retry")
	fails := 1
	w := armClaimMoves(t, fx, true, true, failRecordPut{Store: fx.rel, key: provision.RecordKey("bab", "titogo", "acme.go.tito.io"), fails: &fails})
	if code, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`); code != http.StatusBadGateway || errorText(out) != claimMoveHeldSentence {
		t.Fatalf("first request = %d %s", code, out)
	}
	a, err := hostops.ReadAdmission(ctx, fx.rel, "bab", "titogo", claimMoveAppID)
	if err != nil {
		t.Fatal(err)
	}
	var failed string
	for id := range a.Value.Registrations {
		failed = id
	}
	if code, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`); code != http.StatusAccepted {
		t.Fatalf("retry after the failure cleared = %d %s (failed attempt's effect: %+v)", code, out, a.Value.Effects[failed])
	}
	if err := w.control.SettleRegistration(ctx, "bab", "titogo", claimMoveAppID, failed, time.Now().Add(hostops.RegistrationTTL+2*hostops.RegistrationSkew)); err != nil {
		t.Fatalf("the failed attempt's registration does not drain: %v", err)
	}
	if a, err = hostops.ReadAdmission(ctx, fx.rel, "bab", "titogo", claimMoveAppID); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Value.Registrations[failed]; ok {
		t.Fatal("the failed attempt's registration is still held")
	}
}

// The door and claim transition both resolve the record's empty home placement
// against the roster's named home. The admitted operation retains that binding
// while its move record keeps placement codes.
func TestMoveDoorHostClaimPlacesAHomeSource(t *testing.T) {
	ctx := context.Background()
	fx, token := operatorInstanceFixture(t, "code-inst-move-home")
	fx.srv.cfg.HomeRegion = "ie"
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	u := instancesURL(fx, "bab", "titogo")
	if c, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"acme.go.tito.io","region":"ie"}`); c != http.StatusCreated {
		t.Fatalf("create = %d %s", c, out)
	}
	armMoveFleet(t, fx, ieBox("ie-box"), ukBox("uk-box"))
	claimFor(t, fx, "acme.go.tito.io", "ie-box", "ie")
	if rec, err := provision.GetRecord(ctx, fx.rel, "bab", "titogo", "acme.go.tito.io"); err != nil || rec.Region != "" {
		t.Fatalf("fixture: the record is not home's: %+v %v", rec, err)
	}
	d := hostactors.Directory{Store: fx.rel, PublicKey: fx.priv.Public().(ed25519.PublicKey), Bucket: moveTestBucket}
	roster, err := d.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := roster.Roster
	next.HomeRegion = "ie"
	if _, err := d.Replace(ctx, release.RootSigner(fx.priv), roster, next); err != nil {
		t.Fatal(err)
	}
	armClaimMoves(t, fx, true, true, nil)
	code, _, out := rawReq(t, http.MethodPost, u+"/acme.go.tito.io/move", token, `{"region":"uk"}`)
	if code != http.StatusAccepted {
		t.Fatalf("request = %d %s, want an admitted home-source move", code, out)
	}
	a, err := hostops.ReadAdmission(ctx, fx.rel, "bab", "titogo", claimMoveAppID)
	if err != nil || len(a.Value.Registrations) != 1 {
		t.Fatalf("the move did not register: %+v %v", a.Value.Registrations, err)
	}
	o, err := hostclaim.Read(ctx, fx.rel, "acme.go.tito.io")
	if err != nil || o.Absent || o.Claim == nil {
		t.Fatalf("read admitted claim: %+v %v", o, err)
	}
	if o.Claim.Op.Kind != hostclaim.KindMoving || o.Claim.Op.Exec != "ie-box" || o.Claim.Op.Intent["to"] != "uk" || o.Claim.Op.Intent["home_region"] != "ie" {
		t.Fatalf("admitted operation lost its home binding: %+v", o.Claim.Op)
	}
	if rec, err := provision.GetRecord(ctx, fx.rel, "bab", "titogo", "acme.go.tito.io"); err != nil || rec.Region != "" || rec.Move == nil || rec.Move.From != "" || rec.Move.To != "uk" || rec.Move.ID != o.Claim.Op.ID {
		t.Fatalf("admitted move did not retain placement codes: %+v %v", rec, err)
	}
}

// claimMoveRosterPlaces reads roster regions through the console's home
// translation (homePlacementCode, homeRegionIn's rule): the home's name is
// the record's "", a named region is itself, and with no home named
// nothing is home.
func TestClaimMoveRosterPlacesTranslatesHome(t *testing.T) {
	box := func(b fleetBox) hostactors.Box { return moveRosterBox(b) }
	r := hostactors.Roster{Boxes: map[string]hostactors.Box{"ie-box": box(ieBox("ie-box")), "uk-box": box(ukBox("uk-box"))}}
	home, unnamed := "ie", ""
	for _, tc := range []struct {
		name      string
		in        string
		recRegion string
		to        string
		ok        bool
	}{
		{"home source, home named", home, "", "uk", true},
		{"home source, no home named", unnamed, "", "uk", false},
		{"named source, home named elsewhere", "de", "ie", "uk", true},
		{"named source, no home named", unnamed, "ie", "uk", true},
		{"the record says ie but ie is home", home, "ie", "uk", false},
		{"target in the source's region", home, "", "", false},
	} {
		if got := claimMoveRosterPlaces(r, "ie-box", "uk-box", tc.recRegion, tc.to, tc.in); got != tc.ok {
			t.Fatalf("%s: %v, want %v", tc.name, got, tc.ok)
		}
	}
}
