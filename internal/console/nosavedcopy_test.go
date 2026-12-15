package console

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The doors that tie, move or uncover instances name the ones with no known
// saved copy first (#1969). Fleet pi, boxes pi-1 and pi-2, app shop.

// savedHosts is a report that each of recs has a saved copy, seen at at.
func savedHosts(at time.Time, recs ...*provision.Record) map[string]status.SavedCopy {
	out := map[string]status.SavedCopy{}
	for _, r := range recs {
		out[r.Host] = status.SavedCopy{CreatedAt: r.CreatedAt, CheckedAt: at}
	}
	return out
}

// storeBeat is box's heartbeat now, at the record label floor, saying
// which storage it reads and which copies it saw there.
func storeBeat(t *testing.T, fx *consoleFixture, box, store string, saved map[string]status.SavedCopy, mut func(*status.Box)) {
	t.Helper()
	beat(t, fx, box, time.Now(), func(b *status.Box) {
		b.Metrics.Release, b.Metrics.PrevRelease = release.FleetRecordLabelFloor, "none"
		b.Metrics.ReplicaStore, b.Metrics.SavedCopies = store, saved
		if mut != nil {
			mut(b)
		}
	})
}

// unsavedNamed is the hosts a 409 names, and fails on any other answer.
func unsavedNamed(t *testing.T, code int, raw string) (hosts []string, accept string) {
	t.Helper()
	var out struct {
		Error     string            `json:"error"`
		Code      string            `json:"code"`
		Instances []json.RawMessage `json:"instances"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || code != http.StatusConflict || out.Code != codeNoSavedCopy || out.Error == "" {
		t.Fatalf("answer = %d %s; want the 409 %s", code, raw, codeNoSavedCopy)
	}
	for _, i := range out.Instances {
		var u unsavedInstance
		if err := json.Unmarshal(i, &u); err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, u.Host)
	}
	list, err := json.Marshal(out.Instances)
	if err != nil {
		t.Fatal(err)
	}
	return hosts, `"accept_no_saved_copy":` + string(list)
}

// rawAccept is rawReq by an owner who accepts every instance a door names:
// it sends the named list back, as the carlos command does. The tests that
// use it are about what the door does then.
func rawAccept(t *testing.T, method, u, bearer, body string) (int, http.Header, string) {
	t.Helper()
	code, h, raw := rawReq(t, method, u, bearer, body)
	if code != http.StatusConflict || !strings.Contains(raw, codeNoSavedCopy) {
		return code, h, raw
	}
	_, accept := unsavedNamed(t, code, raw)
	rest := strings.TrimPrefix(body, "{")
	if rest != "}" {
		accept += ","
	}
	return rawReq(t, method, u, bearer, "{"+accept+rest)
}

// savedWorld is pi with pi-1 and pi-2, and shop's instances: tied.example.com
// tied to pi-1 and untied.example.com, which pi-1 serves.
func savedWorld(t *testing.T, code string) (fx *consoleFixture, token string, reg *registry.Registry, tied, untied *provision.Record) {
	t.Helper()
	fx, token, reg = fleetBoxWorld(t, code, "pi-1", "pi-2")
	for _, h := range []string{"tied.example.com", labelHost} {
		putFleetRecord(t, fx, "shop", h, func(r *provision.Record) { r.CreatedAt = time.Now().UTC().Add(-time.Hour) })
	}
	labelOn(t, fx, reg, "tied.example.com", "pi-1")
	untied = shopRec(t, fx, labelHost)
	servingEvidence(t, fx, reg, untied.CreatedAt, "pi-1")
	return fx, token, reg, shopRec(t, fx, "tied.example.com"), untied
}

// savedDoor is one door. named is who it asks about; before readies the
// world; changed reports whether the door has done its work.
type savedDoor struct {
	name, url, body, named string
	before                 func()
	changed                func() bool
}

func savedDoors(t *testing.T, fx *consoleFixture, token string, reg *registry.Registry) []savedDoor {
	base := fleetsURL(fx, fx.sqid) + "/pi/boxes"
	boxOf := func(h string) func() bool {
		return func() bool { return shopRec(t, fx, h).FleetBox != "pi-1" }
	}
	return []savedDoor{
		{name: "add a box", url: base, body: `"label":"pi-3"`, named: labelHost, changed: func() bool {
			rows, err := reg.ListFleetBoxes("pi")
			if err != nil {
				t.Fatal(err)
			}
			return slices.ContainsFunc(rows, func(b registry.FleetBox) bool { return b.Label == "pi-3" })
		}},
		{name: "tie", url: labelURL(fx, labelHost), body: `"box":"pi-1","dry_run":false`, named: labelHost,
			before: func() { // pi-3 never reports, which would stop the tie
				if err := reg.SetFleetBoxStatus("pi", "pi-3", "detached"); err != nil {
					t.Fatal(err)
				}
			},
			changed: func() bool { return shopRec(t, fx, labelHost).FleetBox == "pi-1" }},
		{name: "start maintenance", url: base + "/pi-1/maintenance/start", named: "tied.example.com",
			changed: func() bool { return maintenanceRow(t, fx) != nil || boxRow(t, reg, "pi-1").DrainingSince != 0 }},
		{name: "end maintenance", url: base + "/pi-1/maintenance/end", named: "tied.example.com",
			changed: func() bool { m := maintenanceRow(t, fx); return m == nil || m.Phase != maintenanceStarted }},
		{name: "drain", url: base + "/pi-1/drain", named: "tied.example.com",
			changed: func() bool { return boxRow(t, reg, "pi-1").DrainingSince != 0 || boxOf("tied.example.com")() }},
		{name: "detach", url: base + "/pi-1/detach", body: `"terminated":true`, named: "tied.example.com",
			before: func() {
				// Back on pi-1, as if the drain had not been run.
				if _, err := reg.ClearFleetBoxDraining("pi", "pi-1", boxRow(t, reg, "pi-1").DrainingSince); err != nil {
					t.Fatal(err)
				}
				for _, h := range []string{"tied.example.com", labelHost} {
					labelOn(t, fx, reg, h, "pi-1")
				}
			},
			changed: func() bool { return boxRow(t, reg, "pi-1").Status != "active" }},
	}
}

// A healthy fleet is never asked: every instance that keeps a database has
// been seen to have a saved copy, one that keeps none runs a release that
// says so, and the two boxes reach one bucket, one of them naming its region
// and the other leaving it to the default. The ids are the boxes' own
// (lease.StoreID).
func TestHealthyFleetListsNothing(t *testing.T) {
	fx, token, reg, tied, untied := savedWorld(t, "code-nsc-healthy")
	ctx := context.Background()
	shipStatelessFloorRelease(t, fx, "shop", "v1")
	if err := release.Promote(ctx, fx.rel, fx.priv, fx.sqid, "shop", "beta", "v1"); err != nil {
		t.Fatal(err)
	}
	putFleetRecord(t, fx, "shop", "stateless.example.com", func(r *provision.Record) { r.Channel = "beta" })
	labelOn(t, fx, reg, "stateless.example.com", "pi-1")
	putFleetRecord(t, fx, "shop", "static.example.com", func(r *provision.Record) { r.Kind = "static" })

	t.Setenv("CARLOS_S3_ENDPOINT", "")
	t.Setenv("AWS_REGION", "eu-west-1")
	ids := map[string]string{}
	for box, region := range map[string]string{"pi-1": "", "pi-2": "eu-west-1"} {
		id, err := lease.StoreID(ctx, "pi-fleet-data", "hibernate", region)
		if err != nil {
			t.Fatal(err)
		}
		ids[box] = id
	}
	for _, d := range savedDoors(t, fx, token, reg) {
		if d.before != nil {
			d.before()
		}
		for box, id := range ids {
			storeBeat(t, fx, box, id, savedHosts(time.Now(), tied, untied), func(b *status.Box) {
				b.Metrics.RouteServing = map[string]string{"stateless.example.com": "v1", tied.Host: "v0", untied.Host: "v0"}
			})
		}
		if code, _, raw := rawReq(t, http.MethodPost, d.url, token, "{"+d.body+"}"); code != http.StatusOK {
			t.Fatalf("%s on a healthy fleet = %d %s; want 200 with nothing asked", d.name, code, raw)
		}
		if !d.changed() {
			t.Fatalf("%s answered 200 and did nothing", d.name)
		}
	}
}

// Each door names the instances with no known saved copy and changes
// nothing, takes no other list for it, and goes on once the list comes back.
func TestDoorsNameInstancesWithNoSavedCopy(t *testing.T) {
	fx, token, reg, tied, untied := savedWorld(t, "code-nsc-doors")
	for _, d := range savedDoors(t, fx, token, reg) {
		if d.before != nil {
			d.before()
		}
		// Every instance but the one this door must ask about is saved.
		saved := savedHosts(time.Now(), tied, untied)
		delete(saved, d.named)
		for _, box := range []string{"pi-1", "pi-2"} {
			storeBeat(t, fx, box, "store", saved, nil)
		}
		post := func(extra ...string) (int, string) {
			fields := slices.DeleteFunc(append([]string{d.body}, extra...), func(s string) bool { return s == "" })
			code, _, raw := rawReq(t, http.MethodPost, d.url, token, "{"+strings.Join(fields, ",")+"}")
			return code, raw
		}
		code, raw := post()
		hosts, accept := unsavedNamed(t, code, raw)
		if !slices.Equal(hosts, []string{d.named}) {
			t.Fatalf("%s names %v; want %s", d.name, hosts, d.named)
		}
		// Another instance once held the name: not the one accepted.
		code, raw = post(`"accept_no_saved_copy":[{"host":"` + d.named + `","created_at":"2020-01-01T00:00:00Z"}]`)
		unsavedNamed(t, code, raw)
		if d.changed() {
			t.Fatalf("%s changed something while it was still asking", d.name)
		}
		if code, raw = post(accept); code != http.StatusOK || !d.changed() {
			t.Fatalf("%s with the list accepted = %d %s, changed %v; want done", d.name, code, raw, d.changed())
		}
	}
}

// A tie's dry run and its view say the same without refusing.
func TestLabelDryRunNamesTheInstance(t *testing.T) {
	fx, token, _, _, _ := savedWorld(t, "code-nsc-dry")
	for _, box := range []string{"", "pi-1"} {
		a := labelPost(t, fx, token, box, true)
		if !a.Eligible || a.Applied || len(a.NoSavedCopy) != 1 || a.NoSavedCopy[0].Host != labelHost || !slices.Equal(a.SilentBoxes, []string{"pi-1", "pi-2"}) {
			t.Fatalf("dry run with box %q = %+v; want it eligible, named, and both boxes unable to say", box, a)
		}
	}
}

// The fleet page cannot show the list to accept, so its Detach refuses and
// says which command does.
func TestDetachPageRefusesWithNoSavedCopy(t *testing.T) {
	fx, _, reg, _, _ := savedWorld(t, "code-nsc-page")
	if body := detachPage(t, fx, "pi-1", true); !strings.Contains(body, "carlos fleets detach-box --terminated pi pi-1") {
		t.Fatalf("the page does not point at the command:\n%s", body)
	}
	if b := boxRow(t, reg, "pi-1"); b.Status != "active" {
		t.Fatal("the page detached the box")
	}
}

// Everything short of a recent sight of this very instance's copy, in the
// storage the next box reads, is not a known copy.
func TestSavedCopyKnown(t *testing.T) {
	fx, _, _, tied, _ := savedWorld(t, "code-nsc-known")
	now := time.Now()
	old := func(b *status.Box) { b.GeneratedAt = now.Add(-30 * time.Minute) }
	for _, tc := range []struct {
		name  string
		box1  func(*status.Box) // pi-1, which reports the copy
		store string            // pi-2's storage
		box2  func(*status.Box)
		to    string
		known bool
	}{
		{name: "seen, one storage", store: "store", to: "pi-2", known: true},
		{name: "seen, destination not decided", store: "store", known: true},
		{name: "the box that saw it is silent", box1: old, store: "store", to: "pi-2", known: true},
		{name: "another storage", store: "other", to: "pi-2"},
		{name: "another storage, not decided", store: "other"},
		{name: "another storage on a box that is late, not decided", store: "other", box2: old},
		{name: "one storage, the other box is late, not decided", store: "store", box2: old, known: true},
		{name: "another storage on a box whose clock is ahead, not decided", store: "other", box2: func(b *status.Box) { b.GeneratedAt = now.Add(time.Hour) }},
		{name: "a box that says nothing at all, not decided", store: "store", box2: func(b *status.Box) { b.Metrics = nil }},
		{name: "a destination that cannot say", to: "pi-2"},
		{name: "a destination that never reported", store: "store", to: "pi-9"},
		{name: "the reporting box has no storage id", box1: func(b *status.Box) { b.Metrics.ReplicaStore = "" }, to: "pi-2"},
		{name: "no entry", box1: func(b *status.Box) { b.Metrics.SavedCopies = nil }, store: "store", to: "pi-2"},
		{name: "another instance's", box1: func(b *status.Box) {
			b.Metrics.SavedCopies[tied.Host] = status.SavedCopy{CreatedAt: tied.CreatedAt.Add(time.Second), CheckedAt: now}
		}, store: "store", to: "pi-2"},
		{name: "seen too long ago", box1: func(b *status.Box) {
			b.Metrics.SavedCopies[tied.Host] = status.SavedCopy{CreatedAt: tied.CreatedAt, CheckedAt: now.Add(-savedCopyMaxAge - time.Minute)}
		}, store: "store", to: "pi-2"},
		{name: "seen in the future", box1: func(b *status.Box) {
			b.Metrics.SavedCopies[tied.Host] = status.SavedCopy{CreatedAt: tied.CreatedAt, CheckedAt: now.Add(time.Hour)}
		}, store: "store", to: "pi-2"},
		{name: "a report from the future", box1: func(b *status.Box) { b.GeneratedAt = now.Add(time.Hour) }, store: "store", to: "pi-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storeBeat(t, fx, "pi-1", "store", savedHosts(now, tied), tc.box1)
			storeBeat(t, fx, "pi-2", tc.store, nil, tc.box2)
			named, _, err := fx.srv.withoutSavedCopy(context.Background(), "pi", "", []tiedMove{{*tied, tc.to}}, now)
			if err != nil {
				t.Fatal(err)
			}
			if known := len(named) == 0; known != tc.known {
				t.Fatalf("known = %v, want %v", known, tc.known)
			}
		})
	}
}

// A box whose report cannot be read may use any storage, so it stops an
// undecided move from counting as known. One that has never reported has no
// instance to take yet and changes nothing.
func TestSavedCopyKnownWithAnUnreadableReport(t *testing.T) {
	fx, _, _, tied, _ := savedWorld(t, "code-nsc-unread")
	now := time.Now()
	storeBeat(t, fx, "pi-1", "store", savedHosts(now, tied), nil)
	if err := fx.rel.Delete(context.Background(), "fleets/pi/status/boxes/pi-2.json"); err != nil {
		t.Fatal(err)
	}
	for _, unreadable := range []bool{false, true} {
		if unreadable {
			if _, err := fx.rel.Put(context.Background(), "fleets/pi/status/boxes/pi-2.json", []byte("{"), ""); err != nil {
				t.Fatal(err)
			}
		}
		named, _, err := fx.srv.withoutSavedCopy(context.Background(), "pi", "", []tiedMove{{*tied, ""}}, now)
		if err != nil || (len(named) == 1) != unreadable {
			t.Fatalf("unreadable %v: named %d, %v", unreadable, len(named), err)
		}
	}
}

// A dead box that never said which storage it reads makes every undecided
// move unknown, so the answer names the box.
func TestNoSavedCopyNamesTheBoxThatCannotSay(t *testing.T) {
	fx, _, _, tied, _ := savedWorld(t, "code-nsc-dead")
	now := time.Now()
	storeBeat(t, fx, "pi-1", "store", savedHosts(now, tied), nil)
	storeBeat(t, fx, "pi-2", "", nil, func(b *status.Box) { b.GeneratedAt = now.Add(-30 * time.Hour) })
	named, silent, err := fx.srv.withoutSavedCopy(context.Background(), "pi", "", []tiedMove{{*tied, ""}}, now)
	if err != nil || len(named) != 1 || !slices.Equal(silent, []string{"pi-2"}) {
		t.Fatalf("named %d, boxes %v, %v", len(named), silent, err)
	}
}

// A label detached and used again is asked about like any other: its row
// forgets that records name it, and they still do.
func TestDetachOfALabelUsedAgainStillAsks(t *testing.T) {
	fx, token, reg, tied, untied := savedWorld(t, "code-nsc-again")
	if err := reg.SetFleetBoxStatus("pi", "pi-1", "detached"); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "pi", Label: "pi-1", TokenHash: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	if boxRow(t, reg, "pi-1").LabelledAt != 0 {
		t.Fatal("fixture: the label remembers it was named")
	}
	// Its machine must be ended first, as for any box that holds instances:
	// whether a copy is known, and from the page too.
	unchanged := func(when string) {
		t.Helper()
		if b := boxRow(t, reg, "pi-1"); b.Status != "active" || b.LabelledAt != 0 || shopRec(t, fx, "tied.example.com").FleetBox != "pi-1" {
			t.Fatalf("%s changed something: %+v", when, b)
		}
	}
	for _, saved := range []map[string]status.SavedCopy{nil, savedHosts(time.Now(), tied, untied)} {
		for _, box := range []string{"pi-1", "pi-2"} {
			storeBeat(t, fx, box, "store", saved, nil)
		}
		code, _, raw := rawReq(t, http.MethodPost, fleetsURL(fx, fx.sqid)+"/pi/boxes/pi-1/detach", token, `{}`)
		if code != http.StatusConflict || !strings.Contains(raw, "--terminated") {
			t.Fatalf("detach with the machine not said to be ended = %d %s", code, raw)
		}
		unchanged("the refused detach")
		if body := detachPage(t, fx, "pi-1", false); strings.Contains(body, "Detached pi/pi-1") {
			t.Fatalf("the page detached it:\n%s", body)
		}
		unchanged("the refused detach on the page")
	}
	for _, box := range []string{"pi-1", "pi-2"} {
		storeBeat(t, fx, box, "store", nil, nil)
	}
	code, _, raw := rawReq(t, http.MethodPost, fleetsURL(fx, fx.sqid)+"/pi/boxes/pi-1/detach", token, `{"terminated":true}`)
	hosts, accept := unsavedNamed(t, code, raw)
	if !slices.Equal(hosts, []string{"tied.example.com"}) {
		t.Fatalf("named %v", hosts)
	}
	// Accepted, the instance moves to the box that is left.
	code, _, raw = rawReq(t, http.MethodPost, fleetsURL(fx, fx.sqid)+"/pi/boxes/pi-1/detach", token, `{"terminated":true,`+accept+`}`)
	if got := shopRec(t, fx, "tied.example.com").FleetBox; code != http.StatusOK || got != "pi-2" {
		t.Fatalf("accepted detach = %d %s, and the instance is on %q; want pi-2", code, raw, got)
	}
}

// Only an instance certain to start a release with no database is left out:
// it follows its channel, and both what it last started and the channel's
// build are stateless.
func TestStatelessIsLeftOutOnlyWhenCertain(t *testing.T) {
	fx, _, _, tied, _ := savedWorld(t, "code-nsc-stateless")
	ctx := context.Background()
	shipStatelessFloorRelease(t, fx, "shop", "v1")
	if err := release.Ship(ctx, fx.rel, fx.sqid, release.Manifest{Schema: 1, Kind: "binary", App: "shop", Version: "v2",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: "app"}}}, map[string][]byte{"linux-amd64": []byte("app")}); err != nil {
		t.Fatal(err)
	}
	for channel, v := range map[string]string{"edge": "v1", "beta": "v2"} {
		if err := release.Promote(ctx, fx.rel, fx.priv, fx.sqid, "shop", channel, v); err != nil {
			t.Fatal(err)
		}
	}
	major := 1
	for _, tc := range []struct {
		name    string
		serving map[string]string // by box
		mut     func(*provision.Record)
		known   bool
	}{
		{name: "both builds", serving: map[string]string{"pi-1": "v1"}, known: true},
		{name: "last started unknown"},
		{name: "last started with a database", serving: map[string]string{"pi-1": "v2"}},
		{name: "last started a build that is gone", serving: map[string]string{"pi-1": "v0"}},
		{name: "reported by another box only", serving: map[string]string{"pi-2": "v1"}},
		{name: "the channel's build keeps a database", serving: map[string]string{"pi-1": "v1"}, mut: func(r *provision.Record) { r.Channel = "beta" }},
		{name: "no build on the channel", serving: map[string]string{"pi-1": "v1"}, mut: func(r *provision.Record) { r.Channel = "stable" }},
		{name: "pinned", serving: map[string]string{"pi-1": "v1"}, mut: func(r *provision.Record) { r.Pin = "v1" }},
		{name: "updates held", serving: map[string]string{"pi-1": "v1"}, mut: func(r *provision.Record) { r.Updates = release.UpdatesManual }},
		{name: "major held", serving: map[string]string{"pi-1": "v1"}, mut: func(r *provision.Record) { r.Channel, r.Major = "stable", &major }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := *tied
			if tc.mut != nil {
				tc.mut(&rec)
			}
			beats := map[string]status.Box{}
			for _, box := range []string{"pi-1", "pi-2"} {
				m := &status.BoxMetrics{}
				if v := tc.serving[box]; v != "" {
					m.RouteServing = map[string]string{rec.Host: v}
				}
				beats[box] = status.Box{Label: box, Metrics: m}
			}
			if got := fx.srv.startsStateless(ctx, rec, maps.Clone(beats)); got != tc.known {
				t.Fatalf("certain = %v, want %v", got, tc.known)
			}
		})
	}
}
