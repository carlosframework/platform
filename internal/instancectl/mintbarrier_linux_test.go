package instancectl

import (
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// Observe the first request's server-side close, after its handler has
// run every defer, even when the client disconnected during a seed.
type mintListener struct {
	net.Listener
	first chan struct{}
}

type mintConn struct {
	net.Conn
	signal func()
}

func (l *mintListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil || l.first == nil {
		return c, err
	}
	done := l.first
	l.first = nil
	return &mintConn{c, sync.OnceFunc(func() { close(done) })}, nil
}

func (c *mintConn) Close() error {
	defer c.signal()
	return c.Conn.Close()
}

func observeMintRequest(done chan struct{}) func(net.Listener) net.Listener {
	return func(l net.Listener) net.Listener { return &mintListener{l, done} }
}

func TestMintBarrierSocket(t *testing.T) {
	finished := make(chan struct{})
	s, sock := serveOnSocketWithListener(t, &fakeCtl{}, observeMintRequest(finished))
	c := NewClient(sock)
	before := s.nextConnSeq()
	release, err := c.HoldMintBarrier(t.Context(), bjHost)
	if err != nil {
		t.Fatal(err)
	}
	defer release.Release()
	during := s.nextConnSeq()
	if _, err := c.StartGen(t.Context(), bjHost, 7, 536870912); !errors.Is(err, ErrMintFenced) {
		t.Fatalf("generation: %v", err)
	}
	other, err := c.HoldMintBarrier(t.Context(), "other.example.com")
	if err != nil {
		t.Fatal(err)
	}
	other.Release()
	release.Release()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("disconnect did not release")
	}
	if release, err := c.HoldMintBarrier(t.Context(), "../bad"); err == nil {
		release.Release()
		t.Fatal("invalid host admitted")
	}
	for _, seq := range []uint64{before, during} {
		for _, verb := range []string{"start", "seed", "cmd", "tty"} {
			req := httptest.NewRequest("POST", "/"+verb+"?host="+bjHost, nil)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req.WithContext(context.WithValue(req.Context(), connSeqKey{}, seq)))
			if rec.Code != 409 {
				t.Fatalf("late %s: %d", verb, rec.Code)
			}
		}
	}
	if end, ok := s.starts.register(provision.InstanceID(bjHost), s.nextConnSeq()); !ok {
		t.Fatal("fresh start fenced")
	} else {
		end()
	}
}

func TestMintBarrierPendingLaunch(t *testing.T) {
	for _, role := range []string{"gen", "seed"} {
		t.Run(role, func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "v1", false)
			f.link(t, x.Path)
			r := bjRoleNamed(f, role)
			if role == "seed" {
				f.inv[r.unit], f.staleStarts[r.unit] = 1, 1
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			pending := make(chan struct{})
			resume := make(chan struct{})
			calls := 0
			finished := make(chan struct{})
			s, sock := serveOnSocketWithListener(t, f.ctl, observeMintRequest(finished), func(s *Server) {
				s.DropInDir, s.ExeRoot, s.OptDir, s.HostApp = f.dropins, f.exe, f.opt, f.s.HostApp
				s.Systemctl = func(sc context.Context, args ...string) (string, error) {
					if args[0] == "start" && args[len(args)-1] == r.unit {
						calls++
						if role == "seed" && calls == 1 {
							out, err := f.ctl.run(sc, args...)
							cancel() // disconnect before the detached retry
							select {
							case <-sc.Done():
							case <-time.After(5 * time.Second):
								t.Error("seed client still connected")
							}
							return out, err
						}
						if sc.Err() != nil {
							t.Error("pending submission canceled")
						}
						close(pending)
						<-resume
					}
					return f.ctl.run(sc, args...)
				}
			})
			c := NewClient(sock)
			done := make(chan error, 1)
			go func() {
				if role == "seed" {
					_, err := c.SeedExe(ctx, f.host, 536870912, x)
					done <- err
					return
				}
				_, err := c.StartGenExe(ctx, f.host, 7, 536870912, x)
				done <- err
			}()
			select {
			case <-pending:
			case <-time.After(10 * time.Second):
				close(resume)
				t.Fatalf("no pending start: %s", f.ctl.joined())
			}
			if end, err := c.HoldMintBarrier(t.Context(), f.host); err == nil {
				end.Release()
				t.Error("clear before systemd submission")
			} else if !errors.Is(err, ErrMintStarting) {
				t.Errorf("pending launch: %v", err)
			}
			close(resume)
			if err := <-done; (err != nil) != (role == "seed") {
				t.Errorf("client result: %v", err)
			}
			select {
			case <-finished:
			case <-time.After(5 * time.Second):
				t.Fatal("launch did not finish")
			}
			release, ok := s.closeMintBarrier(provision.InstanceID(f.host))
			if !ok {
				t.Fatal("start registration leaked")
			}
			release()

		})
	}
}

func TestMintBarrierRevoke(t *testing.T) {
	s, e, ctl, sidecar := egressJITBox(t, bjOwnerA)
	s.Egress = e
	s.denyApplied = true
	s.bindEgressFence()
	iid := provision.InstanceID(egressHost)
	release, ok := s.closeMintBarrier(iid)
	if !ok {
		t.Fatal("barrier busy")
	}
	if err := e.Assert(t.Context(), egressHost); err == nil || !e.isRestartDue(SliceName(egressHost)) {
		t.Fatalf("lost revoke: %v", err)
	}
	for _, call := range ctl.takeCalls() {
		if call == "try-restart "+sidecar {
			t.Fatal("restart under barrier")
		}
	}
	release()
	raw := e.Systemctl
	restarted := false
	e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "try-restart" {
			restarted = true
			if end, ok := s.closeMintBarrier(iid); ok {
				end()
				t.Error("clear during restart")
			}
		}
		return raw(ctx, args...)
	}
	mustAssert(t, e, egressHost)
	if !restarted {
		t.Fatal("no retry")
	}
}

func TestMintBarrierLostController(t *testing.T) {
	peer := make(chan net.Conn, 1)
	_, sock := serveOnSocket(t, &fakeCtl{}, func(s *Server) { s.PeerOK = func(c net.Conn) error { peer <- c; return nil } })
	b, err := NewClient(sock).HoldMintBarrier(t.Context(), bjHost)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Release()
	if b.Lost() {
		t.Fatal("lost while connected")
	}
	(<-peer).Close()
	select {
	case <-b.done:
	case <-time.After(5 * time.Second):
		t.Fatal("controller loss not detected")
	}
	if !b.Lost() {
		t.Fatal("accepted a lost barrier")
	}
}

func TestMintBarrierExpiresWithPeerConnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{}
		req := httptest.NewRequest("POST", mintBarrierPath+"?host="+bjHost, nil)
		rec := httptest.NewRecorder()
		start := time.Now()
		go s.Handler().ServeHTTP(rec, req)
		synctest.Wait()
		if !rec.Flushed || rec.Header().Get("X-Carlos-Mint-Barrier") != "clear" {
			t.Fatal("barrier not granted")
		}
		resume := func() (func(), error) {
			return s.mintRestartGate(t.Context(), bjHost, SliceName(bjHost), RootfsUnitName(RoleRun, bjHost))
		}
		if _, err := resume(); !errors.Is(err, ErrMintFenced) {
			t.Fatalf("restart while held: %v", err)
		}
		<-time.After(30 * time.Second)
		synctest.Wait()
		release, err := resume()
		if err != nil {
			t.Fatalf("restart after %v: %v", time.Since(start), err)
		}
		release()
	})
}

func TestMintBarrierUnrecognizedSlice(t *testing.T) {
	s := &Server{DropInDir: t.TempDir()}
	release, err := s.mintRestartGate(t.Context(), bjHost, "unknown.slice", RootfsUnitName(RoleRun, bjHost))
	if err != nil {
		t.Fatalf("non-JIT restart: %v", err)
	}
	release()
	if _, err := s.mintRestartGate(t.Context(), bjHost, "unknown.slice", UnitName(RoleRun, bjHost)); err == nil {
		t.Fatal("bypassed JIT slice validation")
	}
}
