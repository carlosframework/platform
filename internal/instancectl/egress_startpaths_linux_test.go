//go:build linux

package instancectl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The sidecar's populated-slice skip (a staged build on a populated slice
// leaves the tier to the generation owner) still asserts the egress allow
// before the start, and an assert error still refuses it (#328). The
// staged-build fixture is linux-only, as in stagedexe_linux_test.go.
func TestEgressAssertedBeforeStartStagedSidecar(t *testing.T) {
	for _, failSet := range []error{nil, errors.New("exit status 1")} {
		name := "asserted"
		if failSet != nil {
			name = "refused"
		}
		t.Run(name, func(t *testing.T) {
			opt := t.TempDir()
			staged := release.VersionPath(opt, release.OpsAccount, "v2", "blog")
			digest := writeStaged(t, staged, "build v2")
			ctl := &fakeCtl{answers: map[string]string{binaryPostStartShow: binaryPostStartAnswer("abc123")}}
			layer := &egressLayer{next: ctl.run, failSet: failSet}
			_, c := newServer(t, ctl, func(s *Server) {
				s.DropInDir, s.ExeRoot, s.OptDir = t.TempDir(), t.TempDir(), opt
				s.HostApp = func(string) (string, string, error) { return release.OpsAccount, "blog", nil }
				s.Egress = startPathAsserter(layer.run, allowOneSource)
				populateSlice(t, s, genHost)
			})
			q := url.Values{"host": {genHost}, "role": {string(RoleSidecar)}, "memory_max": {startPathTier},
				"exe": {staged}, "version": {"v2"}, "digest": {digest}}
			resp := post(t, c, "/start?"+q.Encode())
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			calls := strings.Split(ctl.joined(), "\n")
			if failSet == nil {
				if resp.StatusCode != 200 {
					t.Fatalf("status %d, body %q", resp.StatusCode, body)
				}
				checkEgressOrder(t, calls, genHost, "start "+UnitName(RoleSidecar, genHost), false)
				return
			}
			if resp.StatusCode != 502 || !strings.HasPrefix(string(body), "egress: ") {
				t.Fatalf("status %d, body %q; want 502 and egress: <err>", resp.StatusCode, body)
			}
			if callIndex(calls, setCall(genHost, "10.0.5.20/32")) < 0 || callIndex(calls, "start ") >= 0 {
				t.Fatalf("want the write tried and no start:\n%s", strings.Join(calls, "\n"))
			}
		})
	}
}

// TestStartTranscriptsUnchangedWithNoPolicyLoop is the sweep's half of the
// byte-identical proof (plan 2 Task 15; the start paths' half is
// TestStartTranscriptsUnchangedWithNoPolicy). On main nothing sweeps the
// slices. Here root's Loop, run for three sweeps over a box with no policy,
// may read each populated slice's allow and nothing more: no set-property
// on a slice or a unit, no restart, no other systemctl call, and no log
// line. The box: a short host, a long host named through Hosts, a long
// host nothing names (the sweep's reset path, which writes only a slice
// that holds something), each slice running its run unit, and a slice
// with nothing running, which is never swept. Before claims and under
// them; and with each slice's first read failing, which with nothing
// wanted writes nothing either (Task 2 ruling).
func TestStartTranscriptsUnchangedWithNoPolicyLoop(t *testing.T) {
	const short, unnamed = "shop-a.example.com", "shop-b-long-name-for-an-instance.example.com"
	long := longEgressHost
	if !strings.HasPrefix(SliceName(unnamed), hostSlicePrefix+"_") || SliceName(unnamed) == SliceName(long) {
		t.Fatalf("fixture: %s is not a second hashed slice name", SliceName(unnamed))
	}

	// Main's control service has no asserter: Loop on nil returns at once.
	(*EgressAsserter)(nil).Loop(context.Background(), time.Millisecond)

	for _, a := range noPolicyAsserters() {
		for _, firstReadFails := range []bool{false, true} {
			name := a.name
			if firstReadFails {
				name += ", first read fails"
			}
			t.Run(name, func(t *testing.T) {
				root := t.TempDir()
				var populated []string
				for _, h := range []string{short, long, unnamed} {
					cgroupSlice(t, root, SliceName(h), true)
					cgroupService(t, root, SliceName(h), UnitName(RoleRun, h), true)
					populated = append(populated, SliceName(h))
				}
				cgroupSlice(t, root, SliceName("shop-c.example.com"), false)
				slices.Sort(populated) // the sweep's order: cgroupfs's, by name

				ctl := newEgressCtl()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var mu sync.Mutex
				calls, failed := 0, map[string]bool{}
				e := a.make(func(ctx context.Context, args ...string) (string, error) {
					out, err := ctl.run(ctx, args...)
					mu.Lock()
					defer mu.Unlock()
					if firstReadFails && err == nil && len(args) == 5 && args[0] == "show" && !failed[args[4]] {
						failed[args[4]] = true
						out, err = "Failed to get properties: Connection timed out", errors.New("exit status 1")
					}
					// Three sweeps of one read per populated slice: stop
					// there. A call more or fewer shows in the transcript.
					if calls++; calls == 3*len(populated) {
						cancel()
					}
					return out, err
				}, root)
				e.Hosts = func() ([]string, error) { return []string{short, long}, nil }
				var logs []string
				e.Logf = func(f string, args ...any) {
					mu.Lock()
					logs = append(logs, fmt.Sprintf(f, args...))
					mu.Unlock()
				}

				done := make(chan struct{})
				go func() { defer close(done); e.Loop(ctx, time.Millisecond) }()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					cancel()
					<-done
					t.Fatalf("Loop did not make three sweeps of reads in 10 s: %q", ctl.takeCalls())
				}

				var want []string
				for range 3 {
					for _, slice := range populated {
						want = append(want, "show -p IPAddressAllow --value "+slice)
					}
				}
				got := ctl.takeCalls()
				checkNoEgressWrite(t, strings.Join(got, "\n"))
				wantCalls(t, got, want...)
				// Every named host ends with the documented report; the
				// unnamed slice has none.
				if reps := e.Reports(); !reflect.DeepEqual(reps, map[string]EgressReport{short: a.report, long: a.report}) {
					t.Fatalf("reports = %+v, want %s and %s: %+v", reps, short, long, a.report)
				}
				mu.Lock()
				defer mu.Unlock()
				if !firstReadFails && len(logs) != 0 {
					t.Fatalf("the sweeps logged %q, want nothing", logs)
				}
				for _, l := range logs {
					if !strings.Contains(l, "nothing written") {
						t.Fatalf("a failed read logged %q, want it to say nothing was written", l)
					}
				}
			})
		}
	}
}
