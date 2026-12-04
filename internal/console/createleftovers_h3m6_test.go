package console

// Hunt H3-M6: a create whose data would live where this console cannot
// read (another region's bucket, a fleet) cannot be proved free of a
// deleted record's replica, which the new record's first wake would
// restore whatever app or account it belonged to. Such a create is refused
// until the hostname history is active, when the mark step refuses every
// host that has held data (S1) and a fresh mark proves the host free. The
// tests go through the production doors (rawReq on the instance and
// sidecar create URLs).

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// msgCreateUnchecked is the shared rule's refusal of a create out of sight
// with the history not active.
func msgCreateUnchecked(subject, place, host string) string {
	return msgTransferUnchecked(subject+" can't be created in "+place, place, host)
}

// shopappFixture is leftoverFixture with a second app of the same account,
// shopapp, enabled for unpooled instances on titogo's instance domain (an
// operator-set domain; the hunt's premise).
func shopappFixture(t *testing.T, code string) *leftoverFx {
	t.Helper()
	fx := leftoverFixture(t, code)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shopapp", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	m := titoManifest()
	m.App, m.Pool = "shopapp", ""
	enableInstances(t, fx.consoleFixture, "shopapp", m)
	return fx
}

func shopappRecord(t *testing.T, fx *leftoverFx, host string) bool {
	t.Helper()
	_, err := provision.GetRecord(context.Background(), fx.rel, "bab", "shopapp", host)
	return err == nil
}

// Another app's create on titogo's leftover host: out of the console's
// region it is refused for want of proof (the hunt's case; 201 before),
// and in the console's region the leftover rail sees the replica and
// refuses it as it always did. Neither writes shopapp's record.
func TestH3M6CrossAppCreateOnALeftoverHost(t *testing.T) {
	for _, c := range []struct {
		name, console, want string
	}{
		{"out-of-region", "uk", msgCreateUnchecked("acme.go.tito.io", "ie", "acme.go.tito.io")},
		{"same-region", "ie", "acme.go.tito.io still holds data from a deleted instance."},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := shopappFixture(t, "code-h3m6-"+c.name)
			fx.leaveReplica(t, "acme.go.tito.io") // titogo's, from its deleted record
			fx.srv.cfg.Region = c.console
			status, _, out := rawReq(t, http.MethodPost, instancesURL(fx.consoleFixture, "bab", "shopapp"), fx.token,
				`{"host":"acme.go.tito.io","region":"ie"}`)
			if status != http.StatusConflict || !strings.Contains(out, c.want) {
				t.Fatalf("shopapp's create on titogo's leftover host = %d %s, want 409 %q", status, out, c.want)
			}
			if shopappRecord(t, fx, "acme.go.tito.io") {
				t.Fatal("a refused create wrote shopapp's record anyway")
			}
		})
	}
}

// A fleet placement is out of sight whatever the console's region: the
// data is in the fleet's own bucket. shopapp placed on a fleet is refused
// the same way, naming the fleet.
func TestH3M6FleetPlacedCreateIsRefused(t *testing.T) {
	fx := shopappFixture(t, "code-h3m6-fleet")
	if status, body := postJSON(t, fx.ts.URL+"/api/cli/fleets/bab/new",
		map[string]string{"name": "eleven", "bucket": "eleven-fleet-data"}, fx.token); status != http.StatusOK {
		t.Fatalf("create fleet = %d %v", status, body)
	}
	owner := cliToken(t, fx.consoleFixture, "paul@keymail.dev", "code-h3m6-fleet-owner")
	if status, body := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/shopapp/place",
		map[string]string{"target": "fleet/eleven"}, owner); status != http.StatusOK {
		t.Fatalf("place = %d %v", status, body)
	}
	status, _, out := rawReq(t, http.MethodPost, instancesURL(fx.consoleFixture, "bab", "shopapp"), fx.token,
		`{"host":"acme.go.tito.io","region":"ie"}`)
	if status != http.StatusConflict || errorText(out) != msgCreateUnchecked("acme.go.tito.io", "fleet eleven", "acme.go.tito.io") {
		t.Fatalf("fleet-placed create = %d %s, want the out-of-sight 409", status, out)
	}
	if shopappRecord(t, fx, "acme.go.tito.io") {
		t.Fatal("a refused create wrote shopapp's record anyway")
	}
	if n := fx.opens.Load(); n != 0 {
		t.Fatalf("replica clients opened = %d for a fleet placement, want 0", n)
	}
}

// activeOutOfRegion is a console in uk whose hostname history is active
// and examined ie, as activation would leave it.
func activeOutOfRegion(t *testing.T, fx *leftoverFx) {
	t.Helper()
	fx.srv.cfg.Region = "uk"
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie", "region:uk"}})
}

// With the history active, the mark is the proof. A host activation found
// data under (marked) is refused with S1 at both doors, whoever's the data
// was; an unmarked host was never used, so the create goes ahead out of
// region, and marks it.
func TestH3M6ActiveHistoryDecidesOutOfRegion(t *testing.T) {
	for _, d := range leftoverDoors {
		t.Run(d.name+"/marked", func(t *testing.T) {
			fx := leftoverFixture(t, "code-h3m6-marked-"+d.name)
			activeOutOfRegion(t, fx)
			if _, err := provision.MarkHostUsed(context.Background(), fx.rel, provision.HostUse{Host: d.host, Source: "activation"}); err != nil {
				t.Fatal(err)
			}
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusConflict || !strings.Contains(out, msgHostUsed(d.host)) {
				t.Fatalf("create on a marked host = %d %s, want S1", status, out)
			}
			if d.exists(t, fx.consoleFixture) {
				t.Fatal("a refused create wrote a record anyway")
			}
		})
		t.Run(d.name+"/unmarked", func(t *testing.T) {
			fx := leftoverFixture(t, "code-h3m6-fresh-"+d.name)
			activeOutOfRegion(t, fx)
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusCreated {
				t.Fatalf("create on an unmarked host = %d %s, want 201", status, out)
			}
			if !d.exists(t, fx.consoleFixture) || !marked(t, fx.rel, d.host) {
				t.Fatal("the create answered 201 without its record and its mark")
			}
		})
	}
}

// The app's own retry of an out-of-region create that landed still gets
// the door's ordinary duplicate answer, after the history stopped being
// active (an operator's invalidation lifted back to incomplete, say).
func TestH3M6OutOfRegionRetryIsTheOrdinaryDuplicate(t *testing.T) {
	dup := map[string]string{"instance": "instance acme.go.tito.io already exists", "sidecar": "sidecar bot already exists"}
	for _, d := range leftoverDoors {
		t.Run(d.name, func(t *testing.T) {
			fx := leftoverFixture(t, "code-h3m6-retry-"+d.name)
			activeOutOfRegion(t, fx)
			if status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body); status != http.StatusCreated {
				t.Fatalf("first create = %d %s", status, out)
			}
			forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeIncomplete})
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusConflict || !strings.Contains(out, dup[d.name]) {
				t.Fatalf("retry = %d %s, want the ordinary 409 %q", status, out, dup[d.name])
			}
		})
	}
}

// Which records the rail cannot see: unpooled, with a data bucket here,
// and homed in another region or on a fleet.
func TestLeftoverOutOfSight(t *testing.T) {
	s := &Server{}
	for _, c := range []struct {
		region, pool, console, bucket string
		want                          bool
	}{
		{"", "", "", "data-test", false},
		{"ie", "", "ie", "data-test", false},
		{"uk", "", "ie", "data-test", true},
		{"", "", "ie", "data-test", true},
		{"ie", "", "", "data-test", true},
		{"fleet/acme", "", "fleet/acme", "data-test", true},
		{"fleet/acme", "", "", "data-test", true},
		{"uk", "", "ie", "", false},
		{"uk", "tito", "ie", "data-test", false},
	} {
		s.cfg.Region, s.cfg.HibernateBucket = c.console, c.bucket
		if got := s.leftoverOutOfSight(c.region, c.pool); got != c.want {
			t.Errorf("record %q pool %q on console %q (bucket %q) = %v, want %v", c.region, c.pool, c.console, c.bucket, got, c.want)
		}
	}
}
