package domains

import (
	"context"
	"encoding/json"
	"sort"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// #1653, Astra R2: a no-removal pass adds and updates regional_domains but
// removes nothing. A claim no longer desired keeps its set, and a desired set
// keeps any key it lacks; either leaves the pass incomplete. Without the flag
// both go.
func TestWriteRegionalNoRemovalKeepsRows(t *testing.T) {
	t.Parallel()
	for _, noRemoval := range []bool{true, false} {
		reg, err := registry.Open(t.TempDir() + "/registry.db")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { reg.Close() })
		row := func(host, target string) registry.RegionalDomain {
			return registry.RegionalDomain{Host: host, Target: target, Account: "bab", App: "shop", Region: "uk", CreatedAt: 1}
		}
		existing := []registry.RegionalDomain{row("a.example", "a-uk.example.net"), row("*.a.example", "a-uk.example.net"),
			row("b.example", "b-uk.example.net"), row("*.b.example", "b-uk.example.net")}
		if err := reg.ReplaceRegionalSet("a.example", existing[:2]); err != nil {
			t.Fatal(err)
		}
		if err := reg.ReplaceRegionalSet("b.example", existing[2:]); err != nil {
			t.Fatal(err)
		}
		// a is gone from the claims; b is desired with a new target and
		// without its star.
		desired := map[string]registry.RegionalDomain{"b.example": row("b.example", "")}
		incomplete := writeRegional(reg, existing, desired, nil, noRemoval)
		got, err := reg.ListRegional()
		if err != nil {
			t.Fatal(err)
		}
		hosts := map[string]string{}
		for _, d := range got {
			hosts[d.Host] = d.Target
		}
		if noRemoval {
			want := map[string]string{"a.example": "a-uk.example.net", "*.a.example": "a-uk.example.net", "b.example": "", "*.b.example": "b-uk.example.net"}
			if !incomplete || len(hosts) != len(want) {
				t.Fatalf("no-removal: incomplete=%v rows %v, want %v", incomplete, hosts, want)
			}
			for h, tg := range want {
				if got, ok := hosts[h]; !ok || got != tg {
					t.Fatalf("no-removal: rows %v, want %v", hosts, want)
				}
			}
			continue
		}
		if incomplete || len(hosts) != 1 || hosts["b.example"] != "" {
			t.Fatalf("ordinary: incomplete=%v rows %v, want b.example alone, denied", incomplete, hosts)
		}
	}
}

// A regional binding whose claim has left the listing, or been replaced by a
// pending one,
// on a pass that is incomplete for another reason too (an unreadable claim):
// the no-removal pass keeps the binding and reports incomplete, and the
// ordinary pass that follows removes it.
func TestNoRemovalPassKeepsRegionalBinding(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"missing", "pending"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			e := newAliasEnv(t)
			c := regionalClaim()
			putRegional(t, e.store, c)
			addRoute(t, e.reg, "other.example.com", "bab", "other")
			putClaim(t, e.store, Claim{Host: "www.other.example.com", Account: "bab", App: "other", Route: "other.example.com"})
			e.mustPass()
			rows := func() []string {
				got, err := e.reg.ListRegional()
				if err != nil {
					t.Fatal(err)
				}
				var hosts []string
				for _, d := range got {
					hosts = append(hosts, d.Host)
				}
				sort.Strings(hosts)
				return hosts
			}
			before := rows()
			if len(before) == 0 {
				t.Fatal("setup: the regional claim derived no rows")
			}
			deleteClaim(t, e.store, c.Host)
			if how == "pending" {
				// The regional claim detached and an unproven attach took the
				// name: the host's claim reads, and is pending (a schema-2
				// regional claim cannot be: its body would not read at all).
				body, err := json.Marshal(Claim{Schema: 1, Host: c.Host, Account: "bcd", App: "else", Pending: true,
					PendingUntil: "2099-01-01T00:00:00Z"})
				if err != nil {
					t.Fatal(err)
				}
				putRawClaim(t, e.store, c.Host, string(body))
			}
			// Another claim's body stops reading: the pass is incomplete
			// whatever the regional rows do.
			deleteClaim(t, e.store, "www.other.example.com")
			putRawClaim(t, e.store, "www.other.example.com", "{not json")

			rep := AliasReport{Complete: true, StartupNoRemoval: true}
			if err := ReconcileAliasesReport(context.Background(), e.store, e.reg, aliasNow(), known(), nil, &rep); err != nil {
				t.Fatal(err)
			}
			if rep.Complete {
				t.Fatal("a no-removal pass with an unreadable claim reported complete")
			}
			if got := rows(); len(got) != len(before) {
				t.Fatalf("the no-removal pass removed regional rows: %v, was %v", got, before)
			}
			if _, err := e.pass(e.store, known(), nil); err != nil {
				t.Fatal(err)
			}
			if got := rows(); len(got) != 0 {
				t.Fatalf("the ordinary pass kept regional rows %v for a %s claim", got, how)
			}
		})
	}
}
