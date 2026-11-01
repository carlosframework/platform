package console

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
)

const ingressIP = "192.0.2.90"
const ingressDetail = "Regional placement details are not available in this view."

func ingressMessage(host string) string {
	return "Placement readiness for " + host + " is unavailable here. For DNS, use the configured public ingress addresses: " + ingressIP + "."
}

func TestRegionIngressParsing(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []string
		bad  string
	}{
		{"", nil, ""}, {" \t ", nil, ""},
		{" 192.0.2.1,2001:0DB8:0:0::1,192.0.2.1,2001:db8::1 ", []string{"192.0.2.1", "2001:db8::1"}, ""},
		{"192.0.2.1,", nil, ""}, {",", nil, ""}, {"edge.example.com", nil, "edge.example.com"},
		{"https://192.0.2.1", nil, "https://192.0.2.1"}, {"192.0.2.1:80", nil, "192.0.2.1:80"},
		{"[2001:db8::1]:443", nil, "[2001:db8::1]:443"}, {"2001:db8::1%eth0", nil, "2001:db8::1%eth0"}, {"bad", nil, "bad"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			got, err := ParseRegionIngress(tc.raw)
			invalid := tc.bad != "" || tc.raw == "," || tc.raw == "192.0.2.1,"
			if invalid {
				if err == nil || got != nil {
					t.Fatalf("parse %q = %v, %v", tc.raw, got, err)
				}
				token := tc.bad
				want := "CONSOLE_REGION_INGRESS must contain comma-separated IP addresses. " + token + " is not a valid IP address."
				if err.Error() != want {
					t.Fatalf("error = %q; want %q", err, want)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parse = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestConfiguredIngressSuppressesMemberIPs(t *testing.T) {
	calls := 0
	s := &Server{cfg: Config{EdgeIPs: []string{"192.0.2.1", "192.0.2.1"}, RegionIngress: []string{ingressIP, "192.0.2.1"}}, foldEdgeIPs: func(context.Context) []string { calls++; return []string{"203.0.113.10", "203.0.113.20"} }}
	for i := 0; i < 2; i++ {
		if got := s.dnsTargets(context.Background()).EdgeIPs; !reflect.DeepEqual(got, []string{"192.0.2.1", ingressIP}) {
			t.Fatalf("DNS union = %v", got)
		}
	}
	if calls != 0 {
		t.Fatalf("configured DNS folded %d times", calls)
	}
	s.cfg.RegionIngress = nil
	s.cfg.EdgeIPs = []string{"192.0.2.1"}
	for i := 0; i < 2; i++ {
		if got := s.dnsTargets(context.Background()).EdgeIPs; len(got) != 3 {
			t.Fatal(got)
		}
	}
	if calls != 1 {
		t.Fatalf("legacy fold calls = %d", calls)
	}
}

func TestConfiguredIngressSuppressesSteering(t *testing.T) {
	s := &Server{cfg: Config{RegionIngress: []string{ingressIP}}, steeringHost: "edge.example.net"}
	for _, host := range []string{"example.com", "shop.example.com", "example.co.uk"} {
		targets := s.dnsTargets(context.Background())
		got := domainGuidance(host, targets)
		want := "Point an A record for " + host + " at " + ingressIP + ". Checks run every few minutes."
		if isApexDomain(host) {
			want = host + " is an apex domain and cannot use a CNAME. Point its A record at the configured public ingress addresses: " + ingressIP + ". Checks run every few minutes."
		}
		if got != want || targets.SteeringHost != "" {
			t.Fatalf("guidance = %q / %+v, want %q", got, targets, want)
		}
		for _, r := range domainRecords(host, targets, false, "") {
			if r.Type != "A" || r.Value != ingressIP {
				t.Fatalf("record = %+v", r)
			}
		}
	}
}

func TestIngressDoesNotWidenProxyTrust(t *testing.T) {
	s := &Server{cfg: Config{EdgeIPs: []string{"192.0.2.1"}, RegionIngress: []string{ingressIP}}}
	for host, want := range map[string]bool{ingressIP: false, "192.0.2.1": true, "127.0.0.1": true, "::1": true, "203.0.113.1": false} {
		if got := s.trustsProxy(host); got != want {
			t.Errorf("trust %s = %v", host, got)
		}
	}
}

func TestConfiguredIngressMultiRegion(t *testing.T) {
	w := newRegionalWorld(t, "ingress-multi")
	w.fx.srv.cfg.RegionIngress = []string{ingressIP}
	w.fx.srv.cfg.HARegions = []string{"ie"}
	for _, st := range []bool{false, true} {
		if st {
			w.fx.srv.cfg.Releases = assetEdgesFailStore{Store: w.fx.rel}
		}
		if got := w.fx.srv.dnsTargets(context.Background()).EdgeIPs; !reflect.DeepEqual(got, []string{ingressIP}) {
			t.Fatalf("HA and non-HA EIPs folded: %v", got)
		}
	}
}

func requireIngressRefusal(t *testing.T, code int, out, host string) {
	t.Helper()
	requireRefusal(t, "configured placements", code, out, http.StatusConflict, ingressMessage(host))
	for _, bad := range []string{`"placements"`, `"ready"`, "203.0.113.10", "203.0.113.20"} {
		if strings.Contains(out, bad) {
			t.Fatalf("refusal contains %q: %s", bad, out)
		}
	}
}

func TestConfiguredIngressPlacements(t *testing.T) {
	for _, mode := range []string{"regional-active", "regional-active-later", "regional-immutable", "single-empty-home", "single-explicit-home", "single-immutable", "single-first-route"} {
		t.Run(mode, func(t *testing.T) {
			w := newRegionalWorld(t, "ingress-"+mode)
			w.fx.srv.cfg.RegionIngress = []string{ingressIP}
			w.fx.srv.cfg.HARegions = []string{"ie"}
			host := rdHost
			switch mode {
			case "regional-active":
				w.putRegionalWorldClaim(t, time.Now())
			case "regional-active-later":
				w.putRegionalWorldClaim(t, time.Now())
				w.fx.srv.cfg.HARegions = []string{"uk"}
			case "regional-immutable":
				w.putRegionalWorldClaim(t, time.Now())
				markHA(t, w.fx.rel, w.fx.sqid, "shop", rdUK)
				w.fx.srv.cfg.HARegions = nil
			case "single-first-route":
				host = "first.example.com"
				w.putRecord(t, w.fx.sqid, "shop", host, "", nil)
				attachShopClaim(t, w.fx, w.fx.sqid, "shop", host, "")
			default:
				route := rdIE
				if mode == "single-explicit-home" {
					route = "explicit.example.net"
					w.putRecord(t, w.fx.sqid, "shop", route, "ie", nil)
				}
				if mode == "single-immutable" {
					markHA(t, w.fx.rel, w.fx.sqid, "shop", rdIE)
					w.fx.srv.cfg.HARegions = nil
				}
				attachShopClaim(t, w.fx, w.fx.sqid, "shop", host, route)
			}
			st := newRDStore(w.fx.rel)
			if mode == "regional-active-later" {
				st.failGet[provision.RecordKey(w.fx.sqid, "shop", rdIE)] = true
			}
			w.fx.srv.cfg.Releases = st
			code, _, out := rawReq(t, http.MethodGet, placementsURL(w.fx, "shop", host), w.token, "")
			requireIngressRefusal(t, code, out, host)
			st.mu.Lock()
			defer st.mu.Unlock()
			if len(st.puts) > 0 {
				t.Fatalf("GET writes: %v", st.puts)
			}
		})
	}
	for _, immutable := range []bool{false, true} {
		t.Run(map[bool]string{false: "put-active", true: "put-immutable"}[immutable], func(t *testing.T) {
			w := newRegionalWorld(t, "ingress-put")
			w.fx.srv.cfg.RegionIngress = []string{ingressIP}
			w.fx.srv.cfg.HARegions = []string{"ie"}
			if immutable {
				markHA(t, w.fx.rel, w.fx.sqid, "shop", rdIE)
				w.fx.srv.cfg.HARegions = nil
			}
			st := newRDStore(w.fx.rel)
			w.fx.srv.cfg.Releases = st
			code, out := w.put(t, rdHost, rdBoth())
			requireIngressRefusal(t, code, out, rdHost)
			w.requireNoClaim(t, rdHost, "refusal")
			st.mu.Lock()
			defer st.mu.Unlock()
			if len(st.puts) > 0 {
				t.Fatalf("PUT wrote claim/index/serial: %v", st.puts)
			}
		})
	}
	t.Run("legacy-and-non-ha-success", func(t *testing.T) {
		w := newRegionalWorld(t, "ingress-legacy")
		w.fx.srv.cfg.HARegions = []string{"ie"}
		w.mustPut(t, rdHost, rdBoth())
		getPlacementsRegionalIngressOK(t, w)
		w.fx.srv.cfg.RegionIngress = []string{ingressIP}
		w.fx.srv.cfg.HARegions = nil
		getPlacementsRegionalIngressOK(t, w)
		w.mustPut(t, rdHost, rdSet("uk="+rdUK))
	})
	t.Run("drop-old-ha", func(t *testing.T) {
		w := newRegionalWorld(t, "ingress-drop")
		w.putRegionalWorldClaim(t, time.Now())
		markHA(t, w.fx.rel, w.fx.sqid, "shop", rdIE)
		w.fx.srv.cfg.RegionIngress = []string{ingressIP}
		w.fx.srv.cfg.HARegions = []string{"ie"}
		// Existing binding validation lists records once. The new guard must not read old targets again.
		st := newRDStore(w.fx.rel)
		w.fx.srv.cfg.Releases = st
		w.mustPut(t, rdHost, rdSet("uk="+rdUK))
		st.mu.Lock()
		defer st.mu.Unlock()
		n := 0
		for _, key := range st.gets {
			if key == provision.RecordKey(w.fx.sqid, "shop", rdIE) {
				n++
			}
		}
		if n > 1 {
			t.Fatalf("old target reread %d times", n)
		}
	})
	t.Run("stranger-neutral", func(t *testing.T) {
		w := newRegionalWorld(t, "ingress-stranger")
		w.fx.srv.cfg.RegionIngress = []string{ingressIP}
		w.fx.srv.cfg.HARegions = []string{"ie"}
		attachShopClaim(t, w.fx, "other", "shop", rdHost, rdIE)
		c, _, b := rawReq(t, http.MethodGet, placementsURL(w.fx, "shop", rdHost), w.token, "")
		nc, _, nb := rawReq(t, http.MethodGet, placementsURL(w.fx, "shop", "missing.example.com"), w.token, "")
		if c != nc || b != nb || c != 404 {
			t.Fatalf("stranger %d %s vs %d %s", c, b, nc, nb)
		}
	})
}
func getPlacementsRegionalIngressOK(t *testing.T, w *regionalWorld) {
	t.Helper()
	c, _, b := rawReq(t, http.MethodGet, placementsURL(w.fx, "shop", rdHost), w.token, "")
	if c != 200 || !strings.Contains(b, `"placements"`) {
		t.Fatalf("legacy = %d %s", c, b)
	}
}

func TestConfiguredIngressDeletedTarget(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(map[bool]string{false: "inactive", true: "active"}[active], func(t *testing.T) {
			w := newRegionalWorld(t, "ingress-deleted")
			w.putRegionalWorldClaim(t, time.Now().Add(-time.Minute))
			w.fx.srv.cfg.RegionIngress = []string{ingressIP}
			if active {
				w.fx.srv.cfg.HARegions = []string{"ie"}
			}
			if err := w.fx.rel.Delete(context.Background(), provision.RecordKey(w.fx.sqid, "shop", rdIE)); err != nil {
				t.Fatal(err)
			}
			w.putBox(t, rdBox("annie", "", "203.0.113.10"))
			c, _, b := rawReq(t, http.MethodGet, placementsURL(w.fx, "shop", rdHost), w.token, "")
			if active {
				requireIngressRefusal(t, c, b, rdHost)
			} else if c != 200 || !strings.Contains(b, reasonNoServingBox) {
				t.Fatalf("missing target = %d %s", c, b)
			}
			checkIngressRows(t, w, active, nil)
		})
	}
}

// checkIngressRows drives list, detail and settings, checking row-local fallback and single-mode records.
func checkIngressRows(t *testing.T, w *regionalWorld, blocked bool, st *rdStore) {
	t.Helper()
	want, detail := regionalDNSGuidance(rdHost), regionalStateDetail
	if blocked {
		want, detail = ingressMessage(rdHost), ingressDetail
	}
	for _, path := range []string{domainsURL(w.fx, w.fx.sqid, "shop"), domainGetURL(w.fx, w.fx.sqid, "shop", rdHost)} {
		if st != nil {
			st.mu.Lock()
			st.gets = nil
			st.mu.Unlock()
		}
		c, _, b := rawReq(t, http.MethodGet, path, w.token, "")
		if c != 200 {
			t.Fatalf("domain read = %d %s", c, b)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(b), &out); err != nil {
			t.Fatal(err)
		}
		if out["deployment"] == nil {
			t.Fatalf("deployment lost: %s", b)
		}
		var rows []any
		if ds, ok := out["domains"].([]any); ok {
			rows = ds
		} else {
			rows = []any{out["domain"]}
		}
		found := false
		for _, raw := range rows {
			row := raw.(map[string]any)
			if row["host"] == rdHost {
				found = true
				if row["guidance"] != want || row["detail"] != detail {
					t.Fatalf("row = %v; want %q / %q", row, want, detail)
				}
			}
			if row["host"] == "healthy.example.com" && (row["guidance"] != regionalDNSGuidance("healthy.example.com") || row["detail"] != regionalStateDetail) {
				t.Fatalf("healthy regional sibling = %v", row)
			}
			if row["host"] == "plain.example.com" && (row["records"] == nil || !strings.Contains(row["guidance"].(string), ingressIP)) {
				t.Fatalf("single row = %v", row)
			}
		}
		if !found {
			t.Fatal("regional row lost")
		}
	}
	acct, err := w.fx.st.AccountBySqid(w.fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	views := w.fx.srv.settingsDomains(withReqMemo(context.Background()), acct, "shop", nil)
	found := false
	for _, dv := range views {
		if dv.Domain == rdHost {
			found = true
			if dv.Guidance != want || dv.Detail != detail {
				t.Fatalf("settings = %+v", dv)
			}
		}
	}
	if !found {
		t.Fatal("settings row lost")
	}
	// The app's assembled view may already contain the claimed domain.
	existing := w.fx.srv.settingsDomains(withReqMemo(context.Background()), acct, "shop", []DomainView{{Domain: rdHost, Guidance: "stale"}})
	for _, dv := range existing {
		if dv.Domain == rdHost && (dv.Guidance != want || dv.Detail != detail) {
			t.Fatalf("existing settings row = %+v", dv)
		}
	}
}

func TestConfiguredIngressTargetReadFailure(t *testing.T) {
	w := newRegionalWorld(t, "ingress-read-failure")
	w.putRegionalWorldClaim(t, time.Now())
	w.fx.srv.cfg.RegionIngress = []string{ingressIP}
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", "plain.example.com", rdUK)
	healthy := domains.Claim{Host: "healthy.example.com", Account: w.fx.sqid, App: "shop", Route: rdUK, CreatedAt: time.Now().UTC().Format(time.RFC3339), Placements: []domains.Placement{{Region: "uk", Host: rdUK}}}
	if _, err := domains.SetClaimPlacements(context.Background(), w.fx.rel, healthy, nil, ""); err != nil {
		t.Fatal(err)
	}
	st := newRDStore(w.fx.rel)
	st.failGet[provision.RecordKey(w.fx.sqid, "shop", rdIE)] = true
	w.fx.srv.cfg.Releases = st
	c, _, b := rawReq(t, http.MethodGet, placementsURL(w.fx, "shop", rdHost), w.token, "")
	requireRefusal(t, "read failure", c, b, 503, placementsUnreadableMsg)
	checkIngressRows(t, w, true, st)
}

func TestConfiguredIngressSingleRowsDoNotReadTargets(t *testing.T) {
	w := newRegionalWorld(t, "ingress-single-reads")
	markHA(t, w.fx.rel, w.fx.sqid, "shop", rdIE)
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", rdHost, rdIE)
	w.fx.srv.cfg.RegionIngress = []string{ingressIP}
	w.fx.srv.cfg.HARegions = []string{"ie"}
	st := newRDStore(w.fx.rel)
	st.failGet[provision.RecordKey(w.fx.sqid, "shop", rdIE)] = true
	w.fx.srv.cfg.Releases = st
	for _, path := range []string{domainsURL(w.fx, w.fx.sqid, "shop"), domainGetURL(w.fx, w.fx.sqid, "shop", rdHost)} {
		c, _, b := rawReq(t, http.MethodGet, path, w.token, "")
		if c != 200 || !strings.Contains(b, `"records"`) || !strings.Contains(b, "Point an A record") {
			t.Fatalf("single = %d %s", c, b)
		}
	}
	acct, _ := w.fx.st.AccountBySqid(w.fx.sqid)
	w.fx.srv.settingsDomains(withReqMemo(context.Background()), acct, "shop", nil)
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, key := range st.gets {
		if key == provision.RecordKey(w.fx.sqid, "shop", rdIE) {
			t.Fatal("single-mode target read")
		}
	}
}

func TestConfiguredIngressRegionalSinks(t *testing.T) {
	for _, immutable := range []bool{false, true} {
		t.Run(map[bool]string{false: "active", true: "immutable"}[immutable], func(t *testing.T) {
			w := newRegionalWorld(t, "ingress-sinks")
			w.putRegionalWorldClaim(t, time.Now())
			w.fx.srv.cfg.RegionIngress = []string{ingressIP}
			if immutable {
				markHA(t, w.fx.rel, w.fx.sqid, "shop", rdUK)
			} else {
				w.fx.srv.cfg.HARegions = []string{"ie"}
			}
			attachShopClaim(t, w.fx, w.fx.sqid, "shop", "plain.example.com", rdIE)
			checkIngressRows(t, w, true, nil)
		})
	}
}

func TestConfiguredIngressMemoAndProof(t *testing.T) {
	w := newRegionalWorld(t, "ingress-memo")
	w.fx.srv.delegationZone = "acme.example.org"
	w.putRegionalWorldClaim(t, time.Now())
	w.fx.srv.cfg.RegionIngress = []string{ingressIP}
	c := *w.claim(t, rdHost)
	c.Host = "second.example.com"
	c.Pending = true
	c.Wildcard = true
	// Preserve the proof and delegation fields while changing only regional DNS guidance.
	st := newRDStore(w.fx.rel)
	w.fx.srv.cfg.Releases = st
	st.failGet[provision.RecordKey(w.fx.sqid, "shop", rdUK)] = true
	ctx := withReqMemo(context.Background())
	for _, host := range []string{rdHost, c.Host} {
		claim := c
		claim.Host = host
		item := w.fx.srv.domainItem(ctx, claim, nil, nil, w.fx.srv.dnsTargets(ctx), time.Now(), false)
		if item.Detail != ingressDetail || !strings.Contains(item.Guidance, ingressMessage(host)) {
			t.Fatalf("row = %+v", item)
		}
		if len(item.Records) != 2 || item.Records[0].Set != "acme" || item.Records[1].Set != "verify" {
			t.Fatalf("proof/delegation lost: %+v", item.Records)
		}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, host := range []string{rdIE, rdUK} {
		n := 0
		for _, key := range st.gets {
			if key == provision.RecordKey(w.fx.sqid, "shop", host) {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("target %s read %d times, want once including failure", host, n)
		}
	}
}

func TestConfiguredIngressTeamScopeNeutrality(t *testing.T) {
	w := newTeamWorld(t, "ingress-team")
	w.fx.srv.cfg.RegionIngress = []string{ingressIP}
	w.fx.srv.cfg.HARegions = []string{w.fx.srv.cfg.HomeRegion, "ie"}
	putRegionalClaim(t, w.fx.rel, rdHost, "bab", "titogo", "mine.go.tito.io", false, false)
	st := newRDStore(w.fx.rel)
	w.fx.srv.cfg.Releases = st
	nc, _, nb := rawReq(t, http.MethodGet, w.url("/domains/missing.example.com"), w.team, "")
	c, _, b := rawReq(t, http.MethodGet, w.url("/domains/"+rdHost+"/placements"), w.team, "")
	if c != 404 || c != nc || b != nb {
		t.Fatalf("team = %d %s; missing = %d %s", c, b, nc, nb)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, key := range st.gets {
		if strings.Contains(key, "/instances/") {
			t.Fatalf("out-of-scope target read %s", key)
		}
	}
}

func TestConfiguredIngressPendingTakeoverIgnoresOldTargets(t *testing.T) {
	w := newRegionalWorld(t, "ingress-takeover")
	foreign := domains.Claim{Schema: 1, Host: rdHost, Account: "other", App: "other", Route: "secret.example.net", Pending: true, CreatedAt: time.Now().Add(-48 * time.Hour).Format(time.RFC3339)}
	raw, err := json.Marshal(foreign)
	if err != nil {
		t.Fatal(err)
	}
	putFixtureObject(t, w.fx.rel, domains.ClaimKey(rdHost), raw)
	w.fx.srv.cfg.RegionIngress = []string{ingressIP}
	w.fx.srv.cfg.HARegions = []string{"ie"}
	st := newRDStore(w.fx.rel)
	w.fx.srv.cfg.Releases = st
	w.mustPut(t, rdHost, rdSet("uk="+rdUK))
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, key := range st.gets {
		if strings.Contains(key, "secret.example.net") {
			t.Fatalf("read pending owner's target %s", key)
		}
	}
}

func TestConfiguredIngressPlacementsPublicUnion(t *testing.T) {
	w := newRegionalWorld(t, "ingress-public-union")
	w.putRegionalWorldClaim(t, time.Now())
	w.fx.srv.cfg.RegionIngress = []string{ingressIP, "192.0.2.1"}
	w.fx.srv.cfg.EdgeIPs = []string{"192.0.2.1"}
	w.fx.srv.cfg.HARegions = []string{"ie"}
	code, _, out := rawReq(t, http.MethodGet, placementsURL(w.fx, "shop", rdHost), w.token, "")
	want := "Placement readiness for shop.example.com is unavailable here. For DNS, use the configured public ingress addresses: 192.0.2.1, 192.0.2.90."
	requireRefusal(t, "public union", code, out, 409, want)
}
