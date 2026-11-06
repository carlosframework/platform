package instancectl

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/registry"
)

type snapshotBuilderFake struct {
	demoBuilder
	mu             sync.Mutex
	busy, poisoned bool
}

func (b *snapshotBuilderFake) AcquireSnapshot(context.Context) (func(bool), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.busy || b.poisoned {
		return nil, demobuild.ErrBuild
	}
	b.busy = true
	return func(clean bool) { b.mu.Lock(); defer b.mu.Unlock(); b.busy = false; b.poisoned = !clean }, nil
}

type snapshotFixture struct {
	s                *Server
	p                *demoSnapshotSupervisor
	d                demo.Descriptor
	op               string
	rt               *registry.Route
	builder          *snapshotBuilderFake
	client           *Client
	mu               sync.Mutex
	stopped, started int
	run              func(context.Context, string) error
	failStop         bool
	status           string
}

func newSnapshotFixture(t *testing.T) *snapshotFixture {
	t.Helper()
	f := &snapshotFixture{status: "success"}
	f.op, _ = demobuild.NewJobID()
	f.d = demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "bright-otter-42.example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	f.rt = &registry.Route{Host: f.d.Host, Account: "shop", App: "tmp-demo-bright-otter-42", DemoID: f.d.ID, DemoHost: f.d.Host, DemoLifetime: f.d.Lifetime, DemoExpiresAt: f.d.ExpiresAt, Status: "moving", HoldOp: "demo-claim/" + f.op}
	f.builder = &snapshotBuilderFake{}
	f.s = &Server{DemoBox: true, DemoConfig: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}, DemoBuilder: f.builder, HostDemo: func(string) (*registry.Route, error) { return f.rt, nil }, DemoPurgeGuard: func(ctx context.Context, fn func() error) error { return fn() }, Statfs: func(string) (uint64, uint64, error) {
		return 2 * uint64(democlaim.MaxScratchBytes), 3 * uint64(democlaim.MaxScratchBytes), nil
	}}
	f.s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch args[0] {
		case "list-units":
			return "", nil
		case "start":
			f.started++
			if f.run != nil {
				return "", f.run(ctx, filepath.Join(f.p.root, f.op, "work"))
			}
			raw, err := os.ReadFile(filepath.Join(f.p.root, f.op, "work/snapshot.db"))
			if err != nil {
				return "", err
			}
			sum := sha256.Sum256(raw)
			meta, _ := json.Marshal(democlaim.Snapshot{SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(raw))})
			return "", os.WriteFile(filepath.Join(f.p.root, f.op, "work/result.json"), meta, 0600)
		case "stop":
			f.stopped++
			if f.failStop {
				return "", errors.New("stop failed")
			}
			return "", nil
		case "kill", "reset-failed":
			return "", nil
		case "show":
			if f.stopped > 0 && !f.failStop {
				return "LoadState=loaded\nActiveState=inactive\nMainPID=0\nControlPID=0\n", nil
			}
			return "LoadState=loaded\nActiveState=active\nSubState=exited\nResult=" + f.status + "\nExecMainCode=1\nExecMainStatus=0\nExecMainStartTimestampMonotonic=123\nMainPID=0\nControlPID=0\n", nil
		}
		return "", errors.New("unexpected systemctl")
	}
	f.p = newDemoSnapshotSupervisor(f.s)
	f.p.root = t.TempDir()
	if e := os.Chmod(f.p.root, 0700); e != nil {
		t.Fatal(e)
	}
	f.p.poll = time.Millisecond
	f.p.stopWindow = 20 * time.Millisecond
	f.p.prepare = func(ctx context.Context, id string) error { return os.Mkdir(filepath.Join(f.p.root, id, "work"), 0777) }
	f.p.unmount = func(context.Context, string) error { return nil }
	f.p.assertUnit = func(context.Context, string) error { return nil }
	f.p.empty = func(string) error { return nil }
	f.s.snapshots = f.p
	if err := f.p.initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(f.s.Handler())
	t.Cleanup(srv.Close)
	f.client = &Client{Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
	return f
}
func (f *snapshotFixture) noScratch(t *testing.T) {
	t.Helper()
	entries, e := os.ReadDir(f.p.root)
	if e != nil || len(entries) != 0 {
		t.Fatalf("scratch remains %v %v", entries, e)
	}
}
func TestDemoClaimExportBounded(t *testing.T) {
	t.Run("streamAndClose", func(t *testing.T) {
		f := newSnapshotFixture(t)
		body, e := f.client.SnapshotDemo(t.Context(), f.d, f.op, strings.NewReader("db bytes"), 8, nil, 0)
		if e != nil {
			t.Fatal(e)
		}
		got, e := io.ReadAll(body)
		if e != nil || string(got) != "db bytes" {
			t.Fatal(string(got), e)
		}
		if e = body.Close(); e != nil {
			t.Fatal(e)
		}
		f.noScratch(t)
		if f.stopped == 0 {
			t.Fatal("unit not stopped")
		}
	})
	for _, fault := range []string{"unheld", "wrongOperation", "wrongLifetime", "shortDisk", "builderBusy", "overLimit", "lengthMismatch", "extraWAL", "failedUnit", "badDigest", "badSize", "outputSymlink", "outputHardlink", "resultPath", "credentialPath", "filename", "extraField"} {
		t.Run(fault, func(t *testing.T) {
			f := newSnapshotFixture(t)
			db := io.Reader(strings.NewReader("data"))
			n := int64(4)
			wal := io.Reader(nil)
			wn := int64(0)
			switch fault {
			case "unheld":
				f.rt.Status = "ready"
			case "wrongOperation":
				f.rt.HoldOp = "demo-claim/other"
			case "wrongLifetime":
				f.rt.DemoLifetime = "other"
			case "shortDisk":
				f.s.Statfs = func(string) (uint64, uint64, error) { return uint64(democlaim.MaxScratchBytes - 1), 0, nil }
			case "builderBusy":
				f.builder.busy = true
			case "overLimit":
				n = democlaim.MaxSnapshotBytes
				wn = 1
				wal = strings.NewReader("x")
			case "lengthMismatch":
				n = 3
			case "extraWAL":
				wal = strings.NewReader("unexpected")
			case "failedUnit":
				f.status = "exit-code"
			case "badDigest", "badSize", "outputSymlink", "outputHardlink", "resultPath":
				f.run = func(_ context.Context, dir string) error {
					sum := sha256.Sum256([]byte("data"))
					result := map[string]any{"sha256": hex.EncodeToString(sum[:]), "bytes": 4}
					switch fault {
					case "badDigest":
						result["sha256"] = strings.Repeat("0", 64)
					case "badSize":
						result["bytes"] = democlaim.MaxSnapshotBytes + 1
					case "resultPath":
						result["path"] = "/etc/credentials"
					case "outputSymlink":
						os.Remove(filepath.Join(dir, "snapshot.db"))
						secret := filepath.Join(t.TempDir(), "credentials")
						if e := os.WriteFile(secret, []byte("data"), 0600); e != nil {
							return e
						}
						os.Symlink(secret, filepath.Join(dir, "snapshot.db"))
					case "outputHardlink":
						os.Link(filepath.Join(dir, "snapshot.db"), filepath.Join(dir, "sibling"))
					}
					raw, _ := json.Marshal(result)
					return os.WriteFile(filepath.Join(dir, "result.json"), raw, 0600)
				}
			}
			if fault == "credentialPath" || fault == "filename" || fault == "extraField" {
				var raw bytes.Buffer
				mw := multipart.NewWriter(&raw)
				meta := map[string]any{"demo": f.d, "operationId": f.op, "transferId": f.op, "dbBytes": 4, "walBytes": 0}
				if fault == "credentialPath" {
					meta["path"] = "/etc/credentials"
				}
				b, _ := json.Marshal(meta)
				p, _ := mw.CreateFormField("metadata")
				p.Write(b)
				if fault == "filename" {
					p, _ = mw.CreateFormFile("db", "/data/sibling.db")
				} else {
					p, _ = mw.CreateFormField("db")
				}
				p.Write([]byte("data"))
				mw.CreateFormField("wal")
				if fault == "extraField" {
					mw.WriteField("argv", "/bin/sh")
				}
				mw.Close()
				req := httptest.NewRequest("POST", "/demo-snapshot", &raw)
				req.Header.Set("Content-Type", mw.FormDataContentType())
				out := httptest.NewRecorder()
				f.s.Handler().ServeHTTP(out, req)
				if out.Code == 200 {
					t.Fatal("unsafe fields accepted")
				}
			} else {
				body, e := f.client.SnapshotDemo(t.Context(), f.d, f.op, db, n, wal, wn)
				if body != nil {
					body.Close()
				}
				if e == nil {
					t.Fatal("unsafe export accepted")
				}
			}
			f.noScratch(t)
			if fault == "unheld" || fault == "wrongOperation" || fault == "shortDisk" || fault == "builderBusy" || fault == "credentialPath" {
				if f.started != 0 {
					t.Fatal("worker started before admission")
				}
			}
		})
	}
	t.Run("oneExportPerBox", func(t *testing.T) {
		f := newSnapshotFixture(t)
		started := make(chan struct{})
		release := make(chan struct{})
		f.run = func(ctx context.Context, _ string) error {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return democlaim.ErrSnapshot
		}
		done := make(chan error, 1)
		go func() {
			_, e := f.client.SnapshotDemo(t.Context(), f.d, f.op, strings.NewReader("data"), 4, nil, 0)
			done <- e
		}()
		<-started
		if _, e := f.client.SnapshotDemo(t.Context(), f.d, f.op, strings.NewReader("data"), 4, nil, 0); e == nil {
			t.Fatal("overlapping export")
		}
		close(release)
		<-done
		f.noScratch(t)
	})
	t.Run("cancelStopsBeforeCleanup", func(t *testing.T) {
		f := newSnapshotFixture(t)
		started := make(chan struct{})
		f.run = func(ctx context.Context, _ string) error { close(started); <-ctx.Done(); return ctx.Err() }
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { _, e := f.client.SnapshotDemo(ctx, f.d, f.op, strings.NewReader("data"), 4, nil, 0); done <- e }()
		<-started
		cancel()
		select {
		case e := <-done:
			if e == nil {
				t.Fatal("cancel succeeded")
			}
		case <-time.After(time.Second):
			t.Fatal("cancel hung")
		}
		f.noScratch(t)
		if f.stopped == 0 {
			t.Fatal("cancel left unit")
		}
	})
	t.Run("restartClearsLeftovers", func(t *testing.T) {
		f := newSnapshotFixture(t)
		os.Mkdir(filepath.Join(f.p.root, f.op), 0700)
		os.WriteFile(filepath.Join(f.p.root, f.op, "leftover"), []byte("partial"), 0600)
		if e := f.p.initialize(t.Context()); e != nil {
			t.Fatal(e)
		}
		f.noScratch(t)
		if f.stopped == 0 {
			t.Fatal("restart did not stop unit")
		}
	})
	t.Run("failedReapPoisonsAndRetainsScratch", func(t *testing.T) {
		f := newSnapshotFixture(t)
		f.failStop = true
		if body, e := f.client.SnapshotDemo(t.Context(), f.d, f.op, strings.NewReader("data"), 4, nil, 0); e == nil {
			body.Close()
			t.Fatal("unproven reap succeeded")
		}
		if !f.builder.poisoned {
			t.Fatal("builder remains available")
		}
		if _, e := os.Stat(filepath.Join(f.p.root, f.op)); e != nil {
			t.Fatal("removed live scratch", e)
		}
	})
}

type snapshotCountingReader struct{ read int64 }

func (r *snapshotCountingReader) Read(b []byte) (int, error) {
	clear(b)
	r.read += int64(len(b))
	return len(b), nil
}

func TestDemoClaimExportBoundedStreaming(t *testing.T) {
	t.Run("overLimitWhileStreaming", func(t *testing.T) {
		f := newSnapshotFixture(t)
		input := &snapshotCountingReader{}
		in := demoSnapshotRequest{Demo: f.d, OperationID: f.op, TransferID: f.op, DBBytes: democlaim.MaxSnapshotBytes}
		reader, kind, err := snapshotMultipart(in, input, nil)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/demo-snapshot", reader)
		req.Header.Set("Content-Type", kind)
		out := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(out, req)
		if out.Code != 400 || f.started != 0 || input.read != democlaim.MaxSnapshotBytes+1 {
			t.Fatal("stream not bounded", out.Code, f.started, input.read)
		}
		f.noScratch(t)
	})
	t.Run("reservationBeforeData", func(t *testing.T) {
		f := newSnapshotFixture(t)
		f.s.Statfs = func(string) (uint64, uint64, error) { return 1, 1, nil }
		input := &snapshotCountingReader{}
		in := demoSnapshotRequest{Demo: f.d, OperationID: f.op, TransferID: f.op, DBBytes: democlaim.MaxSnapshotBytes}
		reader, kind, _ := snapshotMultipart(in, input, nil)
		req := httptest.NewRequest("POST", "/demo-snapshot", reader)
		req.Header.Set("Content-Type", kind)
		out := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(out, req)
		// multipart may prefetch one 4 KiB block while parsing metadata.
		if out.Code != 507 || input.read > 4096 || f.started != 0 {
			t.Fatal("data consumed before reservation", out.Code, input.read)
		}
		f.noScratch(t)
	})
	t.Run("holdChangedAfterInput", func(t *testing.T) {
		f := newSnapshotFixture(t)
		before := f.p.prepare
		f.p.prepare = func(ctx context.Context, id string) error { err := before(ctx, id); f.rt.HoldOp = "other"; return err }
		if body, e := f.client.SnapshotDemo(t.Context(), f.d, f.op, strings.NewReader("data"), 4, nil, 0); e == nil {
			body.Close()
			t.Fatal("changed hold accepted")
		}
		if f.started != 0 {
			t.Fatal("started after hold changed")
		}
		f.noScratch(t)
	})
	t.Run("deadlineStopsWorker", func(t *testing.T) {
		f := newSnapshotFixture(t)
		f.run = func(ctx context.Context, _ string) error {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > democlaim.SnapshotWindow {
				t.Error("unbounded worker")
			}
			<-ctx.Done()
			return ctx.Err()
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()
		if body, e := f.client.SnapshotDemo(ctx, f.d, f.op, strings.NewReader("data"), 4, nil, 0); e == nil {
			body.Close()
			t.Fatal("deadline ignored")
		}
		f.noScratch(t)
		if f.stopped == 0 {
			t.Fatal("worker not stopped")
		}
	})
	t.Run("earlyCloseWaitsForCleanup", func(t *testing.T) {
		f := newSnapshotFixture(t)
		body, e := f.client.SnapshotDemo(t.Context(), f.d, f.op, strings.NewReader("data"), 4, nil, 0)
		if e != nil {
			t.Fatal(e)
		}
		if e = body.Close(); e != nil {
			t.Fatal(e)
		}
		if e = body.Close(); e != nil {
			t.Fatal("close not idempotent", e)
		}
		f.noScratch(t)
	})
	t.Run("failedUnmountPoisons", func(t *testing.T) {
		f := newSnapshotFixture(t)
		f.p.unmount = func(context.Context, string) error { return errors.New("mounted") }
		body, e := f.client.SnapshotDemo(t.Context(), f.d, f.op, strings.NewReader("data"), 4, nil, 0)
		if e != nil {
			t.Fatal(e)
		}
		io.Copy(io.Discard, body)
		if e = body.Close(); e == nil {
			t.Fatal("cleanup failure hidden")
		}
		if !f.builder.poisoned || f.p.ready.Load() {
			t.Fatal("unclean worker stays ready")
		}
	})
	t.Run("restartRejectsSymlink", func(t *testing.T) {
		f := newSnapshotFixture(t)
		other := t.TempDir()
		os.WriteFile(filepath.Join(other, "sentinel"), []byte("keep"), 0600)
		os.Symlink(other, filepath.Join(f.p.root, f.op))
		if e := f.p.initialize(t.Context()); e == nil {
			t.Fatal("startup followed scratch symlink")
		}
		if _, e := os.Stat(filepath.Join(other, "sentinel")); e != nil {
			t.Fatal("sibling removed")
		}
	})
	t.Run("missingInstalledRestrictions", func(t *testing.T) {
		f := newSnapshotFixture(t)
		f.p.assertUnit = func(context.Context, string) error { return democlaim.ErrSnapshot }
		if e := f.p.initialize(t.Context()); e == nil || f.p.ready.Load() {
			t.Fatal("startup did not verify snapshot template")
		}
	})
	t.Run("ordinaryBoxHasNoDoor", func(t *testing.T) {
		s := &Server{}
		for _, path := range []string{"/demo-snapshot", "/demo-snapshot/close"} {
			out := httptest.NewRecorder()
			s.Handler().ServeHTTP(out, httptest.NewRequest("POST", path, nil))
			if out.Code != 404 {
				t.Fatal(path, out.Code)
			}
		}
	})
}

func TestDemoClaimSnapshotCloseStalledInput(t *testing.T) {
	f := newSnapshotFixture(t)
	prepared := make(chan struct{})
	prepare := f.p.prepare
	f.p.prepare = func(ctx context.Context, id string) error { e := prepare(ctx, id); close(prepared); return e }
	transfer, _ := demobuild.NewJobID()
	in := demoSnapshotRequest{Demo: f.d, OperationID: f.op, TransferID: transfer, DBBytes: 1 << 20}
	var prefix bytes.Buffer
	mw := multipart.NewWriter(&prefix)
	part, _ := mw.CreateFormField("metadata")
	json.NewEncoder(part).Encode(in)
	mw.CreateFormField("db")
	conn, e := f.client.Dial(t.Context(), "")
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST /demo-snapshot HTTP/1.1\r\nHost: control\r\nContent-Type: %s\r\nContent-Length: 1048576\r\n\r\n", mw.FormDataContentType())
	conn.Write(prefix.Bytes())
	select {
	case <-prepared:
	case <-time.After(time.Second):
		t.Fatal("request did not reach input")
	}
	start := time.Now()
	if e = f.client.closeDemoSnapshot(in); e != nil {
		t.Fatal(e)
	}
	if time.Since(start) > time.Second {
		t.Fatal("close did not interrupt input")
	}
	f.noScratch(t)
	if f.started != 0 {
		t.Fatal("stalled body started worker")
	}
}

func (b *snapshotBuilderFake) Readiness(context.Context) (demobuild.WorkerReady, error) {
	return demobuild.WorkerReady{Capability: "anonymous-demo-v1", GOARCH: "arm64", BundleSHA256: strings.Repeat("b", 64), Slots: 1}, nil
}
func TestDemoClaimSnapshotRootCapability(t *testing.T) {
	f := newSnapshotFixture(t)
	for _, ready := range []bool{true, false} {
		f.p.ready.Store(ready)
		if !ready {
			f.p.assertUnit = func(context.Context, string) error { return democlaim.ErrSnapshot }
		}
		out := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/demo-build/ready", nil))
		var got demobuild.WorkerReady
		if e := json.Unmarshal(out.Body.Bytes(), &got); e != nil {
			t.Fatal(e)
		}
		if (got.ClaimCapability == democlaim.Capability) != ready {
			t.Fatal("wrong root capability", got)
		}
	}
}

func TestDemoClaimSnapshotReadinessIdentity(t *testing.T) {
	f := newSnapshotFixture(t)
	f.p.assertUnit = func(_ context.Context, id string) error {
		if !demobuild.ValidJobID(id) {
			return errors.New("readiness left an unrecoverable unit name")
		}
		return nil
	}
	if e := f.p.initialize(t.Context()); e != nil {
		t.Fatal(e)
	}
}
