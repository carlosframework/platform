package console

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// unlabelledStatelessCutOff lists the instances of shop that no box of fleet
// pi could ever coordinate (#1008): live, on the fleet, tied to no box (no
// fleet_box, no replica assignment), on a fleet with more than one active box
// (the coordinator door's sole-box rule refuses every box), while their
// channel's current build declares no local database.
func unlabelledStatelessCutOff(t *testing.T, fx *consoleFixture) []string {
	t.Helper()
	ctx := context.Background()
	reg := openTestReg(t, fx)
	defer reg.Close()
	boxes, err := reg.ListFleetBoxes("pi")
	if err != nil {
		t.Fatal(err)
	}
	active := 0
	for _, b := range boxes {
		if b.Status == "active" {
			active++
		}
	}
	recs, err := placeRecords(ctx, fx.rel, nil, fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, rec := range recs {
		if rec.Retired || rec.Region != "fleet/pi" || rec.FleetBox != "" || rec.ReplicaAssignment != nil || active <= 1 {
			continue
		}
		stateless, err := fx.srv.channelHeadStateless(ctx, fx.sqid, "shop", rec.Channel)
		if err != nil {
			t.Fatal(err)
		}
		if stateless {
			out = append(out, rec.Host)
		}
	}
	return out
}

// TestNoTransitionCutsOffAStatelessInstance (#1008, invariant): from each
// starting world, every transition the console ACCEPTS leaves no stateless
// instance that every fleet box would be refused (unlabelledStatelessCutOff
// is empty). The transitions are the trimmed guard's doors: a --stateless
// ship, a stateless promote, a rollback onto a stateless build, copies 2,
// and adding or reactivating a box. The labelled world is the control:
// there the guard refuses nothing.
func TestNoTransitionCutsOffAStatelessInstance(t *testing.T) {
	unlabel := func(t *testing.T, fx *consoleFixture) {
		placementEdit(t, fx, "a.example.com", func(r *provision.Record) { r.FleetBox, r.FleetBoxAt = "", "" })
	}
	type world struct {
		name  string
		setup func(t *testing.T, fx *consoleFixture)
		// refused names the transitions this world must refuse with the
		// #1008 refusal; every other transition must succeed, except a
		// reactivation of a box that is already active (the duplicate).
		refused map[string]bool
		// other names a transition this world refuses for its own reason
		// (not #1008), by a fragment of the refusal.
		other map[string]string
	}
	// edgeHistory gives edge a previous stateless build, so a rollback
	// selects one (v2, then back to v1).
	edgeHistory := func(t *testing.T, fx *consoleFixture) {
		if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "shop", "edge", "v2"); err != nil {
			t.Fatal(err)
		}
	}
	worlds := []world{
		{"two boxes, unlabelled, edge on a local-database build", func(t *testing.T, fx *consoleFixture) {
			unlabel(t, fx)
			shipVersion(t, fx, "shop", "s1")
			if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "shop", "edge", "s1"); err != nil {
				t.Fatal(err)
			}
		}, map[string]bool{"ship stateless": true, "promote stateless onto edge": true, "rollback edge": true, "copies 2": true}, nil},
		{"one box, unlabelled, edge stateless and working", func(t *testing.T, fx *consoleFixture) {
			edgeHistory(t, fx)
			unlabel(t, fx)
			placementEdit(t, fx, "b.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
			reg := openTestReg(t, fx)
			defer reg.Close()
			if err := reg.SetFleetBoxStatus("pi", "pi-2", "detached"); err != nil {
				t.Fatal(err)
			}
		}, map[string]bool{"reactivate pi-2": true, "add pi-3": true}, map[string]string{"copies 2": "eligible boxes"}},
		{"two boxes, labelled", edgeHistory, nil, nil},
	}
	type transition struct {
		name string
		do   func(t *testing.T, fx *consoleFixture, token string) (int, string)
	}
	api := func(method, path, body string) func(*testing.T, *consoleFixture, string) (int, string) {
		return func(t *testing.T, fx *consoleFixture, token string) (int, string) {
			return copiesCall(t, fx, token, copiesDoor{path, method, path, body})
		}
	}
	addBox := func(label string) func(*testing.T, *consoleFixture, string) (int, string) {
		return func(t *testing.T, fx *consoleFixture, token string) (int, string) {
			code, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/pi/boxes", map[string]string{"label": label}, token)
			return code, fmt.Sprint(body)
		}
	}
	transitions := []transition{
		{"ship stateless", func(t *testing.T, fx *consoleFixture, token string) (int, string) {
			code, body := postShip(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/releases", token, []shipPart{metaStateless(t, "v3"), {name: "linux-amd64", body: tinyProgramForConsole(t, "example.com/shop")}})
			return code, fmt.Sprint(body)
		}},
		{"promote stateless onto edge", api("POST", "/promote", `{"channel":"edge","version":"v2","hotfix":true}`)},
		{"rollback edge", api("POST", "/rollback", `{"channel":"edge"}`)},
		{"copies 2", func(t *testing.T, fx *consoleFixture, token string) (int, string) {
			return copiesPut(t, fx, token, `{"copies":2}`)
		}},
		{"reactivate pi-2", addBox("pi-2")},
		{"add pi-3", addBox("pi-3")},
	}
	for _, w := range worlds {
		for _, tr := range transitions {
			t.Run(w.name+"/"+tr.name, func(t *testing.T) {
				fx, token := copiesWorld(t)
				w.setup(t, fx)
				if cut := unlabelledStatelessCutOff(t, fx); len(cut) != 0 {
					t.Fatalf("world starts broken: %v", cut)
				}
				code, out := tr.do(t, fx, token)
				ours := code == http.StatusConflict && (strings.Contains(out, "is not tied to one box") || strings.Contains(out, "is not tied to a box"))
				switch {
				case w.refused[tr.name]:
					if !ours {
						t.Fatalf("want the #1008 refusal, got %d %s", code, out)
					}
				case w.other[tr.name] != "":
					if code < 300 || ours || !strings.Contains(out, w.other[tr.name]) {
						t.Fatalf("want this world's own refusal %q, got %d %s", w.other[tr.name], code, out)
					}
				case tr.name == "reactivate pi-2" && w.name != "one box, unlabelled, edge stateless and working":
					// pi-2 is already active: the duplicate answer.
					if code != http.StatusConflict || ours {
						t.Fatalf("duplicate box: %d %s", code, out)
					}
				default:
					if code >= 300 {
						t.Fatalf("want accepted, got %d %s", code, out)
					}
				}
				if code < 300 {
					if cut := unlabelledStatelessCutOff(t, fx); len(cut) != 0 {
						t.Fatalf("accepted %d %s, and left %v cut off from every box", code, out, cut)
					}
				}
			})
		}
	}
}

// TestStatelessPublicationCoversHibernating: a hibernating stateless build
// needs the coordinator to wake, so the publication check refuses it too.
func TestStatelessPublicationCoversHibernating(t *testing.T) {
	fx, _ := copiesWorld(t)
	placementEdit(t, fx, "a.example.com", func(r *provision.Record) { r.FleetBox, r.FleetBoxAt = "", "" })
	ctx := withWriteMemo(t.Context())
	m := &release.Manifest{App: "shop", Version: "h1", Kind: release.KindRootfs, Stateless: true, Hibernate: true}
	ref := fx.srv.unlabelledFleetRefusal(ctx, fx.sqid, "shop")
	if ref == nil || ref.Msg != fmt.Sprintf(copiesUnlabelled, "a.example.com", "pi") {
		t.Fatalf("unlabelled guard: %+v", ref)
	}
	if got := fx.srv.statelessPublicationRefusal(ctx, fx.sqid, "shop", "edge", m, nil, ""); got == nil || got.Status != http.StatusConflict || got.Msg != fmt.Sprintf(copiesUnlabelled, "a.example.com", "pi") {
		t.Fatalf("hibernating stateless publication: %+v", got)
	}
}

func metaStateless(t *testing.T, version string) shipPart {
	t.Helper()
	return shipPart{name: "meta", body: []byte(`{"version":"` + version + `","kind":"binary","stateless":true}`)}
}

// TestManagedGrowthCannotCutOffStatelessInstance (#1008): a managed fleet's
// add is the other way a fleet grows. With one active box and an unlabelled
// instance whose channel runs a stateless build, the add is refused before
// anything is reserved; with the record labelled, it is reserved.
func TestManagedGrowthCannotCutOffStatelessInstance(t *testing.T) {
	for _, labelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("labelled=%v", labelled), func(t *testing.T) {
			s := managedAPIFixture(t)
			ctx := context.Background()
			managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 1)))
			// The create has run its course; an add may be asked.
			s.store.db.Exec(`UPDATE managed_ops SET state='failed',error='managed_preparation_failed'`)
			reg, err := registry.Open(s.cfg.Registry)
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			if err := reg.AddManagedFleetBox(registry.FleetBox{Fleet: "production", Label: "m-1", TokenHash: strings.Repeat("a", 64), Status: "active", AddedAt: time.Now().Unix()}, time.Now().Unix()); err != nil {
				t.Fatal(err)
			}
			pub, priv, _ := ed25519.GenerateKey(rand.Reader)
			s.cfg.ReleasePub = pub
			if _, err := s.store.CreateAppIn(42, "shop", "owner@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			m := release.Manifest{Schema: 1, Kind: "binary", App: "shop", Version: "v1", Stateless: true, Artifacts: map[string]release.Artifact{"linux-amd64": {File: "app"}}}
			if err := release.Ship(ctx, s.cfg.Releases, "abc", m, map[string][]byte{"linux-amd64": []byte("app")}); err != nil {
				t.Fatal(err)
			}
			if err := release.Promote(ctx, s.cfg.Releases, priv, "abc", "shop", "edge", "v1"); err != nil {
				t.Fatal(err)
			}
			rec := provision.Record{Schema: 1, Host: "a.example.com", Slug: "a", App: "shop", Account: "abc", Region: "fleet/production", Channel: "edge", CreatedAt: time.Now().UTC()}
			if labelled {
				rec.FleetBox = "m-1"
			}
			if err := provision.CreateRecord(ctx, s.cfg.Releases, rec); err != nil {
				t.Fatal(err)
			}
			w := managedAPICall(s, "add", "abc", "production", `{"boxes":1,"request_id":"bbbbbbbbbbbbbbbbbbbbbb"}`)
			var adds int
			s.store.db.QueryRow(`SELECT count(*) FROM managed_ops WHERE kind='add'`).Scan(&adds)
			want := fmt.Sprintf(copiesUnlabelledGrowth, "a.example.com", "production")
			if labelled {
				if w.Code >= 300 || adds != 1 {
					t.Fatalf("labelled control: %d %s, add ops %d", w.Code, w.Body, adds)
				}
				return
			}
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), want) || adds != 0 {
				t.Fatalf("unlabelled: %d %s, add ops %d, want 409 %q and nothing reserved", w.Code, w.Body, adds, want)
			}
		})
	}
}
