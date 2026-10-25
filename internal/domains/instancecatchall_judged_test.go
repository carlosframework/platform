package domains

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fakeObserver judges instance keys by host; a host it does not name is
// live. reads counts what it was asked.
type fakeObserver struct {
	verdicts map[string]InstanceVerdict
	reads    []string
}

func (f *fakeObserver) ObserveInstance(_ context.Context, _ release.Store, _, _, host string) InstanceVerdict {
	f.reads = append(f.reads, host)
	return f.verdicts[host]
}

// shopCatchall is account bab holding shop.example.com and the instance
// catch-all *.shop.example.com for its app shop.
func shopCatchall(t *testing.T) release.Store {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	putClaim(t, s, Claim{Host: "shop.example.com", Account: "bab", App: "site"})
	putClaim(t, s, Claim{Host: "*.shop.example.com", Account: "bab", App: "shop", Instances: true})
	return s
}

func TestInstanceLabelCountsJudged(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	putRecordKey(t, s, "bab", "shop", "team.new.example.com")
	putRecordKey(t, s, "bab", "shop", "team.old.example.com")
	putRecordKey(t, s, "bab", "shop", "solo.new.example.com")
	putRecordKey(t, s, "bab", "shop", "lost.new.example.com")
	putRecordKey(t, s, "bab", "shop", "lost.old.example.com")

	// A nil observer is InstanceLabelCounts exactly.
	got, unknown, err := InstanceLabelCountsJudged(ctx, s, nil, "bab", "shop", 2)
	want, _ := InstanceLabelCounts(ctx, s, "bab", "shop")
	if err != nil || unknown != nil || len(got) != len(want) || got["team"] != 2 || got["solo"] != 1 || got["lost"] != 2 {
		t.Fatalf("nil observer = %v %v %v, want %v", got, unknown, err, want)
	}

	o := &fakeObserver{verdicts: map[string]InstanceVerdict{
		"team.old.example.com": InstanceGone,
		"lost.old.example.com": InstanceUnknown,
		"solo.new.example.com": InstanceGone,
	}}
	got, unknown, err = InstanceLabelCountsJudged(ctx, s, o, "bab", "shop", 2)
	if err != nil || got["team"] != 1 || got["lost"] != 1 || !unknown["lost"] || unknown["team"] {
		t.Fatalf("judged = %v %v %v, want team 1, lost 1 and unknown", got, unknown, err)
	}
	// solo is listed once: under minListed 2 it is counted without a read.
	if got["solo"] != 1 {
		t.Fatalf("solo = %d, want 1 from the listing", got["solo"])
	}
	for _, h := range o.reads {
		if h == "solo.new.example.com" {
			t.Fatal("a label listed once was read under minListed 2")
		}
	}
	got, _, _ = InstanceLabelCountsJudged(ctx, s, o, "bab", "shop", 1)
	if got["solo"] != 0 {
		t.Fatalf("solo under minListed 1 = %d, want 0 (judged gone)", got["solo"])
	}
}

// A stale body beside a retired lifetime does not make a label shared: an
// existing derived name stays (final review F3). A record that cannot be
// judged keeps the label's name as it is. A nil observer is today's count.
func TestInstanceCatchallJudgesTheLabelCount(t *testing.T) {
	setup := func(t *testing.T) (release.Store, func(ctx context.Context) map[string]string) {
		s := shopCatchall(t)
		putRecordKey(t, s, "bab", "shop", "team.new.example.com")
		reg := aliasRegWith(t)
		addInstance(t, reg, "team.new.example.com", "team", "bab", "shop")
		pass := func(ctx context.Context) map[string]string {
			t.Helper()
			if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
				t.Fatal(err)
			}
			out := map[string]string{}
			for k, a := range aliasMap(t, reg) {
				out[k] = a.Host
			}
			return out
		}
		if got := pass(context.Background()); got["team.shop.example.com"] != "team.new.example.com" {
			t.Fatalf("precondition: the name derives: %v", got)
		}
		putRecordKey(t, s, "bab", "shop", "team.old.example.com")
		return s, pass
	}
	t.Run("valid and stale", func(t *testing.T) {
		_, pass := setup(t)
		o := &fakeObserver{verdicts: map[string]InstanceVerdict{"team.old.example.com": InstanceGone}}
		if got := pass(WithInstanceObserver(context.Background(), o)); got["team.shop.example.com"] != "team.new.example.com" {
			t.Fatalf("a stale body beside the live instance removed its name: %v", got)
		}
	})
	t.Run("unreadable evidence", func(t *testing.T) {
		_, pass := setup(t)
		o := &fakeObserver{verdicts: map[string]InstanceVerdict{"team.old.example.com": InstanceUnknown}}
		if got := pass(WithInstanceObserver(context.Background(), o)); got["team.shop.example.com"] != "team.new.example.com" {
			t.Fatalf("an unjudged record removed the label's name: %v", got)
		}
	})
	t.Run("unreadable evidence derives nothing new", func(t *testing.T) {
		s := shopCatchall(t)
		putRecordKey(t, s, "bab", "shop", "team.new.example.com")
		putRecordKey(t, s, "bab", "shop", "team.old.example.com")
		reg := aliasRegWith(t)
		addInstance(t, reg, "team.new.example.com", "team", "bab", "shop")
		o := &fakeObserver{verdicts: map[string]InstanceVerdict{"team.old.example.com": InstanceUnknown}}
		if err := ReconcileAliases(WithInstanceObserver(context.Background(), o), s, reg, aliasNow(), nil, nil); err != nil {
			t.Fatal(err)
		}
		if got := aliasMap(t, reg); len(got) != 0 {
			t.Fatalf("an unjudged label derived a new name: %+v", got)
		}
	})
	t.Run("two live records still share the label", func(t *testing.T) {
		_, pass := setup(t)
		o := &fakeObserver{verdicts: map[string]InstanceVerdict{}}
		if got := pass(WithInstanceObserver(context.Background(), o)); len(got) != 0 {
			t.Fatalf("a label two live instances share kept a name: %v", got)
		}
	})
	t.Run("no observer is today", func(t *testing.T) {
		_, pass := setup(t)
		if got := pass(WithInstanceObserver(context.Background(), nil)); len(got) != 0 {
			t.Fatalf("with no judge the raw count of two removes the name, as today: %v", got)
		}
	})
}

// Keeping an unknown label's existing row never outranks the precedence
// every derived name answers to: an exact claim on the name, a local real
// route or a deployment route still removes it (final review 2, N1).
func TestInstanceCatchallUnknownLabelKeepsPrecedence(t *testing.T) {
	const name = "team.shop.example.com"
	for _, c := range []struct {
		what    string
		arrange func(t *testing.T, s release.Store, reg *registry.Registry) map[string]bool
		kept    bool
	}{
		{"an exact claim on another app, primary on another box", func(t *testing.T, s release.Store, _ *registry.Registry) map[string]bool {
			putClaim(t, s, Claim{Host: name, Account: "bab", App: "other", Route: "x.remote.example.net"})
			return nil
		}, false},
		{"a deployment route", func(t *testing.T, _ release.Store, _ *registry.Registry) map[string]bool {
			return map[string]bool{name: true}
		}, false},
		{"a local real route", func(t *testing.T, _ release.Store, reg *registry.Registry) map[string]bool {
			addRoute(t, reg, name, "bab", "other")
			return nil
		}, false},
		{"no disqualifier", func(*testing.T, release.Store, *registry.Registry) map[string]bool { return nil }, true},
	} {
		t.Run(c.what, func(t *testing.T) {
			s := shopCatchall(t)
			putRecordKey(t, s, "bab", "shop", "team.new.example.com")
			reg := aliasRegWith(t)
			addInstance(t, reg, "team.new.example.com", "team", "bab", "shop")
			if err := ReconcileAliases(context.Background(), s, reg, aliasNow(), nil, nil); err != nil {
				t.Fatal(err)
			}
			if aliasMap(t, reg)[name].Host != "team.new.example.com" {
				t.Fatal("precondition: the name derives")
			}
			putRecordKey(t, s, "bab", "shop", "team.old.example.com")
			deploymentRoutes := c.arrange(t, s, reg)
			o := &fakeObserver{verdicts: map[string]InstanceVerdict{"team.old.example.com": InstanceUnknown}}
			if err := ReconcileAliases(WithInstanceObserver(context.Background(), o), s, reg, aliasNow(), deploymentRoutes, nil); err != nil {
				t.Fatal(err)
			}
			a, ok := aliasMap(t, reg)[name]
			kept := ok && a.App == "shop" && a.Host == "team.new.example.com"
			if kept != c.kept {
				t.Fatalf("derived alias kept = %v (%+v), want %v", kept, a, c.kept)
			}
		})
	}
}
