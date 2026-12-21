package console

// The password and a restore (#658): a restored instance has the password
// it had when it was deleted. Driven through the real doors.

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

const restoreGatePassword = "correct horse battery"

// gatedDoorFx is ltOne live, with a password set through the settings door.
func gatedDoorFx(t *testing.T) *doorFx {
	t.Helper()
	d := doorOver(t, newProofBase(t))
	code, _, out := rawReq(t, http.MethodPatch, d.url()+"/"+ltOne, d.member, `{"gate":"`+restoreGatePassword+`"}`)
	if code != http.StatusOK {
		t.Fatalf("set password = %d %s", code, out)
	}
	if d.record(t).Gate == "" {
		t.Fatal("fixture: no gate on the record")
	}
	return d
}

func (d *doorFx) record(t *testing.T) provision.Record {
	t.Helper()
	return decodeRec(t, mustRaw(t, d))
}

func (d *doorFx) mustDelete(t *testing.T) {
	t.Helper()
	if code, out := d.del(t, ltOne); code != http.StatusOK && code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", code, out)
	}
}

// requireGate: the record carries want, so does the route a box mints from
// it, and the old password still matches.
func (d *doorFx) requireGate(t *testing.T, want string) {
	t.Helper()
	rec := d.record(t)
	if rec.Gate != want {
		t.Fatalf("restored record's gate = %q, want %q", rec.Gate, want)
	}
	if rec.GateSince != 0 || rec.GateIndexGen != 0 {
		t.Fatalf("restored record carries gate evidence %d/%d: the wait must start again", rec.GateSince, rec.GateIndexGen)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	cfg := provision.ReconcileConfig{Region: rec.Region, DataDir: "/data"}
	if err := provision.Reconcile(t.Context(), d.fx.rel, reg, cfg); err != nil {
		t.Fatal(err)
	}
	rt, err := reg.Get(ltOne)
	if err != nil || rt == nil {
		t.Fatalf("route of %s = %v, %v", ltOne, rt, err)
	}
	if rt.Gate != want {
		t.Fatalf("minted route's gate = %q, want %q", rt.Gate, want)
	}
	if want != "" {
		if err := bcrypt.CompareHashAndPassword([]byte(rt.Gate), []byte(restoreGatePassword)); err != nil {
			t.Fatalf("the old password does not match the restored gate: %v", err)
		}
	}
}

// requireGatedReply: the answer says whether the instance is gated, and
// never carries hash.
func requireGatedReply(t *testing.T, out, hash string) {
	t.Helper()
	var reply struct {
		Gated *bool  `json:"gated"`
		Gate  string `json:"gate"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	want := hash != ""
	if reply.Gated == nil || *reply.Gated != want || reply.Gate != "" || want && strings.Contains(out, hash) {
		t.Fatalf("restore answer %s, want gated %v and no hash", out, want)
	}
}

func TestRestoreKeepsGate(t *testing.T) {
	d := gatedDoorFx(t)
	hash := d.record(t).Gate
	d.mustDelete(t)
	code, out := d.restore(t, "")
	d.requireRestored(t, code, out, 2)
	requireGatedReply(t, out, hash)
	d.requireGate(t, hash)
	// And a second round keeps it: the restored record is the next body.
	d.mustDelete(t)
	code, out = d.restore(t, "")
	d.requireRestored(t, code, out, 3)
	d.requireGate(t, hash)
}

func TestRestoreKeepsNoGate(t *testing.T) {
	d := newDoorFx(t)
	code, out := d.restore(t, "")
	d.requireRestored(t, code, out, 2)
	requireGatedReply(t, out, "")
	d.requireGate(t, "")
}

// The instance's newest state counts: turned off by the owner, it stays off.
func TestRestoreKeepsGateTurnedOff(t *testing.T) {
	d := gatedDoorFx(t)
	owner := cliToken(t, d.fx, "paul@keymail.dev", "code-restore-gate-owner")
	code, _, out := rawReq(t, http.MethodPatch, d.url()+"/"+ltOne, owner, `{"gate":""}`)
	if code != http.StatusOK {
		t.Fatalf("owner turns the password off = %d %s", code, out)
	}
	d.mustDelete(t)
	code, out = d.restore(t, "")
	d.requireRestored(t, code, out, 2)
	d.requireGate(t, "")
}

func TestRestoreKeepsGateForInstanceToken(t *testing.T) {
	d := gatedDoorFx(t)
	hash := d.record(t).Gate
	code, _, out := rawReq(t, http.MethodPost, d.fx.ts.URL+"/api/cli/apps/bab/"+ltApp+"/instance-token", d.member, `{"label":"restore"}`)
	var minted struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(out), &minted); err != nil || minted.Token == "" {
		t.Fatalf("mint a token = %d, %v", code, err)
	}
	if code, _, out := rawReq(t, http.MethodDelete, d.url()+"/"+ltOne, minted.Token, ""); code != http.StatusOK && code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", code, out)
	}
	code, _, out = rawReq(t, http.MethodPost, d.url(), minted.Token, restoreBody(""))
	d.requireRestored(t, code, out, 2)
	requireGatedReply(t, out, hash)
	d.requireGate(t, hash)
}

// A sign-in gate that is off and finished leaves the password behind.
func TestRestoreKeepsGateAfterSigninOff(t *testing.T) {
	d := gatedDoorFx(t)
	hash := d.record(t).Gate
	setSigninGate(t, d.fx.st, d.acct(t).ID, ltApp, "off", 2, 2)
	d.mustDelete(t)
	code, out := d.restore(t, "")
	d.requireRestored(t, code, out, 2)
	d.requireGate(t, hash)
}

// allocBody is the newest allocation of ltOne, its state and its body.
func (d *doorFx) allocBody(t *testing.T) (opID, state string, rec provision.Record) {
	t.Helper()
	var body []byte
	if err := d.fx.st.db.QueryRow(`SELECT op_id, state, body FROM host_allocations WHERE host = ? ORDER BY incarnation DESC, rowid DESC LIMIT 1`, ltOne).
		Scan(&opID, &state, &body); err != nil {
		t.Fatal(err)
	}
	return opID, state, decodeRec(t, body)
}

// cutRestore restores ltOne with the first write of key failing: the answer
// is pending and the allocation is left for recovery.
func (d *doorFx) cutRestore(t *testing.T, key string) {
	t.Helper()
	d.bucket.setHook(failNth("put", key, 1, false))
	code, out := d.restore(t, "")
	d.bucket.setHook(nil)
	requireAnswer(t, code, out, http.StatusBadGateway, msgLifetimeCreatePending, "the restore")
}

// restoreCuts are the writes after the allocation that can fail.
var restoreCuts = []struct{ name, key string }{
	{"at the slot", provision.HostIncarnationKey(ltOne)},
	{"at the record", recKey(ltApp, ltOne)},
}

// A restore cut short after its allocation is finished by recovery from the
// allocation's own body.
func TestRestoreRecoveryKeepsGate(t *testing.T) {
	for _, c := range restoreCuts {
		t.Run(c.name, func(t *testing.T) {
			d := gatedDoorFx(t)
			hash := d.record(t).Gate
			d.mustDelete(t)
			d.cutRestore(t, c.key)
			if _, state, body := d.allocBody(t); state != lifetimePending || body.Gate != hash {
				t.Fatalf("allocation %s with gate %q, want pending with the old one", state, body.Gate)
			}
			if err := d.fx.srv.recoverLifetimes(onCtx(t, d.fx.srv)); err != nil {
				t.Fatal(err)
			}
			d.requireGate(t, hash)
		})
	}
}

// oldRestore is d's instance deleted and its restore cut short at key by a
// console from before the gate came back: the pending allocation's body has
// no gate.
func (d *doorFx) oldRestore(t *testing.T, key string) {
	t.Helper()
	d.mustDelete(t)
	d.cutRestore(t, key)
	op, _, body := d.allocBody(t)
	body.Gate = ""
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	d.exec(t, `UPDATE host_allocations SET body = ? WHERE op_id = ?`, b, op)
}

// recoverTo runs one recovery pass and requires the allocation in state,
// its stored body still without a gate.
func (d *doorFx) recoverTo(t *testing.T, state string) {
	t.Helper()
	_, _, before := d.allocBody(t)
	if err := d.fx.srv.recoverLifetimes(onCtx(t, d.fx.srv)); err != nil {
		t.Fatal(err)
	}
	if _, got, body := d.allocBody(t); got != state || body.Gate != "" || !reflect.DeepEqual(body, before) {
		t.Fatalf("allocation %s with body %+v, want %s and its body as it was, %+v", got, body, state, before)
	}
}

// rawRecord is ltOne's record as the store has it, with its ETag.
func (d *doorFx) rawRecord(t *testing.T) (body, etag string) {
	t.Helper()
	b, etag, err := d.fx.rel.Get(t.Context(), recKey(ltApp, ltOne))
	if err != nil {
		t.Fatal(err)
	}
	return string(b), etag
}

// Recovery gives an old pending restore the gate of the retirement it
// names.
func TestRestoreRecoveryGatesOldAllocation(t *testing.T) {
	for _, c := range restoreCuts {
		t.Run(c.name, func(t *testing.T) {
			d := gatedDoorFx(t)
			hash := d.record(t).Gate
			d.oldRestore(t, c.key)
			d.recoverTo(t, lifetimeCommitted)
			d.requireGate(t, hash)
		})
	}
}

// An old pending restore of an instance with no password finishes with none.
func TestRestoreRecoveryKeepsOldAllocationWithNoGate(t *testing.T) {
	d := newDoorFx(t)
	code, out := d.restore(t, "")
	d.requireRestored(t, code, out, 2)
	d.oldRestore(t, recKey(ltApp, ltOne))
	d.recoverTo(t, lifetimeCommitted)
	d.requireGate(t, "")
}

// A retired gate recovery cannot use leaves the restore pending, with no
// record, until it can.
func TestRestoreRecoveryWaitsForUsableGate(t *testing.T) {
	for _, c := range []struct{ name, sql string }{
		{"the gate unusable", `UPDATE record_retirements SET record_body = json_set(CAST(record_body AS TEXT), '$.gate', 'nonsense') WHERE host = ?`},
		{"the body gone", `UPDATE record_retirements SET record_body = NULL WHERE host = ?`},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := gatedDoorFx(t)
			hash := d.record(t).Gate
			d.oldRestore(t, recKey(ltApp, ltOne))
			var kept []byte
			if err := d.fx.st.db.QueryRow(`SELECT record_body FROM record_retirements WHERE host = ?`, ltOne).Scan(&kept); err != nil {
				t.Fatal(err)
			}
			d.exec(t, c.sql, ltOne)
			d.recoverTo(t, lifetimePending)
			d.requireNoRecord(t)
			d.exec(t, `UPDATE record_retirements SET record_body = ? WHERE host = ?`, kept, ltOne)
			d.recoverTo(t, lifetimeCommitted)
			d.requireGate(t, hash)
		})
	}
}

// The commit fails after recovery wrote the record: the next pass finds it
// landed and commits it as it is.
func TestRestoreRecoveryCommitsGatedRecordLater(t *testing.T) {
	d := gatedDoorFx(t)
	hash := d.record(t).Gate
	d.oldRestore(t, recKey(ltApp, ltOne))
	allow := sqlFailCommit(t, d.fx.st)
	d.recoverTo(t, lifetimePending)
	body, etag := d.rawRecord(t)
	if decodeRec(t, []byte(body)).Gate != hash {
		t.Fatalf("recovery wrote %s, want the old gate", body)
	}
	allow()
	d.recoverTo(t, lifetimeCommitted)
	if b, e := d.rawRecord(t); b != body || e != etag {
		t.Fatalf("record %s at %s, want %s at %s", b, e, body, etag)
	}
	d.requireGate(t, hash)
}

// A record the older console had already written is serving: recovery
// commits it as it is, and never asks for the retired gate.
func TestRestoreRecoveryLeavesLandedRecord(t *testing.T) {
	d := gatedDoorFx(t)
	d.oldRestore(t, recKey(ltApp, ltOne))
	var old []byte
	if err := d.fx.st.db.QueryRow(`SELECT body FROM host_allocations WHERE host = ? AND state = ?`, ltOne, lifetimePending).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if _, _, err := provision.WriteRecord(provision.WithRecordSequence(t.Context()), d.fx.rel, recKey(ltApp, ltOne), []byte(`{}`), old, ""); err != nil {
		t.Fatal(err)
	}
	d.exec(t, `UPDATE record_retirements SET record_body = NULL WHERE host = ?`, ltOne)
	body, etag := d.rawRecord(t)
	d.recoverTo(t, lifetimeCommitted)
	if b, e := d.rawRecord(t); b != body || e != etag {
		t.Fatalf("record %s at %s, want %s at %s", b, e, body, etag)
	}
	d.requireGate(t, "")
}

// The gate comes back; the evidence of how long it had been on does not.
func TestRestoreLeavesGateEvidence(t *testing.T) {
	d := gatedDoorFx(t)
	hash := d.record(t).Gate
	d.mustDelete(t)
	d.setBody(t, func(r *provision.Record) { r.Gate, r.GateSince, r.GateIndexGen = hash, 1700000000, 7 })
	code, out := d.restore(t, "")
	d.requireRestored(t, code, out, 2)
	if _, _, body := d.allocBody(t); body.Gate != hash || body.GateSince != 0 || body.GateIndexGen != 0 {
		t.Fatalf("allocation's gate %q, evidence %d/%d, want the old gate and none", body.Gate, body.GateSince, body.GateIndexGen)
	}
	d.requireGate(t, hash)
}

// A kept body whose gate cannot be carried across is refused, and nothing
// is written.
func TestRestoreRefusesUnusableGate(t *testing.T) {
	for _, c := range []struct {
		name   string
		mutate func(*provision.Record)
		status int
		msg    string
	}{
		{"not a hash", func(r *provision.Record) { r.Gate = "nonsense" }, http.StatusServiceUnavailable, msgRestoreUnchecked(ltOne)},
		{"a sign-in gate", func(r *provision.Record) { r.SignIn = &provision.SignInGate{} }, http.StatusConflict, msgRestoreNotPlain(ltOne)},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDoorFx(t)
			d.setBody(t, c.mutate)
			code, out := d.restore(t, "")
			requireAnswer(t, code, out, c.status, c.msg, "the restore")
			d.requireNoRestoreWrite(t, 1)
			d.requireNoRecord(t)
		})
	}
}

// The deciding proof refuses on its own: the kept body goes bad after the
// door's early call passed.
func TestRestoreDecidingCallRefusesUnusableGate(t *testing.T) {
	d := newDoorFx(t)
	g := parkFirst(t, instanceCreateAfterRestoreProof)
	ch := d.async(d.url(), restoreBody(""))
	await(t, g.entered, "the restore past its early proof")
	d.setBody(t, func(r *provision.Record) { r.Gate = "nonsense" })
	g.open()
	a := awaitAnswer(t, ch, "the restore")
	requireAnswer(t, a.code, a.out, http.StatusServiceUnavailable, msgRestoreUnchecked(ltOne), "the restore")
	d.requireNoRestoreWrite(t, 1)
	d.requireNoRecord(t)
}
