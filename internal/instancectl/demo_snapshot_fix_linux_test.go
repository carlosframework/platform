//go:build linux

package instancectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/registry"
	"golang.org/x/sys/unix"
)

// This fixture uses the production adopt flock -> lockDemo -> buildPurge order.
// The slot watchdog breaks the cycle on failure so the test can clean up.
type snapshotPurgeBuilder struct {
	*snapshotBuilderFake
	slot    chan struct{}
	waiting func()
}

func (b *snapshotPurgeBuilder) AcquireSnapshot(context.Context) (func(bool), error) {
	select {
	case b.slot <- struct{}{}:
		return func(bool) { <-b.slot }, nil
	default:
		return nil, demobuild.ErrBuild
	}
}
func (b *snapshotPurgeBuilder) PurgeDemo(_ context.Context, _, _ string, jobs []string) error {
	if len(jobs) != 1 {
		return errors.New("missing purge jobs")
	}
	b.waiting()
	select {
	case b.slot <- struct{}{}:
		<-b.slot
		return nil
	case <-time.After(time.Second):
		return errors.New("deadlock: purge waited for snapshot slot while holding adopt flock")
	}
}

func TestDemoClaimSnapshotPurgeLockOrder(t *testing.T) {
	f := newSnapshotFixture(t)
	f.s.DataRoot, f.s.DemoRunRoot, f.s.CgroupRoot = t.TempDir(), t.TempDir(), t.TempDir()
	other := f.d
	other.Host = "calm-otter-43.example.com"
	f.s.HostDemo = func(host string) (*registry.Route, error) {
		if host == other.Host {
			return nil, nil
		}
		return f.rt, nil
	}
	attempt := make(chan struct{})
	var once sync.Once
	signal := func() { once.Do(func() { close(attempt) }) }
	b := &snapshotPurgeBuilder{snapshotBuilderFake: f.builder, slot: make(chan struct{}, 1), waiting: signal}
	f.s.DemoBuilder = b
	lockPath := filepath.Join(t.TempDir(), "adopt.lock")
	type purgeKey struct{}
	f.s.DemoPurgeGuard = func(ctx context.Context, effect func() error) error {
		lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		defer lock.Close()
		err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if errors.Is(err, unix.EWOULDBLOCK) {
			if ctx.Value(purgeKey{}) != nil {
				signal()
			}
			err = unix.Flock(int(lock.Fd()), unix.LOCK_EX)
		}
		if err != nil {
			return err
		}
		defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)
		return effect()
	}
	purged := make(chan int, 1)
	prepare := f.p.prepare
	f.p.prepare = func(ctx context.Context, id string) error {
		go func() {
			raw, _ := json.Marshal(DemoPurgeRequest{Demo: other, Jobs: []string{f.op}})
			req := httptest.NewRequest("POST", "/demo-purge", bytes.NewReader(raw)).WithContext(context.WithValue(t.Context(), purgeKey{}, true))
			out := httptest.NewRecorder()
			f.s.Handler().ServeHTTP(out, req)
			purged <- out.Code
		}()
		select {
		case <-attempt:
		case <-time.After(2 * time.Second):
			return errors.New("purge did not reach lock")
		}
		return prepare(ctx, id)
	}
	body, err := f.client.SnapshotDemo(t.Context(), f.d, f.op, strings.NewReader("data"), 4, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, body)
	closeErr := body.Close()
	if err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	select {
	case code := <-purged:
		if code != 204 {
			t.Fatalf("purge-with-jobs failed or deadlocked: HTTP %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("purge/export deadlock")
	}
	f.noScratch(t)
}

func (b *snapshotBuilderFake) Initialize(context.Context) error { return nil }

type snapshotStartupBuilder struct {
	*startupBuilder
	recovered chan error
}

func (b *snapshotStartupBuilder) RecoverSnapshots(ctx context.Context, reap func(context.Context) error) error {
	err := reap(ctx)
	b.recovered <- err
	return err
}

func TestDemoClaimSnapshotCleanStartup(t *testing.T) {
	f := newSnapshotFixture(t)
	f.p.ready.Store(false)
	f.p.stopWindow = time.Second
	f.s.PeerOK = func(net.Conn) error { return nil }
	b := &snapshotStartupBuilder{
		startupBuilder: &startupBuilder{entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})},
		recovered:      make(chan error, 1),
	}
	f.s.DemoBuilder = b
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- f.s.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		ln.Close()
		select {
		case err := <-stopped:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("Serve did not stop")
		}
	})
	// Startup must recover even when no claim or readiness request arrives.
	select {
	case err := <-b.recovered:
		if err != nil {
			t.Fatalf("clean startup recovery failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("startup did not run snapshot recovery")
	}
	close(b.release)
	select {
	case <-b.done:
	case <-time.After(time.Second):
		t.Fatal("startup did not initialize builder")
	}
	// Readiness checks run after the reap callback and before builder startup.
	if !f.p.ready.Load() {
		t.Fatal("clean startup did not establish snapshot readiness")
	}
	c := &Client{Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	}}
	if _, err := c.DemoBuildReadiness(t.Context()); err != nil {
		t.Fatalf("clean box unavailable after startup: %v", err)
	}
	f.noScratch(t)
}

// This spy makes build readiness depend on the exact callback result passed to
// RecoverSnapshots. The demobuild tests exercise the real worker's admission.
type snapshotRecoveryBuilder struct {
	*snapshotBuilderFake
	reapErr error
}

func (b *snapshotRecoveryBuilder) RecoverSnapshots(ctx context.Context, reap func(context.Context) error) error {
	b.reapErr = reap(ctx)
	return b.reapErr
}

func (b *snapshotRecoveryBuilder) Readiness(ctx context.Context) (demobuild.WorkerReady, error) {
	if b.reapErr != nil {
		return demobuild.WorkerReady{}, b.reapErr
	}
	return b.snapshotBuilderFake.Readiness(ctx)
}

func TestDemoClaimSnapshotRecoverySeparatesReadiness(t *testing.T) {
	for _, fault := range []string{"missingRoot", "rootMode", "unitProperties", "listedStop", "listedStopMissingRoot", "listedStopWrongMode", "unmount", "listUnits"} {
		t.Run(fault, func(t *testing.T) {
			f := newSnapshotFixture(t)
			b := &snapshotRecoveryBuilder{snapshotBuilderFake: f.builder, reapErr: errors.New("startup not reaped")}
			f.s.DemoBuilder = b
			f.p.ready.Store(false)
			f.p.stopWindow = 100 * time.Millisecond
			root := f.p.root
			missing := fault == "missingRoot" || fault == "listedStopMissingRoot"
			wrongMode := fault == "rootMode" || fault == "listedStopWrongMode"
			listed := strings.HasPrefix(fault, "listedStop") || fault == "unmount"
			if missing {
				f.p.root = filepath.Join(root, "missing")
			}
			if wrongMode {
				if err := os.Chmod(root, 0755); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "unitProperties" {
				f.p.assertUnit = func(context.Context, string) error { return errors.New("unit property mismatch") }
			}
			if listed {
				f.failStop = fault != "unmount"
			}
			if fault == "unmount" {
				if err := os.Mkdir(filepath.Join(root, f.op), 0700); err != nil {
					t.Fatal(err)
				}
				f.p.unmount = func(context.Context, string) error { return errors.New("scratch still mounted") }
			}
			systemctl := f.s.Systemctl
			f.s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				if args[0] == "list-units" {
					if fault == "listUnits" {
						return "", errors.New("unit discovery failed")
					}
					if listed {
						return snapshotUnit(f.op) + " loaded active running", nil
					}
				}
				return systemctl(ctx, args...)
			}
			check := func(builds, snapshots bool) {
				t.Helper()
				out := httptest.NewRecorder()
				f.s.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/demo-build/ready", nil))
				if (out.Code == 200) != builds || (b.reapErr == nil) != builds {
					t.Fatalf("build readiness HTTP %d, reap error %v; want builds=%t", out.Code, b.reapErr, builds)
				}
				if f.p.ready.Load() != snapshots {
					t.Fatalf("snapshot ready=%t, want %t", f.p.ready.Load(), snapshots)
				}
				if builds {
					var ready demobuild.WorkerReady
					if err := json.Unmarshal(out.Body.Bytes(), &ready); err != nil {
						t.Fatal(err)
					}
					if (ready.ClaimCapability != "") != snapshots {
						t.Fatalf("claim capability %q, snapshot ready=%t", ready.ClaimCapability, snapshots)
					}
				}
				if !snapshots {
					out = httptest.NewRecorder()
					f.s.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/demo-snapshot", nil))
					if out.Code != 503 {
						t.Fatalf("snapshot HTTP %d, want 503", out.Code)
					}
				}
			}
			check(!listed && fault != "listUnits", false)
			if listed && f.stopped == 0 {
				t.Fatal("listed helper was not stopped before checking readiness")
			}
			f.mu.Lock()
			f.failStop = false
			f.mu.Unlock()
			f.p.unmount = func(context.Context, string) error { return nil }
			if fault == "listUnits" {
				f.s.Systemctl = systemctl
			}
			// Repair cleanup first, while any root/template readiness fault remains.
			f.p.nextInit = time.Time{}
			check(true, !missing && !wrongMode && fault != "unitProperties")
			if missing {
				if err := os.Mkdir(f.p.root, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(f.p.root, 0700); err != nil {
				t.Fatal(err)
			}
			f.p.assertUnit = func(context.Context, string) error { return nil }
			f.p.nextInit = time.Time{}
			check(true, true)
			f.noScratch(t)
		})
	}
}

func TestDemoClaimSnapshotSoftInitialization(t *testing.T) {
	for _, fault := range []string{"missingRoot", "rootMode", "unexpectedEntry", "cleanup", "unitProperties"} {
		t.Run(fault, func(t *testing.T) {
			f := newSnapshotFixture(t)
			f.s.PeerOK = func(net.Conn) error { return nil }
			f.p.stopWindow = 500 * time.Millisecond
			f.s.Logf = t.Logf
			systemctl := f.s.Systemctl
			f.s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				if args[0] == "show" {
					for _, arg := range args {
						if arg == UnitName(RoleRun, f.d.Host) || arg == GVisorUnitName(f.d.Host) {
							return systemd257Stopped(arg), nil
						}
					}
				}
				if args[0] == "stop" && !strings.HasPrefix(args[len(args)-1], "carlos-demo-snapshot@") {
					return "", nil
				}
				return systemctl(ctx, args...)
			}
			f.s.DataRoot, f.s.DemoRunRoot, f.s.CgroupRoot = t.TempDir(), t.TempDir(), t.TempDir()
			var repair func()
			switch fault {
			case "missingRoot":
				root := f.p.root
				f.p.root = filepath.Join(root, "missing")
				repair = func() {
					if err := os.Mkdir(f.p.root, 0700); err != nil {
						t.Fatal(err)
					}
				}
			case "rootMode":
				os.Chmod(f.p.root, 0755)
				repair = func() { os.Chmod(f.p.root, 0700) }
			case "unexpectedEntry":
				path := filepath.Join(f.p.root, "unexpected")
				os.WriteFile(path, nil, 0600)
				repair = func() { os.Remove(path) }
			case "cleanup":
				os.Mkdir(filepath.Join(f.p.root, f.op), 0700)
				f.failStop = true
				repair = func() { f.mu.Lock(); f.failStop = false; f.mu.Unlock() }
			case "unitProperties":
				f.p.assertUnit = func(context.Context, string) error { return errors.New("unit format mismatch") }
				repair = func() { f.p.assertUnit = func(context.Context, string) error { return nil } }
			}
			f.p.ready.Store(false)
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- f.s.Serve(ctx, ln) }()
			defer func() {
				cancel()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("Serve did not stop")
				}
			}()
			client := &http.Client{Timeout: time.Second}
			defer client.CloseIdleConnections()
			base := "http://" + ln.Addr().String()
			request := func(method, path string, body io.Reader, want int) []byte {
				t.Helper()
				req, _ := http.NewRequest(method, base+path, body)
				res, err := client.Do(req)
				if err != nil {
					t.Fatalf("Serve unavailable after snapshot init failure: %v", err)
				}
				defer res.Body.Close()
				raw, _ := io.ReadAll(res.Body)
				if res.StatusCode != want {
					t.Fatalf("%s: HTTP %d, want %d: %s", path, res.StatusCode, want, raw)
				}
				return raw
			}
			// Existing start hold refusal and a successful stop still dispatch.
			request("POST", "/start?host="+f.d.Host+"&role=run&memory_max=536870912", nil, 409)
			request("POST", "/stop?host="+f.d.Host+"&role=run", nil, 204)
			absent := f.d
			absent.Host = "calm-otter-43.example.com"
			oldHost := f.s.HostDemo
			f.s.HostDemo = func(host string) (*registry.Route, error) {
				if host == absent.Host {
					return nil, nil
				}
				return oldHost(host)
			}
			raw, _ := json.Marshal(DemoPurgeRequest{Demo: absent})
			request("POST", "/demo-purge", bytes.NewReader(raw), 204)
			request("POST", "/demo-snapshot", nil, 503)
			var ready demobuild.WorkerReady
			json.Unmarshal(request("GET", "/demo-build/ready", nil, 200), &ready)
			if ready.ClaimCapability != "" {
				t.Fatal("failed init advertised claims")
			}
			repair()
			// Retry is lazy and bounded; give its rate limit a chance to expire.
			deadline := time.Now().Add(7 * time.Second)
			for time.Now().Before(deadline) {
				json.Unmarshal(request("GET", "/demo-build/ready", nil, 200), &ready)
				if ready.ClaimCapability != "" {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
			t.Fatal("snapshot initialization was never retried")
		})
	}
}

func TestDemoClaimSnapshotCloseUnknownTransfer(t *testing.T) {
	f := newSnapshotFixture(t)
	for i := 0; i < 65; i++ {
		id, _ := demobuild.NewJobID()
		raw, _ := json.Marshal(demoSnapshotClose{OperationID: f.op, TransferID: id})
		out := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/demo-snapshot/close", bytes.NewReader(raw)))
		if out.Code != 409 {
			t.Errorf("unknown close HTTP %d, want 409", out.Code)
			break
		}
	}
	if len(f.p.sessions) != 0 {
		t.Fatalf("unknown closes reserved %d sessions", len(f.p.sessions))
	}
}
