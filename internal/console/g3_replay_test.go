package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/status"
)

func TestG3ReplayConsole(t *testing.T) {
	o, observed, signer := haFixture(t)
	fx := newConsoleFixtureOn(t, true, observed)
	operator := "operator@example.test"
	if err := fx.st.AddMember(OpsAccountID, operator, RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", operator, time.Now()); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, operator, "g3-replay")
	fx.srv.cfg.EdgeIPs = nil
	fx.srv.cli.instances = newRateLimiter(10000, time.Minute)
	fx.srv.cli.domainsCeiling = newRateLimiter(10000, time.Minute)
	fx.srv.cfg.HomeRegion = "ie"
	raw, err := os.ReadFile("../host/testdata/g3-replay.json")
	if err != nil {
		t.Fatal(err)
	}
	var shapes map[string]map[string]any
	if err = json.Unmarshal(raw, &shapes); err != nil {
		t.Fatal(err)
	}
	if err = observed.Delete(t.Context(), edgesfile.Key("leo")); err != nil {
		t.Fatal(err)
	}
	o.config.Regions = map[string]haCoordinates{}
	o.config.FixedBoxes = map[string]haFixedBox{}
	now := time.Now().UTC()
	publish := func(f map[string]any, stamp time.Time, iid string) {
		t.Helper()
		ref := f["box"].(string)
		f["generation"] = now.Format(time.RFC3339Nano)
		f["secrets_key_fp"] = haTestFP
		body, e := json.Marshal(f)
		if e != nil {
			t.Fatal(e)
		}
		putFixtureObject(t, fx.rel, edgesfile.Key(ref), body)
		place, _ := f["placement"].(string)
		putSizeReport(t, fx.rel, ref, place, stamp, &status.BoxMetrics{Release: rdFloor(), AliasesRead: true, InstanceID: iid})
		_, body = signer.Record(t, ref, moveTestAccount, f["region"].(string), iid)
		haPut(t, observed, boxid.Key(ref), body)
	}
	for i, code := range []string{"ie", "us", "au", "uk"} {
		f := shapes["fixed-"+code]
		iid := fmt.Sprintf("i-%017x", 100+i)
		o.config.Regions[code] = haCoordinates{AWSRegion: f["region"].(string), DataBucket: f["data_bucket"].(string), DataBucketRegion: f["data_bucket_region"].(string), HAPools: []string{"hapair"}}
		o.config.FixedBoxes[f["box"].(string)] = haFixedBox{RegionCode: code, InstanceID: iid}
		publish(f, now, iid)
	}
	o.config.home = "ie"
	o.config.universe = []string{"ie", "us", "au", "uk"}
	activeAsNow(t, fx.srv)
	before, _, err := provision.ReadHostsState(t.Context(), fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	baselineRoster, err := (HostsActivation{Releases: fx.rel, Registry: fx.srv.cfg.Registry}).Roster(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for h := range shapes["fixed-ie"]["hosts"].(map[string]any) {
		if !strings.HasPrefix(h, "*.") {
			hosts = append(hosts, h)
		}
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		if _, err = provision.MarkHostUsed(t.Context(), fx.rel, provision.HostUse{Host: h, Account: fx.sqid, App: "shop", Source: "replay", At: now}); err != nil {
			t.Fatal(err)
		}
	}
	var aliases []string
	for h, v := range shapes["fixed-ie"]["hosts"].(map[string]any) {
		r := v.(map[string]any)
		if r["alias"] == true && !strings.HasPrefix(h, "*.") {
			aliases = append(aliases, h)
		}
	}
	sort.Strings(aliases)
	for _, h := range aliases {
		r := shapes["fixed-ie"]["hosts"].(map[string]any)[h].(map[string]any)
		attachShopClaim(t, fx, fx.sqid, "shop", h, r["target_host"].(string))
	}
	record := provision.Record{Schema: 1, Account: fx.sqid, App: "shop", Host: "churn.replay.example.test", Channel: "stable", Region: "us", CreatedAt: now}
	if err = provision.CreateRecord(t.Context(), fx.rel, record); err != nil {
		t.Fatal(err)
	}
	memberKeys := []string{}
	var advice map[string]string
	for cycle := 0; cycle <= 10; cycle++ {
		if cycle == 1 {
			for i := 0; i < 3; i++ {
				body, _ := json.Marshal(shapes["member"])
				var f map[string]any
				if err = json.Unmarshal(body, &f); err != nil {
					t.Fatal(err)
				}
				iid := fmt.Sprintf("i-%017x", 200+i)
				ref := haGroupReference(moveTestAccount, iid)
				f["box"] = ref
				f["box_id"] = ref
				f["eip"] = fmt.Sprintf("203.0.113.%d", i+1)
				stamp := now
				if i == 2 {
					stamp = now.Add(-time.Hour)
				}
				publish(f, stamp, iid)
				memberKeys = append(memberKeys, edgesfile.Key(ref))
			}
		}
		if cycle == 6 {
			if err = fx.rel.Delete(t.Context(), memberKeys[2]); err != nil {
				t.Fatal(err)
			}
		}
		if cycle > 0 {
			record.Channel = fmt.Sprintf("churn-%d", cycle)
			_, tag, e := fx.rel.Get(t.Context(), provision.RecordKey(record.Account, record.App, record.Host))
			if e != nil {
				t.Fatal(e)
			}
			if e = provision.UpdateRecord(t.Context(), fx.rel, record, tag); e != nil {
				t.Fatal(e)
			}
		}
		o.current.Store(o.observe(context.Background(), time.Now()))
		fx.srv.haCapacity.Store(o)
		if cycle >= 1 && cycle < 6 {
			for _, k := range memberKeys {
				ref := strings.TrimSuffix(strings.TrimPrefix(k, edgesfile.Prefix), ".json")
				if !o.current.Load().provenGroupMember("", ref) {
					t.Fatalf("cycle %d: member unproved %s", cycle, ref)
				}
			}
		}
		for _, place := range []string{"", "us", "au", "uk"} {
			if refusal := fx.srv.hostsCoverageRefusal(t.Context(), place); refusal != nil {
				t.Fatalf("cycle %d region %s history refusal: %+v", cycle, place, refusal)
			}
		}
		for _, h := range hosts {
			if !marked(t, fx.rel, h) {
				t.Fatalf("history lost %s", h)
			}
		}
		if ref := fx.srv.gateDataCreate(t.Context(), "fresh.replay.example.test", ""); ref != nil {
			t.Fatalf("fresh hostname refused: %+v", ref)
		}
		if marked(t, fx.rel, "fresh.replay.example.test") {
			t.Fatal("fresh name became used")
		}
		after, _, e := provision.ReadHostsState(t.Context(), fx.rel)
		if e != nil || !reflect.DeepEqual(before, after) {
			t.Fatalf("history changed: %v", e)
		}
		roster, e := (HostsActivation{Releases: fx.rel, Registry: fx.srv.cfg.Registry}).Roster(t.Context())
		if e != nil {
			t.Fatal(e)
		}
		wantTargets := len(baselineRoster.Targets)
		if cycle >= 1 && cycle < 6 {
			wantTargets += 3
		} else if cycle >= 6 {
			wantTargets += 2
		}
		if len(roster.Targets) != wantTargets {
			t.Fatalf("roster targets=%d want=%d", len(roster.Targets), wantTargets)
		}
		fx.srv.edgeFold.mu.Lock()
		fx.srv.edgeFold.at = time.Now().Add(-edgeFoldTTL - time.Second)
		fx.srv.edgeFold.mu.Unlock()
		got := map[string]string{}
		for _, h := range aliases {
			code, _, out := rawReq(t, http.MethodGet, domainGetURL(fx, fx.sqid, "shop", h), token, "")
			if code != 200 {
				t.Fatalf("domain %s: %d %s", h, code, out)
			}
			for _, ip := range []string{"203.0.113.1", "203.0.113.2", "203.0.113.3"} {
				if strings.Contains(out, ip) {
					t.Fatalf("member address in DNS advice: %s", out)
				}
			}
			for i := 1; i <= 4; i++ {
				ip := fmt.Sprintf("198.51.100.%d", i)
				if !strings.Contains(out, ip) {
					t.Fatalf("fixed address %s missing: %s", ip, out)
				}
			}
			p := getPlacements(t, fx, token, h)
			for _, pl := range p.Placements {
				if !pl.Ready {
					t.Fatalf("placement no longer ready: %+v", p)
				}
				for i := 1; i <= 3; i++ {
					if strings.Contains(string(pl.Boxes), fmt.Sprintf("203.0.113.%d", i)) {
						t.Fatalf("member address offered: %s", pl.Boxes)
					}
				}
			}
			got[h] = p.Route
		}
		if cycle == 0 {
			advice = got
		} else if !reflect.DeepEqual(advice, got) {
			t.Fatal("alias placement moved")
		}
	}
	t.Logf("11 logical 30s cycles, %d alias advice/placement reads per cycle, %d used names; live and stale proven members preserve history", len(aliases), len(hosts))
}
