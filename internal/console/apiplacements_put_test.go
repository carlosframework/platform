package console

// The placements PUT (apiplacements.go, #447 Task 7, spec §6.2): the only
// way into regional mode. Every test goes through the real console server,
// the real claim writer, real heartbeats (status.WriteBox), real instance
// records (provision.CreateRecord) and edges files in the shape a box
// publishes them.
//
// newRegionalWorld is the shared world (Tasks 8 and 9 reuse it): see its
// comment for what it holds.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/svcrole"
)

// The world's two bound instances (the same names Task 3's helpers use).
const (
	rdIE   = rdHomeHost // shop-ie.example.net, the home region, named "ie"
	rdUK   = rdUKHost   // shop-uk.example.net, uk
	rdHost = "shop.example.com"
)

// regionalWorld is the placements PUT's test world: a console whose ops
// account (fx.sqid) holds app shop, the home region named "ie", two
// instance records of shop (rdIE at home, rdUK in uk), and two fresh boxes
// at the regional floor, each with a heartbeat that says aliases_read and
// an edges file carrying its eip, placement and hosts: annie (home) serving
// rdIE and betty (uk) serving rdUK. Tests change a box with putBox.
type regionalWorld struct {
	fx    *consoleFixture
	token string
	reg   *registry.Registry
}

// regionalBox is one box of the world: its heartbeat and its edges file.
type regionalBox struct {
	Label, Placement, EIP string
	// Hosts is the edges file's hosts block.
	Hosts map[string]edgesfile.Host
	// Release is the heartbeat's metrics.release; At its generated_at.
	Release string
	At      time.Time
	// AliasesRead and Aliases are the heartbeat's alias read and rows.
	AliasesRead bool
	Aliases     map[string]status.AliasReading
	// NoMetrics writes a heartbeat with no metrics object; NoEdges writes
	// no edges file.
	NoMetrics, NoEdges bool
	// Channel is the heartbeat's metrics.system_channel ("" follows stable).
	Channel string
}

// rdBox is a fresh box at the floor whose alias read succeeded, publishing
// each of serves under home.
func rdBox(label, placement, eip string, serves ...string) regionalBox {
	hosts := map[string]edgesfile.Host{}
	for _, h := range serves {
		hosts[h] = edgesfile.Host{Role: edgesfile.RoleHome}
	}
	return regionalBox{Label: label, Placement: placement, EIP: eip, Hosts: hosts,
		Release: rdFloor(), At: time.Now(), AliasesRead: true}
}

// rdFloor is the regional floor as a release tag.
func rdFloor() string { return "v" + release.RegionalDomainsFloor.String() }

func newRegionalWorld(t *testing.T, code string) *regionalWorld {
	t.Helper()
	fx, token, reg := rootfsDoorWorldToken(t, code)
	fx.srv.cfg.HomeRegion = "ie"
	w := &regionalWorld{fx: fx, token: token, reg: reg}
	w.putRecord(t, fx.sqid, "shop", rdIE, "", nil)
	w.putRecord(t, fx.sqid, "shop", rdUK, "uk", nil)
	w.putBox(t, rdBox("annie", "", "203.0.113.10", rdIE))
	w.putBox(t, rdBox("betty", "uk", "203.0.113.20", rdUK))
	return w
}

// putBox writes b's heartbeat and, unless NoEdges, its edges file.
func (w *regionalWorld) putBox(t *testing.T, b regionalBox) {
	t.Helper()
	hb := status.Box{GeneratedAt: b.At, Label: b.Label, Region: "eu-west-1"}
	if !b.NoMetrics {
		hb.Metrics = &status.BoxMetrics{Release: b.Release, AliasesRead: b.AliasesRead, Aliases: b.Aliases, SystemChannel: b.Channel}
	}
	if err := status.WriteBox(context.Background(), w.fx.rel, hb); err != nil {
		t.Fatal(err)
	}
	if b.NoEdges {
		return
	}
	body, err := json.Marshal(map[string]any{"v": 1, "box": b.Label, "eip": b.EIP, "region": "eu-west-1",
		"placement": b.Placement, "hosts": b.Hosts})
	if err != nil {
		t.Fatal(err)
	}
	putFixtureObject(t, w.fx.rel, edgesfile.Key(b.Label), body)
}

// putRecord writes an instance record of acct/app at host in region, after
// mod edits it.
func (w *regionalWorld) putRecord(t *testing.T, acct, app, host, region string, mod func(*provision.Record)) {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: app, Account: acct,
		Region: region, Channel: "stable", CreatedAt: time.Now().UTC(), CreatedBy: "paul@keymail.dev"}
	if mod != nil {
		mod(&rec)
	}
	if err := provision.CreateRecord(context.Background(), w.fx.rel, rec); err != nil {
		t.Fatal(err)
	}
}

// putAccount writes another account's manifest, so the record walk knows
// it, and returns its sqid.
func (w *regionalWorld) putAccount(t *testing.T, id int64) string {
	t.Helper()
	sqid := domains.Sqid(id)
	body, err := json.Marshal(domains.AccountManifest{ID: id, Sqid: sqid, Name: "other", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	putFixtureObject(t, w.fx.rel, domains.AccountManifestKey(sqid), body)
	return sqid
}

// rdSet is a PUT body binding each "region=host" pair, in order.
func rdSet(pairs ...string) placementsPutBody {
	var b placementsPutBody
	for _, p := range pairs {
		region, host, _ := strings.Cut(p, "=")
		b.Placements = append(b.Placements, placementIn{Region: region, Host: host})
	}
	return b
}

// rdBoth is the world's whole set: ie and uk.
func rdBoth() placementsPutBody { return rdSet("ie="+rdIE, "uk="+rdUK) }

// put sends the placements PUT for host with body as the world's owner.
func (w *regionalWorld) put(t *testing.T, host string, body placementsPutBody) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	code, _, out := rawReq(t, http.MethodPut, placementsURL(w.fx, "shop", host), w.token, string(raw))
	return code, out
}

// mustPut is put, failing unless the answer is 200.
func (w *regionalWorld) mustPut(t *testing.T, host string, body placementsPutBody) {
	t.Helper()
	if code, out := w.put(t, host, body); code != http.StatusOK {
		t.Fatalf("PUT %s = %d %s, want 200", host, code, out)
	}
}

// claim is host's stored claim, failing if there is none.
func (w *regionalWorld) claim(t *testing.T, host string) *domains.Claim {
	t.Helper()
	c, err := domains.GetClaim(context.Background(), w.fx.rel, host)
	if err != nil {
		t.Fatalf("claim %s: %v", host, err)
	}
	return c
}

// requireNoClaim fails unless host has no claim object at all.
func (w *regionalWorld) requireNoClaim(t *testing.T, host, what string) {
	t.Helper()
	if _, _, err := w.fx.rel.Get(context.Background(), domains.ClaimKey(host)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: claim %s: %v, want none written", what, host, err)
	}
}

// requireRefusal fails unless code and out are status and the JSON error msg.
func requireRefusal(t *testing.T, what string, code int, out string, status int, msg string) {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal([]byte(out), &e)
	if code != status || e.Error != msg {
		t.Fatalf("%s = %d %s, want %d %q", what, code, out, status, msg)
	}
}

// rdStore wraps the console's store: it records Gets and Puts, and can fail
// a Get or a List by key, or run a hook before a Put.
type rdStore struct {
	release.Store
	mu        sync.Mutex
	gets      []string
	puts      []string
	failGet   map[string]bool
	failList  map[string]bool
	beforeGet func(key string)
	beforePut func(key string)
}

func newRDStore(s release.Store) *rdStore {
	return &rdStore{Store: s, failGet: map[string]bool{}, failList: map[string]bool{}}
}

func (s *rdStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.gets = append(s.gets, key)
	fail := s.failGet[key]
	hook := s.beforeGet
	s.mu.Unlock()
	if hook != nil {
		hook(key)
	}
	if fail {
		return nil, "", errors.New("rdStore: get refused")
	}
	return s.Store.Get(ctx, key)
}

func (s *rdStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	fail := s.failList[prefix]
	s.mu.Unlock()
	if fail {
		return nil, errors.New("rdStore: list refused")
	}
	return s.Store.List(ctx, prefix)
}

func (s *rdStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	s.mu.Lock()
	s.puts = append(s.puts, key)
	hook := s.beforePut
	s.mu.Unlock()
	if hook != nil {
		hook(key)
	}
	return s.Store.Put(ctx, key, body, etag)
}

func (s *rdStore) got(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.gets, key)
}

func (s *rdStore) put(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.puts, key)
}

// wrap puts an rdStore in front of the world's console.
func (w *regionalWorld) wrap() *rdStore {
	st := newRDStore(w.fx.rel)
	w.fx.srv.cfg.Releases = st
	return st
}

// The happy path the other tests depart from: a PUT creates a schema-2
// claim, Route the first binding in body order, and answers the GET body.
func TestPlacementsPutCreates(t *testing.T) {
	w := newRegionalWorld(t, "code-rdput-create")
	code, out := w.put(t, rdHost, rdSet("uk="+rdUK, "ie="+rdIE))
	if code != http.StatusOK {
		t.Fatalf("PUT = %d %s, want 200", code, out)
	}
	var got placementsResp
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.Host != rdHost || got.Route != rdUK {
		t.Fatalf("answer = %s (%v), want the GET body for %s, route %s", out, err, rdHost, rdUK)
	}
	c := w.claim(t, rdHost)
	want := []domains.Placement{{Region: "", Host: rdIE}, {Region: "uk", Host: rdUK}}
	if c.Schema != 2 || !c.Regional() || !slices.Equal(c.Placements, want) || c.Route != rdUK ||
		c.Account != w.fx.sqid || c.App != "shop" || c.CreatedBy == "" || c.CreatedAt == "" ||
		c.Wildcard || c.Catchall || c.Pending {
		t.Fatalf("claim = %+v, want schema 2, %v, route %s, no capabilities", c, want, rdUK)
	}
	if got := serial(t, w.fx); got != 1 {
		t.Fatalf("serial = %d, want 1", got)
	}
	if got := eventsOf(t, w.fx.st, "shop", "domain-placements"); got != 1 {
		t.Fatalf("domain-placements rows = %d, want 1", got)
	}
}

// TestPlacementsPutTargetRefusals (W5): a binding must name an instance
// record of this app in that region that can carry a regional name. Every
// way it does not answers RD-20, and a host nobody holds answers the same
// bytes as another account's or another app's instance.
func TestPlacementsPutTargetRefusals(t *testing.T) {
	w := newRegionalWorld(t, "code-rdput-targets")
	const de = "shop-de.example.net"
	unknownCode, unknown := w.put(t, rdHost, rdSet("ie="+rdIE, "de="+de))
	requireRefusal(t, "an unknown host", unknownCode, unknown, http.StatusBadRequest, placementsNotInstanceMsg(de, "de"))
	other := w.putAccount(t, 77)
	w.putRecord(t, other, "blog", de, "de", nil)
	if code, out := w.put(t, rdHost, rdSet("ie="+rdIE, "de="+de)); code != unknownCode || out != unknown {
		t.Fatalf("another account's instance = %d %s, want the unknown host's %d %s", code, out, unknownCode, unknown)
	}
	w.putRecord(t, w.fx.sqid, "blog", de, "de", nil)
	if code, out := w.put(t, rdHost, rdSet("ie="+rdIE, "de="+de)); code != unknownCode || out != unknown {
		t.Fatalf("another app's instance = %d %s, want the unknown host's %d %s", code, out, unknownCode, unknown)
	}

	w.putRecord(t, w.fx.sqid, "shop", "shop-r.example.net", "uk", func(r *provision.Record) { r.Role = "replica" })
	w.putRecord(t, w.fx.sqid, "shop", "shop-f.example.net", "fleet/home", nil)
	w.putRecord(t, w.fx.sqid, "shop", "shop-s.example.net", "uk", func(r *provision.Record) { r.Kind = "static" })
	w.putRecord(t, w.fx.sqid, "shop", "shop-v.example.net", "uk", func(r *provision.Record) { r.Kind = "service" })
	// TCP-backed instances (a legacy Addr, and Addrs): no derived socket, so
	// RegionalTarget could never serve them (T7+T8 R1 P2-1).
	w.putRecord(t, w.fx.sqid, "shop", "shop-a.example.net", "uk", func(r *provision.Record) { r.Addr = "127.0.0.1:8080" })
	w.putRecord(t, w.fx.sqid, "shop", "shop-m.example.net", "uk", func(r *provision.Record) { r.Addrs = []string{"127.0.0.1:8080", "127.0.0.1:8081"} })
	for _, c := range []struct{ what, region, host string }{
		{"a region mismatch", "uk", rdIE},
		{"a replica", "uk", "shop-r.example.net"},
		{"a fleet-placed instance", "fleet/home", "shop-f.example.net"},
		{"a static site", "uk", "shop-s.example.net"},
		{"a service", "uk", "shop-v.example.net"},
		{"a legacy Addr upstream", "uk", "shop-a.example.net"},
		{"an Addrs upstream set", "uk", "shop-m.example.net"},
		{"a sidecar", "uk", "bot.sidecar.internal"},
		{"not a hostname", "uk", "not a host"},
	} {
		code, out := w.put(t, rdHost, rdSet(c.region+"="+c.host))
		requireRefusal(t, c.what, code, out, http.StatusBadRequest, placementsNotInstanceMsg(c.host, c.region))
	}

	w.fx.srv.cfg.DenyDomains = []string{"denied.test"}
	code, out := w.put(t, "shop.denied.test", rdBoth())
	requireRefusal(t, "a platform hostname", code, out, http.StatusBadRequest, "that hostname is platform-managed")
	w.requireNoClaim(t, "shop.denied.test", "a platform hostname")

	// A service credential never reaches the handler: the door is closed to
	// every role (cliRoute's gate, before apiPerson's inner wall).
	svc := serviceToken(t, w.fx.st, OpsAccountID, "ci", "shop", svcrole.Publish)
	raw, _ := json.Marshal(rdBoth())
	code, _, out = rawReq(t, http.MethodPut, placementsURL(w.fx, "shop", rdHost), svc, string(raw))
	if code != http.StatusForbidden || !strings.Contains(out, "closed to service credentials") {
		t.Fatalf("a service credential = %d %s, want the closed-door 403", code, out)
	}

	// The shelved host-claim mode: RD-25.
	w.fx.srv.cfg.HostClaim = true
	code, out = w.put(t, rdHost, rdBoth())
	requireRefusal(t, "a host-claim console", code, out, http.StatusConflict, placementsHostClaimMsg)
	w.fx.srv.cfg.HostClaim = false

	w.requireNoClaim(t, rdHost, "every refusal")
	if got := serial(t, w.fx); got != 0 {
		t.Fatalf("serial = %d after refusals only, want 0", got)
	}
}

// TestPlacementsPutClaimStates (W5): the claim rule. No claim, the caller's
// own pending claim and another owner's reservation this caller may take
// are created fresh; the caller's own verified ordinary claim is RD-21;
// another owner's verified claim is the neutral 409; and with proof on and
// no TXT record nothing is written and the answer carries the record.
func TestPlacementsPutClaimStates(t *testing.T) {
	w := newRegionalWorld(t, "code-rdput-states")
	ctx := context.Background()

	w.mustPut(t, rdHost, rdBoth())
	if raw, _, err := w.fx.rel.Get(ctx, domains.ClaimKey(rdHost)); err != nil || strings.Contains(string(raw), "pending") {
		t.Fatalf("created claim %s (%v): want no pending field", raw, err)
	}

	// The caller's own pending claim, carrying every field a claim can.
	const pend = "pend.example.com"
	pendBody, _ := json.Marshal(domains.Claim{Schema: 1, Host: pend, Account: w.fx.sqid, App: "shop",
		Route: "elsewhere.example.net", CreatedAt: "2026-01-01T00:00:00Z", CreatedBy: "old@example.com",
		Wildcard: true, Catchall: true, Paths: map[string]string{"blog": "blog.example.net"},
		Pending: true, PendingUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	putFixtureObject(t, w.fx.rel, domains.ClaimKey(pend), pendBody)
	w.mustPut(t, pend, rdBoth())
	c := w.claim(t, pend)
	if c.Pending || c.PendingUntil != "" || c.Route != rdIE || c.CreatedAt == "2026-01-01T00:00:00Z" ||
		c.CreatedBy == "old@example.com" || c.Wildcard || c.Catchall || len(c.Paths) != 0 || !c.Regional() {
		t.Fatalf("replaced pending claim = %+v, want a fresh regional body", c)
	}

	// The caller's own verified ordinary claims: an alias and a first route.
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", "alias.example.com", rdIE)
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", "first.example.com", "")
	for _, h := range []string{"alias.example.com", "first.example.com"} {
		raw, etag := regionalClaimBytes(t, w.fx.rel, h)
		code, out := w.put(t, h, rdBoth())
		requireRefusal(t, "own verified "+h, code, out, http.StatusConflict, placementsOrdinaryMsg(h))
		requireClaimUnchanged(t, w.fx.rel, h, raw, etag, "own verified "+h)
	}

	// Another owner's verified claim.
	attachShopClaim(t, w.fx, "zzz", "blog", "theirs.example.com", "theirs.example.net")
	raw, etag := regionalClaimBytes(t, w.fx.rel, "theirs.example.com")
	code, out := w.put(t, "theirs.example.com", rdBoth())
	requireRefusal(t, "another owner's verified claim", code, out, http.StatusConflict, hostUnavailableMsg)
	requireClaimUnchanged(t, w.fx.rel, "theirs.example.com", raw, etag, "another owner's verified claim")

	// Proof on, no TXT: 409 with the verify record, nothing written.
	w.fx.srv.cfg.DomainProof = true
	lookups := 0
	w.fx.srv.lookupTXT = noTXT(&lookups)
	const proof = "proof.example.com"
	code, out = w.put(t, proof, rdBoth())
	var ans proofAttachResp
	if err := json.Unmarshal([]byte(out), &ans); err != nil || code != http.StatusConflict ||
		ans.Verified == nil || *ans.Verified || ans.Verify.Type != "TXT" || ans.Verify.Name != domains.ChallengeName(proof) ||
		ans.Verify.Value != domains.ChallengeToken(w.fx.srv.challengeDeployment(), w.fx.sqid, proof) {
		t.Fatalf("unproven create = %d %s, want 409 carrying the verify record", code, out)
	}
	w.requireNoClaim(t, proof, "an unproven create")

	// Another owner's live reservation: unproven, the neutral 409 (one TXT
	// lookup); proven, taken.
	const theirsPending = "reserved.example.com"
	if _, _, _, err := domains.AttachClaimProven(ctx, w.fx.rel, domains.Claim{Host: theirsPending, Account: "zzz",
		App: "blog", Route: "theirs.example.net"}, time.Now(), func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	raw, etag = regionalClaimBytes(t, w.fx.rel, theirsPending)
	lookups = 0
	code, out = w.put(t, theirsPending, rdBoth())
	requireRefusal(t, "another owner's live reservation, unproven", code, out, http.StatusConflict, hostUnavailableMsg)
	requireClaimUnchanged(t, w.fx.rel, theirsPending, raw, etag, "another owner's live reservation")
	if lookups != 1 {
		t.Fatalf("TXT lookups = %d, want 1", lookups)
	}
	w.fx.srv.lookupTXT = txtFor(w.fx.srv, w.fx.sqid, theirsPending)
	w.mustPut(t, theirsPending, rdBoth())
	if c := w.claim(t, theirsPending); c.Account != w.fx.sqid || !c.Regional() {
		t.Fatalf("taken reservation = %+v, want the caller's regional claim", c)
	}
}

// TestPlacementsPutEvidenceRefusals (W5): the never-served and collision
// evidence, with no owner exemption, and the incomplete-evidence 503s.
func TestPlacementsPutEvidenceRefusals(t *testing.T) {
	t.Run("a real route at the host or its star, on an update", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-ev-route")
		w.mustPut(t, rdHost, rdBoth())
		raw, etag := regionalClaimBytes(t, w.fx.rel, rdHost)
		for _, key := range []string{rdHost, "*." + rdHost} {
			w.putBox(t, rdBox("betty", "uk", "203.0.113.20", rdUK, key))
			code, out := w.put(t, rdHost, rdSet("ie="+rdIE))
			requireRefusal(t, "betty publishing "+key, code, out, http.StatusConflict, hostUnavailableMsg)
			requireClaimUnchanged(t, w.fx.rel, rdHost, raw, etag, "betty publishing "+key)
		}
		// An alias entry under home refuses too: the name has served.
		b := rdBox("betty", "uk", "203.0.113.20", rdUK)
		b.Hosts[rdHost] = edgesfile.Host{Role: edgesfile.RoleHome, Alias: true}
		w.putBox(t, b)
		code, out := w.put(t, rdHost, rdSet("ie="+rdIE))
		requireRefusal(t, "an alias entry", code, out, http.StatusConflict, hostUnavailableMsg)
		requireClaimUnchanged(t, w.fx.rel, rdHost, raw, etag, "an alias entry")
	})
	t.Run("alias rows in a heartbeat", func(t *testing.T) {
		for _, key := range []string{rdHost, "*." + rdHost, "*.example.com"} {
			w := newRegionalWorld(t, "code-rdput-ev-rows")
			b := rdBox("annie", "", "203.0.113.10", rdIE)
			b.Aliases = map[string]status.AliasReading{key: {Route: rdIE}}
			w.putBox(t, b)
			code, out := w.put(t, rdHost, rdBoth())
			requireRefusal(t, "a heartbeat listing "+key, code, out, http.StatusConflict, hostUnavailableMsg)
			w.requireNoClaim(t, rdHost, "a heartbeat listing "+key)
		}
	})
	t.Run("a pending operation on the host", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-ev-pending")
		if err := w.fx.st.BeginAllocation(Allocation{OpID: "op-a", Account: w.fx.sqid, App: "shop", Host: rdHost,
			Incarnation: 1, Body: []byte(`{"app":"shop"}`), PredecessorETag: `"p"`, StaleETag: `"s"`,
			AppLifetime: "00112233aabbccdd"}); err != nil {
			t.Fatal(err)
		}
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "a pending allocation", code, out, http.StatusConflict, hostUnavailableMsg)
		w.requireNoClaim(t, rdHost, "a pending allocation")
	})
	t.Run("a pending-operation read that fails", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-ev-pendread")
		if _, err := w.fx.st.db.Exec(`ALTER TABLE record_migrations RENAME TO record_migrations_gone`); err != nil {
			t.Fatal(err)
		}
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "a failed pending read", code, out, http.StatusServiceUnavailable, placementsUnreadableMsg)
		w.requireNoClaim(t, rdHost, "a failed pending read")
	})
	for _, c := range []struct {
		what  string
		spoil func(t *testing.T, w *regionalWorld)
	}{
		{"an edges file that does not read", func(t *testing.T, w *regionalWorld) {
			w.wrap().failGet[edgesfile.Key("betty")] = true
		}},
		{"a heartbeat that does not read", func(t *testing.T, w *regionalWorld) {
			w.wrap().failGet["status/boxes/betty.json"] = true
		}},
		{"a fresh heartbeat with no edges file", func(t *testing.T, w *regionalWorld) {
			b := rdBox("carol", "uk", "203.0.113.30")
			b.NoEdges = true
			w.putBox(t, b)
		}},
		{"a fresh heartbeat with no metrics", func(t *testing.T, w *regionalWorld) {
			b := rdBox("betty", "uk", "203.0.113.20", rdUK)
			b.NoMetrics = true
			w.putBox(t, b)
		}},
		{"no fresh box", func(t *testing.T, w *regionalWorld) {
			for _, label := range []string{"annie", "betty"} {
				b := rdBox(label, "", "203.0.113.10")
				b.At = time.Now().Add(-time.Hour)
				w.putBox(t, b)
			}
		}},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newRegionalWorld(t, "code-rdput-ev-503")
			c.spoil(t, w)
			code, out := w.put(t, rdHost, rdBoth())
			requireRefusal(t, c.what, code, out, http.StatusServiceUnavailable, placementsUnreadableMsg)
			w.requireNoClaim(t, rdHost, c.what)
		})
	}
}

// TestPlacementsPutOverlapRefusals (W5): spec §6.7's table for
// shop.example.com, whose parent example.com can hold a claim.
func TestPlacementsPutOverlapRefusals(t *testing.T) {
	putRaw := func(t *testing.T, w *regionalWorld, host string, c domains.Claim) {
		body, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		putFixtureObject(t, w.fx.rel, domains.ClaimKey(host), body)
	}
	for _, c := range []struct {
		what   string
		status int
		setup  func(t *testing.T, w *regionalWorld)
	}{
		{"a parent claim with catchall", http.StatusConflict, func(t *testing.T, w *regionalWorld) {
			attachShopClaim(t, w.fx, "zzz", "blog", "example.com", "theirs.example.net")
			if _, err := domains.SetClaimCapabilities(context.Background(), w.fx.rel, "example.com", "zzz", "blog", true, true); err != nil {
				t.Fatal(err)
			}
		}},
		{"a parent claim that does not parse", http.StatusConflict, func(t *testing.T, w *regionalWorld) {
			putFixtureObject(t, w.fx.rel, domains.ClaimKey("example.com"), []byte("not json"))
		}},
		{"an instance catch-all on the parent", http.StatusConflict, func(t *testing.T, w *regionalWorld) {
			putRaw(t, w, "*.example.com", domains.Claim{Schema: 1, Host: "*.example.com", Account: "zzz", App: "blog", Instances: true})
		}},
		{"an instance catch-all on the host", http.StatusConflict, func(t *testing.T, w *regionalWorld) {
			putRaw(t, w, "*."+rdHost, domains.Claim{Schema: 1, Host: "*." + rdHost, Account: w.fx.sqid, App: "shop", Instances: true})
		}},
		{"a file publishing *.<parent> as home", http.StatusConflict, func(t *testing.T, w *regionalWorld) {
			w.putBox(t, rdBox("betty", "uk", "203.0.113.20", rdUK, "*.example.com"))
		}},
		{"a heartbeat listing *.<parent>", http.StatusConflict, func(t *testing.T, w *regionalWorld) {
			b := rdBox("betty", "uk", "203.0.113.20", rdUK)
			b.Aliases = map[string]status.AliasReading{"*.example.com": {Route: "x.example.net"}}
			w.putBox(t, b)
		}},
		{"an unreadable parent claim", http.StatusServiceUnavailable, func(t *testing.T, w *regionalWorld) {
			attachShopClaim(t, w.fx, "zzz", "blog", "example.com", "theirs.example.net")
			w.wrap().failGet[domains.ClaimKey("example.com")] = true
		}},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newRegionalWorld(t, "code-rdput-overlap")
			c.setup(t, w)
			msg := hostUnavailableMsg
			if c.status == http.StatusServiceUnavailable {
				msg = placementsUnreadableMsg
			}
			code, out := w.put(t, rdHost, rdBoth())
			requireRefusal(t, c.what, code, out, c.status, msg)
			w.requireNoClaim(t, rdHost, c.what)
		})
	}
	// A parent claim without catchall is no overlap.
	w := newRegionalWorld(t, "code-rdput-overlap-ok")
	attachShopClaim(t, w.fx, "zzz", "blog", "example.com", "theirs.example.net")
	w.mustPut(t, rdHost, rdBoth())
}

// TestPlacementsPutDeclaredOwnership (W5): a committed, unprovisioned record
// at the host (no route, nothing in any file) refuses, whoever holds it,
// and a walk that cannot read an account manifest refuses with 503.
func TestPlacementsPutDeclaredOwnership(t *testing.T) {
	t.Run("another account's record", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-decl-other")
		other := w.putAccount(t, 77)
		w.putRecord(t, other, "blog", rdHost, "", nil)
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "another account's record", code, out, http.StatusConflict, hostUnavailableMsg)
		w.requireNoClaim(t, rdHost, "another account's record")
	})
	t.Run("the caller's own record", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-decl-own")
		w.putRecord(t, w.fx.sqid, "shop", rdHost, "", nil)
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "the caller's own record", code, out, http.StatusConflict, hostUnavailableMsg)
		w.requireNoClaim(t, rdHost, "the caller's own record")
	})
	t.Run("a manifest that does not read", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-decl-503")
		other := w.putAccount(t, 77)
		w.wrap().failGet[domains.AccountManifestKey(other)] = true
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "an unreadable manifest", code, out, http.StatusServiceUnavailable, placementsUnreadableMsg)
		w.requireNoClaim(t, rdHost, "an unreadable manifest")
	})
}

// TestPlacementsPutTwoLabelApex (W5): example.com's parent com can hold no
// claim, so neither GET at com is made; the GET of *.example.com is, and
// anything there refuses.
func TestPlacementsPutTwoLabelApex(t *testing.T) {
	const apex = "example.com"
	w := newRegionalWorld(t, "code-rdput-apex")
	st := w.wrap()
	w.mustPut(t, apex, rdBoth())
	if !st.got(domains.ClaimKey("*." + apex)) {
		t.Fatalf("gets = %v, want domains/*.%s.json read", st.gets, apex)
	}
	for _, k := range []string{domains.ClaimKey("com"), domains.ClaimKey("*.com")} {
		if st.got(k) {
			t.Fatalf("gets = %v, want no read of %s", st.gets, k)
		}
	}

	pending := domains.Claim{Schema: 1, Host: "*." + apex, Account: "zzz", App: "blog", Instances: true,
		Pending: true, PendingUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	pendingBody, _ := json.Marshal(pending)
	verified := pending
	verified.Pending, verified.PendingUntil = false, ""
	verifiedBody, _ := json.Marshal(verified)
	for _, c := range []struct {
		what string
		body []byte
	}{{"a verified catch-all", verifiedBody}, {"a pending catch-all", pendingBody}, {"an object that does not parse", []byte("{")}} {
		w := newRegionalWorld(t, "code-rdput-apex-409")
		putFixtureObject(t, w.fx.rel, domains.ClaimKey("*."+apex), c.body)
		code, out := w.put(t, apex, rdBoth())
		requireRefusal(t, c.what, code, out, http.StatusConflict, hostUnavailableMsg)
		w.requireNoClaim(t, apex, c.what)
	}
	w = newRegionalWorld(t, "code-rdput-apex-503")
	w.wrap().failGet[domains.ClaimKey("*."+apex)] = true
	code, out := w.put(t, apex, rdBoth())
	requireRefusal(t, "a failed GET at *."+apex, code, out, http.StatusServiceUnavailable, placementsUnreadableMsg)
	w.requireNoClaim(t, apex, "a failed GET")
}

// TestPlacementsPutCapabilitiesAtCreation (W5, ruling 6): the body's
// wildcard and catchall are written on create, through the attach door's
// enabling gate, and any later change is refused.
func TestPlacementsPutCapabilitiesAtCreation(t *testing.T) {
	const zone = "acme.example.org"
	delegated := func(w *regionalWorld) {
		w.fx.srv.delegationZone = zone
		w.fx.srv.lookupCNAME = func(_ context.Context, name string) (string, error) {
			return name + "." + zone + ".", nil
		}
	}
	both := rdBoth()
	both.Wildcard, both.Catchall = boolp(true), boolp(true)

	w := newRegionalWorld(t, "code-rdput-caps")
	delegated(w)
	w.mustPut(t, rdHost, both)
	if c := w.claim(t, rdHost); !c.Wildcard || !c.Catchall {
		t.Fatalf("claim = %+v, want both capabilities", c)
	}
	w.mustPut(t, "plain.example.com", rdBoth())
	if c := w.claim(t, "plain.example.com"); c.Wildcard || c.Catchall {
		t.Fatalf("claim = %+v, want neither capability", c)
	}

	// Fixed after creation: a different value is RD-26, the same is a no-op.
	raw, etag := regionalClaimBytes(t, w.fx.rel, "plain.example.com")
	for _, body := range []placementsPutBody{
		{Placements: rdBoth().Placements, Wildcard: boolp(true)},
		{Placements: rdBoth().Placements, Wildcard: boolp(true), Catchall: boolp(true)},
	} {
		code, out := w.put(t, "plain.example.com", body)
		requireRefusal(t, "a capability change", code, out, http.StatusConflict, domains.ErrRegionalClaim.Error())
		requireClaimUnchanged(t, w.fx.rel, "plain.example.com", raw, etag, "a capability change")
	}
	same := rdBoth()
	same.Wildcard, same.Catchall = boolp(false), boolp(false)
	w.mustPut(t, "plain.example.com", same)
	requireClaimUnchanged(t, w.fx.rel, "plain.example.com", raw, etag, "the same capabilities")
	off := rdBoth()
	off.Wildcard = boolp(false)
	code, out := w.put(t, rdHost, off)
	requireRefusal(t, "turning wildcard off", code, out, http.StatusConflict, domains.ErrRegionalClaim.Error())

	// catchall alone.
	alone := rdBoth()
	alone.Catchall = boolp(true)
	code, out = w.put(t, "alone.example.com", alone)
	requireRefusal(t, "catchall alone", code, out, http.StatusUnprocessableEntity, domains.ErrCatchallNeedsWildcard.Error())
	w.requireNoClaim(t, "alone.example.com", "catchall alone")

	// The enabling gate: no zone, then no delegating CNAME.
	wild := rdBoth()
	wild.Wildcard = boolp(true)
	w.fx.srv.delegationZone = ""
	code, out = w.put(t, "wild.example.com", wild)
	requireRefusal(t, "no delegation zone", code, out, http.StatusUnprocessableEntity, "deployment has no delegation zone configured")
	w.fx.srv.delegationZone = zone
	w.fx.srv.lookupCNAME = func(context.Context, string) (string, error) { return "", errors.New("not found") }
	code, out = w.put(t, "wild.example.com", wild)
	requireRefusal(t, "no delegating CNAME", code, out, http.StatusUnprocessableEntity,
		"create CNAME _acme-challenge.wild.example.com -> _acme-challenge.wild.example.com."+zone+", then retry")
	w.requireNoClaim(t, "wild.example.com", "the enabling gate")
	delegated(w)

	// The descendant scan on create with catchall.
	const parent = "cat.example.com"
	if err := writeRegionalClaim(w.fx.rel, "alice."+parent, "zzz", "blog", "alice-ie.example.net", false, false); err != nil {
		t.Fatal(err)
	}
	code, out = w.put(t, parent, both)
	requireRefusal(t, "a regional claim under it", code, out, http.StatusConflict, hostUnavailableMsg)
	w.requireNoClaim(t, parent, "a regional claim under it")
	// Without catchall the scan is not run.
	w.mustPut(t, parent, rdBoth())

	const parent2 = "dog.example.com"
	putFixtureObject(t, w.fx.rel, domains.ClaimKey("bob."+parent2), []byte("not json"))
	code, out = w.put(t, parent2, both)
	requireRefusal(t, "an unread claim under it", code, out, http.StatusConflict, hostUnavailableMsg)
	w.requireNoClaim(t, parent2, "an unread claim under it")

	w.wrap().failList[domains.ClaimsPrefix] = true
	code, out = w.put(t, "eel.example.com", both)
	requireRefusal(t, "a failed claim listing", code, out, http.StatusServiceUnavailable, placementsUnreadableMsg)
	w.requireNoClaim(t, "eel.example.com", "a failed claim listing")
}

// TestPlacementsPutUnchangedWritesNothing (W5): the same set again writes
// nothing, announces nothing and audits nothing; an update keeps Route
// while it is still bound; and a claim that changes between the read and
// the write is RD-24.
func TestPlacementsPutUnchangedWritesNothing(t *testing.T) {
	w := newRegionalWorld(t, "code-rdput-same")
	w.mustPut(t, rdHost, rdBoth())
	st := w.wrap()
	w.mustPut(t, rdHost, rdBoth())
	w.mustPut(t, rdHost, rdSet("uk="+rdUK, "ie="+rdIE))
	if st.put(domains.ClaimKey(rdHost)) {
		t.Fatalf("puts = %v, want no write of the claim", st.puts)
	}
	if got := serial(t, w.fx); got != 1 {
		t.Fatalf("serial = %d, want 1", got)
	}
	if got := eventsOf(t, w.fx.st, "shop", "domain-placements"); got != 1 {
		t.Fatalf("domain-placements rows = %d, want 1", got)
	}

	// Route: kept while bound, otherwise the first region in code order.
	w.mustPut(t, rdHost, rdSet("uk="+rdUK))
	if c := w.claim(t, rdHost); c.Route != rdUK {
		t.Fatalf("route = %s, want %s once %s is unbound", c.Route, rdUK, rdIE)
	}
	w.mustPut(t, rdHost, rdBoth())
	if c := w.claim(t, rdHost); c.Route != rdUK || len(c.Placements) != 2 {
		t.Fatalf("claim = %+v, want route %s kept", c, rdUK)
	}
	if got := serial(t, w.fx); got != 3 {
		t.Fatalf("serial = %d, want 3", got)
	}

	// A write racing in between this request's read and its write.
	st.beforePut = func(key string) {
		if key != domains.ClaimKey(rdHost) {
			return
		}
		st.beforePut = nil
		cur, etag, err := domains.GetClaimETag(context.Background(), w.fx.rel, rdHost)
		if err != nil {
			t.Error(err)
			return
		}
		next := *cur
		next.CreatedBy = "racer@example.com"
		if _, err := domains.SetClaimPlacements(context.Background(), w.fx.rel, next, cur, etag); err != nil {
			t.Error(err)
		}
	}
	code, out := w.put(t, rdHost, rdSet("ie="+rdIE))
	requireRefusal(t, "a racing write", code, out, http.StatusConflict, placementsChangedMsg)
	if c := w.claim(t, rdHost); c.CreatedBy != "racer@example.com" || len(c.Placements) != 2 {
		t.Fatalf("claim = %+v, want the racing write standing", c)
	}
}

// TestPlacementsRefusesWithABoxBelowTheFloor (W7 barrier).
func TestPlacementsRefusesWithABoxBelowTheFloor(t *testing.T) {
	floor := rdFloor()
	t.Run("a fresh box below the floor", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-floor-old")
		b := rdBox("betty", "uk", "203.0.113.20", rdUK)
		b.Release, b.AliasesRead = "v0.30.2", false // an old binary never sends aliases_read
		w.putBox(t, b)
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "betty at v0.30.2", code, out, http.StatusConflict, placementsBelowFloorMsg("betty", "v0.30.2", floor))
		w.requireNoClaim(t, rdHost, "a box below the floor")
	})
	t.Run("the first by label", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-floor-first")
		for _, label := range []string{"betty", "annie"} {
			b := rdBox(label, "", "203.0.113.10", rdIE)
			b.Release = "v0.29." + label[:1]
			w.putBox(t, b)
		}
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "two old boxes", code, out, http.StatusConflict, placementsBelowFloorMsg("annie", "v0.29.a", floor))
	})
	t.Run("a missing release", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-floor-missing")
		b := rdBox("betty", "uk", "203.0.113.20", rdUK)
		b.Release = ""
		w.putBox(t, b)
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "a missing release", code, out, http.StatusConflict, placementsNoReleaseMsg("betty", floor))
		w.requireNoClaim(t, rdHost, "a missing release")
	})
	t.Run("incomplete heartbeats", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-floor-incomplete")
		w.wrap().failGet["status/boxes/annie.json"] = true
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "incomplete heartbeats", code, out, http.StatusServiceUnavailable, placementsUnreadableMsg)
	})
	t.Run("aliases_read absent at the floor", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-floor-aliases")
		b := rdBox("betty", "uk", "203.0.113.20", rdUK)
		b.AliasesRead = false
		w.putBox(t, b)
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "aliases_read absent", code, out, http.StatusServiceUnavailable, placementsUnreadableMsg)
		w.requireNoClaim(t, rdHost, "aliases_read absent")
	})
	t.Run("a stale old box is ignored", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-floor-stale")
		b := rdBox("carol", "uk", "203.0.113.30", rdUK)
		b.Release, b.AliasesRead, b.At = "v0.30.2", false, time.Now().Add(-time.Hour)
		w.putBox(t, b)
		w.mustPut(t, rdHost, rdBoth())
	})
}

// [T10 R1 P1, test (c)] The barrier's second half: a downgrade already
// published on a system channel the fresh boxes follow refuses the PUT
// while their heartbeats still show the floor release, RD-45 naming the
// channel. Only the channels fresh boxes follow are read, one pointer GET
// each; a channel nobody follows, or one with no pointer, never refuses;
// a pointer that cannot be verified is incomplete evidence.
func TestPlacementsRefusesBelowAPublishedChannel(t *testing.T) {
	floor := rdFloor()
	t.Run("a downgrade published, boxes still at the floor", func(t *testing.T) {
		w := regionalWorldOnStable(t, "code-rdput-chan-down")
		if p, err := w.fx.srv.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false); err != nil || p.Current.Version != "v0.30.2" {
			t.Fatalf("the downgrade = %+v, %v", p, err)
		}
		st := w.wrap()
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "stable published at v0.30.2", code, out, http.StatusConflict, placementsChannelBelowFloorMsg("stable", "v0.30.2", floor))
		w.requireNoClaim(t, rdHost, "a published downgrade")
		if !st.got(release.SystemPointerKey("router", "stable")) || st.got(release.SystemPointerKey("router", "canary")) {
			t.Fatalf("pointer reads = %v, want stable's alone", st.gets)
		}
	})
	t.Run("at the floor", func(t *testing.T) {
		w := regionalWorldOnStable(t, "code-rdput-chan-floor")
		w.mustPut(t, rdHost, rdBoth())
	})
	t.Run("a channel no fresh box follows", func(t *testing.T) {
		w := regionalWorldOnStable(t, "code-rdput-chan-unfollowed")
		rel := release.SystemRelease{Version: "v0.30.2", Source: "release:v0.30.2", ReleaseTag: "v0.30.2", Artifacts: map[string]release.SystemArtifact{"linux-amd64": {Key: release.SystemArtifactKey("v0.30.2", "linux-amd64"), SHA256: strings.Repeat("a", 64)}}}
		if _, err := release.PromoteSystem(t.Context(), w.fx.rel, release.RootSigner(w.fx.priv), "router", "canary", rel, release.SystemPromoteOptions{}); err != nil {
			t.Fatal(err)
		}
		// A stale box on canary does not count.
		b := rdBox("carol", "uk", "203.0.113.30", rdUK)
		b.Channel, b.At = "canary", time.Now().Add(-time.Hour)
		w.putBox(t, b)
		w.mustPut(t, rdHost, rdBoth())
	})
	t.Run("a fresh box on canary", func(t *testing.T) {
		w := regionalWorldOnStable(t, "code-rdput-chan-canary")
		rel := release.SystemRelease{Version: "v0.30.2", Source: "release:v0.30.2", ReleaseTag: "v0.30.2", Artifacts: map[string]release.SystemArtifact{"linux-amd64": {Key: release.SystemArtifactKey("v0.30.2", "linux-amd64"), SHA256: strings.Repeat("a", 64)}}}
		if _, err := release.PromoteSystem(t.Context(), w.fx.rel, release.RootSigner(w.fx.priv), "router", "canary", rel, release.SystemPromoteOptions{}); err != nil {
			t.Fatal(err)
		}
		b := rdBox("betty", "uk", "203.0.113.20", rdUK)
		b.Channel = "canary"
		w.putBox(t, b)
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "canary published at v0.30.2", code, out, http.StatusConflict, placementsChannelBelowFloorMsg("canary", "v0.30.2", floor))
		w.requireNoClaim(t, rdHost, "canary below the floor")
	})
	// [T10 R2 P2-1] The request budget: one pointer GET per distinct channel
	// the fresh heartbeats follow, however many boxes follow it, so three
	// channels with repeated followers cost exactly three GETs (stable,
	// canary and a sub-channel), and nothing else reads a pointer.
	t.Run("three channels, repeated followers", func(t *testing.T) {
		w := regionalWorldOnStable(t, "code-rdput-chan-count")
		for _, b := range []regionalBox{
			rdBox("carol", "uk", "203.0.113.30", rdUK),
			rdBox("dave", "uk", "203.0.113.40", rdUK),
			rdBox("erin", "uk", "203.0.113.50", rdUK),
			rdBox("frank", "uk", "203.0.113.60", rdUK),
			rdBox("grace", "uk", "203.0.113.70", rdUK),
		} {
			b.Channel = map[string]string{"carol": "canary", "dave": "canary", "erin": "canary/paul", "frank": "stable", "grace": "canary/paul"}[b.Label]
			w.putBox(t, b)
		}
		st := w.wrap()
		w.mustPut(t, rdHost, rdBoth())
		var pointers []string
		for _, k := range st.gets {
			if strings.HasPrefix(k, "control/system/") {
				pointers = append(pointers, k)
			}
		}
		slices.Sort(pointers)
		want := []string{
			release.SystemPointerKey("router", "canary"),
			release.SystemPointerKey("router", "canary/paul"),
			release.SystemPointerKey("router", "stable"),
		}
		if !slices.Equal(pointers, want) {
			t.Fatalf("pointer GETs = %v, want exactly one each of %v", pointers, want)
		}
	})
	t.Run("no pointer at all", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-chan-none")
		w.mustPut(t, rdHost, rdBoth())
	})
	t.Run("an unverifiable pointer", func(t *testing.T) {
		w := newRegionalWorld(t, "code-rdput-chan-forged")
		putFixtureObject(t, w.fx.rel, release.SystemPointerKey("router", "stable"), []byte(`{"payload":"x","sig":"y"}`))
		code, out := w.put(t, rdHost, rdBoth())
		requireRefusal(t, "an unverifiable pointer", code, out, http.StatusServiceUnavailable, placementsUnreadableMsg)
		w.requireNoClaim(t, rdHost, "an unverifiable pointer")
	})
}

// TestPlacementsPutNormalisesInput (Review Focus 2): hosts and regions are
// lower-cased and trimmed, the home region's name is stored as "", and an
// empty or unknown region is RD-20.
func TestPlacementsPutNormalisesInput(t *testing.T) {
	w := newRegionalWorld(t, "code-rdput-norm")
	w.mustPut(t, "Shop.Example.COM", rdSet(" UK =SHOP-UK.Example.NET", "ie=Shop-IE.example.net."))
	c := w.claim(t, rdHost)
	want := []domains.Placement{{Region: "", Host: rdIE}, {Region: "uk", Host: rdUK}}
	if !slices.Equal(c.Placements, want) || c.Host != rdHost || c.Route != rdUK {
		t.Fatalf("claim = %+v, want %v on %s", c, want, rdHost)
	}
	code, out := w.put(t, "other.example.com", rdSet("="+rdIE))
	requireRefusal(t, "an empty region", code, out, http.StatusBadRequest, placementsNotInstanceMsg(rdIE, ""))
	code, out = w.put(t, "other.example.com", rdSet("de="+rdIE))
	requireRefusal(t, "an unknown region", code, out, http.StatusBadRequest, placementsNotInstanceMsg(rdIE, "de"))
	w.requireNoClaim(t, "other.example.com", "a refused region")
}

// TestPlacementsPutRefusesDuplicates (Review Focus 3): a region or an
// instance named twice, and a set of none or more than eight, write nothing.
func TestPlacementsPutRefusesDuplicates(t *testing.T) {
	w := newRegionalWorld(t, "code-rdput-dup")
	nine := make([]string, 9)
	for i := range nine {
		nine[i] = "r" + string(rune('a'+i)) + "=" + rdIE
	}
	for _, c := range []struct {
		what string
		body placementsPutBody
		msg  string
	}{
		{"a region twice", rdSet("uk="+rdUK, "UK="+rdIE), placementsRegionTwiceMsg("UK")},
		{"the home twice", rdSet("ie="+rdIE, "ie="+rdUK), placementsRegionTwiceMsg("ie")},
		{"an instance twice", rdSet("ie="+rdIE, "uk=SHOP-IE.example.net"), placementsHostTwiceMsg(rdIE)},
		{"no placements", rdSet(), placementsCountMsg},
		{"nine placements", rdSet(nine...), placementsCountMsg},
	} {
		code, out := w.put(t, rdHost, c.body)
		requireRefusal(t, c.what, code, out, http.StatusBadRequest, c.msg)
	}
	w.requireNoClaim(t, rdHost, "duplicates")
}

// The PUT holds the app lock, then the hostname exclusion, for the host it
// writes: instance create's regional recheck runs under that exclusion.
func TestPlacementsPutHoldsTheHostExclusion(t *testing.T) {
	w := newRegionalWorld(t, "code-rdput-locks")
	var (
		mu     sync.Mutex
		events []string
	)
	hook := func(kind, key, event string) {
		if event == lockHeld && (key == rdHost || key == w.fx.sqid+"/shop") {
			mu.Lock()
			events = append(events, kind+" "+key)
			mu.Unlock()
		}
	}
	lifetimeLockHook.Store(&hook)
	t.Cleanup(func() { lifetimeLockHook.Store(nil) })
	w.mustPut(t, rdHost, rdBoth())
	mu.Lock()
	got := slices.Clone(events)
	mu.Unlock()
	want := []string{"app " + w.fx.sqid + "/shop", "host " + rdHost}
	if !slices.Equal(got, want) {
		t.Fatalf("locks held = %v, want %v", got, want)
	}
	// regionalMu was released: a second PUT does not wait forever.
	w.mustPut(t, rdHost, rdBoth())
}

// On a plan without custom domains the cap sentence comes before any
// answer about another owner's claim, as on the attach door: a free name
// and a name someone else holds get the same bytes. A claim the caller
// already holds, verified, is no new domain and meets no cap.
func TestPlacementsPutPlanCapComesFirst(t *testing.T) {
	w := newRegionalWorld(t, "code-rdput-cap")
	w.mustPut(t, rdHost, rdBoth())
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", "alias.example.com", rdIE)
	attachShopClaim(t, w.fx, "zzz", "blog", "theirs.example.com", "theirs.example.net")
	w.fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(w.fx) // the fixture account is ops
	if _, err := w.fx.st.SetAccountPlan(OpsAccountID, "free", nil, PlanSourceOperator, nil, "r", "ops@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	freeCode, free := w.put(t, "free.example.com", rdBoth())
	if freeCode != http.StatusConflict || !strings.Contains(free, `"code":"cap"`) {
		t.Fatalf("a free name on a capped plan = %d %s, want the cap 409", freeCode, free)
	}
	if code, out := w.put(t, "theirs.example.com", rdBoth()); code != freeCode ||
		strings.ReplaceAll(out, "theirs", "free") != free {
		t.Fatalf("another owner's name = %d %s, want the free name's %d %s", code, out, freeCode, free)
	}
	code, out := w.put(t, "alias.example.com", rdBoth())
	requireRefusal(t, "own verified claim on a capped plan", code, out, http.StatusConflict, placementsOrdinaryMsg("alias.example.com"))
	w.mustPut(t, rdHost, rdSet("uk="+rdUK))
	w.requireNoClaim(t, "free.example.com", "a capped create")
}

// TestPlacementsPutCatchallOverForeignChild (review round 2, Fable N3):
// the placements PUT that creates a claim with wildcard and catch-all
// meets the capability door's foreign-child refusal, and writes nothing.
func TestPlacementsPutCatchallOverForeignChild(t *testing.T) {
	const zone = "acme.example.org"
	w := newRegionalWorld(t, "code-rdput-foreign-child")
	w.fx.srv.delegationZone = zone
	w.fx.srv.lookupCNAME = func(_ context.Context, name string) (string, error) {
		return name + "." + zone + ".", nil
	}
	noCatchallProof(w.fx)
	const parent = "fox.example.com"
	if _, _, err := domains.AttachClaim(context.Background(), w.fx.rel, domains.Claim{Host: "kid." + parent, Account: "zzz",
		App: "blog", Route: "blog.example.net", CreatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	both := rdBoth()
	both.Wildcard, both.Catchall = boolp(true), boolp(true)
	code, out := w.put(t, parent, both)
	if proof := w.fx.srv.domainChallenge(parent, w.fx.sqid); code != http.StatusConflict || !strings.Contains(out, proof.Name) {
		t.Fatalf("PUT with catch-all over a foreign child = %d %s, want 409 naming %s", code, out, proof.Name)
	}
	w.requireNoClaim(t, parent, "a catch-all over a foreign child")
	// Without the catch-all, the same PUT creates.
	w.mustPut(t, parent, rdBoth())
}
