package instancectl

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// egressLayer puts a slice's IPAddressAllow over a recording fake
// systemctl (#328): next records every call, a set-property's
// IPAddressAllow= assignments replace what show then reads back, failSet
// fails that set-property once it is recorded, and failShow fails every
// read of an allow once it is recorded.
type egressLayer struct {
	next     func(context.Context, ...string) (string, error)
	mu       sync.Mutex
	held     map[string]string // slice -> show's answer
	failSet  error
	failShow error
}

func (l *egressLayer) run(ctx context.Context, args ...string) (string, error) {
	out, err := l.next(ctx, args...)
	if err != nil {
		return out, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case len(args) == 5 && args[0] == "show" && args[1] == "-p" && args[2] == "IPAddressAllow" && args[3] == "--value":
		if l.failShow != nil {
			return "Failed to get properties: Connection timed out", l.failShow
		}
		return l.held[args[4]] + "\n", nil
	case len(args) >= 4 && args[0] == "set-property" && strings.HasPrefix(args[3], "IPAddressAllow="):
		if l.failSet != nil {
			return "Failed to set unit properties", l.failSet
		}
		var v string
		for _, a := range args[3:] {
			v = strings.TrimPrefix(a, "IPAddressAllow=")
		}
		if l.held == nil {
			l.held = map[string]string{}
		}
		l.held[args[2]] = v
		return "", nil
	}
	return out, nil
}

// startPathAsserter is an asserter whose systemctl calls land in the
// same transcript as the start path's own.
func startPathAsserter(systemctl func(context.Context, ...string) (string, error), src EgressSource) *EgressAsserter {
	return &EgressAsserter{
		Systemctl:  systemctl,
		Source:     src,
		LocalAddrs: func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, nil },
		// As production, a cgroup root (one with no carlos.slice: nothing
		// runs for a change to be applied to).
		CgroupRoot: os.TempDir(),
		// No runtime drop-in for any slice.
		readDropin: noDropins,
	}
}

var allowOneSource = staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil)

const startPathTier = "536870912"

// startPathCase is one start path driven through the control service's
// socket with a fake systemctl: the request, its fixture, and the
// systemctl start it ends in.
type startPathCase struct {
	name  string
	path  string
	ctl   func() *fakeCtl
	setup func(t *testing.T, s *Server)
	start string
	tier  bool // false: the populated-slice skip leaves the tier alone
}

func populateSlice(t *testing.T, s *Server, host string) {
	t.Helper()
	events := filepath.Join(s.CgroupRoot, parentSlices, SliceName(host), "cgroup.events")
	if err := os.MkdirAll(filepath.Dir(events), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(events, []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func cmdStartCtl() *fakeCtl {
	ctl := &fakeCtl{answers: map[string]string{
		"show -p ActiveState --value":  "inactive\n",
		"show -p InvocationID --value": "old\n",
		mdweShow:                       "yes\n",
	}}
	ctl.onStart = func() { ctl.set("show -p InvocationID --value", "new\n") }
	return ctl
}

func genStartSetup(t *testing.T, s *Server) { s.DropInDir, s.ExeRoot = t.TempDir(), t.TempDir() }

func startPathCases() []startPathCase {
	q := "host=" + genHost + "&memory_max=" + startPathTier
	runCtl := func() *fakeCtl {
		return &fakeCtl{answers: map[string]string{binaryPostStartShow: binaryPostStartAnswer("abc123")}}
	}
	seedCtl := func() *fakeCtl {
		return &fakeCtl{answers: map[string]string{
			"show -p InvocationID,Result,ExecMainStatus,ExecMainCode": "InvocationID=feed\nResult=success\nExecMainStatus=0\nExecMainCode=exited\nMemoryDenyWriteExecute=yes\n",
			mdweShow: "yes\n",
		}}
	}
	none := func(*testing.T, *Server) {}
	return []startPathCase{
		{name: "run", path: "/start?role=run&" + q, ctl: runCtl, setup: none, start: "start " + UnitName(RoleRun, genHost), tier: true},
		{name: "sidecar", path: "/start?role=sidecar&" + q, ctl: runCtl, setup: none, start: "start " + UnitName(RoleSidecar, genHost), tier: true},
		{name: "seed", path: "/seed?" + q, ctl: seedCtl, setup: none, start: "start " + UnitName(RoleSeed, genHost), tier: true},
		{name: "gen", path: "/start?role=run&gen=7&" + q, ctl: genCtl, setup: genStartSetup, start: "start " + genUnit, tier: true},
		{name: "gen populated", path: "/start?role=run&gen=7&" + q, ctl: genCtl, setup: func(t *testing.T, s *Server) {
			genStartSetup(t, s)
			populateSlice(t, s, genHost)
		}, start: "start " + genUnit},
		{name: "cmd", path: "/cmd?" + q, ctl: cmdStartCtl, setup: func(_ *testing.T, s *Server) { fastCmd(s) }, start: "start --no-block " + UnitName(RoleCmd, genHost), tier: true},
		{name: "cmd populated", path: "/cmd?" + q, ctl: cmdStartCtl, setup: func(t *testing.T, s *Server) {
			fastCmd(s)
			populateSlice(t, s, genHost)
		}, start: "start --no-block " + UnitName(RoleCmd, genHost)},
	}
}

// runStartPath starts tc through the control service with egress set by
// withEgress (nil leaves Server.Egress nil) and returns the status, body
// and the server.
func runStartPath(t *testing.T, tc startPathCase, ctl *fakeCtl, withEgress func(*Server)) (int, string, *Server) {
	t.Helper()
	s, c := newServer(t, ctl, func(s *Server) {
		tc.setup(t, s)
		if withEgress != nil {
			withEgress(s)
		}
	})
	resp := post(t, c, tc.path)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), s
}

func callIndex(calls []string, prefix string) int {
	for i, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func tierPrefix(host string) string {
	return "set-property --runtime " + SliceName(host) + " MemoryMax="
}

// checkEgressOrder: the tier call (when not skipped), then at once the
// asserter's read, its write and its read back, then the start.
func checkEgressOrder(t *testing.T, calls []string, host, start string, tier bool) {
	t.Helper()
	ti := callIndex(calls, tierPrefix(host))
	read := callIndex(calls, showCall(host))
	set := callIndex(calls, setCall(host, "10.0.5.20/32"))
	st := callIndex(calls, start)
	if read < 0 || set != read+1 || set+1 >= len(calls) || calls[set+1] != showCall(host) {
		t.Fatalf("no read, write and read back of the allow in a row:\n%s", strings.Join(calls, "\n"))
	}
	if st < 0 || st < set {
		t.Fatalf("the start is not after the allow's write:\n%s", strings.Join(calls, "\n"))
	}
	switch {
	case tier && ti < 0:
		t.Fatalf("no tier call:\n%s", strings.Join(calls, "\n"))
	case tier && ti+1 != read:
		t.Fatalf("the allow is not asserted straight after the tier:\n%s", strings.Join(calls, "\n"))
	case !tier && ti >= 0:
		t.Fatalf("the populated slice's tier was touched:\n%s", strings.Join(calls, "\n"))
	}
}

func TestEgressAssertedBeforeStart(t *testing.T) {
	for _, tc := range startPathCases() {
		t.Run(tc.name, func(t *testing.T) {
			ctl := tc.ctl()
			status, body, _ := runStartPath(t, tc, ctl, func(s *Server) {
				s.Egress = startPathAsserter((&egressLayer{next: ctl.run}).run, allowOneSource)
			})
			if status != 200 {
				t.Fatalf("status %d, body %q", status, body)
			}
			checkEgressOrder(t, strings.Split(ctl.joined(), "\n"), genHost, tc.start, tc.tier)
		})
	}
}

func TestEgressFailureRefusesTheStart(t *testing.T) {
	for _, tc := range startPathCases() {
		t.Run(tc.name, func(t *testing.T) {
			ctl := tc.ctl()
			layer := &egressLayer{next: ctl.run, failSet: errors.New("exit status 1")}
			status, body, s := runStartPath(t, tc, ctl, func(s *Server) {
				s.Egress = startPathAsserter(layer.run, allowOneSource)
			})
			if status != 502 || !strings.HasPrefix(body, "egress: ") {
				t.Fatalf("status %d, body %q; want 502 and egress: <err>", status, body)
			}
			calls := ctl.joined()
			if !strings.Contains(calls, setCall(genHost, "10.0.5.20/32")) {
				t.Fatalf("the allow was never written:\n%s", calls)
			}
			if strings.Contains(calls, "\nstart ") || strings.HasPrefix(calls, "start ") {
				t.Fatalf("started despite the failed assert:\n%s", calls)
			}
			if strings.HasPrefix(tc.name, "gen") {
				// Refused through fail: the generation's files go too.
				if dropIn, exe := genFilesPresent(t, s, s.DropInDir); dropIn || exe {
					t.Errorf("files left behind: drop-in %v exe %v", dropIn, exe)
				}
			}
		})
	}
}

// noPolicyAsserter is an asserter as a box with no policy runs it (plan 2
// Task 15): before claims, a source with nothing for the host (no row, or
// a row with no egress_allow); under host claims, the claims source, which
// answers every host under_claims. Its cgroup root has the host's slice
// running a service of every role (runningSliceRoot), so a nudge or a
// restart, had one been made, would be in the transcript.
type noPolicyAsserter struct {
	name   string
	report EgressReport // what GET /egress then says for the host
	make   func(systemctl func(context.Context, ...string) (string, error), cgroupRoot string) *EgressAsserter
}

// claimsDetail is the host package's claimsEgressDetail.
const claimsDetail = "host claims are on, so this box did not apply the allow"

func noPolicyAsserters() []noPolicyAsserter {
	return []noPolicyAsserter{
		{name: "no policy", make: func(systemctl func(context.Context, ...string) (string, error), root string) *EgressAsserter {
			e := startPathAsserter(systemctl, staticSource(EgressPolicy{}, nil))
			e.CgroupRoot = root
			return e
		}},
		{name: "under claims", report: EgressReport{State: EgressUnderClaims, Detail: claimsDetail},
			make: func(systemctl func(context.Context, ...string) (string, error), root string) *EgressAsserter {
				e := startPathAsserter(systemctl, staticSource(EgressPolicy{Closed: EgressUnderClaims, Detail: claimsDetail}, nil))
				e.CgroupRoot = root
				e.UnderClaims = true
				return e
			}},
	}
}

// runningSliceRoot is a cgroup tree, laid out as /sys/fs/cgroup is, in
// which host's slice is populated and runs a service of every role.
func runningSliceRoot(t *testing.T, host string) string {
	t.Helper()
	root := t.TempDir()
	slice := filepath.Join(root, parentSlices, SliceName(host))
	for _, dir := range []string{
		slice,
		filepath.Join(slice, UnitName(RoleRun, host)),
		filepath.Join(slice, UnitName(RoleSeed, host)),
		filepath.Join(slice, UnitName(RoleSidecar, host)),
		filepath.Join(slice, UnitName(RoleCmd, host)),
		filepath.Join(slice, GenUnitName(host, 7)),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// failedReadDetail is the report's Detail after failFirstAllowRead's
// failure, with nothing wanted.
const failedReadDetail = "read back: Failed to get properties: Connection timed out: exit status 1; nothing written"

// failFirstAllowRead fails the first read of a host slice's allow, after
// next has recorded it: systemd (or D-Bus) not answering once.
func failFirstAllowRead(next func(context.Context, ...string) (string, error)) func(context.Context, ...string) (string, error) {
	var mu sync.Mutex
	failed := false
	return func(ctx context.Context, args ...string) (string, error) {
		out, err := next(ctx, args...)
		mu.Lock()
		defer mu.Unlock()
		if !failed && len(args) == 5 && args[0] == "show" && args[2] == "IPAddressAllow" && strings.HasPrefix(args[4], hostSlicePrefix) {
			failed = true
			return "Failed to get properties: Connection timed out", errors.New("exit status 1")
		}
		return out, err
	}
}

// checkNoEgressWrite: no set-property of an allow on anything (a slice or
// a unit: the nudge), and no restart.
func checkNoEgressWrite(t *testing.T, transcript string) {
	t.Helper()
	for _, c := range strings.Split(transcript, "\n") {
		if (strings.HasPrefix(c, "set-property ") && strings.Contains(c, "IPAddressAllow=")) || strings.HasPrefix(c, "try-restart ") {
			t.Fatalf("a box with no policy got %q:\n%s", c, transcript)
		}
	}
}

// The byte-identical proof (plan 2 Task 15; spec §7: "with no policy
// object, every unit, slice and probe line is byte-identical to today").
// Root changes a unit or slice property only through systemctl, so on
// every start path, with Egress set and no policy, the transcript must be
// the Egress-nil transcript (main's) plus the asserter's one read of the
// slice's allow: no set-property (so no runtime drop-in), no nudge of a
// running service, no restart. Before claims and under them; and with
// the read failing, where the start still goes ahead as on main
// (AssertStart: the asserter does not know the slice to hold an allow)
// and the report says failing. The sweep's half is
// TestStartTranscriptsUnchangedWithNoPolicyLoop.
func TestStartTranscriptsUnchangedWithNoPolicy(t *testing.T) {
	for _, tc := range startPathCases() {
		t.Run(tc.name, func(t *testing.T) {
			off := tc.ctl()
			if status, body, _ := runStartPath(t, tc, off, nil); status != 200 {
				t.Fatalf("Egress nil: status %d, body %q", status, body)
			}
			for _, a := range noPolicyAsserters() {
				for _, failRead := range []bool{false, true} {
					name, want := a.name, a.report
					if failRead {
						name += ", the read fails"
						want = EgressReport{State: EgressFailing, Detail: failedReadDetail}
					}
					t.Run(name, func(t *testing.T) {
						on := tc.ctl()
						ctl := on.run
						if failRead {
							ctl = failFirstAllowRead(on.run)
						}
						status, body, s := runStartPath(t, tc, on, func(s *Server) {
							s.Egress = a.make(ctl, runningSliceRoot(t, genHost))
						})
						if status != 200 {
							t.Fatalf("Egress set: status %d, body %q; main starts it", status, body)
						}
						checkNoEgressWrite(t, on.joined())
						checkOneReadMore(t, off.joined(), on.joined(), genHost)
						if got := s.Egress.Reports(); !reflect.DeepEqual(got, map[string]EgressReport{genHost: want}) {
							t.Fatalf("reports = %+v, want %s: %+v", got, genHost, want)
						}
					})
				}
			}
		})
	}
	t.Run("claim", func(t *testing.T) {
		u, offCtl, in, _ := claimUnitFixture(t)
		if _, err := u.Start(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		for _, a := range noPolicyAsserters() {
			for _, failRead := range []bool{false, true} {
				name, want := a.name, a.report
				if failRead {
					name += ", the read fails"
					want = EgressReport{State: EgressFailing, Detail: failedReadDetail}
				}
				t.Run(name, func(t *testing.T) {
					u2, onCtl, in2, _ := claimUnitFixture(t)
					ctl := onCtl.run
					if failRead {
						ctl = failFirstAllowRead(onCtl.run)
					}
					u2.Egress = a.make(ctl, runningSliceRoot(t, in2.Host))
					if _, err := u2.Start(context.Background(), in2); err != nil {
						t.Fatalf("Start: %v; main starts it", err)
					}
					checkNoEgressWrite(t, onCtl.joined())
					checkOneReadMore(t, offCtl.joined(), onCtl.joined(), in.Host)
					if got := u2.Egress.Reports(); !reflect.DeepEqual(got, map[string]EgressReport{in2.Host: want}) {
						t.Fatalf("reports = %+v, want %s: %+v", got, in2.Host, want)
					}
				})
			}
		}
	})
}

// TestEgressStartRefusedWhenTheSliceMayHoldAnAllow (coordinator ruling on
// Task 15's concern 1): a start whose read of the slice fails, with
// nothing wanted, is still refused when root knows the slice may hold an
// allow, and nothing is written:
//   - "held an allow": POST /egress read 10.0.5.20/32 back (already as
//     wanted, so nothing was written); the policy is then revoked;
//   - "a revoke owed": the slice owes its running services a revoke (as
//     after a revoke whose restart failed; the linux
//     TestEgressStartRefusedWhileARevokeIsOwed makes one).
//
// And once a revoke has landed and the slice read back empty ("revoked
// since"), a start whose read fails goes ahead again, as on main.
func TestEgressStartRefusedWhenTheSliceMayHoldAnAllow(t *testing.T) {
	for _, tc := range startPathCases() {
		for _, known := range []string{"held an allow", "a revoke owed", "revoked since"} {
			t.Run(tc.name+"/"+known, func(t *testing.T) {
				ctl := tc.ctl()
				layer := &egressLayer{next: ctl.run, held: map[string]string{SliceName(genHost): "10.0.5.20/32"}}
				var mu sync.Mutex
				policy := EgressPolicy{Allow: []string{"10.0.5.20"}}
				if known == "a revoke owed" {
					policy, layer.held = EgressPolicy{}, nil
				}
				src := func(context.Context, string) (EgressPolicy, error) {
					mu.Lock()
					defer mu.Unlock()
					return policy, nil
				}
				s, c := newServer(t, ctl, func(s *Server) {
					tc.setup(t, s)
					s.Egress = startPathAsserter(layer.run, src)
				})
				egressPost := func(want string) {
					t.Helper()
					resp := post(t, c, "/egress?host="+genHost)
					resp.Body.Close()
					if resp.StatusCode != 204 || layer.held[SliceName(genHost)] != want {
						t.Fatalf("POST /egress = %d, slice %q: want 204 and %q", resp.StatusCode, layer.held[SliceName(genHost)], want)
					}
				}
				switch known {
				case "held an allow", "revoked since":
					egressPost("10.0.5.20/32")
					if strings.Contains(ctl.joined(), "set-property") {
						t.Fatalf("fixture: POST /egress wrote:\n%s", ctl.joined())
					}
					mu.Lock()
					policy = EgressPolicy{}
					mu.Unlock()
					if known == "revoked since" {
						egressPost("")
					}
				case "a revoke owed":
					s.Egress.setDue(SliceName(genHost), dueRevoke)
				}
				before := len(strings.Split(ctl.joined(), "\n"))
				layer.mu.Lock()
				layer.failShow = errors.New("exit status 1")
				layer.mu.Unlock()

				resp := post(t, c, tc.path)
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				if known == "revoked since" {
					if resp.StatusCode != 200 {
						t.Fatalf("status %d, body %q; a slice read back empty starts as on main", resp.StatusCode, body)
					}
					return
				}
				if resp.StatusCode != 502 || !strings.HasPrefix(string(body), "egress: ") {
					t.Fatalf("status %d, body %q; want 502 and egress: <err>", resp.StatusCode, body)
				}
				calls := strings.Split(ctl.joined(), "\n")[before:]
				for _, c := range calls {
					if strings.HasPrefix(c, "start ") || (strings.HasPrefix(c, "set-property ") && strings.Contains(c, "IPAddressAllow=")) {
						t.Fatalf("got %q after the failed read:\n%s", c, strings.Join(calls, "\n"))
					}
				}
				if rep := s.Egress.Reports()[genHost]; rep.State != EgressFailing {
					t.Fatalf("report = %+v, want failing", rep)
				}
			})
		}
	}
	t.Run("claim/held an allow", func(t *testing.T) {
		u, ctl, in, _ := claimUnitFixture(t)
		layer := &egressLayer{next: ctl.run}
		u.Egress = startPathAsserter(layer.run, allowOneSource)
		if err := u.Egress.Assert(context.Background(), in.Host); err != nil {
			t.Fatal(err)
		}
		u.Egress.Source = staticSource(EgressPolicy{}, nil)
		layer.failShow = errors.New("exit status 1")
		ctl.calls = nil
		if _, err := u.Start(context.Background(), in); err == nil || !strings.HasPrefix(err.Error(), "egress: ") {
			t.Fatalf("Start = %v, want egress: <err>", err)
		}
		if calls := ctl.joined(); strings.Contains(calls, "start ") || strings.Contains(calls, "IPAddressAllow=") {
			t.Fatalf("started or wrote after the failed read:\n%s", calls)
		}
	})
}

func checkOneReadMore(t *testing.T, off, on string, host string) {
	t.Helper()
	var rest []string
	reads := 0
	for _, c := range strings.Split(on, "\n") {
		if c == showCall(host) {
			reads++
			continue
		}
		rest = append(rest, c)
	}
	if reads != 1 || strings.Join(rest, "\n") != off {
		t.Fatalf("%d allow reads; transcript with Egress:\n%s\nwithout:\n%s", reads, on, off)
	}
}

func TestClaimUnitStartAssertsEgress(t *testing.T) {
	t.Run("asserted before the start", func(t *testing.T) {
		u, ctl, in, _ := claimUnitFixture(t)
		u.Egress = startPathAsserter((&egressLayer{next: ctl.run}).run, allowOneSource)
		if _, err := u.Start(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		checkEgressOrder(t, strings.Split(ctl.joined(), "\n"), in.Host, "start "+UnitName(RoleRun, in.Host), true)
	})
	t.Run("a failed assert refuses the start", func(t *testing.T) {
		u, ctl, in, _ := claimUnitFixture(t)
		u.Egress = startPathAsserter((&egressLayer{next: ctl.run, failSet: errors.New("exit status 1")}).run, allowOneSource)
		if _, err := u.Start(context.Background(), in); err == nil || !strings.HasPrefix(err.Error(), "egress: ") {
			t.Fatalf("Start = %v, want egress: <err>", err)
		}
		calls := ctl.joined()
		if !strings.Contains(calls, setCall(in.Host, "10.0.5.20/32")) {
			t.Fatalf("the allow was never written:\n%s", calls)
		}
		if strings.Contains(calls, "start ") {
			t.Fatalf("started despite the failed assert:\n%s", calls)
		}
	})
}
