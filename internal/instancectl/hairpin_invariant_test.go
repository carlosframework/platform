package instancectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hairpin"
)

// These seams replace only kernel identity, kernel commands and persistence.
// The handler, Operations, deny application and restart decisions are real.
type hairpinMachine struct {
	persisted            hairpin.State
	failure              error
	readbackCanceled     bool
	t                    *testing.T
	s                    *Server
	l                    *hairpin.Lease
	p                    hairpin.Process
	live                 bool
	addresses, denied    bool
	watches, maxWatches  int
	fail, cancelAt       string
	nth, seen            int
	cancel               context.CancelFunc
	trace                []string
	removed, deactivated bool
	readbackFailure      bool
	lookupFailed         bool
}

func newHairpinMachine(t *testing.T) *hairpinMachine {
	t.Helper()
	m := &hairpinMachine{t: t, p: hairpin.Process{PID: 101, Start: "1", Boot: "boot"}, live: true, denied: true}
	m.l = &hairpin.Lease{Config: hairpin.Config{PublicIPs: []string{"8.8.8.8", "9.9.9.9"}}}
	resetServer := hairpinResetServer
	auth, watch, save, addresses, euid := hairpinAuthenticate, hairpinWatchExit, hairpinSave, hairpinAddresses, hairpinEUID
	install, verify, check, main, prepare := hairpinInstall, hairpinVerify, hairpinCheck, hairpinMainProcess, hairpinPrepare
	t.Cleanup(func() {
		m.s.stopHairpinWatch()
		hairpinResetServer = resetServer
		hairpinAuthenticate, hairpinWatchExit, hairpinSave, hairpinAddresses, hairpinEUID = auth, watch, save, addresses, euid
		hairpinInstall, hairpinVerify, hairpinCheck, hairpinMainProcess, hairpinPrepare = install, verify, check, main, prepare
	})
	hairpinResetServer = func() *Server { return m.s }
	hairpinAuthenticate = func(ctx context.Context, _ net.Conn, p hairpin.Process) error {
		if !m.live || p != m.p {
			return errors.New("stale")
		}
		return ctx.Err()
	}
	hairpinMainProcess = func(ctx context.Context) (hairpin.Process, error) {
		if err := m.step(ctx, "current"); err != nil {
			m.lookupFailed = true
			return hairpin.Process{}, err
		}
		if !m.live {
			return hairpin.Process{}, nil
		}
		return m.p, nil
	}
	hairpinPrepare = func(*hairpin.Lease, context.Context) error { return nil }
	hairpinEUID = func() int { return 0 }
	hairpinWatchExit = func(p hairpin.Process, _ func()) (func(), error) {
		if err := m.step(context.Background(), "watch"); err != nil {
			return nil, err
		}
		if !m.live || p != m.p {
			return nil, errors.New("dead")
		}
		m.watches++
		m.maxWatches = max(m.maxWatches, m.watches)
		stopped := false
		return func() {
			if !stopped {
				m.watches--
				stopped = true
			}
		}, nil
	}
	hairpinInstall = func(_ *hairpin.Lease, ctx context.Context) error { return m.step(ctx, "install") }
	hairpinVerify = func(_ *hairpin.Lease, ctx context.Context) error {
		err := m.step(ctx, "verify")
		if err != nil && !hairpinContextError(ctx, err) {
			m.readbackFailure = true
		}
		return err
	}
	hairpinCheck = func(_ *hairpin.Lease, ctx context.Context, on bool) error {
		if err := m.step(ctx, "check"); err != nil {
			if !hairpinContextError(ctx, err) {
				m.readbackFailure = true
			}
			return err
		}
		if m.addresses != on {
			return errors.New("address readback")
		}
		return nil
	}
	hairpinAddresses = func(_ *hairpin.Lease, ctx context.Context, on bool) error {
		name := "remove"
		if on {
			name = "addresses"
		}
		if !on {
			m.removed = false
			m.cleanupContext(ctx)
		}
		if err := m.step(ctx, name); err != nil {
			return err
		}
		m.addresses = on
		if on {
			return hairpinCheck(m.l, ctx, true)
		}
		if !on {
			m.removed = true
		}
		return nil
	}
	hairpinSave = func(l *hairpin.Lease, state hairpin.State) error {
		name := "save-off"
		if state.Active {
			name = "save"
		} else {
			m.deactivated = true
		}
		err := m.step(context.Background(), name)
		if err == nil {
			m.persisted = state
		}
		l.State = state
		return err
	}
	m.resetServer()
	return m
}

func (m *hairpinMachine) resetServer() {
	m.s = &Server{Logf: func(string, ...any) {}, LocalAddrs: func() ([]netip.Prefix, error) {
		return parsePrefixes("172.31.7.19/32", "8.8.8.8/32", "9.9.9.9/32"), nil
	}, Systemctl: func(ctx context.Context, args ...string) (string, error) {
		deny := strings.Contains(args[len(args)-1], "8.8.8.8/32")
		name := "exempt"
		if deny {
			name = "deny"
			m.cleanupContext(ctx)
		}
		if err := m.step(ctx, name); err != nil {
			return "", err
		}
		m.denied = deny
		return "", nil
	}}
}
func (m *hairpinMachine) cleanupContext(ctx context.Context) {
	m.t.Helper()
	// Ordinary refreshes also apply a deny. Only deactivation is detached.
	if !m.deactivated {
		return
	}
	deadline, ok := ctx.Deadline()
	if ctx.Err() != nil || !ok || time.Until(deadline) > 15*time.Second {
		m.t.Fatalf("cleanup context: err=%v deadline=%v", ctx.Err(), deadline)
	}
}
func (m *hairpinMachine) step(ctx context.Context, name string) error {
	m.trace = append(m.trace, name)
	if name == m.cancelAt {
		m.cancel()
		m.cancelAt = ""
	}
	if err := ctx.Err(); err != nil {
		if name == "verify" || name == "check" {
			m.readbackCanceled = true
		}
		return err
	}
	if name == m.fail {
		m.seen++
		if m.seen == max(1, m.nth) {
			if m.failure != nil {
				return m.failure
			}
			return errors.New("injected " + name)
		}
	}
	return nil
}
func (m *hairpinMachine) context() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), hairpinLeaseKey{}, m.l))
	m.cancel = cancel
	m.trace = nil
	m.seen = 0
	m.removed = false
	m.deactivated = false
	m.readbackFailure = false
	m.lookupFailed = false
	m.readbackCanceled = false
	return ctx, cancel
}
func (m *hairpinMachine) request(ctx context.Context, on bool, p hairpin.Process) int {
	raw, _ := json.Marshal(hairpinRequest{Enable: &on, Process: p})
	local, remote := net.Pipe()
	defer local.Close()
	defer remote.Close()
	req := httptest.NewRequest("POST", "/group-hairpin", strings.NewReader(string(raw)))
	req = req.WithContext(requestConnContext(ctx, local))
	w := httptest.NewRecorder()
	m.s.handleHairpin(w, req)
	return w.Code
}
func (m *hairpinMachine) initial(active, closed bool) {
	m.l.State = hairpin.State{Process: m.p, Active: active, Closed: closed}
	m.persisted = m.l.State
	m.addresses = active
	m.denied = !active
}
func (m *hairpinMachine) act(ctx context.Context, path string) int {
	switch path {
	case "enable":
		return m.request(ctx, true, m.p)
	case "disable":
		return m.request(ctx, false, m.p)
	case "clear":
		if ClearGroupHairpin(ctx) != nil {
			return 503
		}
	case "resume":
		m.s.stopHairpinWatch()
		m.l.State = m.persisted
		m.resetServer()
		if m.s.resumeGroupHairpin(ctx) != nil {
			return 503
		}
	case "deny":
		if m.s.denyLocalAddrs(ctx) != nil {
			return 503
		}
	case "exit":
		m.live = false
		m.s.cleanupHairpinExit(ctx, m.p)
	default:
		m.t.Fatal(path)
	}
	return 204
}

func TestGroupHairpinRevocationGuard(t *testing.T) {
	for _, tc := range []struct {
		name, path                string
		active, closed, successor bool
		fail, cancel              string
		wantActive, wantClosed    bool
		next, nth                 int
	}{
		{name: "N1/predecessor-removal", path: "enable", active: true, successor: true, fail: "remove", next: 204},
		{name: "N1/predecessor-watch", path: "enable", active: true, successor: true, fail: "watch", next: 204},
		{name: "N2/restart-retry", path: "resume", next: 204},
		{name: "N2/restart-closed", path: "resume", closed: true, wantClosed: true, next: 409},
		{name: "N2/restart-active", path: "resume", active: true, wantActive: true, next: 204},
		{name: "N2/restart-dead", path: "resume", active: true, successor: true, wantClosed: true, next: 204},
		{name: "N3/deny-cancel-verify", path: "deny", active: true, cancel: "verify", next: 204},
		{name: "N3/deny-cancel-check", path: "deny", active: true, cancel: "check", next: 204},
		{name: "N3/resume-cancel-current", path: "resume", active: true, cancel: "current", next: 204},
		{name: "N3/resume-cancel-verify", path: "resume", active: true, cancel: "verify", next: 204},
		{name: "N3/deny-real-failure", path: "deny", active: true, fail: "verify", wantClosed: true, next: 409},
		{name: "N3/resume-real-failure", path: "resume", active: true, fail: "verify", wantClosed: true, next: 409},
		{name: "N4/idempotent-cancel", path: "enable", active: true, cancel: "verify", next: 204},
		{name: "idempotent-verify", path: "enable", active: true, fail: "verify", next: 204},
		{name: "disable", path: "disable", active: true, wantClosed: true, next: 409},
		{name: "disable-cancel", path: "disable", active: true, cancel: "remove", wantClosed: true, next: 409},
		{name: "clear", path: "clear", wantClosed: true, next: 409},
		{name: "exit", path: "exit", active: true, wantClosed: true, next: 403},
		{name: "install", path: "enable", fail: "install", next: 204},
		{name: "verify", path: "enable", fail: "verify", next: 204},
		{name: "enable-readback-verify", path: "enable", fail: "verify", nth: 2, next: 204},
		{name: "enable-readback-check", path: "enable", fail: "check", nth: 2, next: 204},
		{name: "resume-current", path: "resume", active: true, fail: "current", next: 204},
		{name: "addresses", path: "enable", fail: "addresses", next: 204},
		{name: "exempt", path: "enable", fail: "exempt", next: 204},
		{name: "save", path: "enable", fail: "save", next: 204},
		{name: "save-off", path: "enable", fail: "save-off", next: 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newHairpinMachine(t)
			m.initial(tc.active, tc.closed)
			old := m.p
			if tc.successor {
				m.p.Start = "2"
			}
			m.fail, m.cancelAt, m.nth = tc.fail, tc.cancel, tc.nth
			ctx, cancel := m.context()
			defer cancel()
			m.act(ctx, tc.path)
			wantProcess := m.p
			if tc.name == "N2/restart-dead" {
				wantProcess = old
			}
			want := hairpin.State{Process: wantProcess, Active: tc.wantActive, Closed: tc.wantClosed}
			if m.l.State != want {
				t.Fatalf("state=%+v want=%+v trace=%v", m.l.State, want, m.trace)
			}
			if !tc.wantActive && tc.fail != "remove" && (m.addresses || !m.denied) {
				t.Fatalf("deactivation addresses=%v denied=%v trace=%v", m.addresses, m.denied, m.trace)
			}
			m.fail, m.cancelAt = "", ""
			ctx, cancel = m.context()
			defer cancel()
			if got := m.request(ctx, true, m.p); got != tc.next {
				t.Fatalf("next=%d want=%d state=%+v trace=%v", got, tc.next, m.l.State, m.trace)
			}
		})
	}
}

func TestGroupHairpinSingleExitWatch(t *testing.T) {
	m := newHairpinMachine(t)
	for range 8 {
		ctx, cancel := m.context()
		if m.request(ctx, true, m.p) != 204 {
			t.Fatal("enable")
		}
		for range 3 {
			if m.request(ctx, true, m.p) != 204 {
				t.Fatal("idempotent")
			}
		}
		m.fail = "verify"
		m.seen = 0
		if m.request(ctx, true, m.p) != 503 {
			t.Fatal("verify")
		}
		m.fail = ""
		cancel()
	}
	if m.maxWatches != 1 || m.watches != 0 {
		t.Fatalf("watchers max=%d left=%d", m.maxWatches, m.watches)
	}
}

func TestGroupHairpinSeededInvariants(t *testing.T) {
	paths := []string{"enable", "enable", "disable", "clear", "resume", "exit", "successor", "deny", "stale"}
	failures := []string{"", "current", "install", "verify", "check", "addresses", "remove", "exempt", "deny", "save", "save-off", "watch"}
	cancellations := []string{"", "current", "watch", "install", "verify", "check", "addresses", "remove", "exempt", "deny", "save", "save-off"}
	for seed := int64(0); seed < 500; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewSource(seed))
			m := newHairpinMachine(t)
			revoked := map[hairpin.Process]bool{}
			for n := 0; n < 80; n++ {
				path := paths[r.Intn(len(paths))]
				m.fail = failures[r.Intn(len(failures))]
				m.cancelAt = cancellations[r.Intn(len(cancellations))]
				m.nth = 1 + r.Intn(2)
				m.l.State = m.persisted
				ctx, cancel := m.context()
				prior := m.l.State
				switch path {
				case "successor":
					old := m.p
					m.p.Start = fmt.Sprint(n + 2)
					m.live = true
					if got := m.request(ctx, true, old); got != 403 || m.l.State != prior {
						t.Fatalf("S4 step=%d successor accepted stale request=%d state=%+v", n, got, m.l.State)
					}
				case "stale":
					stale := m.p
					stale.Start = "exited"
					if got := m.request(ctx, true, stale); got != 403 {
						t.Fatalf("S4 step=%d stale=%d", n, got)
					}
				default:
					m.act(ctx, path)
					if path == "clear" {
						if m.lookupFailed || !m.live {
							revoked[prior.Process] = true
						} else {
							revoked[m.p] = true
						}
					}
					if path == "disable" && m.live || path == "exit" && prior.Process == m.p {
						revoked[m.p] = true
					}
					if path == "resume" && prior.Process != m.p || path == "resume" && !m.live {
						revoked[prior.Process] = true
					}
					// A genuine readback in refresh/resume revokes an active exemption.
					// Idempotent verification and pre-exemption Verify are retryable.
					if (path == "deny" || path == "resume") && prior.Active && m.readbackFailure && !m.readbackCanceled {
						revoked[prior.Process] = true
					}
				}
				cancel()
				if m.l.State.Active && revoked[m.l.State.Process] {
					t.Fatalf("S2 step=%d path=%s state=%+v trace=%v", n, path, m.l.State, m.trace)
				}
				if m.deactivated && !m.l.State.Active && m.removed && m.addresses {
					t.Fatalf("S3 step=%d path=%s removed address remains", n, path)
				}
				if m.deactivated && !m.l.State.Active && m.removed && m.fail != "deny" && !m.denied {
					t.Fatalf("S3 step=%d path=%s deny missing trace=%v", n, path, m.trace)
				}
				// Stop failures after each transition. A restart retries incomplete
				// deactivation before the next enable; no elapsed-time escape is used.
				m.fail, m.cancelAt = "", ""
				m.nth = 1
				ctx, finish := m.context()
				if !m.l.State.Active {
					if err := m.s.resumeGroupHairpin(ctx); err != nil {
						t.Fatal(err)
					}
					if m.addresses || !m.denied {
						t.Fatalf("S3 step=%d path=%s cleanup addresses=%v deny=%v", n, path, m.addresses, m.denied)
					}
				}
				got := m.request(ctx, true, m.p)
				switch {
				case !m.live:
					if got != 403 {
						t.Fatalf("S4 step=%d dead enable=%d", n, got)
					}
				case revoked[m.p]:
					if got != 409 || m.l.State.Active {
						t.Fatalf("S2 step=%d path=%s revoked retry=%d state=%+v", n, path, got, m.l.State)
					}
				default:
					if got != 204 || !m.l.State.Active {
						t.Fatalf("S1 step=%d path=%s retry=%d state=%+v", n, path, got, m.l.State)
					}
				}
				finish()
				if m.maxWatches > 1 {
					t.Fatalf("watch leak step=%d max=%d", n, m.maxWatches)
				}
			}
		})
	}
}

func TestGroupHairpinReadbackDeadlineIsRetryable(t *testing.T) {
	for _, path := range []string{"enable", "deny", "resume"} {
		for _, step := range []string{"verify", "check"} {
			t.Run(path+"/"+step, func(t *testing.T) {
				m := newHairpinMachine(t)
				m.initial(true, false)
				m.fail = step
				m.failure = fmt.Errorf("readback: %w", context.DeadlineExceeded)
				ctx, cancel := m.context()
				defer cancel()
				m.act(ctx, path)
				if m.l.State.Active || m.l.State.Closed || m.addresses || !m.denied {
					t.Fatalf("deadline state=%+v addresses=%v deny=%v", m.l.State, m.addresses, m.denied)
				}
				m.fail = ""
				ctx, cancel = m.context()
				defer cancel()
				if got := m.request(ctx, true, m.p); got != 204 {
					t.Fatalf("deadline retry=%d", got)
				}
			})
		}
	}
}

func TestGroupHairpinFailedRemovalRetries(t *testing.T) {
	for _, path := range []string{"enable", "disable", "clear", "resume", "deny"} {
		t.Run(path, func(t *testing.T) {
			m := newHairpinMachine(t)
			m.initial(true, false)
			m.fail = "remove"
			if path == "enable" || path == "resume" || path == "deny" {
				m.cancelAt = "verify"
			}
			ctx, cancel := m.context()
			defer cancel()
			m.act(ctx, path)
			if m.l.State.Active || !m.addresses || !m.denied {
				t.Fatalf("failed removal state=%+v addresses=%v deny=%v", m.l.State, m.addresses, m.denied)
			}
			closed := path == "disable" || path == "clear"
			if m.l.State.Closed != closed {
				t.Fatalf("closed=%v want=%v", m.l.State.Closed, closed)
			}
			m.fail, m.cancelAt = "", ""
			ctx, cancel = m.context()
			defer cancel()
			if err := m.s.resumeGroupHairpin(ctx); err != nil {
				t.Fatal(err)
			}
			if m.addresses || !m.denied {
				t.Fatal("restart did not retry removal")
			}
			want := 204
			if closed {
				want = 409
			}
			if got := m.request(ctx, true, m.p); got != want {
				t.Fatalf("retry=%d want=%d", got, want)
			}
		})
	}
}

func TestGroupHairpinTransientRevocationSaveSurvivesRestart(t *testing.T) {
	for _, path := range []string{"disable", "clear", "exit"} {
		t.Run(path, func(t *testing.T) {
			m := newHairpinMachine(t)
			m.initial(true, false)
			m.fail = "save-off"
			ctx, cancel := m.context()
			defer cancel()
			m.act(ctx, path)
			if m.persisted.Active || !m.persisted.Closed {
				t.Fatalf("revocation lost on disk: %+v trace=%v", m.persisted, m.trace)
			}
			m.fail = ""
			ctx, cancel = m.context()
			defer cancel()
			m.act(ctx, "resume")
			want := 409
			if path == "exit" {
				want = 403
			}
			if got := m.request(ctx, true, m.p); got != want {
				t.Fatalf("restart enable=%d want=%d", got, want)
			}
		})
	}
}
