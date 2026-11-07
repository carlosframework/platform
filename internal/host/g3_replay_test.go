package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/steering"
)

func replayShapes(t *testing.T) map[string]edgesFile {
	t.Helper()
	raw, err := os.ReadFile("testdata/g3-replay.json")
	if err != nil {
		t.Fatal(err)
	}
	var shapes map[string]edgesFile
	if err = json.Unmarshal(raw, &shapes); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][3]int{"fixed-ie": {325, 70, 4}, "fixed-us": {74, 15, 1}, "fixed-au": {74, 14, 1}, "fixed-uk": {82, 18, 1}, "member": {4, 0, 0}} {
		f := shapes[name]
		got := [3]int{len(f.Hosts), 0, 0}
		for _, h := range f.Hosts {
			if h.Alias {
				got[1]++
			}
			if h.Wildcard {
				got[2]++
			}
		}
		if got != want {
			t.Fatalf("%s shape = %v, want %v", name, got, want)
		}
	}
	return shapes
}

func replayPut(t *testing.T, s release.Store, key string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	_, tag, err := s.Get(t.Context(), key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err = s.Put(t.Context(), key, raw, tag); err != nil {
		t.Fatal(err)
	}
}

func replayFixedWorld(t *testing.T, s release.Store, at time.Time) (map[string]edgesFile, []provision.Record) {
	t.Helper()
	shapes := replayShapes(t)
	owners := map[string]string{}
	all := map[string]edgeHost{}
	locations := map[string]string{}
	for _, name := range []string{"fixed-ie", "fixed-us", "fixed-au", "fixed-uk", "member"} {
		for h := range shapes[name].Hosts {
			if _, ok := locations[h]; !ok {
				locations[h] = shapes[name].Placement
			}
		}
	}
	for _, f := range shapes {
		for host, h := range f.Hosts {
			all[host] = h
			owners[h.Account] = ""
		}
	}
	var accounts []string
	for a := range owners {
		if a != "" {
			accounts = append(accounts, a)
		}
	}
	sort.Strings(accounts)
	for i, a := range accounts {
		owners[a] = seedAccount(t, s, int64(8000+i), "replay-"+a)
	}
	var names []string
	for h, v := range all {
		if !v.Alias && !strings.HasPrefix(h, "*.") && v.Role != "wildcard" {
			names = append(names, h)
		}
	}
	sort.Strings(names)
	var records []provision.Record
	steered := 0
	for _, h := range names {
		v := all[h]
		rec := provision.Record{Schema: 1, Account: owners[v.Account], App: v.App, Host: h, Channel: "stable", Region: locations[h], CreatedAt: at.Add(-time.Hour)}
		if _, member := shapes["member"].Hosts[h]; member {
			rec.Pool = "hapair"
			rec.HA = true
		}
		if rec.Account == "" || rec.App == "" {
			continue
		}
		if steered < 70 && strings.HasSuffix(h, ".oncarlos.test") {
			rec.Steering = "latency"
			steered++
		}
		if err := provision.CreateRecord(t.Context(), s, rec); err != nil {
			t.Fatal(err)
		}
		records = append(records, rec)
	}
	for name, f := range shapes {
		for h, v := range f.Hosts {
			v.Account = owners[v.Account]
			f.Hosts[h] = v
		}
		f.Generation = at.Format(time.RFC3339)
		shapes[name] = f
		if name != "member" {
			replayPut(t, s, edgesfile.Key(f.Box), f)
			if err := status.WriteBox(t.Context(), s, status.Box{Label: f.Box, GeneratedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}
	}
	return shapes, records
}

func replayChurn(t *testing.T, s release.Store, records []provision.Record, cycle int) {
	t.Helper()
	rec := records[cycle%len(records)]
	rec.Channel = fmt.Sprintf("churn-%02d", cycle)
	_, tag, err := s.Get(t.Context(), provision.RecordKey(rec.Account, rec.App, rec.Host))
	if err != nil {
		t.Fatal(err)
	}
	if err = provision.UpdateRecord(t.Context(), s, rec, tag); err != nil {
		t.Fatal(err)
	}
}

func TestG3ReplaySteeringAndDomains(t *testing.T) {
	t.Setenv("CARLOS_HOST_CLAIM", "")
	t.Setenv("CARLOS_REGION_HA", "")
	for k, v := range map[string]string{"AWS_ACCESS_KEY_ID": "replay", "AWS_SECRET_ACCESS_KEY": "replay", "AWS_SESSION_TOKEN": "", "AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "", "AWS_CONFIG_FILE": "/dev/null", "AWS_SHARED_CREDENTIALS_FILE": "/dev/null", "AWS_REGION": "eu-west-1", "AWS_EC2_METADATA_DISABLED": "true"} {
		t.Setenv(k, v)
	}
	at := time.Now().UTC()
	s := release.NewDirStore(t.TempDir())
	shapes, records := replayFixedWorld(t, s, at)
	fake := &g3Route53{t: t, records: map[string]g3DNSRecord{}, checks: map[string]types.HealthCheck{}, tags: map[string][]types.Tag{}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	client, err := steering.NewClient(t.Context(), func(o *route53.Options) {
		o.BaseEndpoint = &server.URL
		o.HTTPClient = g3LocalHTTPClient{server.URL, server.Client()}
	})
	if err != nil {
		t.Fatal(err)
	}
	pass := steeringPassFor(s, client, "ZG3TEST", "oncarlos.test", nil)
	type box struct {
		reg       *registry.Registry
		cache     *domains.ClaimCache
		auth      *assetAuthority
		aliases   []registry.RouteAlias
		wildcards []registry.WildcardDomain
		region    string
	}
	boxes := map[string]*box{}
	claims := map[string]domains.Claim{}
	for _, name := range []string{"fixed-ie", "fixed-us", "fixed-au", "fixed-uk"} {
		f := shapes[name]
		b := &box{reg: edgesTestRegistry(t), cache: &domains.ClaimCache{}, auth: newAssetAuthority(nil), region: f.Placement}
		boxes[name] = b
		for host, h := range f.Hosts {
			if h.Alias {
				parent := strings.TrimPrefix(host, "*.")
				claims[parent] = domains.Claim{Schema: 1, Host: parent, Account: h.Account, App: h.App, Route: h.TargetHost, Wildcard: h.Wildcard, Catchall: h.Wildcard}
				continue
			}
			if h.Role == "wildcard" || strings.HasPrefix(host, "*.") {
				continue
			}
			if err = b.reg.Upsert(registry.Route{Host: host, Account: h.Account, App: h.App, Kind: "service", Addr: "192.0.2.200:3000", Status: "ready", Provisioned: true}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range claims {
		replayPut(t, s, domains.ClaimKey(c.Host), c)
	}
	oldEpoch := boxHAIngress.epoch
	oldRoutes, oldAliases, oldRegional := boxHAIngress.routes.Load(), boxHAIngress.aliases.Load(), boxHAIngress.regional.Load()
	boxHAIngress.routes.Store(nil)
	t.Cleanup(func() {
		boxHAIngress.routes.Store(oldRoutes)
		boxHAIngress.aliases.Store(oldAliases)
		boxHAIngress.regional.Store(oldRegional)
		boxHAIngress.epoch = oldEpoch
	})
	var dnsBefore map[string]g3DNSRecord
	var writes int
	for cycle := 0; cycle <= 10; cycle++ {
		if cycle == 1 {
			for i := 0; i < 3; i++ {
				f := shapes["member"]
				f.Box = fmt.Sprintf("g-%020x", i+1)
				f.BoxID = f.Box
				f.EIP = fmt.Sprintf("203.0.113.%d", i+1)
				replayPut(t, s, edgesfile.Key(f.Box), f)
				stamp := time.Now()
				if i == 2 {
					stamp = stamp.Add(-time.Hour)
				}
				if err := status.WriteBox(t.Context(), s, status.Box{Label: f.Box, GeneratedAt: stamp}); err != nil {
					t.Fatal(err)
				}
			}
		}
		if cycle == 6 {
			if err = s.Delete(t.Context(), edgesfile.Key("g-00000000000000000003")); err != nil {
				t.Fatal(err)
			}
		}
		if cycle > 0 {
			replayChurn(t, s, records, cycle)
		}
		if err = pass(t.Context()); err != nil {
			t.Fatalf("cycle %d steering: %v", cycle, err)
		}
		fake.mu.Lock()
		if len(fake.records) != 284 || len(fake.checks) != 4 {
			t.Errorf("cycle %d: DNS records=%d checks=%d, want 284/4", cycle, len(fake.records), len(fake.checks))
		}
		for _, rr := range fake.records {
			if strings.HasPrefix(rr.SetIdentifier, "g-") {
				t.Errorf("member steered: %+v", rr)
			}
		}
		if cycle == 0 {
			dnsBefore = map[string]g3DNSRecord{}
			for k, v := range fake.records {
				dnsBefore[k] = v
			}
			writes = fake.writes
		} else if !reflect.DeepEqual(dnsBefore, fake.records) || writes != fake.writes {
			t.Errorf("cycle %d: member/churn changed DNS or issued writes", cycle)
		}
		fake.mu.Unlock()
		for name, b := range boxes {
			cfg := domains.Config{AppsDomain: "oncarlos.test", Resolve: func(string) ([]string, error) { return []string{fmt.Sprintf("198.51.100.%d", cycle%4+1)}, nil }, Now: func() time.Time { return at.Add(time.Duration(cycle) * 30 * time.Second) }, EdgeIPs: func() []string { return edgesfile.EdgeIPs(t.Context(), s, nil, time.Now()) }}
			if err = domainsDuty(func(ctx context.Context) error { return domains.Reconcile(ctx, s, b.reg, cfg) }).run(t.Context()); err != nil {
				t.Fatal(err)
			}
			complete, e := aliasPassReportingComplete(t.Context(), s, b.reg, b.cache, b.auth, b.region, false)
			if e != nil || !complete {
				t.Fatalf("%s cycle %d aliases incomplete: %v", name, cycle, e)
			}
			if err = domains.StampHealth(t.Context(), b.reg, cfg, nil); err != nil {
				t.Fatal(err)
			}
			aliases, e := b.reg.ListAliases()
			if e != nil {
				t.Fatal(e)
			}
			for i := range aliases {
				if aliases[i].DNSStatus != "pointing" || aliases[i].DNSCheckedAt != cfg.Now().Unix() {
					t.Fatalf("%s cycle %d alias health: %+v", name, cycle, aliases[i])
				}
				aliases[i].DNSCheckedAt = 0
			}
			wildcards, e := b.reg.ListWildcardDomains()
			if e != nil {
				t.Fatal(e)
			}
			if cycle == 0 {
				if len(aliases) == 0 || len(wildcards) == 0 {
					t.Fatalf("%s empty alias/wildcard baseline", name)
				}
				targets := map[string]string{}
				for _, a := range aliases {
					targets[a.Alias] = a.Host
				}
				for h, v := range shapes[name].Hosts {
					if v.Alias && targets[h] != v.TargetHost {
						t.Fatalf("%s alias %s = %q, want %q", name, h, targets[h], v.TargetHost)
					}
				}
				b.aliases = aliases
				b.wildcards = wildcards
			} else if !reflect.DeepEqual(b.aliases, aliases) || !reflect.DeepEqual(b.wildcards, wildcards) {
				t.Fatalf("%s cycle %d aliases/wildcards changed", name, cycle)
			}
		}
	}
	t.Logf("11 cycles, 30s record churn, %d records, %d claims, 284 latency sets, 4 fixed boxes, 3 members", len(records), len(claims))
}

func TestG3ReplayDepartures(t *testing.T) {
	x := newG3Departure(t, 1)
	shapes, records := replayFixedWorld(t, x.store, x.start)
	x.records = append(x.records, records...)
	home := shapes["fixed-ie"]
	home.DataBucket = x.dead.Scope.DataBucket
	home.SecretsKeyFP = x.dead.Scope.SecretsKeyFP
	replayPut(t, x.store, edgesfile.Key(home.Box), home)
	thirdIID := "i-3123456789abcdef0"
	thirdRef := groupReferenceOf(x.dead.Account, thirdIID)
	_, identity := x.signer.Record(t, thirdRef, x.dead.Account, x.dead.Scope.CloudRegion, thirdIID)
	if _, err := x.store.Put(t.Context(), boxid.Key(thirdRef), identity, ""); err != nil {
		t.Fatal(err)
	}
	for i, b := range []struct{ ref, ip string }{{x.peer.Ref, "203.0.113.1"}, {thirdRef, "203.0.113.2"}, {x.dead.Ref, "203.0.113.3"}} {
		f := shapes["member"]
		f.Box = b.ref
		f.BoxID = b.ref
		f.EIP = b.ip
		f.Region = x.dead.Scope.CloudRegion
		f.Placement = x.dead.Scope.Placement
		f.DataBucket = x.dead.Scope.DataBucket
		f.SecretsKeyFP = x.dead.Scope.SecretsKeyFP
		replayPut(t, x.store, edgesfile.Key(f.Box), f)
		if i == 2 {
			var err error
			_, x.edgesTag, err = x.store.Get(t.Context(), x.edgesKey)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	x.expiry = x.start.Add(-time.Second)
	x.putLock(t, x.dead, 5, x.expiry)
	x.reconcile(t)
	if d := x.row(t); d.ProofKey == "" || d.ProofDigest == "" {
		t.Fatal("termination proof missing")
	}
	retired := -time.Second
	for cycle := 0; cycle <= 10; cycle++ {
		x.now = x.start.Add(time.Duration(cycle) * 30 * time.Second)
		if cycle > 0 {
			replayChurn(t, x.store, records, cycle)
			x.reconcile(t)
		}
		if err := x.c.step(t.Context()); err != nil {
			t.Fatalf("cycle %d departure: %v", cycle, err)
		}
		d := x.row(t)
		if d.Phase == "complete" && retired < 0 {
			retired = x.now.Sub(x.start)
		}
		if d.LastError == "blocked" || d.RetryCount != 0 || x.pages != 0 {
			t.Fatalf("cycle %d: %+v pages=%d", cycle, d, x.pages)
		}
		for _, name := range []string{"fixed-ie", "fixed-us", "fixed-au", "fixed-uk"} {
			if _, _, err := x.store.Get(t.Context(), edgesfile.Key(shapes[name].Box)); err != nil {
				t.Fatal("fixed edges removed", err)
			}
		}
		for _, ref := range []string{x.peer.Ref, thirdRef} {
			if _, _, err := x.store.Get(t.Context(), edgesfile.Key(ref)); err != nil {
				t.Fatal("live member removed", err)
			}
		}
	}
	if x.row(t).Phase != "complete" || retired > 5*time.Minute {
		t.Fatalf("dead member not retired within 5m: %+v", x.row(t))
	}
	if _, _, err := x.store.Get(t.Context(), x.edgesKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dead edges retained", err)
	}
	if _, _, acks := x.queue.counts(); acks != 1 {
		t.Fatalf("acknowledgements=%d", acks)
	}
	timer, err := x.a.Registry.GetTimer(x.records[0].Host, "reminder")
	if err != nil || timer == nil || timer.Registration != "original" {
		t.Fatalf("wake duty not imported: %+v %v", timer, err)
	}
	t.Logf("%d records, one write/30s: retired at %s with wake duty imported", len(x.records), retired)
}
