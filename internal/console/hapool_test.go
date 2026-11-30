package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// TestHAPoolRestrictedPredicate: the restricted set is every pool named in
// ANY region's ha_pools, whatever CONSOLE_HA_REGIONS switches on; a set but
// broken config restricts every named pool; neither variable set restricts
// nothing; the shared pool "" is never restricted. An empty allowlist is
// nobody.
func TestHAPoolRestrictedPredicate(t *testing.T) {
	scopedUS := haPoolRaw("us", true)
	server := func(t *testing.T, raw string, regions []string) *Server {
		t.Helper()
		fx := newConsoleFixtureWith(t, consoleFixtureOptions{Tweak: func(c *Config) {
			c.HomeRegion = "ie"
			c.HACapacityConfig = raw
			c.HARegions = regions
		}})
		return fx.srv
	}
	for _, tc := range []struct {
		name    string
		raw     string
		regions []string
		want    map[string]bool
	}{
		{"scoped-us", scopedUS, []string{"us"}, map[string]bool{"ha": true, "other": false, "": false}},
		{"us-dropped-from-switch", scopedUS, nil, map[string]bool{"ha": true, "other": false}},
		{"only-ie-switched-on", scopedUS, []string{"ie"}, map[string]bool{"ha": true}},
		{"set-unparseable", `{`, nil, map[string]bool{"ha": true, "other": true, "": false}},
		{"missing-with-regions", "", []string{"us"}, map[string]bool{"other": true, "": false}},
		{"no-ha-anywhere", "", nil, map[string]bool{"ha": false, "other": false}},
		{"blank-is-unset", "  ", nil, map[string]bool{"ha": false, "other": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := server(t, tc.raw, tc.regions)
			for pool, want := range tc.want {
				if got := srv.haPoolRestricted(pool); got != want {
					t.Errorf("haPoolRestricted(%q) = %v, want %v", pool, got, want)
				}
			}
		})
	}

	t.Run("allowed", func(t *testing.T) {
		srv := server(t, scopedUS, []string{"us"})
		bab := &Account{Sqid: "bab"}
		for _, tc := range []struct {
			list []string
			pool string
			want bool
		}{
			{nil, "ha", false},
			{[]string{}, "ha", false},
			{[]string{"bab"}, "ha", true},
			{[]string{"cdef"}, "ha", false},
			{nil, "", true},
			{nil, "other", true},
		} {
			srv.cfg.HAPoolAccounts = tc.list
			if got := srv.haPoolAllowed(bab, tc.pool); got != tc.want {
				t.Errorf("list %v: haPoolAllowed(bab, %q) = %v, want %v", tc.list, tc.pool, got, tc.want)
			}
		}
	})

	t.Run("pool-for", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			raw     string
			regions []string
			want    map[string]string
		}{
			{"scoped-us", scopedUS, []string{"us"}, map[string]string{"us": "ha", "ie": "", "": ""}},
			{"us-dropped-from-switch", scopedUS, nil, map[string]string{"us": "", "": ""}},
			{"scoped-home", haPoolRaw("ie", true), []string{"ie"}, map[string]string{"": "ha", "ie": "ha", "us": ""}},
			{"broken", `{`, []string{"us"}, map[string]string{"us": "", "": ""}},
		} {
			srv := server(t, tc.raw, tc.regions)
			for region, want := range tc.want {
				if got := srv.haPoolFor(region); got != want {
					t.Errorf("%s: haPoolFor(%q) = %q, want %q", tc.name, region, got, want)
				}
			}
		}
	})
}

// The gate world's success probe: its own host and sidecar name, so no
// test's request or record collides with it.
const (
	haGateProbeHost    = "probe.go.tito.io"
	haGateProbeSidecar = "probe"
)

// haPoolGateWorld is haPoolWorldNew for the gate tests, owning the fixture
// contract's success control (ruling F2): before it returns, a plain
// instance create and a plain sidecar create answer 201 in this world with
// bab listed. Then the allowlist goes back to what tweak set, and the
// control, data and home stores' counters are reset, so every test's no-write
// assertions start from zero and see only its own requests.
func haPoolGateWorld(t *testing.T, region, pool string, tweak func(*Config)) *haPoolWorld {
	t.Helper()
	w := haPoolWorldNew(t, region, pool, tweak)
	list := w.srv.cfg.HAPoolAccounts
	w.srv.cfg.HAPoolAccounts = []string{"bab"}
	if pool == "" {
		w.legacyAdmitted(t)
	}
	if code, _, out := w.post(t, false, fmt.Sprintf(`{"host":%q,"region":%q}`, haGateProbeHost, region)); code != http.StatusCreated {
		t.Fatalf("fixture success control (instance) = %d %s", code, out)
	}
	if code, _, out := w.post(t, true, fmt.Sprintf(`{"name":%q,"region":%q}`, haGateProbeSidecar, region)); code != http.StatusCreated {
		t.Fatalf("fixture success control (sidecar) = %d %s", code, out)
	}
	w.srv.cfg.HAPoolAccounts = list
	w.track()
	w.data.reset()
	w.home.reset()
	return w
}

func (s *haCreateStore) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes, s.pages = 0, nil
}

// haGateSnap is what a refused create must leave untouched: the bucket keys
// under the app's prefix, the control store's write count, and the regional
// data store's writes and LISTs.
type haGateSnap struct {
	keys          []string
	control, data int
	pages         []string
}

func (w *haPoolWorld) gateSnap(t *testing.T) haGateSnap {
	t.Helper()
	keys, err := w.evidence.List(context.Background(), "apps/bab/titogo/")
	if err != nil {
		t.Fatal(err)
	}
	control, _ := w.control.counts()
	data, pages := w.data.counts()
	return haGateSnap{keys, control, data, pages}
}

// assertGateRefused checks a refusal: 403, the gate's sentence and code,
// nothing written, no proof LIST, the home store untouched, and no record
// at host.
func (w *haPoolWorld) assertGateRefused(t *testing.T, before haGateSnap, code int, out, host string, sidecar bool) {
	t.Helper()
	var body struct{ Error, Code string }
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		t.Fatalf("refusal body %q: %v", out, err)
	}
	if code != http.StatusForbidden || body.Error != haCopyNotAllowed || body.Code != haPoolNotAllowedCode {
		t.Fatalf("create = %d %s, want 403 %q %q", code, out, haCopyNotAllowed, haPoolNotAllowedCode)
	}
	if after := w.gateSnap(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("refusal touched the buckets:\nbefore %+v\nafter  %+v", before, after)
	}
	if writes, pages := w.home.counts(); writes != 0 || len(pages) != 0 {
		t.Fatalf("home store touched: %d %v", writes, pages)
	}
	var err error
	if sidecar {
		_, err = provision.GetSidecarRecord(context.Background(), w.evidence, "bab", "titogo", host)
	} else {
		_, err = provision.GetRecord(context.Background(), w.evidence, "bab", "titogo", host)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("record at %s after a refusal: err=%v", host, err)
	}
}

func (w *haPoolWorld) record(t *testing.T, host string) *provision.Record {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), w.evidence, "bab", "titogo", host)
	if err != nil {
		t.Fatalf("record %s: %v", host, err)
	}
	return rec
}

// TestHAPoolGateInstanceCreate: an account not on CONSOLE_HA_POOL_ACCOUNTS
// is refused a record in the restricted pool at the instance door, the
// seeded (--from) arm included; a non-member still meets the byte-identical
// 404; the same request with bab listed succeeds.
func TestHAPoolGateInstanceCreate(t *testing.T) {
	w := haPoolGateWorld(t, "us", "ha", func(c *Config) { c.HAPoolAccounts = nil })
	const host, sibling = "acme.go.tito.io", "beta.go.tito.io"

	before := w.gateSnap(t)
	code, _, out := w.post(t, false, w.body(false))
	w.assertGateRefused(t, before, code, out, host, false)

	// A non-member never reaches the gate: the door's own 404, byte for byte.
	stranger := cliToken(t, w.consoleFixture, "stranger@example.com", "pool-gate-stranger")
	before = w.gateSnap(t)
	code, hdr, out := rawReq(t, http.MethodPost, instancesURL(w.consoleFixture, "bab", "titogo"), stranger, w.body(false))
	assertNotFound(t, "non-member create", canonicalNotFound(t), code, hdr, out)
	if after := w.gateSnap(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("non-member touched the buckets: %+v -> %+v", before, after)
	}

	// Control: the same request with bab listed is born HA in the pool.
	w.srv.cfg.HAPoolAccounts = []string{"bab"}
	if code, _, out := w.post(t, false, w.body(false)); code != http.StatusCreated {
		t.Fatalf("control create = %d %s", code, out)
	}
	if rec := w.record(t, host); !rec.HA || rec.Pool != "ha" || rec.Region != "us" {
		t.Fatalf("control record = %+v", rec)
	}

	// The seeded arm is behind the gate too.
	from := fmt.Sprintf(`{"host":%q,"region":"us","from":{"host":%q}}`, sibling, host)
	w.srv.cfg.HAPoolAccounts = nil
	before = w.gateSnap(t)
	code, _, out = w.post(t, false, from)
	w.assertGateRefused(t, before, code, out, sibling, false)

	// Its control is not a success by design: with bab listed the request
	// advances past the gate to the seed door's placement refusal (every
	// pooled manifest), still writing nothing.
	w.srv.cfg.HAPoolAccounts = []string{"bab"}
	before = w.gateSnap(t)
	code, _, out = w.post(t, false, from)
	if want := seedPlacementRefusal(seedCreate{app: "titogo", m: &provision.Manifest{Pool: "ha"}}).Msg; code != http.StatusConflict || errorText(out) != want {
		t.Fatalf("seeded control = %d %s, want 409 %q", code, out, want)
	}
	if after := w.gateSnap(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("seeded control touched the buckets: %+v -> %+v", before, after)
	}
}

// TestHAPoolGateSidecarCreate: the same gate at the standalone sidecar door.
func TestHAPoolGateSidecarCreate(t *testing.T) {
	w := haPoolGateWorld(t, "us", "ha", func(c *Config) { c.HAPoolAccounts = nil })

	before := w.gateSnap(t)
	code, _, out := w.post(t, true, w.body(true))
	w.assertGateRefused(t, before, code, out, "bot", true)

	stranger := cliToken(t, w.consoleFixture, "stranger@example.com", "pool-gate-stranger")
	before = w.gateSnap(t)
	code, hdr, out := rawReq(t, http.MethodPost, sidecarsURL(w.consoleFixture, "bab", "titogo"), stranger, w.body(true))
	assertNotFound(t, "non-member sidecar create", canonicalNotFound(t), code, hdr, out)
	if after := w.gateSnap(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("non-member touched the buckets: %+v -> %+v", before, after)
	}

	w.srv.cfg.HAPoolAccounts = []string{"bab"}
	if code, _, out := w.post(t, true, w.body(true)); code != http.StatusCreated {
		t.Fatalf("control create = %d %s", code, out)
	}
	rec, err := provision.GetSidecarRecord(context.Background(), w.evidence, "bab", "titogo", "bot")
	if err != nil || !rec.HA || rec.Pool != "ha" || rec.Region != "us" {
		t.Fatalf("control record = %+v err=%v", rec, err)
	}
}

// TestHAPoolGateRegionDroppedFromSwitch: US is off CONSOLE_HA_REGIONS but
// keeps ha_pools ["ha"] in the capacity config. The pool is still
// restricted, so the legacy (not born-HA) create path is gated too.
func TestHAPoolGateRegionDroppedFromSwitch(t *testing.T) {
	w := haPoolGateWorld(t, "us", "ha", func(c *Config) {
		c.HARegions = nil
		c.HAPoolAccounts = nil
	})
	for _, sidecar := range []bool{false, true} {
		host := "acme.go.tito.io"
		if sidecar {
			host = "bot"
		}
		before := w.gateSnap(t)
		code, _, out := w.post(t, sidecar, w.body(sidecar))
		w.assertGateRefused(t, before, code, out, host, sidecar)
	}

	// Control: the same requests with bab listed reach the legacy path.
	w.srv.cfg.HAPoolAccounts = []string{"bab"}
	if code, _, out := w.post(t, false, w.body(false)); code != http.StatusCreated {
		t.Fatalf("control create = %d %s", code, out)
	}
	if rec := w.record(t, "acme.go.tito.io"); rec.HA || rec.Pool != "ha" || rec.Region != "us" {
		t.Fatalf("control record = %+v, want legacy HA=false in pool ha", rec)
	}
	if code, _, out := w.post(t, true, w.body(true)); code != http.StatusCreated {
		t.Fatalf("control sidecar create = %d %s", code, out)
	}
	rec, err := provision.GetSidecarRecord(context.Background(), w.evidence, "bab", "titogo", "bot")
	if err != nil || rec.HA || rec.Pool != "ha" {
		t.Fatalf("control sidecar record = %+v err=%v", rec, err)
	}
}

// TestHAPoolGateStaticRecordAnyRegion: a static record at the unscoped home
// in the restricted pool is refused. A US box serving pool "ha" would serve
// this record whatever its stored region: provision.ReconcileConfig.inScope
// checks the pool first and widens the region for everywhere classes
// (internal/provision/reconcile.go inScope, everywhere). That is why the
// gate ignores the region.
func TestHAPoolGateStaticRecordAnyRegion(t *testing.T) {
	w := haPoolGateWorld(t, "us", "ha", func(c *Config) { c.HAPoolAccounts = nil })
	cases := []struct{ host, body string }{
		{"acme.go.tito.io", `{"host":"acme.go.tito.io","kind":"static"}`},
		{"beta.go.tito.io", `{"host":"beta.go.tito.io","kind":"static","region":"ie"}`},
	}
	for _, c := range cases {
		before := w.gateSnap(t)
		code, _, out := w.post(t, false, c.body)
		w.assertGateRefused(t, before, code, out, c.host, false)
	}
	w.srv.cfg.HAPoolAccounts = []string{"bab"}
	for _, c := range cases {
		if code, _, out := w.post(t, false, c.body); code != http.StatusCreated {
			t.Fatalf("control %s = %d %s", c.body, code, out)
		}
		if rec := w.record(t, c.host); rec.Kind != "static" || rec.Pool != "ha" || rec.Region != "" || rec.HA {
			t.Fatalf("control record = %+v", rec)
		}
	}
}

// TestHAPoolGateLeavesUnrestrictedAlone: with nobody listed, the shared
// pool, a pool in no region's ha_pools, and any pool on a deployment with no
// HA config create exactly as before the gate.
func TestHAPoolGateLeavesUnrestrictedAlone(t *testing.T) {
	for _, tc := range []struct {
		name, pool string
		noHA       bool
		status     int
	}{
		{"shared-pool", "", false, http.StatusCreated},
		// Pinned on the base commit (4a806f0d), before the gate existed.
		{"unlisted-pool", "tito", false, http.StatusCreated},
		{"no-ha-config", "tito", true, http.StatusCreated},
	} {
		for _, sidecar := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", tc.name, sidecar), func(t *testing.T) {
				w := haPoolGateWorld(t, "us", tc.pool, func(c *Config) {
					c.HAPoolAccounts = nil
					if tc.noHA {
						c.HACapacityConfig, c.HARegions = "", nil
					}
				})
				code, _, out := w.post(t, sidecar, w.body(sidecar))
				if code != tc.status {
					t.Fatalf("create = %d %s, want %d", code, out, tc.status)
				}
				if strings.Contains(out, haPoolNotAllowedCode) {
					t.Fatalf("gated an unrestricted pool: %s", out)
				}
				if !sidecar {
					if rec := w.record(t, "acme.go.tito.io"); rec.HA || rec.Pool != tc.pool {
						t.Fatalf("record = %+v, want legacy in pool %q", rec, tc.pool)
					}
				}
			})
		}
	}
}
