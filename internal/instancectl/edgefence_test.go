package instancectl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgefence"
)

// fakeNFT models the one table the fence owns: loaded or not, and, once
// the slice is recreated (stale), printed with a bare cgroup id as nft
// does (plan evidence 4).
type fakeNFT struct {
	mu        sync.Mutex
	loaded    string // the table's text as nft would print it; "" when not loaded
	stale     bool
	failLoad  error
	loads     int
	readbacks int
	log       []string
}

var tableBody = regexp.MustCompile(`(?s)table inet ` + edgefence.Table + ` \{.*`)

func (f *fakeNFT) run(_ context.Context, input string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := strings.Join(args, " ")
	f.log = append(f.log, line)
	switch line {
	case "nft -f -":
		f.loads++
		if f.failLoad != nil {
			return []byte("Error: Could not process rule"), f.failLoad
		}
		f.loaded, f.stale = tableBody.FindString(input), false
		return nil, nil
	case "nft -s -nn -y list table inet " + edgefence.Table:
		f.readbacks++
		if f.loaded == "" {
			return []byte("Error: No such file or directory"), errors.New("exit status 1")
		}
		if f.stale {
			return []byte(strings.ReplaceAll(f.loaded, fmt.Sprintf("%q", edgefence.Cgroup), "803329")), nil
		}
		return []byte(f.loaded), nil
	}
	return nil, fmt.Errorf("unexpected nft call %q", line)
}

func (f *fakeNFT) set(fn func(*fakeNFT)) { f.mu.Lock(); defer f.mu.Unlock(); fn(f) }
func (f *fakeNFT) counts() (loads, readbacks int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loads, f.readbacks
}

// A box like leo-bookbinding: one public IPv4 on its interface, plus a
// private one and a global IPv6 for coverage.
var fenceLocal = func() ([]netip.Prefix, error) {
	return parsePrefixes("127.0.0.0/8", "172.31.7.19/32", "203.0.113.7/32", "2001:db8::7/128", "fe80::1/128"), nil
}

const (
	wholeDeny  = "IPAddressDeny=127.0.0.0/8 172.31.7.19/32 2001:db8::7/128 203.0.113.7/32 fe80::1/128"
	fencedDeny = "IPAddressDeny=127.0.0.0/8 172.31.7.19/32 fe80::1/128"
)

func notGroup(t *testing.T) {
	t.Helper()
	old := edgeFenceGroupBox
	edgeFenceGroupBox = func() bool { return false }
	t.Cleanup(func() { edgeFenceGroupBox = old })
}

func fenceServer(t *testing.T) (*Server, *fakeCtl, *fakeNFT) {
	t.Helper()
	notGroup(t)
	ctl, nft := &fakeCtl{}, &fakeNFT{}
	s := &Server{Systemctl: ctl.run, Logf: t.Logf, LocalAddrs: fenceLocal, NFT: nft.run}
	return s, ctl, nft
}

// #990: the box's global addresses leave the deny only after the fence for
// exactly those addresses reads back as loaded, and the slice is started
// before the load so the rules name the cgroup instances will join.
func TestEdgeFenceExemptsOnlyAfterTheReadback(t *testing.T) {
	s, ctl, nft := fenceServer(t)
	if err := s.denyLocalAddrs(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctl.mustHaveCallsInOrder(t, "start "+InstancesSlice, "set-property --runtime "+InstancesSlice+" IPAddressDeny= "+fencedDeny)
	if got := strings.Join(nft.log, "; "); got != "nft -s -nn -y list table inet carlos_edge_fence; nft -f -; nft -s -nn -y list table inet carlos_edge_fence" {
		t.Fatalf("nft calls: %s", got)
	}
	want, _ := edgefence.Rules([]netip.Addr{netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("2001:db8::7")})
	if nft.loaded != want {
		t.Fatalf("loaded %q, want %q", nft.loaded, want)
	}
	st := s.EdgeFence()
	if !st.On || len(st.Addresses) != 2 || st.Reason != "" {
		t.Fatalf("state = %+v", st)
	}
}

// Every way the fence can fail leaves the deny whole and says why.
func TestEdgeFenceFailuresKeepTheWholeDeny(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(*fakeCtl, *fakeNFT)
		reason string
	}{
		{"the load fails", func(_ *fakeCtl, n *fakeNFT) { n.failLoad = errors.New("exit status 1") }, "load"},
		{"the slice cannot start", func(c *fakeCtl, _ *fakeNFT) {
			c.fail = map[string]error{"start": errors.New("exit status 5")}
		}, "start " + InstancesSlice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ctl, nft := fenceServer(t)
			tc.setup(ctl, nft)
			if err := s.denyLocalAddrs(context.Background()); err != nil {
				t.Fatal(err)
			}
			if n := ctl.count(wholeDeny); n != 1 {
				t.Fatalf("whole deny applied %d times; calls %q", n, ctl.joined())
			}
			st := s.EdgeFence()
			if st.On || !strings.Contains(st.Reason, tc.reason) {
				t.Fatalf("state = %+v, want off naming %q", st, tc.reason)
			}
		})
	}
}

// A readback that differs after a load (here: the slice recreated between
// the load and the readback) is a failure too.
func TestEdgeFenceRefusesAReadbackThatDiffersAfterTheLoad(t *testing.T) {
	s, ctl, _ := fenceServer(t)
	stale := &fakeNFT{}
	s.NFT = func(ctx context.Context, input string, args ...string) ([]byte, error) {
		out, err := stale.run(ctx, input, args...)
		if args[1] == "-f" {
			stale.set(func(f *fakeNFT) { f.stale = true })
		}
		return out, err
	}
	if err := s.denyLocalAddrs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := ctl.count(wholeDeny); n != 1 {
		t.Fatalf("whole deny applied %d times; calls %q", n, ctl.joined())
	}
	if st := s.EdgeFence(); st.On || !strings.Contains(st.Reason, "recreated") {
		t.Fatalf("state = %+v", st)
	}
}

// The off switch, a group box, a claims-mode box, a box with no public
// address and a service with no NFT never touch nft or the slice, and
// keep the deny whole.
func TestEdgeFenceOffCases(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(*Server)
		reason string
	}{
		{"off switch", func(s *Server) { s.EdgeFenceOff = true }, fenceOffSwitch},
		{"group box", func(*Server) { edgeFenceGroupBox = func() bool { return true } }, fenceOffGroup},
		{"claims mode", func(s *Server) { s.ClaimStop = http.NotFoundHandler() }, fenceOffClaims},
		{"no public address", func(s *Server) {
			s.LocalAddrs = func() ([]netip.Prefix, error) { return parsePrefixes("127.0.0.0/8", "172.31.7.19/32"), nil }
		}, fenceOffNoAddr},
		{"no nft", func(s *Server) { s.NFT = nil }, fenceOffUnwired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ctl, nft := fenceServer(t)
			tc.setup(s)
			if err := s.denyLocalAddrs(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(nft.log) != 0 {
				t.Fatalf("nft ran: %v", nft.log)
			}
			if ctl.count("start") != 0 {
				t.Fatalf("the slice was started: %q", ctl.joined())
			}
			if ctl.count("set-property") != 1 || ctl.count(fencedDeny) != 0 {
				t.Fatalf("calls %q", ctl.joined())
			}
			if st := s.EdgeFence(); st.On || st.Reason != tc.reason {
				t.Fatalf("state = %+v, want reason %q", st, tc.reason)
			}
		})
	}
}

// While the fence exempts, every tick reads it back, addresses changed or
// not, without setting an unchanged deny again. A flushed table is
// reloaded on the next tick; one that cannot be reloaded puts the whole
// deny back.
func TestDenyLoopRereadsTheFenceEveryTick(t *testing.T) {
	s, ctl, nft := fenceServer(t)
	ticks, handled := make(chan time.Time), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.denyLoopWith(ctx, ticks, func() { handled <- struct{}{} })
	tick := func() { ticks <- time.Time{}; <-handled }

	tick()
	if n := ctl.count(fencedDeny); n != 1 {
		t.Fatalf("first tick: fenced deny applied %d times; %q", n, ctl.joined())
	}
	_, before := nft.counts()
	for i := 0; i < 3; i++ {
		tick()
	}
	if _, after := nft.counts(); after != before+3 {
		t.Fatalf("3 ticks with unchanged addresses read the fence back %d times, want 3", after-before)
	}
	if n := ctl.count("set-property"); n != 1 {
		t.Fatalf("an unchanged deny was set again: %d set-property calls", n)
	}

	// `systemctl reload nftables` flushed the ruleset.
	nft.set(func(f *fakeNFT) { f.loaded = "" })
	loads, _ := nft.counts()
	tick()
	if l, _ := nft.counts(); l != loads+1 {
		t.Fatalf("a flushed fence was not reloaded on the next tick")
	}
	if !s.EdgeFence().On || ctl.count("set-property") != 1 {
		t.Fatalf("a reloaded fence changed the deny: %q", ctl.joined())
	}

	// Flushed again, and now it cannot load: the whole deny returns.
	nft.set(func(f *fakeNFT) { f.loaded, f.failLoad = "", errors.New("exit status 1") })
	tick()
	if n := ctl.count(wholeDeny); n != 1 {
		t.Fatalf("whole deny applied %d times after a failed reload; %q", n, ctl.joined())
	}
	if s.EdgeFence().On {
		t.Fatal("the fence still reads as on")
	}
}

// guardStarts refuses a start before this service has applied a deny, and
// otherwise checks the fence before every start: a slice recreated under a
// loaded fence (bare cgroup id) gets a fresh fence, or the whole deny,
// before the unit starts.
func TestGuardStartsChecksTheFenceBeforeEveryStart(t *testing.T) {
	s, ctl, nft := fenceServer(t)
	s.Systemctl = s.guardStarts(ctl.run)
	ctx := context.Background()

	if _, err := s.Systemctl(ctx, "start", "carlos-instance@a.service"); !errors.Is(err, errFenceUnknown) {
		t.Fatalf("start before any deny: %v", err)
	}
	if ctl.count("carlos-instance@a.service") != 0 {
		t.Fatal("the unit started")
	}
	if err := s.denyLocalAddrs(ctx); err != nil {
		t.Fatal(err)
	}

	_, before := nft.counts()
	if _, err := s.Systemctl(ctx, "start", "carlos-instance@a.service"); err != nil {
		t.Fatal(err)
	}
	if _, after := nft.counts(); after != before+1 {
		t.Fatalf("the start read the fence back %d times, want 1", after-before)
	}
	// Verbs that start nothing are not checked.
	if _, err := s.Systemctl(ctx, "stop", "carlos-instance@a.service"); err != nil {
		t.Fatal(err)
	}
	if _, after := nft.counts(); after != before+1 {
		t.Fatal("a stop read the fence back")
	}

	// The slice was stopped and is about to be recreated by this start.
	nft.set(func(f *fakeNFT) { f.stale = true })
	loads, _ := nft.counts()
	if _, err := s.Systemctl(ctx, "restart", "carlos-instance@a.service"); err != nil {
		t.Fatal(err)
	}
	if l, _ := nft.counts(); l != loads+1 {
		t.Fatal("a stale fence was not reloaded before the restart")
	}
	ctl.mustHaveCallsInOrder(t, "start "+InstancesSlice, "restart carlos-instance@a.service")

	// Stale again, and the reload fails: the whole deny is set before the
	// unit starts.
	nft.set(func(f *fakeNFT) { f.stale, f.failLoad = true, errors.New("exit status 1") })
	if _, err := s.Systemctl(ctx, "start", "carlos-instance@b.service"); err != nil {
		t.Fatal(err)
	}
	ctl.mustHaveCallsInOrder(t, "set-property --runtime "+InstancesSlice+" IPAddressDeny= "+wholeDeny, "start carlos-instance@b.service")
}

// A whole deny that cannot be set when the fence fails before a start
// refuses the start: the last deny may exempt an address nothing fences.
func TestGuardStartsRefusesWhenTheWholeDenyCannotBeSet(t *testing.T) {
	s, ctl, nft := fenceServer(t)
	s.Systemctl = s.guardStarts(ctl.run)
	ctx := context.Background()
	if err := s.denyLocalAddrs(ctx); err != nil {
		t.Fatal(err)
	}
	nft.set(func(f *fakeNFT) { f.loaded, f.failLoad = "", errors.New("exit status 1") })
	ctl.mu.Lock()
	ctl.fail = map[string]error{"set-property": errors.New("exit status 1")}
	ctl.mu.Unlock()
	if _, err := s.Systemctl(ctx, "start", "carlos-instance@a.service"); err == nil {
		t.Fatal("the start went ahead")
	}
	if ctl.count("start carlos-instance@a.service") != 0 {
		t.Fatal("the unit started")
	}
}

// The egress asserter restarts instance units with a systemctl of its own;
// its RestartAllowed runs the fence check first.
func TestEgressRestartsCheckTheFence(t *testing.T) {
	s, _, _ := fenceServer(t)
	called := false
	s.Egress = &EgressAsserter{RestartAllowed: func(context.Context) error { called = true; return nil }}
	s.bindEgressFence()
	if err := s.Egress.RestartAllowed(context.Background()); !errors.Is(err, errFenceUnknown) {
		t.Fatalf("restart before any deny: %v", err)
	}
	if called {
		t.Fatal("the earlier hook ran after the fence refused")
	}
	if err := s.denyLocalAddrs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Egress.RestartAllowed(context.Background()); err != nil || !called {
		t.Fatalf("after the deny: %v, earlier hook ran %v", err, called)
	}
}

// Every start the package asks systemd for goes through a systemctl the
// fence check sees: the Server's (guardStarts), the egress asserter's
// (RestartAllowed, bindEgressFence), or a claim unit's (the fence stays
// off in claims mode). A start site on any other systemctl, or on exec
// directly, would start a unit behind the fence check; this test names
// it.
func TestEveryStartIsSeenByTheFenceCheck(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	call := regexp.MustCompile(`([\w.]+)\.Systemctl\(\w+, "(start|restart|try-restart|reload-or-restart|try-reload-or-restart)"`)
	direct := regexp.MustCompile(`"systemctl", "(start|restart|try-restart)"`)
	allowed := map[string]bool{"s": true, "p.s": true, "e": true, "u": true}
	seen := 0
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if m := call.FindStringSubmatch(line); m != nil {
				seen++
				if !allowed[m[1]] {
					t.Errorf("%s:%d: %s starts a unit through %s.Systemctl, which the fence check does not see", path, i+1, m[2], m[1])
				}
			}
			if direct.MatchString(line) {
				t.Errorf("%s:%d: a unit started by exec, not through a fenced systemctl", path, i+1)
			}
		}
	}
	if seen < 10 {
		t.Fatalf("found %d start sites; the pattern has stopped matching them", seen)
	}
}

// /ready carries the fence's state once a deny has been applied: on, or
// off with the reason (a box with no public address is off, saying so,
// never "not needed": review round 1, P2).
func TestEdgeFenceReport(t *testing.T) {
	s, _, _ := fenceServer(t)
	if r := s.edgeFenceReport(); r != nil {
		t.Fatalf("before any deny: %+v", r)
	}
	if err := s.denyLocalAddrs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := s.edgeFenceReport(); r == nil || r.State != EdgeFenceOn || r.Reason != "" {
		t.Fatalf("fence on: %+v", r)
	}
	s.EdgeFenceOff = true
	if err := s.denyLocalAddrs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := s.edgeFenceReport(); r == nil || r.State != EdgeFenceOff || r.Reason != fenceOffSwitch {
		t.Fatalf("switched off: %+v", r)
	}
	s.EdgeFenceOff = false
	s.LocalAddrs = func() ([]netip.Prefix, error) { return parsePrefixes("127.0.0.0/8", "172.31.7.19/32"), nil }
	if err := s.denyLocalAddrs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := s.edgeFenceReport(); r == nil || r.State != EdgeFenceOff || r.Reason != fenceOffNoAddr {
		t.Fatalf("no public address on the box: %+v", r)
	}
}

// The agent reads the state from /ready whether or not the box is ready.
func TestClientReadsTheEdgeFenceFromANotReadyBox(t *testing.T) {
	notGroup(t)
	nft := &fakeNFT{}
	ctl := &fakeCtl{}
	s, sock := serveOnSocket(t, ctl, func(s *Server) { s.LocalAddrs, s.NFT = fenceLocal, nft.run })
	if err := s.denyLocalAddrs(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.report, s.probed = ProbeReport{Ready: false, Lines: []VerdictLine{{Check: "x", Verdict: "fail"}}}, true
	s.mu.Unlock()
	c := &Client{Path: sock}
	got, err := c.EdgeFence(context.Background())
	if err != nil || got == nil || got.State != EdgeFenceOn {
		t.Fatalf("EdgeFence = %+v, %v", got, err)
	}
}

// A fence that failed to load is tried again on every tick, with the
// whole deny standing meanwhile and set only once, and comes back on
// without waiting for the next probe. A settled reason (the off switch)
// is not retried.
func TestDenyLoopRetriesAFailedFence(t *testing.T) {
	s, ctl, nft := fenceServer(t)
	nft.set(func(f *fakeNFT) { f.failLoad = errors.New("exit status 1") })
	ticks, handled := make(chan time.Time), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.denyLoopWith(ctx, ticks, func() { handled <- struct{}{} })
	tick := func() { ticks <- time.Time{}; <-handled }

	tick()
	tick()
	tick()
	if n := ctl.count(wholeDeny); n != 1 {
		t.Fatalf("whole deny set %d times over 3 failing ticks, want 1; %q", n, ctl.joined())
	}
	if loads, _ := nft.counts(); loads != 3 {
		t.Fatalf("%d loads over 3 failing ticks, want 3", loads)
	}
	nft.set(func(f *fakeNFT) { f.failLoad = nil })
	tick()
	if !s.EdgeFence().On || ctl.count(fencedDeny) != 1 {
		t.Fatalf("the fence did not come back on the next tick: %+v %q", s.EdgeFence(), ctl.joined())
	}

	s.EdgeFenceOff = true
	tick()
	loads, _ := nft.counts()
	tick()
	tick()
	if l, _ := nft.counts(); l != loads {
		t.Fatal("a fence switched off was retried")
	}
}

// Review round 1, P1: with the fence exempting and the box's addresses
// unreadable, a flushed fence is still checked every tick: reloaded for
// the remembered addresses, or the whole deny rebuilt from the last deny
// plus those addresses. The pre-start check does the same and refuses the
// start.
func TestFenceIsCheckedWhenAddressesCannotBeRead(t *testing.T) {
	unreadable := func() ([]netip.Prefix, error) { return nil, errors.New("fib_trie: permission denied") }
	loop := func(t *testing.T, s *Server) func() {
		ticks, handled := make(chan time.Time), make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go s.denyLoopWith(ctx, ticks, func() { handled <- struct{}{} })
		return func() { ticks <- time.Time{}; <-handled }
	}

	t.Run("reloaded", func(t *testing.T) {
		s, ctl, nft := fenceServer(t)
		tick := loop(t, s)
		tick()
		s.mu.Lock()
		s.LocalAddrs = unreadable
		s.mu.Unlock()
		nft.set(func(f *fakeNFT) { f.loaded = "" })
		_, before := nft.counts()
		for i := 0; i < 3; i++ {
			tick()
		}
		if _, after := nft.counts(); after-before < 3 {
			t.Fatalf("%d readbacks over 3 ticks with unreadable addresses", after-before)
		}
		if loads, _ := nft.counts(); loads != 2 {
			t.Fatalf("loads = %d, want the first and one reload", loads)
		}
		if !s.EdgeFence().On || ctl.count("set-property") != 1 {
			t.Fatalf("a reloaded fence changed the deny: %+v %q", s.EdgeFence(), ctl.joined())
		}
	})

	t.Run("whole deny", func(t *testing.T) {
		s, ctl, nft := fenceServer(t)
		tick := loop(t, s)
		tick()
		s.mu.Lock()
		s.LocalAddrs = unreadable
		s.mu.Unlock()
		nft.set(func(f *fakeNFT) { f.loaded, f.failLoad = "", errors.New("exit status 1") })
		tick()
		if n := ctl.count(wholeDeny); n != 1 {
			t.Fatalf("whole deny applied %d times; %q", n, ctl.joined())
		}
		if r := s.edgeFenceReport(); r == nil || r.State != EdgeFenceOff || r.Reason != fenceOffUnread {
			t.Fatalf("/ready = %+v", r)
		}
		tick()
		tick()
		if n := ctl.count("set-property"); n != 2 {
			t.Fatalf("set-property %d times, want the fenced deny then the whole one", n)
		}
		// Addresses readable and nft working again: the fence comes back.
		s.mu.Lock()
		s.LocalAddrs = fenceLocal
		s.mu.Unlock()
		nft.set(func(f *fakeNFT) { f.failLoad = nil })
		tick()
		if !s.EdgeFence().On || ctl.count(fencedDeny) != 2 {
			t.Fatalf("the fence did not come back: %+v %q", s.EdgeFence(), ctl.joined())
		}
	})

	t.Run("before a start", func(t *testing.T) {
		s, ctl, nft := fenceServer(t)
		s.Systemctl = s.guardStarts(ctl.run)
		if err := s.denyLocalAddrs(context.Background()); err != nil {
			t.Fatal(err)
		}
		s.LocalAddrs = unreadable
		nft.set(func(f *fakeNFT) { f.stale, f.failLoad = true, errors.New("exit status 1") })
		if _, err := s.Systemctl(context.Background(), "start", "carlos-instance@a.service"); err == nil {
			t.Fatal("the start went ahead")
		}
		if ctl.count("start carlos-instance@a.service") != 0 {
			t.Fatal("the unit started")
		}
		if n := ctl.count(wholeDeny); n != 1 {
			t.Fatalf("whole deny applied %d times before the refusal; %q", n, ctl.joined())
		}
	})
}
