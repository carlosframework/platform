package provision

import (
	"testing"
)

// The Reconcile scan's selector (S3 polling part 4, spec §3.1 rules 1-7),
// row by row. Everything else about the filtered pass is in
// judgeselect_diff_test.go (package provision_test, which can use judgediff).

// selRec is a listed record whose body decoded: account acct, app app, host
// host, in region region and pool pool.
func selRec(acct, app, host, region, pool string) ListedRecord {
	rec := Record{Schema: 1, Account: acct, App: app, Host: host, Region: region, Pool: pool, Channel: "edge"}
	return ListedRecord{Key: RecordKey(acct, app, host), Account: acct, App: app, Host: host, Rec: &rec}
}

func TestReconcileSelectorRules(t *testing.T) {
	box := ReconcileConfig{Region: "ie", Pools: []string{"", "hapair"}, Judge: NewLifetimeJudge(), JudgeSelected: true}
	hub := box
	hub.FleetOwners = func() (map[string]string, error) { return map[string]string{}, nil }
	watched := box
	watched.ReplicaWatched = func(host string) bool { return host == "w.example.com" }

	static := selRec("bac", "site", "s.example.com", "us", "")
	off := false
	static.Rec.Kind, static.Rec.Hibernate = "static", &off
	undecodable := ListedRecord{Key: RecordKey("bac", "app0", "u.example.com"), Account: "bac", App: "app0", Host: "u.example.com", Raw: []byte("{not")}

	remote := selRec("bac", "far", "r.example.com", "us", "")
	cases := []struct {
		name   string
		cfg    ReconcileConfig
		local  scanLocal
		listed []ListedRecord
		key    string
		want   bool
	}{
		{"rule 1: in scope by region", box, scanLocal{}, []ListedRecord{selRec("bac", "app0", "a.example.com", "ie", "")}, RecordKey("bac", "app0", "a.example.com"), true},
		{"rule 1: in scope by pool", box, scanLocal{}, []ListedRecord{selRec("bac", "app0", "a.example.com", "ie", "hapair")}, RecordKey("bac", "app0", "a.example.com"), true},
		{"rule 1: a pool this box does not serve", box, scanLocal{}, []ListedRecord{selRec("bac", "app0", "a.example.com", "ie", "other")}, RecordKey("bac", "app0", "a.example.com"), false},
		{"rule 1: everywhere-class kind", box, scanLocal{}, []ListedRecord{static}, static.Key, true},
		{"rule 2: a local row", box, scanLocal{rows: map[string]bool{"r.example.com": true}}, []ListedRecord{remote}, remote.Key, true},
		{"rule 3: a host two keys in different apps name", box, scanLocal{}, []ListedRecord{remote, selRec("cad", "other", "r.example.com", "au", "")}, remote.Key, true},
		{"rule 4: a fleet-placed body on the hub", hub, scanLocal{}, []ListedRecord{selRec("bac", "app0", "f.example.com", "fleet/acme", "")}, RecordKey("bac", "app0", "f.example.com"), true},
		{"rule 4: a fleet-placed body off the hub", box, scanLocal{}, []ListedRecord{selRec("bac", "app0", "f.example.com", "fleet/acme", "")}, RecordKey("bac", "app0", "f.example.com"), false},
		{"rule 5: a replica-watched host", watched, scanLocal{}, []ListedRecord{selRec("bac", "app0", "w.example.com", "us", "")}, RecordKey("bac", "app0", "w.example.com"), true},
		{"rule 6: a journal host with its route row", box, scanLocal{rows: map[string]bool{"r.example.com": true}, journals: map[string]bool{"r.example.com": true}}, []ListedRecord{remote}, remote.Key, true},
		{"rule 6: a journal host whose route row is gone", box, scanLocal{journals: map[string]bool{"r.example.com": true}}, []ListedRecord{remote}, remote.Key, true},
		{"rule 7: the app has an in-scope record", box, scanLocal{}, []ListedRecord{selRec("bac", "far", "a.example.com", "ie", ""), remote}, remote.Key, true},
		{"rule 7': the re-scan judges a key the pass's scan judged", box, scanLocal{rescan: true, skipped: map[string]bool{}}, []ListedRecord{remote}, remote.Key, true},
		{"rule 7': the re-scan judges a key the pass's scan never listed", box, scanLocal{rescan: true, skipped: map[string]bool{"other": true}}, []ListedRecord{remote}, remote.Key, true},
		{"rule 7': the re-scan skips a key the pass's scan skipped", box, scanLocal{rescan: true, skipped: map[string]bool{remote.Key: true}}, []ListedRecord{remote}, remote.Key, false},
		{"an undecodable body is judged", box, scanLocal{}, []ListedRecord{undecodable}, undecodable.Key, true},
		{"a remote, unrelated record is skipped", box, scanLocal{rows: map[string]bool{"x.example.com": true}, journals: map[string]bool{"y.example.com": true}}, []ListedRecord{remote, selRec("bac", "app0", "a.example.com", "ie", "")}, remote.Key, false},
	}
	for _, c := range cases {
		sel := c.cfg.reconcileSelector(c.local)
		if sel == nil {
			t.Errorf("%s: no selector on a JudgeSelected pass", c.name)
			continue
		}
		judge, cov := selectJudged(c.listed, sel)
		if judge[c.key] != c.want {
			t.Errorf("%s: judged %v, want %v (coverage %+v)", c.name, judge[c.key], c.want, cov)
		}
		if c.want && cov.SkippedHosts[c.listed[0].Host] && c.key == c.listed[0].Key {
			t.Errorf("%s: the judged key's host is in SkippedHosts", c.name)
		}
	}
}

// The selector is nil, a full pass exactly as today, unless the pass asks
// for it, and whenever HA ingress runs from the scan (rule 8) or the pass has
// no judge (it reads no slot, so there is nothing to save).
func TestReconcileSelectorNilUnlessSelected(t *testing.T) {
	base := ReconcileConfig{Region: "ie", Judge: NewLifetimeJudge()}
	if base.reconcileSelector(scanLocal{}) != nil {
		t.Fatal("JudgeSelected false: a selector")
	}
	on := base
	on.JudgeSelected = true
	if on.reconcileSelector(scanLocal{}) == nil {
		t.Fatal("JudgeSelected: no selector")
	}
	ha := on
	ha.HAIngress = func([]Record, error) {}
	if ha.reconcileSelector(scanLocal{}) != nil {
		t.Fatal("HA ingress from the scan: a selector (rule 8)")
	}
	noJudge := on
	noJudge.Judge = nil
	if noJudge.reconcileSelector(scanLocal{}) != nil {
		t.Fatal("no judge: a selector")
	}
}
