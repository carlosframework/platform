package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// fakeEgressStatus answers GET /egress with st, or err, and records the
// deadline it was asked under.
type fakeEgressStatus struct {
	st       instancectl.EgressStatus
	err      error
	calls    int
	deadline time.Duration
}

func (f *fakeEgressStatus) EgressStatus(ctx context.Context) (instancectl.EgressStatus, error) {
	f.calls++
	if d, ok := ctx.Deadline(); ok {
		f.deadline = time.Until(d)
	}
	return f.st, f.err
}

func rootReports(r map[string]instancectl.EgressReport) *fakeEgressStatus {
	return &fakeEgressStatus{st: instancectl.EgressStatus{Hosts: r}}
}

func egressStatusRow(host, account, app, allow string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Account: account, App: app, EgressAllow: allow}
}

func TestEgressStatusProbeConvertsAndFailsQuiet(t *testing.T) {
	t.Parallel()
	rows := []registry.Route{
		egressStatusRow("shop-a.example.com", "abc", "shop", "10.0.5.20 10.0.0.0/8"),
		egressStatusRow("shop-b.example.com", "abc", "shop", "10.0.5.20"),
		egressStatusRow("shop-c.example.com", "zzz", "blog", ""),
	}
	c := rootReports(map[string]instancectl.EgressReport{
		"shop-a.example.com": {Allowed: []string{"10.0.5.20"}, Refused: []string{"10.0.0.0/8: too wide"}},
		"shop-b.example.com": {Allowed: []string{"10.0.5.20"}, State: instancectl.EgressFailing, Detail: "set-property: exit status 1"},
		// Asserted with nothing wanted and nothing held: nothing to say.
		"shop-c.example.com": {},
		// A report for a host this box no longer lists is not published.
		"gone.example.com": {Allowed: []string{"10.0.5.21"}},
	})
	got := egressStatusProbe(c, rows, nil)
	want := map[string]status.HostEgress{
		"shop-a.example.com": {Allowed: []string{"10.0.5.20"}, Refused: []string{"10.0.0.0/8: too wide"}},
		"shop-b.example.com": {Allowed: []string{"10.0.5.20"}, State: "failing", Detail: "set-property: exit status 1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("probe = %+v\nwant %+v", got, want)
	}
	if c.calls != 1 || c.deadline <= 0 || c.deadline > egressStatusTimeout {
		t.Fatalf("asked root %d times under a %s deadline, want once under at most %s", c.calls, c.deadline, egressStatusTimeout)
	}

	// Root unreachable: the field is absent ("not reported"), never an
	// empty table that would read as "nothing allowed".
	failing := &fakeEgressStatus{err: errors.New("dial unix /run/carlos/control.sock: connect: no such file or directory")}
	if got := egressStatusProbe(failing, rows, map[string]string{"abc/shop": "policy expired"}); got != nil {
		t.Fatalf("a failed read = %+v, want nil", got)
	}
	// No control channel on this box: nothing asked, nothing published.
	if got := egressStatusProbe(nil, rows, map[string]string{"abc/shop": "policy expired"}); got != nil {
		t.Fatalf("no client = %+v, want nil", got)
	}
	// Root reports nothing at all: no table.
	if got := egressStatusProbe(rootReports(nil), rows, nil); got != nil {
		t.Fatalf("no reports = %+v, want nil", got)
	}
}

func TestEgressStatusProbeCarriesTheAgentsPolicyState(t *testing.T) {
	t.Parallel()
	rows := []registry.Route{egressStatusRow("shop-a.example.com", "abc", "shop", "")}
	agent := map[string]string{"abc/shop": "policy expired"}

	// Before claims the agent empties the column, so root asserted an
	// empty allow and has nothing to say: the agent's word is the state.
	got := egressStatusProbe(rootReports(map[string]instancectl.EgressReport{"shop-a.example.com": {}}), rows, agent)
	if want := (status.HostEgress{State: "expired"}); got["shop-a.example.com"].State != want.State || len(got) != 1 {
		t.Fatalf("root {} with policy expired = %+v, want %+v", got, want)
	}
	// Root's own state stands.
	got = egressStatusProbe(rootReports(map[string]instancectl.EgressReport{
		"shop-a.example.com": {State: instancectl.EgressFailing, Detail: "read back: timeout; nothing written"},
	}), rows, agent)
	if h := got["shop-a.example.com"]; h.State != "failing" || h.Detail != "read back: timeout; nothing written" {
		t.Fatalf("root failing with policy expired = %+v, want failing kept", h)
	}

	// Each of plan 1's words maps to its status word; unverifiable is
	// never a root state but is still published.
	for word, want := range map[string]string{
		"policy unreadable":   "unreadable",
		"policy unverifiable": "unverifiable",
		"policy expired":      "expired",
	} {
		got := egressStatusProbe(rootReports(map[string]instancectl.EgressReport{"shop-a.example.com": {}}), rows,
			map[string]string{"abc/shop": word})
		if got["shop-a.example.com"].State != want {
			t.Errorf("%q = %+v, want state %q", word, got, want)
		}
	}

	// A row root has not reported on yet still carries the agent's word;
	// a word this code does not know, another app's word, and a sidecar
	// member's row (which never has a policy) do not.
	rows = []registry.Route{
		egressStatusRow("shop-b.example.com", "abc", "shop", ""),
		egressStatusRow("blog.example.com", "zzz", "blog", ""),
		egressStatusRow("odd.example.com", "bab", "odd", ""),
		{Host: "side.shop.abc.sidecar.internal", Kind: "sidecar", Account: "abc", App: "shop"},
	}
	got = egressStatusProbe(rootReports(nil), rows, map[string]string{"abc/shop": "policy expired", "bab/odd": "policy mislaid"})
	// The agent's own word is about the row: it carries the row's tenant.
	want := map[string]status.HostEgress{"shop-b.example.com": {State: "expired", Account: "abc", App: "shop"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("probe = %+v\nwant %+v", got, want)
	}
}

func TestEgressStatusProbeCarriesDetail(t *testing.T) {
	t.Parallel()
	const detail = "side.shop.abc.sidecar.internal is a sidecar member, which runs flat"
	rows := []registry.Route{egressStatusRow("shop-a.example.com", "abc", "shop", "10.0.5.20")}
	got := egressStatusProbe(rootReports(map[string]instancectl.EgressReport{
		"shop-a.example.com": {State: instancectl.EgressNotNested, Detail: detail},
	}), rows, nil)
	if h := got["shop-a.example.com"]; h.State != "not_nested" || h.Detail != detail {
		t.Fatalf("probe = %+v, want root's state and detail unchanged", got)
	}
}

func TestEgressStatusProbeShowsUnderClaimsOnlyWhereGranted(t *testing.T) {
	t.Parallel()
	underClaims := instancectl.EgressReport{State: instancectl.EgressUnderClaims, Detail: claimsEgressDetail}
	c := rootReports(map[string]instancectl.EgressReport{
		"shop-a.example.com": underClaims,
		"shop-b.example.com": underClaims,
	})

	rows := []registry.Route{
		egressStatusRow("shop-a.example.com", "abc", "shop", "10.0.5.20"),
		egressStatusRow("shop-b.example.com", "zzz", "blog", ""),
	}
	got := egressStatusProbe(c, rows, nil)
	want := map[string]status.HostEgress{
		"shop-a.example.com": {State: "under_claims", Detail: "host claims are on, so this box did not apply the allow"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("probe = %+v\nwant %+v", got, want)
	}

	// No row carries an allow: nothing new is published, and the box's
	// snapshot has no egress key.
	rows[0].EgressAllow = ""
	got = egressStatusProbe(c, rows, nil)
	if len(got) != 0 {
		t.Fatalf("probe = %+v, want empty", got)
	}
	box := status.CollectBox(rows, status.Probes{MachineID: "m", Release: "v1", Egress: got}, time.Now())
	raw, err := json.Marshal(box)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"egress"`) {
		t.Fatalf("snapshot carries an egress key: %s", raw)
	}
}

// TestEgressStatusProbeHostnameReuse is final review F3 on the agent's
// side: root keeps a host's last report after it stops, and the host name
// can pass to another tenant. A report root asserted from another
// tenant's row is pruned, as if root had none (the agent's own word about
// the new row still stands); one from this row's tenant carries the
// tenant (release.RouteAccount, as the rollout report has it); one root
// could not attribute is published with no tenant.
func TestEgressStatusProbeHostnameReuse(t *testing.T) {
	t.Parallel()
	rows := []registry.Route{
		egressStatusRow("shop-a.example.com", "zzz", "blog", ""),                          // reused: root's report is abc/shop's
		egressStatusRow("shop-b.example.com", "abc", "blog", ""),                          // reused within the account
		egressStatusRow("shop-c.example.com", "abc", "shop", "10.0.5.20"),                 // root's report is this row's
		egressStatusRow("shop-d.example.com", "zzz", "blog", ""),                          // reused, and the agent has a word
		egressStatusRow("shop-e.example.com", "abc", "shop", "10.0.5.20"),                 // root read no row
		{Host: "ops.example.com", Kind: "instance", App: "ops", EgressAllow: "10.0.5.20"}, // no account: the ops account
	}
	earlier := instancectl.EgressReport{Allowed: []string{"10.0.7.1"}, State: instancectl.EgressFailing, Detail: "x", Account: "abc", App: "shop"}
	c := rootReports(map[string]instancectl.EgressReport{
		"shop-a.example.com": earlier,
		"shop-b.example.com": earlier,
		"shop-c.example.com": {Allowed: []string{"10.0.5.20"}, Account: "abc", App: "shop"},
		"shop-d.example.com": earlier,
		"shop-e.example.com": {Allowed: []string{"10.0.7.3"}, State: instancectl.EgressFailing},
		"ops.example.com":    {Allowed: []string{"10.0.5.20"}, App: "ops"},
	})
	got := egressStatusProbe(c, rows, map[string]string{"zzz/blog": "policy expired"})
	want := map[string]status.HostEgress{
		"shop-c.example.com": {Allowed: []string{"10.0.5.20"}, Account: "abc", App: "shop"},
		"shop-d.example.com": {State: "expired", Account: "zzz", App: "blog"},
		"shop-e.example.com": {Allowed: []string{"10.0.7.3"}, State: "failing"},
		"ops.example.com":    {Allowed: []string{"10.0.5.20"}, Account: release.OpsAccount, App: "ops"},
	}
	// shop-a: pruned, and the agent's word for zzz/blog applies (a row of
	// zzz/blog), so it reads expired like shop-d.
	want["shop-a.example.com"] = want["shop-d.example.com"]
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("probe = %+v\nwant %+v", got, want)
	}
}

// TestEgressStatusProbeHostnameMovedResetFails is the F3 residual's
// sequence on root's and the agent's side: shop-a.example.com is abc/shop's
// with 10.0.5.20 allowed and held; the host name passes to zzz/blog (no
// allow), and root's reset of the slice fails. Root's report then carries
// zzz/blog's name with the previous tenant's address still held, state
// failing, and the agent publishes it under zzz/blog. The operator view
// keeps the address; TestAPIInstancesJoinsEgress's shop-a (the same shape)
// pins that a member of the new tenant sees only "failing" and its reason,
// no address (memberEgressView shows held addresses on a clean report only).
func TestEgressStatusProbeHostnameMovedResetFails(t *testing.T) {
	t.Parallel()
	const host = "shop-a.example.com"
	reg, dd := egressRegistry(t)
	clock := &testClock{now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	old := nestedRow(dd, host)
	old.Account, old.App = "abc", "shop"
	upsertRows(t, reg, old)
	setAllow(t, reg, host, "10.0.5.20", unixText(clock.Now().Add(time.Hour)))

	var mu sync.Mutex
	held, failWrites := "", false
	slice := instancectl.SliceName(host)
	e := &instancectl.EgressAsserter{
		Systemctl: func(_ context.Context, args ...string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case len(args) == 5 && args[0] == "show" && args[4] == slice:
				return held + "\n", nil
			case len(args) == 5 && args[0] == "show":
				return "\n", nil // the parent holds nothing
			case len(args) >= 4 && args[0] == "set-property" && args[2] == slice:
				if failWrites {
					return "Failed to set unit properties", errors.New("exit status 1")
				}
				held = strings.TrimPrefix(args[len(args)-1], "IPAddressAllow=")
				return "", nil
			}
			return "", errors.New("unexpected call: " + strings.Join(args, " "))
		},
		Source:     testEgressSource(t, dd, clock.Now),
		LocalAddrs: func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, nil },
		CgroupRoot: t.TempDir(),
		Logf:       func(string, ...any) {},
	}
	if err := e.Assert(context.Background(), host); err != nil {
		t.Fatal(err)
	}
	if rep := e.Reports()[host]; rep.Account != "abc" || !reflect.DeepEqual(rep.Allowed, []string{"10.0.5.20"}) {
		t.Fatalf("abc/shop's grant: %+v", rep)
	}

	// The host name passes to zzz/blog; the reset of the old allow fails.
	if err := reg.Delete(host); err != nil {
		t.Fatal(err)
	}
	moved := nestedRow(dd, host)
	moved.Account, moved.App = "zzz", "blog"
	upsertRows(t, reg, moved)
	mu.Lock()
	failWrites = true
	mu.Unlock()
	if err := e.Assert(context.Background(), host); err == nil {
		t.Fatal("the failed reset reported success")
	}
	rep := e.Reports()[host]
	if rep.State != instancectl.EgressFailing || rep.Account != "zzz" || rep.App != "blog" || !reflect.DeepEqual(rep.Allowed, []string{"10.0.5.20"}) {
		t.Fatalf("root's report after the failed reset = %+v, want failing under zzz/blog holding abc/shop's 10.0.5.20", rep)
	}
	rows, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	got := egressStatusProbe(rootReports(e.Reports()), rows, nil)[host]
	if got.State != "failing" || got.Account != "zzz" || got.App != "blog" || !reflect.DeepEqual(got.Allowed, []string{"10.0.5.20"}) {
		t.Fatalf("published entry = %+v, want failing under zzz/blog with the held address (operators see it)", got)
	}
}
