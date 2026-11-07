package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The world of TestFailedAliasReadIsIncompleteEvidence: app shop of the ops
// account, an instance at home (named ie) and one in uk, a box serving
// each, and the console over the same deployment store.
const (
	arHost = "shop.example.com"
	arIE   = "shop-ie.example.net"
	arUK   = "shop-uk.example.net"
	arAddr = "owner@example.com"
)

// arBox is one box: its own registry, as its agent opens it, and the
// identity its edges file publishes.
type arBox struct {
	name, placement, eip string
	path                 string
	reg                  *registry.Registry
}

// arWorld is the deployment store, the console's doors over it and the
// two boxes.
type arWorld struct {
	t           *testing.T
	s           release.Store
	base, token string
	annie       *arBox
	betty       *arBox
}

func newAliasReadWorld(t *testing.T) *arWorld {
	t.Helper()
	ctx := context.Background()
	t.Setenv("CARLOS_HOST_CLAIM", "")
	s := release.NewDirStore(t.TempDir())

	// The console, built as the offline move's end-to-end world builds it
	// (movesoffline_e2e_test.go): the real server over the deployment
	// store, an owner of the ops account holding app shop, a CLI token.
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	relPriv, err := release.ParseSigningKey(seed, "test")
	if err != nil {
		t.Fatal(err)
	}
	relPub, err := release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cst, err := console.Open(filepath.Join(dir, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	if srv, err = console.NewServer(console.Config{Origin: ts.URL, Keymail: "http://keymail.invalid",
		Registry: filepath.Join(dir, "registry.db"), Releases: s, ReleasePub: relPub, Key: relPriv, AppScheme: "http",
		HomeRegion: "ie"}, cst); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := cst.AddMember(console.OpsAccountID, arAddr, console.RoleOwner, now); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, "shop", arAddr, now); err != nil {
		t.Fatal(err)
	}
	userCode, deviceCode, err := cst.NewCLIAuth("owner@laptop", "127.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := cst.ApproveCLIAuth(userCode, arAddr, now); err != nil {
		t.Fatal(err)
	}
	_, token, _, err := cst.PollCLIAuth(deviceCode, now)
	if err != nil || token == "" {
		t.Fatalf("no CLI token: %v", err)
	}

	// The deployment: the ops account's manifest, shop's, and its two
	// instance records.
	acct := release.OpsAccount
	manifest, err := json.Marshal(map[string]any{"id": console.OpsAccountID, "sqid": acct, "name": "ops", "created_at": now})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, domains.AccountManifestKey(acct), manifest, ""); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, s, acct, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "example.net"}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct{ host, region string }{{arIE, ""}, {arUK, "uk"}} {
		if err := provision.CreateRecord(ctx, s, provision.Record{Schema: 1, Host: r.host, Slug: strings.SplitN(r.host, ".", 2)[0],
			App: "shop", Account: acct, Region: r.region, Channel: "stable", CreatedAt: now.UTC(), CreatedBy: arAddr}); err != nil {
			t.Fatal(err)
		}
	}

	w := &arWorld{t: t, s: s, base: ts.URL + "/api/cli/apps/" + acct + "/shop/domains/", token: token}
	w.annie = w.box("annie", "", "203.0.113.10", arIE)
	w.betty = w.box("betty", "uk", "203.0.113.20", arUK)
	return w
}

// box opens a box's registry with its instance's route, ready, and
// publishes its edges file through the production writer.
func (w *arWorld) box(name, placement, eip, serves string) *arBox {
	w.t.Helper()
	b := &arBox{name: name, placement: placement, eip: eip, path: filepath.Join(w.t.TempDir(), "registry.db")}
	reg, err := registry.Open(b.path)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { reg.Close() })
	b.reg = reg
	if err := reg.Upsert(registry.Route{Host: serves, Kind: "instance", Socket: "/run/carlos/" + serves + ".sock",
		Status: "ready", Account: release.OpsAccount, App: "shop", Region: placement}); err != nil {
		w.t.Fatal(err)
	}
	if err := reg.SetProvisioned(serves, true); err != nil {
		w.t.Fatal(err)
	}
	var last []byte
	if err := edgesFileWrite(context.Background(), w.s, reg, edgesFile{Box: name, Region: "eu-west-1", Placement: placement, ServesSharedPool: true}, eip, &last, false); err != nil {
		w.t.Fatal(err)
	}
	return b
}

// tick is the box's status loop once: the real statusTick, its heartbeat
// naming a release at the regional floor.
func (w *arWorld) tick(b *arBox) {
	w.t.Helper()
	p := status.Probes{MachineID: b.name, Release: "v" + release.RegionalDomainsFloor.String()}
	if err := statusTick(context.Background(), w.s, b.reg, p, false, b.name); err != nil {
		w.t.Fatal(err)
	}
}

// breakAliasRead makes the box's alias read fail, every other read still
// working, by renaming the table through a second handle on the file; the
// row it holds survives for restoreAliasRead.
func (w *arWorld) breakAliasRead(b *arBox) { w.renameAliases(b, "route_aliases", "route_aliases_away") }

func (w *arWorld) restoreAliasRead(b *arBox) {
	w.renameAliases(b, "route_aliases_away", "route_aliases")
}

func (w *arWorld) renameAliases(b *arBox, from, to string) {
	w.t.Helper()
	db, err := sql.Open("sqlite", b.path)
	if err != nil {
		w.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		w.t.Fatal(err)
	}
	if _, err := db.Exec("ALTER TABLE " + from + " RENAME TO " + to); err != nil {
		w.t.Fatal(err)
	}
}

// heartbeat is the box's latest heartbeat as stored.
func (w *arWorld) heartbeat(b *arBox) (raw []byte, box status.Box) {
	w.t.Helper()
	raw, _, err := w.s.Get(context.Background(), "status/boxes/"+b.name+".json")
	if err != nil {
		w.t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &box); err != nil {
		w.t.Fatal(err)
	}
	return raw, box
}

// do is one request to the console's domain doors for shop.
func (w *arWorld) do(method, path, body string) (int, string) {
	w.t.Helper()
	req, err := http.NewRequest(method, w.base+path, strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+w.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

// put is the regional PUT of arHost: ie and uk.
func (w *arWorld) put() (int, string) {
	w.t.Helper()
	return w.do(http.MethodPut, arHost+"/placements",
		`{"placements":[{"region":"ie","host":"`+arIE+`"},{"region":"uk","host":"`+arUK+`"}]}`)
}

// requireNoClaim fails unless no claim object exists for arHost.
func (w *arWorld) requireNoClaim(what string) {
	w.t.Helper()
	if _, _, err := w.s.Get(context.Background(), domains.ClaimKey(arHost)); !errors.Is(err, os.ErrNotExist) {
		w.t.Fatalf("%s: claim %s: %v, want none written", what, arHost, err)
	}
}

// reasons is the placements GET's (ready, reason) per region.
func (w *arWorld) reasons(what string) map[string]string {
	w.t.Helper()
	code, out := w.do(http.MethodGet, arHost+"/placements", "")
	if code != http.StatusOK {
		w.t.Fatalf("%s: GET = %d %s", what, code, out)
	}
	var got struct {
		Mode       string `json:"mode"`
		Placements []struct {
			Region string `json:"region"`
			Ready  bool   `json:"ready"`
			Reason string `json:"reason"`
		} `json:"placements"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.Mode != "regional" || len(got.Placements) != 2 {
		w.t.Fatalf("%s: GET = %s (%v), want the regional view of two regions", what, out, err)
	}
	r := map[string]string{}
	for _, p := range got.Placements {
		if p.Ready {
			r[p.Region] = "ready"
		} else {
			r[p.Region] = p.Reason
		}
	}
	return r
}

func (w *arWorld) requireReasons(what, want string) {
	w.t.Helper()
	if got := w.reasons(what); got["ie"] != want || got["uk"] != want {
		w.t.Fatalf("%s: GET = %v, want %q in ie and uk", what, got, want)
	}
}

// TestFailedAliasReadIsIncompleteEvidence (W13, #447 ruling 5a), through the
// real statusTick, CollectBox, heartbeat store, production edges writer and
// console server. Box betty, current, holds a retained route_aliases row for
// shop.example.com whose DNS status is not pointing, so its edges file
// leaves it out; with its alias read failing its heartbeat names a current
// release and has no aliases_read. Nothing else can see the row:
//
//  1. the regional PUT answers 503 and writes nothing;
//  2. with the read healthy, the same PUT 409s on the row the heartbeat lists;
//  3. with the claim written directly and the read failing again, a
//     heartbeat after created_at: the GET says evidence-incomplete in every
//     region, never ready;
//  4. the row gone and the read healthy, both regions are ready (the
//     control: step 3's boxes do serve);
//  5. a heartbeat decoded from a pre-field binary's JSON (no key at all) is
//     judged as a failed read: the GET says evidence-incomplete and an
//     update PUT answers 503.
//
// Mutation check (recorded in the task report): with the barrier
// (regionalReadyRefusal) ignoring aliases_read, step 1's PUT writes the
// claim.
func TestFailedAliasReadIsIncompleteEvidence(t *testing.T) {
	w := newAliasReadWorld(t)
	if err := w.betty.reg.UpsertAlias(registry.RouteAlias{Alias: arHost, Host: arUK, Account: release.OpsAccount, App: "shop",
		DNSStatus: "elsewhere", CreatedAt: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
	// Republished with the row in place: not pointing, so withheld.
	var last []byte
	if err := edgesFileWrite(context.Background(), w.s, w.betty.reg, edgesFile{Box: "betty", Region: "eu-west-1", Placement: "uk", ServesSharedPool: true}, w.betty.eip, &last, false); err != nil {
		t.Fatal(err)
	}
	if raw, _, err := w.s.Get(context.Background(), edgesFileKey("betty")); err != nil || strings.Contains(string(raw), `"`+arHost+`"`) {
		t.Fatalf("betty's edges file = %s (%v), want the alias withheld", raw, err)
	}

	// 1. The read fails: a current release, no aliases_read, no rows.
	w.tick(w.annie)
	w.breakAliasRead(w.betty)
	w.tick(w.betty)
	raw, hb := w.heartbeat(w.betty)
	if hb.Metrics == nil || hb.Metrics.Release == "" || hb.Metrics.AliasesRead || len(hb.Metrics.Aliases) != 0 ||
		strings.Contains(string(raw), "aliases_read") {
		t.Fatalf("betty's heartbeat = %s, want a current release, no aliases_read and no alias rows", raw)
	}
	if code, out := w.put(); code != http.StatusServiceUnavailable {
		t.Fatalf("PUT with betty's alias read failing = %d %s, want 503", code, out)
	}
	w.requireNoClaim("the PUT with the read failing")

	// 2. The read healthy: the heartbeat lists the row, and the PUT refuses.
	w.restoreAliasRead(w.betty)
	w.tick(w.betty)
	if _, hb := w.heartbeat(w.betty); hb.Metrics == nil || !hb.Metrics.AliasesRead {
		t.Fatalf("betty's healthy heartbeat = %+v, want aliases_read", hb.Metrics)
	} else if _, listed := hb.Metrics.Aliases[arHost]; !listed {
		t.Fatalf("betty's healthy heartbeat lists %v, want %s", hb.Metrics.Aliases, arHost)
	}
	if code, out := w.put(); code != http.StatusConflict {
		t.Fatalf("PUT with the row listed = %d %s, want 409", code, out)
	}
	w.requireNoClaim("the PUT with the row listed")

	// 3. The claim written directly; betty still holds the row, its read
	// failing, and both boxes report after created_at.
	claim := domains.Claim{Host: arHost, Account: release.OpsAccount, App: "shop", Route: arIE,
		CreatedAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), CreatedBy: arAddr,
		Placements: []domains.Placement{{Region: "", Host: arIE}, {Region: "uk", Host: arUK}}}
	if changed, err := domains.SetClaimPlacements(context.Background(), w.s, claim, nil, ""); err != nil || !changed {
		t.Fatalf("SetClaimPlacements: changed=%v err=%v", changed, err)
	}
	w.breakAliasRead(w.betty)
	w.tick(w.annie)
	w.tick(w.betty)
	w.requireReasons("betty's read failing", "evidence-incomplete")

	// 4. The control: the row gone and the read healthy, both are ready.
	w.restoreAliasRead(w.betty)
	if err := w.betty.reg.DeleteAlias(arHost); err != nil {
		t.Fatal(err)
	}
	w.tick(w.betty)
	w.requireReasons("betty healthy, no row", "ready")

	// 5. A pre-field binary's heartbeat: the same body with no key.
	raw, _ = w.heartbeat(w.betty)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	metrics, _ := doc["metrics"].(map[string]any)
	if metrics["aliases_read"] != true {
		t.Fatalf("betty's heartbeat = %s, want aliases_read true before it is removed", raw)
	}
	delete(metrics, "aliases_read")
	old, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	_, etag, err := w.s.Get(context.Background(), "status/boxes/betty.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Put(context.Background(), "status/boxes/betty.json", old, etag); err != nil {
		t.Fatal(err)
	}
	w.requireReasons("a pre-field heartbeat", "evidence-incomplete")
	before, _, err := w.s.Get(context.Background(), domains.ClaimKey(arHost))
	if err != nil {
		t.Fatal(err)
	}
	if code, out := w.do(http.MethodPut, arHost+"/placements", `{"placements":[{"region":"ie","host":"`+arIE+`"}]}`); code != http.StatusServiceUnavailable {
		t.Fatalf("update PUT with a pre-field heartbeat = %d %s, want 503", code, out)
	}
	if after, _, err := w.s.Get(context.Background(), domains.ClaimKey(arHost)); err != nil || string(after) != string(before) {
		t.Fatalf("the claim changed under a refused update: %s (%v), was %s", after, err, before)
	}
}
