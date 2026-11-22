package instancectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const egressHost = "shop-a.example.com"

// egressCtl is a fake systemctl for the asserter: it records every call
// and answers `show -p IPAddressAllow --value <slice>` with what the slice
// holds, which a `set-property --runtime <slice> IPAddressAllow= ...`
// replaces (the reset first, then the list, as systemd applies them).
type egressCtl struct {
	mu     sync.Mutex
	calls  []string
	held   map[string]string // slice -> show's answer
	ignore bool              // accept set-property but change nothing
	// For a revoke closed by restart (closeByRestart): each unit's
	// ActiveState and InvocationID (a try-restart moves it on), and units
	// whose try-restart fails. What runs in a slice is the fixture cgroup
	// tree's to say, as on a real box; systemd's ConsistsOf never lists a
	// slice's services, so this fake does not answer it either.
	active      map[string]string
	invocations map[string]int
	restartFail map[string]bool
}

func newEgressCtl() *egressCtl {
	return &egressCtl{held: map[string]string{}, active: map[string]string{}, invocations: map[string]int{}, restartFail: map[string]bool{}}
}

func (f *egressCtl) run(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(args, " "))
	switch {
	case len(args) == 5 && args[0] == "show" && args[1] == "-p" && args[2] == "IPAddressAllow" && args[3] == "--value":
		return f.held[args[4]] + "\n", nil
	case len(args) == 5 && args[0] == "show" && args[1] == "-p" && args[2] == "ActiveState" && args[3] == "--value":
		if st, ok := f.active[args[4]]; ok {
			return st + "\n", nil
		}
		return "inactive\n", nil
	case len(args) == 5 && args[0] == "show" && args[1] == "-p" && args[2] == "InvocationID" && args[3] == "--value":
		return strconv.Itoa(f.invocations[args[4]]) + "\n", nil
	case len(args) == 2 && args[0] == "try-restart":
		if f.restartFail[args[1]] {
			return "Job failed", errors.New("exit status 1")
		}
		f.invocations[args[1]]++
		return "", nil
	case len(args) >= 4 && args[0] == "set-property" && args[1] == "--runtime":
		if f.ignore {
			return "", nil
		}
		var v string
		for _, a := range args[3:] {
			val, ok := strings.CutPrefix(a, "IPAddressAllow=")
			if !ok {
				return "", errors.New("unexpected property " + a)
			}
			v = val // "" is the reset; the next assignment appends to it
		}
		f.held[args[2]] = v
		return "", nil
	}
	return "", errors.New("unexpected call: " + strings.Join(args, " "))
}

func (f *egressCtl) setHeld(slice, v string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held[slice] = v
}

func (f *egressCtl) takeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

func (f *egressCtl) sets() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "set-property ") {
			out = append(out, c)
		}
	}
	return out
}

// staticSource answers every host with one policy (or one error).
func staticSource(p EgressPolicy, err error) EgressSource {
	return func(context.Context, string) (EgressPolicy, error) { return p, err }
}

func newEgressAsserter(ctl *egressCtl, src EgressSource) *EgressAsserter {
	return &EgressAsserter{
		Systemctl:  ctl.run,
		Source:     src,
		LocalAddrs: func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, nil },
		// A root that exists and holds no carlos.slice: no host slice is
		// populated. Tests of what runs set their own fixture tree.
		CgroupRoot: os.TempDir(),
		Logf:       func(string, ...any) {},
		// No runtime drop-ins: a directory that does not exist. Tests of
		// what one says make their own (dropinBox).
		readDropin: noDropins,
	}
}

// noDropins answers every runtime drop-in read with "not there", without
// touching the filesystem, on any platform.
func noDropins(sub, name string) ([]byte, error) {
	return nil, fmt.Errorf("%s/%s: %w", sub, name, fs.ErrNotExist)
}

func showCall(host string) string { return "show -p IPAddressAllow --value " + SliceName(host) }

// emptiedCalls are reach's systemctl calls after a revoke empties a slice
// outside host claims while carlos-instances.slice holds nothing: the
// parent's allow. Nothing runs in the slice here (its cgroup is absent
// under the asserter's root), so nothing is restarted. Under claims a
// revoke restarts without reading the parent, so there are none.
func emptiedCalls(string) []string {
	return []string{"show -p IPAddressAllow --value " + InstancesSlice}
}

func setCall(host string, list ...string) string {
	c := "set-property --runtime " + SliceName(host) + " IPAddressAllow="
	if len(list) > 0 {
		c += " IPAddressAllow=" + strings.Join(list, " ")
	}
	return c
}

func mustAssert(t *testing.T, e *EgressAsserter, host string) EgressReport {
	t.Helper()
	if err := e.Assert(context.Background(), host); err != nil {
		t.Fatalf("Assert(%s): %v", host, err)
	}
	return e.Reports()[host]
}

func wantCalls(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("systemctl calls:\n  got  %q\n  want %q", got, want)
	}
}

func TestEgressNoPolicyWritesNothing(t *testing.T) {
	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.takeCalls(), showCall(egressHost))
	if !reflect.DeepEqual(rep, EgressReport{}) {
		t.Fatalf("report = %+v, want {}", rep)
	}
}

func TestEgressWritesResetThenList(t *testing.T) {
	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"fd00:5::20", "10.0.5.20", "10.0.5.20"}}, nil))
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.takeCalls(),
		showCall(egressHost),
		setCall(egressHost, "10.0.5.20/32", "fd00:5::20/128"),
		showCall(egressHost))
	if want := (EgressReport{Allowed: []string{"10.0.5.20", "fd00:5::20"}}); !reflect.DeepEqual(rep, want) {
		t.Fatalf("report = %+v, want %+v", rep, want)
	}
}

func TestEgressRefusesEachBadEntryWithItsReason(t *testing.T) {
	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{
		"10.0.5.20", "127.0.0.1", "8.8.8.8", "10.0.5.20:5432", "::ffff:10.0.5.21",
	}}, nil))
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.sets(), setCall(egressHost, "10.0.5.20/32", "10.0.5.21/32"))
	// egressaddr's errors already name the address (C4): carried as-is.
	want := []string{
		"127.0.0.1 is loopback",
		"8.8.8.8 is a public address and is already reachable. no allow is needed",
		`"10.0.5.20:5432" has a port. an allow opens an address, never a port`,
	}
	if !reflect.DeepEqual(rep.Refused, want) {
		t.Fatalf("Refused = %q, want %q", rep.Refused, want)
	}
	if want := []string{"10.0.5.20", "10.0.5.21"}; !reflect.DeepEqual(rep.Allowed, want) || rep.State != "" {
		t.Fatalf("report = %+v, want Allowed %q and no state", rep, want)
	}
}

func TestEgressDropsTheBoxsOwnAddress(t *testing.T) {
	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20", "10.0.5.21"}}, nil))
	e.LocalAddrs = func() ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("10.0.5.20/32")}, nil
	}
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.sets(), setCall(egressHost, "10.0.5.21/32"))
	if want := []string{"10.0.5.20: this box has an address in 10.0.5.20/32"}; !reflect.DeepEqual(rep.Refused, want) {
		t.Fatalf("Refused = %q, want %q", rep.Refused, want)
	}
	if want := []string{"10.0.5.21"}; !reflect.DeepEqual(rep.Allowed, want) {
		t.Fatalf("Allowed = %q, want %q", rep.Allowed, want)
	}
}

// desired takes a prefix exactly (#1357 decision 7): written as its own
// prefix, never widened and never masked, refused when it overlaps any of
// the box's own addresses, a single address as before.
func TestEgressDesiredTakesPrefixesExactly(t *testing.T) {
	local := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("10.0.5.20/32"),
		netip.MustParsePrefix("10.0.80.7/32"),
		netip.MustParsePrefix("10.1.0.0/24"),
		netip.MustParsePrefix("fd00:6::9/128"),
	}
	pfx := func(ss ...string) []netip.Prefix {
		var out []netip.Prefix
		for _, s := range ss {
			out = append(out, netip.MustParsePrefix(s))
		}
		return out
	}
	var nine []string
	for i := 1; i <= 9; i++ {
		nine = append(nine, fmt.Sprintf("10.%d.0.0/16", 100+i))
	}
	for _, c := range []struct {
		name    string
		allow   []string
		want    []netip.Prefix
		refused []string
		tooMany bool
	}{
		{name: "a prefix is written as is", allow: []string{"10.0.64.0/20", "10.0.5.21"},
			want: pfx("10.0.5.21/32", "10.0.64.0/20")},
		{name: "a prefix and its own first address are two entries", allow: []string{"10.0.64.0", "10.0.64.0/20", "fd00:5::/64"},
			want: pfx("10.0.64.0/20", "10.0.64.0/32", "fd00:5::/64")},
		{name: "duplicates collapse by prefix", allow: []string{"10.0.64.0/20", " 10.0.64.0/20", "10.0.5.21", "10.0.5.21/32"},
			want: pfx("10.0.5.21/32", "10.0.64.0/20")},
		{name: "a prefix holding a local /32 is refused", allow: []string{"10.0.80.0/20", "10.0.64.0/20"},
			want:    pfx("10.0.64.0/20"),
			refused: []string{"10.0.80.0/20: overlaps an address or range of this box (10.0.80.7/32)"}},
		{name: "a prefix overlapping a local range is refused", allow: []string{"10.1.0.0/16", "fd00:6::/64"},
			refused: []string{
				"10.1.0.0/16: overlaps an address or range of this box (10.1.0.0/24)",
				"fd00:6::/64: overlaps an address or range of this box (fd00:6::9/128)",
			}},
		{name: "a single local address keeps its text", allow: []string{"10.0.5.20", "10.1.0.9"},
			refused: []string{
				"10.0.5.20: this box has an address in 10.0.5.20/32",
				"10.1.0.9: this box has an address in 10.1.0.0/24",
			}},
		{name: "a host-bits entry is refused, never masked", allow: []string{"10.0.64.5/20"},
			refused: []string{`"10.0.64.5/20" has host bits set. write it as 10.0.64.0/20`}},
		{name: "a wide prefix is refused", allow: []string{"10.0.0.0/8"},
			refused: []string{"10.0.0.0/8 is wider than /16. allow at most a /16"}},
		{name: "nine prefixes close every one", allow: nine, tooMany: true},
		{name: "eight prefixes are written", allow: nine[:8],
			want: pfx("10.101.0.0/16", "10.102.0.0/16", "10.103.0.0/16", "10.104.0.0/16",
				"10.105.0.0/16", "10.106.0.0/16", "10.107.0.0/16", "10.108.0.0/16")},
	} {
		e := newEgressAsserter(newEgressCtl(), nil)
		e.LocalAddrs = func() ([]netip.Prefix, error) { return local, nil }
		want, refused, tooMany := e.desired(egressHost, c.allow)
		if !slices.Equal(want, c.want) {
			t.Errorf("%s: want = %v, want %v", c.name, want, c.want)
		}
		if !slices.Equal(refused, c.refused) {
			t.Errorf("%s: refused = %q, want %q", c.name, refused, c.refused)
		}
		if (tooMany != "") != c.tooMany {
			t.Errorf("%s: tooMany = %q, want set %v", c.name, tooMany, c.tooMany)
		}
	}
}

// Assert writes a prefix through systemctl as is, and systemd's read-back
// of it counts as in force: nothing is written again and nothing fails.
func TestEgressWritesAPrefixAndReadsItBack(t *testing.T) {
	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.64.0/20", "10.0.5.20", "fd00:5::/64"}}, nil))
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.takeCalls(),
		showCall(egressHost),
		setCall(egressHost, "10.0.5.20/32", "10.0.64.0/20", "fd00:5::/64"),
		showCall(egressHost))
	if want := (EgressReport{Allowed: []string{"10.0.5.20", "10.0.64.0/20", "fd00:5::/64"}}); !reflect.DeepEqual(rep, want) {
		t.Fatalf("report = %+v, want %+v", rep, want)
	}

	// systemd's own form of the same allow, in its order: in force.
	ctl = newEgressCtl()
	ctl.setHeld(SliceName(egressHost), "10.0.64.0/20 fd00:5::/64 10.0.5.20/32")
	e = newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20", "10.0.64.0/20", "fd00:5::/64"}}, nil))
	rep = mustAssert(t, e, egressHost)
	wantCalls(t, ctl.takeCalls(), showCall(egressHost))
	if rep.State != "" || !reflect.DeepEqual(rep.Allowed, []string{"10.0.5.20", "10.0.64.0/20", "fd00:5::/64"}) {
		t.Fatalf("report = %+v, want in force with nothing written", rep)
	}

	// A held prefix that differs from the wanted one is not in force.
	ctl = newEgressCtl()
	ctl.setHeld(SliceName(egressHost), "10.0.0.0/16")
	e = newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.64.0/20"}}, nil))
	mustAssert(t, e, egressHost)
	wantCalls(t, ctl.sets(), setCall(egressHost, "10.0.64.0/20"))
}

func TestEgressClosesWhenTheBoxsAddressesCannotBeRead(t *testing.T) {
	ctl := newEgressCtl()
	ctl.setHeld(SliceName(egressHost), "10.0.5.20/32")
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20", "fd00:5::20"}}, nil))
	e.LocalAddrs = func() ([]netip.Prefix, error) { return nil, errors.New("/proc/net/fib_trie: permission denied") }
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.sets(), setCall(egressHost))
	want := []string{
		"10.0.5.20: this box's addresses could not be read",
		"fd00:5::20: this box's addresses could not be read",
	}
	if !reflect.DeepEqual(rep.Refused, want) {
		t.Fatalf("Refused = %q, want %q", rep.Refused, want)
	}
	if rep.Allowed != nil {
		t.Fatalf("Allowed = %q, want none", rep.Allowed)
	}
}

func TestEgressMoreThanEightClosesAll(t *testing.T) {
	ctl := newEgressCtl()
	ctl.setHeld(SliceName(egressHost), "10.0.5.20/32")
	var nine []string
	for i := 20; i < 29; i++ {
		nine = append(nine, "10.0.5."+strconv.Itoa(i))
	}
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: nine}, nil))
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.sets(), setCall(egressHost))
	if rep.State != EgressUnreadable || !strings.Contains(rep.Detail, "more than 8") {
		t.Fatalf("report = %+v, want state %q and a detail saying more than 8", rep, EgressUnreadable)
	}
	if rep.Allowed != nil {
		t.Fatalf("Allowed = %q, want none", rep.Allowed)
	}
}

func TestEgressClosedPolicyResets(t *testing.T) {
	for _, state := range []string{EgressExpired, EgressNotNested, EgressUnderClaims} {
		t.Run(state, func(t *testing.T) {
			ctl := newEgressCtl()
			ctl.setHeld(SliceName(egressHost), "10.0.5.20/32")
			e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}, Closed: state}, nil))
			rep := mustAssert(t, e, egressHost)
			wantCalls(t, ctl.sets(), setCall(egressHost))
			if rep.State != state || rep.Allowed != nil {
				t.Fatalf("report = %+v, want state %q and nothing allowed", rep, state)
			}
		})
	}
}

func TestEgressClosedPolicyCarriesItsDetail(t *testing.T) {
	ctl := newEgressCtl()
	detail := "the policy expired at 2026-10-24T00:00:00Z"
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Closed: EgressExpired, Detail: detail}, nil))
	rep := mustAssert(t, e, egressHost)
	if rep.State != "expired" || rep.Detail != detail {
		t.Fatalf("report = %+v, want state expired and detail %q", rep, detail)
	}

	e = newEgressAsserter(ctl, staticSource(EgressPolicy{}, errors.New("registry: locked")))
	rep = mustAssert(t, e, egressHost)
	if rep.State != EgressUnreadable || !strings.Contains(rep.Detail, "registry: locked") {
		t.Fatalf("report = %+v, want state %q and a detail naming the source error", rep, EgressUnreadable)
	}
}

func TestEgressUnderClaimsResetsAHeldAllow(t *testing.T) {
	ctl := newEgressCtl()
	held, empty := "shop-a.example.com", "shop-b.example.com"
	ctl.setHeld(SliceName(held), "10.0.5.20/32")
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Closed: EgressUnderClaims}, nil))

	rep := mustAssert(t, e, held)
	wantCalls(t, ctl.takeCalls(), showCall(held), setCall(held), showCall(held))
	if rep.State != EgressUnderClaims || rep.Allowed != nil {
		t.Fatalf("held slice: report = %+v, want state %q and nothing allowed", rep, EgressUnderClaims)
	}

	rep = mustAssert(t, e, empty)
	wantCalls(t, ctl.takeCalls(), showCall(empty))
	if rep.State != EgressUnderClaims || rep.Allowed != nil {
		t.Fatalf("empty slice: report = %+v, want state %q and nothing allowed", rep, EgressUnderClaims)
	}
}

func TestEgressReadBackFormsAreOneSet(t *testing.T) {
	ctl := newEgressCtl()
	ctl.setHeld(SliceName(egressHost), "fd00:5:0:0:0:0:0:20/128 10.0.5.20")
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20", "fd00:5::20"}}, nil))
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.takeCalls(), showCall(egressHost))
	if want := (EgressReport{Allowed: []string{"10.0.5.20", "fd00:5::20"}}); !reflect.DeepEqual(rep, want) {
		t.Fatalf("report = %+v, want %+v", rep, want)
	}
}

func TestEgressReadBackUnparseableTokenIsADifference(t *testing.T) {
	ctl := newEgressCtl()
	ctl.setHeld(SliceName(egressHost), "10.0.5.20/32 localhost")
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.sets(), setCall(egressHost, "10.0.5.20/32"))
	if want := []string{"10.0.5.20"}; !reflect.DeepEqual(rep.Allowed, want) {
		t.Fatalf("Allowed = %q, want %q", rep.Allowed, want)
	}
}

func TestEgressFailingAfterAWriteThatDoesNotHold(t *testing.T) {
	ctl := newEgressCtl()
	ctl.ignore = true
	ctl.setHeld(SliceName(egressHost), "10.0.5.21/32")
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
	if err := e.Assert(context.Background(), egressHost); err == nil {
		t.Fatal("Assert = nil, want an error when the write does not hold")
	}
	rep := e.Reports()[egressHost]
	if rep.State != EgressFailing {
		t.Fatalf("State = %q, want %q", rep.State, EgressFailing)
	}
	if want := []string{"10.0.5.21"}; !reflect.DeepEqual(rep.Allowed, want) {
		t.Fatalf("Allowed = %q, want what show returned, %q", rep.Allowed, want)
	}
}

func TestEgressSourceErrorKeepsTheLastPolicy(t *testing.T) {
	ctl := newEgressCtl()
	var srcErr error
	e := newEgressAsserter(ctl, func(context.Context, string) (EgressPolicy, error) {
		if srcErr != nil {
			return EgressPolicy{}, srcErr
		}
		return EgressPolicy{Allow: []string{"10.0.5.20"}}, nil
	})
	mustAssert(t, e, egressHost)
	ctl.takeCalls()

	srcErr = errors.New("registry: locked")
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.takeCalls(), showCall(egressHost))
	if rep.State != EgressUnreadable || !reflect.DeepEqual(rep.Allowed, []string{"10.0.5.20"}) {
		t.Fatalf("report = %+v, want state %q and Allowed [10.0.5.20]", rep, EgressUnreadable)
	}
}

func TestEgressNoCacheAndSourceErrorCloses(t *testing.T) {
	ctl := newEgressCtl()
	ctl.setHeld(SliceName(egressHost), "10.0.5.20/32")
	var srcErr = errors.New("registry: locked")
	e := newEgressAsserter(ctl, func(context.Context, string) (EgressPolicy, error) {
		if srcErr != nil {
			return EgressPolicy{}, srcErr
		}
		return EgressPolicy{Allow: []string{"10.0.5.20"}}, nil
	})
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.sets(), setCall(egressHost))
	if rep.State != EgressUnreadable || rep.Allowed != nil {
		t.Fatalf("report = %+v, want state %q and nothing allowed", rep, EgressUnreadable)
	}
	ctl.takeCalls()

	srcErr = nil
	rep = mustAssert(t, e, egressHost)
	wantCalls(t, ctl.sets(), setCall(egressHost, "10.0.5.20/32"))
	if want := (EgressReport{Allowed: []string{"10.0.5.20"}}); !reflect.DeepEqual(rep, want) {
		t.Fatalf("report = %+v, want %+v", rep, want)
	}
}

func TestEgressNilAsserterIsANoOp(t *testing.T) {
	var e *EgressAsserter
	if err := e.Assert(context.Background(), egressHost); err != nil {
		t.Fatalf("nil Assert = %v, want nil", err)
	}
	if r := e.Reports(); r != nil {
		t.Fatalf("nil Reports = %v, want nil", r)
	}
}

func TestEgressReportsIsACopy(t *testing.T) {
	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
	rep := mustAssert(t, e, egressHost)
	rep.Allowed[0] = "10.0.5.99"
	r := e.Reports()
	delete(r, egressHost)
	if got := e.Reports()[egressHost].Allowed; !reflect.DeepEqual(got, []string{"10.0.5.20"}) {
		t.Fatalf("Reports after the caller changed its copy: Allowed = %q", got)
	}
}

// failingShow wraps ctl so that the first n `show` calls fail (each still
// recorded); everything else is ctl's.
func failingShow(ctl *egressCtl, n int) func(context.Context, ...string) (string, error) {
	return func(ctx context.Context, args ...string) (string, error) {
		out, err := ctl.run(ctx, args...)
		if args[0] == "show" && n > 0 {
			n--
			return "Failed to get properties", errors.New("exit status 1")
		}
		return out, err
	}
}

// Fix round 1, item 2: a read that fails with nothing wanted establishes
// no difference, so nothing is written; the next assert whose read works
// lands the revoke.
func TestEgressReadErrorWithNothingWantedWritesNothing(t *testing.T) {
	ctl := newEgressCtl()
	ctl.setHeld(SliceName(egressHost), "10.0.5.20/32")
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Closed: EgressUnderClaims}, nil))
	e.Systemctl = failingShow(ctl, 1)
	if err := e.Assert(context.Background(), egressHost); err == nil {
		t.Fatal("Assert = nil, want the read error")
	}
	wantCalls(t, ctl.takeCalls(), showCall(egressHost))
	if rep := e.Reports()[egressHost]; rep.State != EgressFailing || !strings.Contains(rep.Detail, "Failed to get properties") || rep.Allowed != nil {
		t.Fatalf("report = %+v, want state %q naming the read error", rep, EgressFailing)
	}

	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.takeCalls(), showCall(egressHost), setCall(egressHost), showCall(egressHost))
	if rep.State != EgressUnderClaims || rep.Allowed != nil {
		t.Fatalf("report = %+v, want state %q and nothing allowed", rep, EgressUnderClaims)
	}

	// No policy at all: the same, never a blind reset.
	ctl2 := newEgressCtl()
	e2 := newEgressAsserter(ctl2, staticSource(EgressPolicy{}, nil))
	e2.Systemctl = failingShow(ctl2, 1)
	if err := e2.Assert(context.Background(), egressHost); err == nil {
		t.Fatal("Assert with no policy = nil, want the read error")
	}
	wantCalls(t, ctl2.takeCalls(), showCall(egressHost))
}

// Fix round 1, item 2: with an allow wanted, a failed first read still
// writes it, and the read after the write decides.
func TestEgressReadErrorWithAnAllowWantedWrites(t *testing.T) {
	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
	e.Systemctl = failingShow(ctl, 1)
	rep := mustAssert(t, e, egressHost)
	wantCalls(t, ctl.takeCalls(), showCall(egressHost), setCall(egressHost, "10.0.5.20/32"), showCall(egressHost))
	if want := (EgressReport{Allowed: []string{"10.0.5.20"}}); !reflect.DeepEqual(rep, want) {
		t.Fatalf("report = %+v, want %+v", rep, want)
	}
}

// Fix round 1, item 1: a failed write never hides an allow the slice was
// seen to hold. Each case revokes a held 10.0.5.20/32.
func TestEgressWriteErrorIsFailing(t *testing.T) {
	for _, tc := range []struct {
		name        string
		setFails    bool // set-property returns an error
		setApplies  bool // ... after changing the slice anyway (a partial change)
		failShowsAt int  // 1-based show call that fails (0: none)
		wantAllowed []string
		wantDetail  []string
	}{
		{name: "reset fails, slice unchanged", setFails: true,
			wantAllowed: []string{"10.0.5.20"}, wantDetail: []string{"Failed to set unit properties", "the slice now holds 10.0.5.20"}},
		{name: "reset fails, slice changed anyway", setFails: true, setApplies: true,
			wantAllowed: nil, wantDetail: []string{"Failed to set unit properties", "the slice now holds nothing"}},
		{name: "reset fails, re-read fails", setFails: true, failShowsAt: 2,
			wantAllowed: []string{"10.0.5.20"}, wantDetail: []string{"Failed to set unit properties", "as read before the write and may have changed"}},
		{name: "reset written, read after it fails", setApplies: true, failShowsAt: 2,
			wantAllowed: []string{"10.0.5.20"}, wantDetail: []string{"read back after the write", "as read before the write and may have changed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctl := newEgressCtl()
			ctl.setHeld(SliceName(egressHost), "10.0.5.20/32")
			e := newEgressAsserter(ctl, staticSource(EgressPolicy{Closed: EgressExpired}, nil))
			shows := 0
			e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				switch args[0] {
				case "set-property":
					if !tc.setApplies {
						ctl.mu.Lock()
						ctl.calls = append(ctl.calls, strings.Join(args, " "))
						ctl.mu.Unlock()
					} else if _, err := ctl.run(ctx, args...); err != nil {
						return "", err
					}
					if tc.setFails {
						return "Failed to set unit properties", errors.New("exit status 1")
					}
					return "", nil
				case "show":
					shows++
					out, err := ctl.run(ctx, args...)
					if shows == tc.failShowsAt {
						return "Failed to get properties", errors.New("exit status 1")
					}
					return out, err
				}
				return ctl.run(ctx, args...)
			}
			if err := e.Assert(context.Background(), egressHost); err == nil {
				t.Fatal("Assert = nil, want an error")
			}
			wantCalls(t, ctl.sets(), setCall(egressHost))
			rep := e.Reports()[egressHost]
			if rep.State != EgressFailing {
				t.Fatalf("State = %q, want %q", rep.State, EgressFailing)
			}
			if !reflect.DeepEqual(rep.Allowed, tc.wantAllowed) {
				t.Fatalf("Allowed = %q, want %q", rep.Allowed, tc.wantAllowed)
			}
			for _, d := range tc.wantDetail {
				if !strings.Contains(rep.Detail, d) {
					t.Fatalf("Detail = %q, want it to contain %q", rep.Detail, d)
				}
			}
		})
	}
}

func TestEgressRefusesABadHost(t *testing.T) {
	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
	if err := e.Assert(context.Background(), "../x y"); err == nil {
		t.Fatal("Assert(bad host) = nil, want an error")
	}
	wantCalls(t, ctl.takeCalls())
}

func TestEgressLoopLogsAHostsError(t *testing.T) {
	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
	e.CgroupRoot = t.TempDir()
	e.Hosts = func() ([]string, error) { return nil, errors.New("registry: locked") }
	var mu sync.Mutex
	var logs []string
	e.Logf = func(f string, a ...any) { mu.Lock(); logs = append(logs, fmt.Sprintf(f, a...)); mu.Unlock() }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.Loop(ctx, time.Hour) // returns: the context is done
	mu.Lock()
	defer mu.Unlock()
	if !slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "registry: locked") }) {
		t.Fatalf("logs = %q, want the Hosts error", logs)
	}
}

// egressServer serves a Server whose Egress writes through ctl.
func egressServer(t *testing.T, ectl *egressCtl, src EgressSource, configure ...func(*Server)) (*fakeCtl, *http.Client) {
	t.Helper()
	ctl := &fakeCtl{}
	e := newEgressAsserter(ectl, src)
	_, c := newServer(t, ctl, append([]func(*Server){func(s *Server) { s.Egress = e }}, configure...)...)
	return ctl, c
}

func getEgress(t *testing.T, c *http.Client) EgressStatus {
	t.Helper()
	resp, err := c.Get("http://unix/egress")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /egress = %d", resp.StatusCode)
	}
	var st EgressStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestEgressRouteAsserts(t *testing.T) {
	ectl := newEgressCtl()
	_, c := egressServer(t, ectl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
	if st := getEgress(t, c); st.Hosts == nil || len(st.Hosts) != 0 {
		t.Fatalf("GET /egress before any assert = %+v, want an empty hosts object", st)
	}
	resp := post(t, c, "/egress?host="+egressHost)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /egress = %d, want 204", resp.StatusCode)
	}
	wantCalls(t, ectl.takeCalls(), showCall(egressHost), setCall(egressHost, "10.0.5.20/32"), showCall(egressHost))
	st := getEgress(t, c)
	if want := (EgressReport{Allowed: []string{"10.0.5.20"}}); !reflect.DeepEqual(st.Hosts[egressHost], want) {
		t.Fatalf("GET /egress = %+v, want %s: %+v", st, egressHost, want)
	}

	// A write that does not hold is a 502 carrying the error, and the
	// report says failing.
	ectl.ignore = true
	ectl.setHeld(SliceName(egressHost), "")
	resp = post(t, c, "/egress?host="+egressHost)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), SliceName(egressHost)) {
		t.Fatalf("POST /egress = %d %q, want 502 naming the slice", resp.StatusCode, body)
	}
	if st := getEgress(t, c); st.Hosts[egressHost].State != EgressFailing {
		t.Fatalf("GET /egress = %+v, want failing", st)
	}
}

func TestEgressRouteRefusesABadHost(t *testing.T) {
	ectl := newEgressCtl()
	_, c := egressServer(t, ectl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
	for _, q := range []string{"", "?host=", "?host=..%2Fx", "?host=a%20b.example.com", "?host=" + egressHost + "&gen=1", "?host=" + egressHost + "&exe=%2Fx"} {
		resp := post(t, c, "/egress"+q)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("POST /egress%s = %d, want 400", q, resp.StatusCode)
		}
	}
	wantCalls(t, ectl.takeCalls())
}

func TestEgressRoutesServedWithClaimsOn(t *testing.T) {
	ectl := newEgressCtl()
	ctl, c := egressServer(t, ectl, staticSource(EgressPolicy{Closed: EgressUnderClaims, Detail: "deferred"}, nil), func(s *Server) {
		s.ClaimStop = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	})
	ectl.setHeld(SliceName(egressHost), "10.0.5.20/32")
	resp := post(t, c, "/egress?host="+egressHost)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /egress with claims on = %d, want 204", resp.StatusCode)
	}
	wantCalls(t, ectl.sets(), setCall(egressHost))
	st := getEgress(t, c)
	if want := (EgressReport{State: EgressUnderClaims, Detail: "deferred"}); !reflect.DeepEqual(st.Hosts[egressHost], want) {
		t.Fatalf("GET /egress = %+v, want %+v", st, want)
	}
	resp = post(t, c, "/start?host="+egressHost+"&role=run&memory_max=536870912")
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("POST /start with claims on = %d, want 503", resp.StatusCode)
	}
	if ctl.joined() != "" {
		t.Fatalf("the legacy start reached systemctl: %s", ctl.joined())
	}
}

// nudgeCalls are nudgeRunning's systemctl calls for one running unit: its
// own allow read back (empty), then the write that makes systemd
// recompile its filter.
func nudgeCalls(unit string) []string {
	return []string{"show -p IPAddressAllow --value " + unit, "set-property --runtime " + unit + " IPAddressAllow="}
}

// TestEgressReportCarriesThePolicysTenant (final review F3): the report
// names the tenant of the row its policy was read from, the cached one's
// when the source cannot be read, and none when no row was ever read.
func TestEgressReportCarriesThePolicysTenant(t *testing.T) {
	ctl := newEgressCtl()
	var p EgressPolicy
	var readErr error
	e := newEgressAsserter(ctl, func(context.Context, string) (EgressPolicy, error) { return p, readErr })

	readErr = errors.New("registry: locked")
	if rep := mustAssert(t, e, egressHost); rep.Account != "" || rep.App != "" {
		t.Fatalf("no policy ever read: report %+v names a tenant", rep)
	}
	p, readErr = EgressPolicy{Allow: []string{"10.0.5.20"}, Account: "abc", App: "shop"}, nil
	if rep := mustAssert(t, e, egressHost); rep.Account != "abc" || rep.App != "shop" {
		t.Fatalf("report %+v, want tenant abc/shop", rep)
	}
	readErr = errors.New("registry: locked")
	if rep := mustAssert(t, e, egressHost); rep.Account != "abc" || rep.App != "shop" || rep.State != EgressUnreadable {
		t.Fatalf("source unreadable: report %+v, want the cached tenant abc/shop and unreadable", rep)
	}
	// Nothing to say (no policy, nothing held) names no tenant: {} as on main.
	p, readErr = EgressPolicy{Account: "abc", App: "shop"}, nil
	if rep := mustAssert(t, e, egressHost); !reflect.DeepEqual(rep, EgressReport{}) {
		t.Fatalf("no policy, nothing held: report %+v, want {}", rep)
	}
	p = EgressPolicy{Allow: []string{"10.0.5.20"}, Account: "abc", App: "shop"}
	mustAssert(t, e, egressHost)
	raw, err := json.Marshal(e.Reports()[egressHost])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"account":"abc","app":"shop"`) {
		t.Fatalf("GET /egress's JSON %s does not carry the tenant", raw)
	}
}
