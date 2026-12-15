package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/svcrole"
)

// Fleet record labels (#1008 option B), spec §4 and §5: the owner's door
// that ties an unlabelled fleet record to the box serving it now. App shop
// in bab, fleet pi, boxes pi-1, pi-2, ..., hosts under example.com. Every
// box and the console report FleetRecordLabelFloor unless a test says
// otherwise.

const labelHost = "a.example.com"

// labelWorld is fleetBoxWorld with every box beating now at the record
// label floor, the console at it too, and shop's unlabelled record of
// labelHost created an hour ago. It answers the record's stored creation
// time.
func labelWorld(t *testing.T, code string, boxes ...string) (*consoleFixture, string, *registry.Registry, time.Time) {
	t.Helper()
	fx, token, reg := fleetBoxWorld(t, code, boxes...)
	for _, b := range boxes {
		piBeat(t, fx, b, true, time.Now(), release.FleetRecordLabelFloor)
	}
	fx.srv.consoleBuild = release.FleetRecordLabelFloor
	putFleetRecord(t, fx, "shop", labelHost, func(r *provision.Record) { r.CreatedAt = time.Now().UTC().Add(-time.Hour) })
	return fx, token, reg, shopRec(t, fx, labelHost).CreatedAt
}

// hubRow writes the hub's forward row for host on fleet pi, unlabelled,
// stamped with box as the bindings pass stamps it.
func hubRow(t *testing.T, fx *consoleFixture, reg *registry.Registry, host, box string) {
	t.Helper()
	if err := reg.PutForward(registry.Route{Host: host, Kind: registry.KindForward, Slug: strings.TrimSuffix(host, ".example.com"),
		App: "shop", Account: fx.sqid, Region: "fleet/pi", Channel: "edge"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := reg.SetFleetBoxIf(host, "pi", box); err != nil || !ok {
		t.Fatalf("stamp %s with %s: %v, %v", host, box, ok, err)
	}
}

// servingEvidence writes agreeing evidence: box's binding, a second after the
// record's creation, and the hub's stamp naming box.
func servingEvidence(t *testing.T, fx *consoleFixture, reg *registry.Registry, created time.Time, box string) {
	t.Helper()
	bindTo(t, fx, labelHost, box, created.Add(time.Second))
	hubRow(t, fx, reg, labelHost, box)
}

func labelURL(fx *consoleFixture, host string) string {
	return fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/shop/instances/" + host + "/label"
}

// labelBody is the door's request body.
func labelBody(box string, dryRun bool) string {
	raw, _ := json.Marshal(map[string]any{"box": box, "dry_run": dryRun})
	return string(raw)
}

// labelPost asks the door about labelHost and decodes a 200's answer.
func labelPost(t *testing.T, fx *consoleFixture, token, box string, dryRun bool) instanceLabelAnswer {
	t.Helper()
	code, _, raw := rawAccept(t, http.MethodPost, labelURL(fx, labelHost), token, labelBody(box, dryRun))
	if code != http.StatusOK {
		t.Fatalf("label = %d %s; want 200", code, raw)
	}
	var a instanceLabelAnswer
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		t.Fatalf("answer %s: %v", raw, err)
	}
	return a
}

// wantRefused fails unless the answer refuses with why and wrote nothing
// to the record.
func wantRefused(t *testing.T, fx *consoleFixture, a instanceLabelAnswer, why string) {
	t.Helper()
	if a.WhyNot != why || a.Eligible || a.Applied {
		t.Fatalf("answer %+v; want refused with %q", a, why)
	}
	wantNoLabel(t, shopRec(t, fx, labelHost))
}

// editShop changes shop's stored record of labelHost with mut, as another
// writer would.
func editShop(t *testing.T, fx *consoleFixture, mut func(*provision.Record)) {
	t.Helper()
	ctx := context.Background()
	key := provision.RecordKey(fx.sqid, "shop", labelHost)
	raw, etag, err := fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := provision.DecodeRecord(raw)
	if err != nil {
		t.Fatal(err)
	}
	mut(&rec)
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, key, body, etag); err != nil {
		t.Fatal(err)
	}
}

// --- authorization ---

func TestLabelDoorOwnerOnly(t *testing.T) {
	fx, _, reg, created := labelWorld(t, "code-ld-owner", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member := cliToken(t, fx, "alice@keymail.dev", "code-ld-member")
	code, _, raw := rawReq(t, http.MethodPost, labelURL(fx, labelHost), member, labelBody("pi-1", false))
	if code != http.StatusForbidden || errorOf(t, raw) != "only an account owner can tie an instance to a box" {
		t.Fatalf("member = %d %s; want 403 with C18", code, raw)
	}
	wantNoLabel(t, shopRec(t, fx, labelHost))
	if b := boxRow(t, reg, "pi-1"); b.LabelledAt != 0 {
		t.Fatal("a member's request marked pi-1")
	}
}

func TestLabelDoorNonMemberIs404(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-stranger", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	stranger := cliToken(t, fx, "eve@keymail.dev", "code-ld-eve")
	want := canonicalNotFound(t)
	code, h, raw := rawReq(t, http.MethodPost, labelURL(fx, labelHost), stranger, labelBody("pi-1", false))
	assertNotFound(t, "a non-member", want, code, h, raw)
	unknown := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/ghost/instances/" + labelHost + "/label"
	code, h, raw = rawReq(t, http.MethodPost, unknown, token, labelBody("pi-1", false))
	assertNotFound(t, "the owner, an unknown app", want, code, h, raw)
	wantNoLabel(t, shopRec(t, fx, labelHost))
}

func TestLabelDoorRefusesServiceRoles(t *testing.T) {
	fx, _, reg, created := labelWorld(t, "code-ld-roles", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	for _, role := range []svcrole.Role{svcrole.Admin, svcrole.Service, svcrole.Instance, svcrole.Operate} {
		tok := serviceToken(t, fx.st, OpsAccountID, "bot-"+strings.ToLower(string(role)), "shop", role)
		code, _, raw := rawReq(t, http.MethodPost, labelURL(fx, labelHost), tok, labelBody("pi-1", false))
		if code != http.StatusForbidden {
			t.Errorf("%s credential = %d %s; want 403", role, code, raw)
		}
	}
	wantNoLabel(t, shopRec(t, fx, labelHost))
	if b := boxRow(t, reg, "pi-1"); b.LabelledAt != 0 {
		t.Fatal("a service credential's request marked pi-1")
	}
}

// A fleet box's bearer, presented with the tunnel's channel header as a
// box presents it, is not a CLI principal (spec §5).
func TestLabelDoorRefusesAFleetBoxToken(t *testing.T) {
	fx, _, reg, created := labelWorld(t, "code-ld-boxtoken", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	tok, hash, err := mintFleetToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetBoxToken("pi", "pi-1", hash); err != nil {
		t.Fatal(err)
	}
	code, _, raw := rawReqHeader(t, http.MethodPost, labelURL(fx, labelHost), tok, labelBody("pi-1", false),
		map[string]string{"Carlos-Tunnel-Name": "pi/pi-1"})
	if code != http.StatusUnauthorized {
		t.Fatalf("a fleet box token = %d %s; want 401", code, raw)
	}
	wantNoLabel(t, shopRec(t, fx, labelHost))
	if b := boxRow(t, reg, "pi-1"); b.LabelledAt != 0 {
		t.Fatal("a fleet box token's request marked pi-1")
	}
}

// A record the owner's account does not hold, and the owner's record on a
// fleet another account owns, are both the family's 404.
func TestLabelDoorWrongAccountRecordIs404(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-wrongacct", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	fskAway(t, fx) // bob's account cdef, with fleet away
	want := canonicalNotFound(t)

	code, h, raw := rawReq(t, http.MethodPost, labelURL(fx, "b.example.com"), token, labelBody("pi-1", false))
	assertNotFound(t, "a host with no record in this account", want, code, h, raw)

	editShop(t, fx, func(r *provision.Record) { r.Region = "fleet/away" })
	code, h, raw = rawAccept(t, http.MethodPost, labelURL(fx, labelHost), token, labelBody("pi-1", false))
	assertNotFound(t, "a record placed on another account's fleet", want, code, h, raw)
	if r := shopRec(t, fx, labelHost); r.FleetBox != "" {
		t.Fatalf("labelled %q", r.FleetBox)
	}
}

func TestLabelDoorWrongFleetBox(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-otherfleet", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	if st, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "ox", "bucket": "ox-fleet-data"}, token); st != http.StatusOK {
		t.Fatalf("create fleet ox = %d %v", st, body)
	}
	registerFleetBox(t, reg, "ox", "ox-1")
	writeFleetBoxOn(t, fx, "ox", "ox-1", "", true, time.Now(), release.FleetRecordLabelFloor)
	a := labelPost(t, fx, token, "ox-1", false)
	wantRefused(t, fx, a, "not_active")
	if b := boxRow(t, reg, "pi-1"); b.LabelledAt != 0 {
		t.Fatal("pi-1 was marked")
	}
}

// --- records ---

func TestLabelDoorRetiredRecordIs404(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-retired", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	editShop(t, fx, func(r *provision.Record) { r.Retired = true })
	code, h, raw := rawAccept(t, http.MethodPost, labelURL(fx, labelHost), token, labelBody("pi-1", false))
	assertNotFound(t, "a retired record", canonicalNotFound(t), code, h, raw)
}

func TestLabelDoorRefusesMoveAndAssignment(t *testing.T) {
	for _, c := range []struct {
		why string
		mut func(*provision.Record)
	}{
		{"move", func(r *provision.Record) { r.Move = &provision.MoveState{ID: "mv_1", To: "eu"} }},
		{"assigned", func(r *provision.Record) {
			r.ReplicaAssignment = &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"pi-1"}}
		}},
		{"import", func(r *provision.Record) {
			id, _ := seeds.NewID()
			r.Seed = &provision.SeedSource{ID: id, Kind: seeds.KindImport, State: seeds.StateSwapped, SHA256: strings.Repeat("a", 64), Bytes: 10,
				Replaces: "127.0.0.1:8401", VerifyHash: strings.Repeat("b", 64), By: "t", At: time.Now()}
		}},
		{"coordinated", func(r *provision.Record) {
			r.Coordinator = &replicas.Coordinator{Term: "t1", Box: "pi-2", BootID: "b", ExpiresAt: time.Now().Add(time.Hour)}
		}},
	} {
		t.Run(c.why, func(t *testing.T) {
			fx, token, reg, created := labelWorld(t, "code-ld-rec-"+c.why, "pi-1", "pi-2")
			servingEvidence(t, fx, reg, created, "pi-1")
			editShop(t, fx, c.mut)
			a := labelPost(t, fx, token, "pi-1", false)
			wantRefused(t, fx, a, c.why)
			if want := map[bool]string{true: "pi-2"}[c.why == "coordinated"]; a.CoordinatorBox != want {
				t.Fatalf("coordinator_box %q; want %q", a.CoordinatorBox, want)
			}
			if a.FloorBox != "" || a.FloorRelease != "" || a.Floor != "" {
				t.Fatalf("answer %+v; floor fields set off a floor refusal", a)
			}
			if b := boxRow(t, reg, "pi-1"); b.LabelledAt != 0 {
				t.Fatal("pi-1 was marked")
			}
		})
	}
	t.Run("labelled", func(t *testing.T) {
		fx, token, reg, created := labelWorld(t, "code-ld-rec-labelled", "pi-1", "pi-2")
		servingEvidence(t, fx, reg, created, "pi-1")
		labelOn(t, fx, reg, labelHost, "pi-2")
		a := labelPost(t, fx, token, "pi-1", false)
		if a.WhyNot != "labelled" || a.Label != "pi-2" || a.Applied {
			t.Fatalf("answer %+v; want labelled, naming pi-2", a)
		}
	})
}

// --- boxes ---

func TestLabelDoorDetachedBox(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-detached", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-2")
	if err := reg.SetFleetBoxStatus("pi", "pi-2", "detached"); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, fx, labelPost(t, fx, token, "pi-2", false), "not_active")
}

func TestLabelDoorDrainingBox(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-draining", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-2")
	if _, err := reg.SetFleetBoxDraining("pi", "pi-2", time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, fx, labelPost(t, fx, token, "pi-2", false), "draining")
	if b := boxRow(t, reg, "pi-2"); b.LabelledAt != 0 {
		t.Fatal("a draining box was marked")
	}
}

func TestLabelDoorStaleBox(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-stale", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-2")
	piBeat(t, fx, "pi-2", true, time.Now().Add(-time.Hour), release.FleetRecordLabelFloor)
	wantRefused(t, fx, labelPost(t, fx, token, "pi-2", false), "stale")
}

// A rootfs record needs a box that is rootfs-ready.
func TestLabelDoorRootfsNeedsARootfsReadyBox(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-rootfs", "pi-1", "pi-2")
	editShop(t, fx, func(r *provision.Record) { r.Runtime = provision.RuntimeRootfsV1 })
	servingEvidence(t, fx, reg, created, "pi-2")
	piBeat(t, fx, "pi-2", false, time.Now(), release.FleetRecordLabelFloor)
	wantRefused(t, fx, labelPost(t, fx, token, "pi-2", false), "runtime")
}

func TestLabelDoorFloor(t *testing.T) {
	t.Run("a box below the floor", func(t *testing.T) {
		fx, token, reg, created := labelWorld(t, "code-ld-floor-box", "pi-1", "pi-2", "pi-3")
		servingEvidence(t, fx, reg, created, "pi-1")
		piBeat(t, fx, "pi-3", true, time.Now(), release.StatelessReplicasFloor) // above the label floor, below the record floor
		a := labelPost(t, fx, token, "pi-1", false)
		wantRefused(t, fx, a, "floor")
		if a.FloorBox != "pi-3" || a.FloorRelease != release.StatelessReplicasFloor || a.Floor != release.FleetRecordLabelFloor {
			t.Fatalf("answer %+v; want floor_box pi-3 at %s, floor %s", a, release.StatelessReplicasFloor, release.FleetRecordLabelFloor)
		}
		if b := boxRow(t, reg, "pi-1"); b.LabelledAt != 0 {
			t.Fatal("pi-1 was marked below the floor")
		}
	})
	t.Run("the console below the floor", func(t *testing.T) {
		fx, token, reg, created := labelWorld(t, "code-ld-floor-console", "pi-1", "pi-2")
		servingEvidence(t, fx, reg, created, "pi-1")
		fx.srv.consoleBuild = release.StatelessReplicasFloor
		a := labelPost(t, fx, token, "pi-1", false)
		wantRefused(t, fx, a, "floor")
		if a.FloorBox != "console" || a.FloorRelease != release.StatelessReplicasFloor || a.Floor != release.FleetRecordLabelFloor {
			t.Fatalf("answer %+v; want floor_box console at %s, floor %s", a, release.StatelessReplicasFloor, release.FleetRecordLabelFloor)
		}
	})
}

// A deployment heartbeat that cannot be read leaves the view incomplete
// with no error: the door refuses, whatever the rest says.
func TestLabelDoorIncompleteView(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-incomplete", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	writeFleetBoxOn(t, fx, "", "box-1", "", true, time.Now(), release.FleetRecordLabelFloor)
	fx.srv.cfg.Releases = &failGetStore{Store: fx.srv.cfg.Releases, key: "status/boxes/box-1.json"}
	v, err := fx.srv.loadFleetViewRequiredAt(context.Background(), "pi", time.Now(), true)
	if err != nil || v.Complete {
		t.Fatalf("view complete %v, %v; want incomplete with no error", v.Complete, err)
	}
	wantRefused(t, fx, labelPost(t, fx, token, "pi-1", false), "incomplete")
}

// --- evidence ---

func TestLabelDoorLabelsTheServingBox(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-serving", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	cs := newCountStore(fx.srv.cfg.Releases)
	fx.srv.cfg.Releases = cs

	// No box: the dry run names the box it would accept.
	a := labelPost(t, fx, token, "", false)
	if a.Host != labelHost || a.Fleet != "pi" || a.Label != "" || a.Binding == nil || a.Binding.Box != "pi-1" || !a.Binding.AfterCreate ||
		a.HubBox != "pi-1" || !a.Agree || a.ServingBox != "pi-1" || a.Box != "pi-1" || !a.Eligible || a.WhyNot != "" || a.Applied {
		t.Fatalf("no-box answer %+v; want the evidence, pi-1 eligible, nothing applied", a)
	}
	if cs.recordPuts() != 0 || cs.puts[release.SerialKey] != 0 || boxRow(t, reg, "pi-1").LabelledAt != 0 {
		t.Fatal("a call without --box wrote")
	}

	a = labelPost(t, fx, token, "pi-1", false)
	if !a.Applied || !a.Eligible || a.WhyNot != "" || a.Label != "pi-1" || a.Box != "pi-1" {
		t.Fatalf("answer %+v; want applied to pi-1", a)
	}
	rec := shopRec(t, fx, labelHost)
	at, err := time.Parse(time.RFC3339Nano, rec.FleetBoxAt)
	if rec.FleetBox != "pi-1" || !rec.FleetBoxMoved || err != nil || time.Since(at) > time.Minute {
		t.Fatalf("record %+v; want labelled pi-1 now, moved", rec)
	}
	if b := boxRow(t, reg, "pi-1"); b.LabelledAt == 0 {
		t.Fatal("pi-1 was not marked labelled")
	}
	if cs.puts[release.SerialKey] == 0 {
		t.Fatal("the serial was not bumped")
	}
}

func TestLabelDoorRefusesAnotherBox(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-another", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	a := labelPost(t, fx, token, "pi-2", false)
	wantRefused(t, fx, a, "not_serving")
	if a.ServingBox != "pi-1" || !a.Agree || a.Box != "pi-2" {
		t.Fatalf("answer %+v; want pi-1 named serving", a)
	}
	if b := boxRow(t, reg, "pi-2"); b.LabelledAt != 0 {
		t.Fatal("pi-2 was marked")
	}
}

func TestLabelDoorRefusesDisagreement(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-disagree", "pi-1", "pi-2")
	bindTo(t, fx, labelHost, "pi-1", created.Add(time.Second))
	hubRow(t, fx, reg, labelHost, "pi-2")
	for _, box := range []string{"pi-1", "pi-2", ""} {
		a := labelPost(t, fx, token, box, false)
		wantRefused(t, fx, a, "disagree")
		if a.Agree || a.ServingBox != "" || a.HubBox != "pi-2" || a.Binding == nil || a.Binding.Box != "pi-1" {
			t.Fatalf("--box %q: answer %+v; want the disagreement shown", box, a)
		}
	}
}

// A binding written before the record was created is an earlier record's
// at the same host: it is not evidence (the removed worker's test, spec
// §4).
func TestBindingDatedBeforeCreateIsNoEvidence(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-early", "pi-1", "pi-2")
	bindTo(t, fx, labelHost, "pi-1", created.Add(-time.Second))
	hubRow(t, fx, reg, labelHost, "pi-1")
	a := labelPost(t, fx, token, "pi-1", false)
	wantRefused(t, fx, a, "no_evidence")
	if a.Binding == nil || a.Binding.AfterCreate || a.Agree || a.ServingBox != "" {
		t.Fatalf("answer %+v; want the binding shown as before the record", a)
	}
	// The same millisecond as the creation counts.
	bindTo(t, fx, labelHost, "pi-1", time.UnixMilli(created.UnixMilli()))
	if a := labelPost(t, fx, token, "pi-1", true); !a.Eligible || !a.Binding.AfterCreate {
		t.Fatalf("a binding at the creation millisecond: %+v; want evidence", a)
	}
}

func TestMissingHubRowIsNoEvidence(t *testing.T) {
	fx, token, _, created := labelWorld(t, "code-ld-nohub", "pi-1", "pi-2")
	bindTo(t, fx, labelHost, "pi-1", created.Add(time.Second))
	a := labelPost(t, fx, token, "pi-1", false)
	wantRefused(t, fx, a, "no_evidence")
	if a.HubBox != "" || a.Binding == nil || a.Binding.Box != "pi-1" {
		t.Fatalf("answer %+v; want the binding and no hub box", a)
	}
}

// --- the rest ---

func TestLabelDoorDryRunWritesNothing(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-dry", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	cs := newCountStore(fx.srv.cfg.Releases)
	fx.srv.cfg.Releases = cs
	a := labelPost(t, fx, token, "pi-1", true)
	if !a.Eligible || a.Applied || a.WhyNot != "" || a.Box != "pi-1" {
		t.Fatalf("dry run %+v; want eligible, not applied", a)
	}
	if n := cs.recordPuts(); n != 0 {
		t.Fatalf("a dry run wrote %d records", n)
	}
	if n := cs.puts[release.SerialKey]; n != 0 {
		t.Fatalf("a dry run wrote the serial %d times", n)
	}
	if b := boxRow(t, reg, "pi-1"); b.LabelledAt != 0 {
		t.Fatal("a dry run marked pi-1")
	}
	wantNoLabel(t, shopRec(t, fx, labelHost))
}

func TestLabelDoorOneBoxFleet(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-onebox", "pi-1")
	servingEvidence(t, fx, reg, created, "pi-1")
	if a := labelPost(t, fx, token, "pi-1", false); !a.Applied {
		t.Fatalf("answer %+v; want applied", a)
	}
	if r := shopRec(t, fx, labelHost); r.FleetBox != "pi-1" || !r.FleetBoxMoved {
		t.Fatalf("record %+v; want labelled pi-1", r)
	}
}

func TestLabelDoorUnmovable(t *testing.T) {
	off := false
	for _, c := range []struct {
		why string
		mut func(*provision.Record)
	}{
		{"static", func(r *provision.Record) { r.Kind = "static" }},
		{"addr", func(r *provision.Record) { r.Kind = "instance"; r.Addr = "127.0.0.1:9000" }},
		{"always_on", func(r *provision.Record) { r.Hibernate = &off }},
		{"unit", func(r *provision.Record) { r.Hibernate = &off; r.Unit = "shop.service" }},
		{"ha", func(r *provision.Record) { r.HA = true }},
		{"demo", func(r *provision.Record) {
			r.Demo = &demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: labelHost, Lifetime: "1h", ExpiresAt: time.Now().Add(time.Hour).Unix()}
		}},
	} {
		t.Run(c.why, func(t *testing.T) {
			fx, token, reg, created := labelWorld(t, "code-ld-unmovable-"+c.why, "pi-1", "pi-2")
			shipVersion(t, fx, "shop", "v1") // a binary, not stateless
			seedChannel(t, fx, "shop", "edge", "v1")
			servingEvidence(t, fx, reg, created, "pi-1")
			editShop(t, fx, c.mut)
			wantRefused(t, fx, labelPost(t, fx, token, "pi-1", false), "unmovable:"+c.why)
			if b := boxRow(t, reg, "pi-1"); b.LabelledAt != 0 {
				t.Fatal("pi-1 was marked")
			}
		})
	}
}

// An always-on binary whose selected release is stateless is labelled
// (R3's verified eligibility).
func TestLabelDoorLabelsAnAlwaysOnStatelessRecord(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-stateless", "pi-1", "pi-2")
	shipStatelessFloorRelease(t, fx, "shop", "v1")
	seedChannel(t, fx, "shop", "edge", "v1")
	editShop(t, fx, func(r *provision.Record) { r.Hibernate = new(bool) })
	servingEvidence(t, fx, reg, created, "pi-1")
	if a := labelPost(t, fx, token, "pi-1", false); !a.Applied {
		t.Fatalf("answer %+v; want applied", a)
	}
}

func TestLabelDoorSidecars(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-sidecars", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	if err := provision.CreateSidecarRecord(context.Background(), fx.rel, provision.SidecarRecord{Schema: 1, Name: "bot",
		Host: provision.SidecarHost("bot", "shop", fx.sqid), App: "shop", Account: fx.sqid, Region: "fleet/pi",
		Channel: "edge", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, fx, labelPost(t, fx, token, "pi-1", false), "sidecars")
}

func TestLabelDoorHostClaimConsole(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-claim", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	fx.srv.cfg.HostClaim = true
	code, _, raw := rawAccept(t, http.MethodPost, labelURL(fx, labelHost), token, labelBody("pi-1", false))
	if code != http.StatusConflict || errorOf(t, raw) != "tying instances to boxes is not available on this console" {
		t.Fatalf("host-claim console = %d %s; want 409 with C33", code, raw)
	}
	wantNoLabel(t, shopRec(t, fx, labelHost))
}

// The box is detached after the door read the registry and before the
// mark: MarkFleetBoxLabelled refuses a detached box, so nothing is written
// to the record.
func TestLabelDoorDetachedBetweenCheckAndWrite(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-race-detach", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	fx.srv.labelBeforeMark = func(host string) {
		if err := reg.SetFleetBoxStatus("pi", "pi-1", "detached"); err != nil {
			t.Error(err)
		}
	}
	wantRefused(t, fx, labelPost(t, fx, token, "pi-1", false), "mark_failed")
}

// putFailStore fails every Put of key.
type putFailStore struct {
	release.Store
	key string
}

func (p putFailStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == p.key {
		return "", errors.New("injected put failure")
	}
	return p.Store.Put(ctx, key, body, ifMatch)
}

// Spec §5, what is not atomic: a record write that fails after the mark
// leaves the box marked. The answer is not applied.
func TestLabelDoorMarkSurvivesFailedWrite(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-failwrite", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	fx.srv.cfg.Releases = putFailStore{Store: fx.srv.cfg.Releases, key: provision.RecordKey(fx.sqid, "shop", labelHost)}
	code, _, raw := rawAccept(t, http.MethodPost, labelURL(fx, labelHost), token, labelBody("pi-1", false))
	want := fmt.Sprintf("the result is unknown: it may or may not be tied. to see which, run carlos instances label --app shop %s", labelHost)
	if code != http.StatusBadGateway || errorOf(t, raw) != want {
		t.Fatalf("a failed write = %d %s; want 502 with C38", code, raw)
	}
	if strings.Contains(raw, `"applied":true`) {
		t.Fatalf("a failed write answered applied: %s", raw)
	}
	wantNoLabel(t, shopRec(t, fx, labelHost))
	if b := boxRow(t, reg, "pi-1"); b.LabelledAt == 0 {
		t.Fatal("the mark did not survive the failed write")
	}
}

// labelPostAsync is labelPost for a goroutine: it reports instead of
// failing the test, and accepts in its one request that labelHost has no
// saved copy.
func labelPostAsync(fx *consoleFixture, token, box string) (instanceLabelAnswer, error) {
	var a instanceLabelAnswer
	rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", labelHost)
	if err != nil {
		return a, err
	}
	body, err := json.Marshal(map[string]any{"box": box, "accept_no_saved_copy": []unsavedInstance{{Host: rec.Host, App: rec.App, CreatedAt: rec.CreatedAt}}})
	if err != nil {
		return a, err
	}
	req, err := http.NewRequest(http.MethodPost, labelURL(fx, labelHost), bytes.NewReader(body))
	if err != nil {
		return a, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return a, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return a, fmt.Errorf("label = %d", res.StatusCode)
	}
	return a, json.NewDecoder(res.Body).Decode(&a)
}

// Two owners' requests both read the unlabelled record before either takes
// the fleet's lock (a barrier holds each after its read until both have
// read). One label is written; the other request is refused by the writer
// with labelled_first and names the label that won (C34; M2 review P3-4).
func TestLabelDoorConcurrentLabels(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-concurrent", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	fx.srv.labelAfterRead = func(string) {
		arrived <- struct{}{}
		<-release
	}
	answers := make([]instanceLabelAnswer, 2)
	errs := make([]error, 2)
	done := make(chan struct{}, 2)
	var wg sync.WaitGroup
	for i := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { done <- struct{}{} }()
			answers[i], errs[i] = labelPostAsync(fx, token, "pi-1")
		}()
	}
	for n := 0; n < 2; {
		select {
		case <-arrived:
			n++
		case <-done:
			// A request answered before reaching the barrier: no second
			// request can be held there with it.
			close(release)
			wg.Wait()
			t.Fatalf("a request answered before both had read: %+v, %v", answers, errs)
		}
	}
	close(release)
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	applied, lost := 0, 0
	for _, a := range answers {
		switch {
		case a.Applied && a.Label == "pi-1":
			applied++
		case !a.Applied && a.WhyNot == "labelled_first" && a.Label == "pi-1":
			lost++
		}
	}
	if applied != 1 || lost != 1 {
		t.Fatalf("answers %+v; want one applied and one labelled_first naming pi-1", answers)
	}
	if r := shopRec(t, fx, labelHost); r.FleetBox != "pi-1" || !r.FleetBoxMoved {
		t.Fatalf("record %+v; want labelled pi-1", r)
	}
}

// M2 review P1 (Astra): a unit-backed record is never tied to one box,
// whatever its hibernation: unset, on or off. The door answers
// unmovable:unit (C31) and neither marks the box nor writes the record.
func TestLabelDoorRefusesAUnitWhateverItsHibernation(t *testing.T) {
	on, off := true, false
	for _, c := range []struct {
		name string
		hib  *bool
	}{{"unset", nil}, {"on", &on}, {"off", &off}} {
		t.Run(c.name, func(t *testing.T) {
			fx, token, reg, created := labelWorld(t, "code-ld-unit-"+c.name, "pi-1", "pi-2")
			servingEvidence(t, fx, reg, created, "pi-1")
			editShop(t, fx, func(r *provision.Record) { r.Unit = "shop.service"; r.Hibernate = c.hib })
			cs := newCountStore(fx.srv.cfg.Releases)
			fx.srv.cfg.Releases = cs
			wantRefused(t, fx, labelPost(t, fx, token, "pi-1", false), "unmovable:unit")
			if n := cs.recordPuts(); n != 0 {
				t.Fatalf("a refused unit made %d record writes", n)
			}
			if b := boxRow(t, reg, "pi-1"); b.LabelledAt != 0 {
				t.Fatal("pi-1 was marked")
			}
		})
	}
}

// M2 review P2 (Astra): a coordinator that appears after the door judged
// the record is found by the writer. The answer is coordinated and names
// the coordinating box (C24's blank), and nothing is written.
func TestLabelDoorCoordinatorFoundByTheWriterIsNamed(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-coord-writer", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	fx.srv.labelBeforeMark = func(string) {
		editShop(t, fx, func(r *provision.Record) {
			r.Coordinator = &replicas.Coordinator{Term: "t1", Box: "pi-2", BootID: "b", ExpiresAt: time.Now().Add(time.Hour)}
		})
	}
	a := labelPost(t, fx, token, "pi-1", false)
	wantRefused(t, fx, a, "coordinated")
	if a.CoordinatorBox != "pi-2" {
		t.Fatalf("answer %+v; want coordinator_box pi-2", a)
	}
}

// M2 review P3-1 (Fable): a read that fails before any write is 503 with
// C37, so the CLI says nothing was attempted rather than C38.
func TestLabelDoorReadFailureIs503(t *testing.T) {
	fx, token, reg, created := labelWorld(t, "code-ld-read-503", "pi-1", "pi-2")
	servingEvidence(t, fx, reg, created, "pi-1")
	fx.srv.cfg.Releases = &getFailStore{Store: fx.srv.cfg.Releases, key: provision.RecordKey(fx.sqid, "shop", labelHost), n: -1}
	code, _, raw := rawAccept(t, http.MethodPost, labelURL(fx, labelHost), token, labelBody("pi-1", false))
	if code != http.StatusServiceUnavailable || errorOf(t, raw) != "could not read the instance or its fleet, so it was not tied. try again" {
		t.Fatalf("a failed read = %d %s; want 503 with C37", code, raw)
	}
	if b := boxRow(t, reg, "pi-1"); b.LabelledAt != 0 {
		t.Fatal("pi-1 was marked")
	}
}

// landedConflictStore loses the first Put of key without writing (a real
// CAS loss), then writes the second and answers it with ErrCASConflict, as
// an SDK retry of a landed conditional put does against its own write.
type landedConflictStore struct {
	release.Store
	key  string
	mu   sync.Mutex
	puts int
}

func (c *landedConflictStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key != c.key {
		return c.Store.Put(ctx, key, body, ifMatch)
	}
	c.mu.Lock()
	c.puts++
	n := c.puts
	c.mu.Unlock()
	if n == 1 {
		return "", release.ErrCASConflict
	}
	if _, err := c.Store.Put(ctx, key, body, ifMatch); err != nil {
		return "", err
	}
	return "", release.ErrCASConflict
}

// M2 review P3-2 (Fable) and re-review A (Astra): a record a migration has
// marked refuses before any Put, so it is "changed" (C35). A CAS conflict
// that outlasts updateRecord's retry may hide a write that landed, so it
// stays an unknown outcome: 502 with C38, not applied.
func TestLabelDoorDefiniteNonWritesAreChanged(t *testing.T) {
	t.Run("cas conflict after a landed write", func(t *testing.T) {
		fx, token, reg, created := labelWorld(t, "code-ld-cas", "pi-1", "pi-2")
		servingEvidence(t, fx, reg, created, "pi-1")
		fx.srv.cfg.Releases = &landedConflictStore{Store: fx.srv.cfg.Releases, key: provision.RecordKey(fx.sqid, "shop", labelHost)}
		code, _, raw := rawAccept(t, http.MethodPost, labelURL(fx, labelHost), token, labelBody("pi-1", false))
		want := fmt.Sprintf("the result is unknown: it may or may not be tied. to see which, run carlos instances label --app shop %s", labelHost)
		if code != http.StatusBadGateway || errorOf(t, raw) != want || strings.Contains(raw, `"applied":true`) {
			t.Fatalf("an exhausted CAS = %d %s; want 502 with C38, not applied", code, raw)
		}
		if r := shopRec(t, fx, labelHost); r.FleetBox != "pi-1" {
			t.Fatalf("record %+v; the witness needs the second write to land", r)
		}
	})
	t.Run("migrating", func(t *testing.T) {
		fx, token, reg, created := labelWorld(t, "code-ld-migrating", "pi-1", "pi-2")
		servingEvidence(t, fx, reg, created, "pi-1")
		t.Cleanup(provision.SetRecordMigrationWaitForTest(time.Nanosecond, time.Nanosecond))
		fx.srv.labelBeforeMark = func(string) {
			editShop(t, fx, func(r *provision.Record) { r.IncarnationMigrating = "m-1" })
		}
		wantRefused(t, fx, labelPost(t, fx, token, "pi-1", false), "changed")
	})
}
