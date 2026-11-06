package instancectl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/provision"
)

const demoSnapshotRoot = "/var/lib/carlos-demo-snapshots"

type snapshotSlot interface {
	AcquireSnapshot(context.Context) (func(bool), error)
}
type snapshotSession struct {
	op         string
	cancel     context.CancelFunc
	done       chan struct{}
	cleanupErr error
	created    time.Time
}
type demoSnapshotSupervisor struct {
	s                *Server
	root             string
	poll, stopWindow time.Duration
	prepare          func(context.Context, string) error
	unmount          func(context.Context, string) error
	assertUnit       func(context.Context, string) error
	empty            func(string) error
	ready, busy      atomic.Bool
	initMu           sync.Mutex
	nextInit         time.Time
	mu               sync.Mutex
	sessions         map[string]*snapshotSession
}

func newDemoSnapshotSupervisor(s *Server) *demoSnapshotSupervisor {
	p := &demoSnapshotSupervisor{s: s, root: demoSnapshotRoot, poll: 100 * time.Millisecond, stopWindow: 10 * time.Second, sessions: map[string]*snapshotSession{}}
	p.prepare = p.prepareDisk
	p.unmount = p.unmountDisk
	p.assertUnit = p.checkUnit
	p.empty = p.emptyCgroup
	return p
}
func snapshotUnit(id string) string { return "carlos-demo-snapshot@" + id + ".service" }

// snapshotHeld rechecks the registry under lockDemo; its caller holds DemoPurgeGuard.
func (s *Server) snapshotHeld(ctx context.Context, in demoSnapshotRequest) error {
	if !s.DemoBox || s.HostDemo == nil || s.DemoPurgeGuard == nil || !s.DemoConfig.BoxMode() || !demobuild.ValidJobID(in.OperationID) || !provision.ValidHostShape(in.Demo.Host) || ctx.Err() != nil {
		return demo.ErrPolicy
	}
	name, _, ok := strings.Cut(in.Demo.Host, ".")
	if !ok || s.DemoConfig.ValidateBinding(in.Demo, s.DemoConfig.Account, demo.AppPrefix+name, in.Demo.Host, in.Demo.Lifetime, s.DemoConfig.Fleet) != nil || time.Now().Unix() >= in.Demo.ExpiresAt {
		return demo.ErrPolicy
	}
	defer s.lockDemo(in.Demo.Host)()
	rt, err := s.HostDemo(in.Demo.Host)
	if err != nil {
		return err
	}
	if rt == nil || !rt.IsDemo() || rt.Host != in.Demo.Host || rt.DemoID != in.Demo.ID || rt.DemoHost != in.Demo.Host || rt.DemoLifetime != in.Demo.Lifetime || rt.DemoExpiresAt != in.Demo.ExpiresAt || rt.Account != s.DemoConfig.Account || rt.App != demo.AppPrefix+name || rt.Status != "moving" || rt.HoldOp != "demo-claim/"+in.OperationID {
		return demo.ErrPolicy
	}
	return nil
}
func snapshotPart(m *multipart.Reader, name string) (*multipart.Part, error) {
	p, err := m.NextRawPart()
	if err != nil {
		return nil, err
	}
	kind, params, err := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
	if err != nil || len(p.Header) != 1 || kind != "form-data" || len(params) != 1 || params["name"] != name {
		return nil, democlaim.ErrSnapshot
	}
	return p, nil
}
func (s *Server) handleDemoSnapshot(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	p := s.snapshots
	if p == nil || !p.ensureReady(r.Context()) {
		http.Error(w, democlaim.ErrSnapshot.Error(), 503)
		return
	}
	deadline := time.Now().Add(democlaim.SnapshotWindow)
	ctl := http.NewResponseController(w)
	_ = ctl.SetReadDeadline(deadline)
	_ = ctl.SetWriteDeadline(deadline)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	// The socket deadline interrupts stalled net/http reads; cancellation also
	// interrupts them when a separate close request arrives.
	stopRead := context.AfterFunc(ctx, func() { _ = ctl.SetReadDeadline(time.Now()); _ = ctl.SetWriteDeadline(time.Now()) })
	defer stopRead()
	r.Body = http.MaxBytesReader(w, r.Body, democlaim.MaxSnapshotBytes+16384)
	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "multipart/form-data" || len(params) != 1 || params["boundary"] == "" {
		http.Error(w, democlaim.ErrSnapshot.Error(), 400)
		return
	}
	m := multipart.NewReader(r.Body, params["boundary"])
	part, err := snapshotPart(m, "metadata")
	if err != nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 400)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(part, 4097))
	var in demoSnapshotRequest
	if err != nil || len(raw) > 4096 || demobuild.DecodeMessage(raw, &in) != nil || !demobuild.ValidJobID(in.TransferID) || !demobuild.ValidJobID(in.OperationID) || in.DBBytes <= 0 || in.DBBytes > democlaim.MaxSnapshotBytes || in.WALBytes < 0 || in.WALBytes > democlaim.MaxSnapshotBytes-in.DBBytes {
		http.Error(w, democlaim.ErrSnapshot.Error(), 400)
		return
	}
	session, err := p.register(in, cancel)
	if err != nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 409)
		return
	}
	defer close(session.done)
	if s.DemoPurgeGuard == nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 409)
		return
	}
	// Take the adopt guard before the snapshot/buildPurge slot and retain it
	// through response cleanup. Purge takes adopt -> lockDemo -> buildPurge;
	// this outer guard serializes both paths, including the lockDemo rechecks.
	// Never reacquire the adopt guard while holding the snapshot slot.
	if err = s.DemoPurgeGuard(ctx, func() error {
		s.exportDemoSnapshot(ctx, w, m, in, session)
		return nil
	}); err != nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 409)
	}
}

// The caller holds DemoPurgeGuard until all export defers have finished.
func (s *Server) exportDemoSnapshot(ctx context.Context, w http.ResponseWriter, m *multipart.Reader, in demoSnapshotRequest, session *snapshotSession) {
	p := s.snapshots
	if err := s.snapshotHeld(ctx, in); err != nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 409)
		return
	}
	if !p.busy.CompareAndSwap(false, true) {
		http.Error(w, democlaim.ErrSnapshot.Error(), 409)
		return
	}
	defer p.busy.Store(false)
	slot, ok := s.DemoBuilder.(snapshotSlot)
	if !ok {
		http.Error(w, democlaim.ErrSnapshot.Error(), 503)
		return
	}
	release, err := slot.AcquireSnapshot(ctx)
	if err != nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 409)
		return
	}
	defer func() { release(session.cleanupErr == nil) }()
	if s.Statfs == nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 503)
		return
	}
	available, _, err := s.Statfs(p.root)
	if err != nil || available < uint64(democlaim.MaxScratchBytes) {
		http.Error(w, democlaim.ErrSnapshot.Error(), 507)
		return
	}
	root, err := instancefs.OpenRootBeneath(p.root, ".")
	if err != nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 503)
		return
	}
	defer root.Close()
	if err = root.Mkdir(in.OperationID, 0700); err != nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 409)
		return
	}
	cleaned := false
	cleanup := func() {
		if !cleaned {
			cleaned = true
			session.cleanupErr = p.cleanup(in.OperationID)
		}
	}
	defer cleanup()
	if err = p.prepare(ctx, in.OperationID); err != nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 503)
		return
	}
	work := filepath.Join(p.root, in.OperationID, "work")
	for _, field := range []struct {
		name, file string
		bytes      int64
	}{{"db", "snapshot.db", in.DBBytes}, {"wal", "snapshot.db-wal", in.WALBytes}} {
		part, err := snapshotPart(m, field.name)
		if err != nil {
			http.Error(w, democlaim.ErrSnapshot.Error(), 400)
			return
		}
		f, err := instancefs.OpenBeneath(work, field.file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			http.Error(w, democlaim.ErrSnapshot.Error(), 503)
			return
		}
		n, copyErr := io.CopyN(f, part, field.bytes)
		var extra [1]byte
		extraN, endErr := part.Read(extra[:])
		// The enclosing root-only operation directory keeps these writable private
		// copies inaccessible on the host. The dynamic UID sees only its /work bind.
		modeErr := f.Chmod(0666)
		syncErr := f.Sync()
		closeErr := f.Close()
		if ctx.Err() != nil || copyErr != nil || extraN != 0 || endErr != io.EOF || modeErr != nil || syncErr != nil || closeErr != nil || n != field.bytes {
			http.Error(w, democlaim.ErrSnapshot.Error(), 400)
			return
		}
	}
	if _, err = m.NextRawPart(); err != io.EOF {
		http.Error(w, democlaim.ErrSnapshot.Error(), 400)
		return
	}
	if err = s.snapshotHeld(ctx, in); err != nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 409)
		return
	}
	if err = p.run(ctx, in.OperationID); err != nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 422)
		return
	}
	// Reap before interpreting any worker-controlled inode or metadata.
	if err = p.stop(in.OperationID); err != nil {
		session.cleanupErr = err
		http.Error(w, democlaim.ErrSnapshot.Error(), 503)
		return
	}
	source, meta, err := p.result(ctx, in.OperationID)
	if err != nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 422)
		return
	}
	if err = s.snapshotHeld(ctx, in); err != nil {
		source.Close()
		http.Error(w, democlaim.ErrSnapshot.Error(), 409)
		return
	}
	w.Header().Set(BuildHeader, s.Build)
	w.Header().Set("Content-Type", "application/vnd.sqlite3")
	w.Header().Set(democlaim.SnapshotBytesHeader, strconv.FormatInt(meta.Bytes, 10))
	w.Header().Set(democlaim.SnapshotSHA256Header, meta.SHA256)
	// A trailer keeps EOF behind cleanup. Close additionally asks the root door
	// for a cleanup acknowledgment, including when transport cancellation hid EOF.
	w.Header().Set("Trailer", "Carlos-Demo-Snapshot-Clean")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.LimitReader(source.DB, meta.Bytes))
	source.Close()
	cleanup()
	if session.cleanupErr == nil {
		w.Header().Set("Carlos-Demo-Snapshot-Clean", "1")
	}
}
func (p *demoSnapshotSupervisor) register(in demoSnapshotRequest, cancel context.CancelFunc) (*snapshotSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune()
	if _, ok := p.sessions[in.TransferID]; ok || len(p.sessions) >= 64 {
		return nil, democlaim.ErrSnapshot
	}
	session := &snapshotSession{op: in.OperationID, cancel: cancel, done: make(chan struct{}), created: time.Now()}
	p.sessions[in.TransferID] = session
	return session, nil
}
func (p *demoSnapshotSupervisor) prune() {
	for key, v := range p.sessions {
		if time.Since(v.created) > democlaim.SnapshotWindow+30*time.Second {
			select {
			case <-v.done:
				delete(p.sessions, key)
			default:
			}
		}
	}
}
func (s *Server) handleDemoSnapshotClose(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	p := s.snapshots
	if p == nil {
		http.Error(w, democlaim.ErrSnapshot.Error(), 503)
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(15 * time.Second))
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1025))
	var in demoSnapshotClose
	if err != nil || len(raw) > 1024 || demobuild.DecodeMessage(raw, &in) != nil || !demobuild.ValidJobID(in.OperationID) || !demobuild.ValidJobID(in.TransferID) {
		http.Error(w, democlaim.ErrSnapshot.Error(), 400)
		return
	}
	p.mu.Lock()
	p.prune()
	session := p.sessions[in.TransferID]
	p.mu.Unlock()
	if session == nil || session.op != in.OperationID {
		http.Error(w, democlaim.ErrSnapshot.Error(), 409)
		return
	}
	session.cancel()
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	select {
	case <-session.done:
		if session.cleanupErr == nil {
			w.WriteHeader(204)
			return
		}
	case <-ctx.Done():
	}
	http.Error(w, democlaim.ErrSnapshot.Error(), 503)
}

func (p *demoSnapshotSupervisor) run(ctx context.Context, id string) error {
	if err := p.assertUnit(ctx, id); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, err := p.s.Systemctl(ctx, "start", "--no-block", snapshotUnit(id)); err != nil {
		return err
	}
	ticker := time.NewTicker(p.poll)
	defer ticker.Stop()
	for {
		raw, err := p.s.Systemctl(ctx, "show", snapshotUnit(id), "-p", "ActiveState,SubState,Result,ExecMainCode,ExecMainStatus,ExecMainStartTimestampMonotonic")
		if err != nil {
			return err
		}
		m := snapshotProperties(raw)
		if m["ActiveState"] == "failed" {
			return democlaim.ErrSnapshot
		}
		if m["ActiveState"] == "active" && m["SubState"] == "exited" && m["ExecMainStartTimestampMonotonic"] != "" && m["ExecMainStartTimestampMonotonic"] != "0" {
			if m["Result"] != "success" || m["ExecMainCode"] != "1" || m["ExecMainStatus"] != "0" {
				return democlaim.ErrSnapshot
			}
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
func snapshotProperties(raw string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok {
			out[k] = v
		}
	}
	return out
}
func (p *demoSnapshotSupervisor) stop(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), p.stopWindow)
	defer cancel()
	return p.stopContext(ctx, id)
}
func (p *demoSnapshotSupervisor) stopContext(ctx context.Context, id string) error {
	if p.s.Systemctl == nil {
		return democlaim.ErrSnapshot
	}
	_, stopErr := p.s.Systemctl(ctx, "stop", "--no-block", snapshotUnit(id))
	_, _ = p.s.Systemctl(ctx, "kill", "--kill-whom=all", "--signal=SIGKILL", snapshotUnit(id))
	ticker := time.NewTicker(p.poll)
	defer ticker.Stop()
	for {
		raw, err := p.s.Systemctl(ctx, "show", snapshotUnit(id), "-p", "LoadState,ActiveState,MainPID,ControlPID")
		m := snapshotProperties(raw)
		gone := m["LoadState"] == "not-found"
		inactive := (m["ActiveState"] == "inactive" || m["ActiveState"] == "failed") && m["MainPID"] == "0" && m["ControlPID"] == "0"
		if err == nil && (gone || stopErr == nil && inactive) && p.empty(id) == nil {
			_, _ = p.s.Systemctl(ctx, "reset-failed", snapshotUnit(id))
			return nil
		}
		select {
		case <-ctx.Done():
			return democlaim.ErrSnapshot
		case <-ticker.C:
		}
	}
}
func (p *demoSnapshotSupervisor) cleanup(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), p.stopWindow)
	defer cancel()
	if err := p.stopContext(ctx, id); err != nil {
		p.ready.Store(false)
		return err
	}
	if err := p.unmount(ctx, id); err != nil {
		p.ready.Store(false)
		return err
	}
	root, err := instancefs.OpenRootBeneath(p.root, ".")
	if errors.Is(err, os.ErrNotExist) {
		// Stop and unmount proof above still apply when scratch is absent.
		return nil
	}
	if err != nil {
		p.ready.Store(false)
		return err
	}
	defer root.Close()
	if err = root.RemoveAll(id); err != nil {
		p.ready.Store(false)
	}
	return err
}
func (p *demoSnapshotSupervisor) result(ctx context.Context, id string) (*democlaim.Source, democlaim.Snapshot, error) {
	work := filepath.Join(p.root, id, "work")
	f, err := instancefs.OpenBeneath(work, "result.json", os.O_RDONLY, 0)
	if err != nil {
		return nil, democlaim.Snapshot{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(f, 1025))
	err = errors.Join(err, f.Close())
	var meta struct {
		SHA256 string `json:"sha256"`
		Bytes  int64  `json:"bytes"`
	}
	if err != nil || len(raw) > 1024 || demobuild.DecodeMessage(raw, &meta) != nil || meta.Bytes <= 0 || meta.Bytes > democlaim.MaxSnapshotBytes {
		return nil, democlaim.Snapshot{}, democlaim.ErrSnapshot
	}
	source, err := democlaim.OpenSource(work, "snapshot.db")
	if err != nil {
		return nil, democlaim.Snapshot{}, err
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(source.DB, democlaim.MaxSnapshotBytes+1))
	if err == nil {
		err = source.VerifyUnchanged()
	}
	if err != nil || ctx.Err() != nil || n != meta.Bytes || hex.EncodeToString(hash.Sum(nil)) != meta.SHA256 {
		source.Close()
		return nil, democlaim.Snapshot{}, democlaim.ErrSnapshot
	}
	if _, err = source.DB.Seek(0, io.SeekStart); err != nil {
		source.Close()
		return nil, democlaim.Snapshot{}, err
	}
	return source, democlaim.Snapshot{SHA256: meta.SHA256, Bytes: meta.Bytes}, nil
}

// Retry only on demand. Serialize recovery with exports and the builder slot:
// a readiness probe must never reap the helper of an active export.
func (p *demoSnapshotSupervisor) ensureReady(ctx context.Context) bool {
	if p.ready.Load() {
		return true
	}
	if !p.initMu.TryLock() {
		return false
	}
	defer p.initMu.Unlock()
	if p.ready.Load() {
		return true
	}
	if time.Now().Before(p.nextInit) || !p.busy.CompareAndSwap(false, true) {
		return false
	}
	defer p.busy.Store(false)
	defer func() { p.nextInit = time.Now().Add(5 * time.Second) }()
	ctx, cancel := context.WithTimeout(ctx, p.stopWindow)
	defer cancel()
	if err := p.initialize(ctx); err != nil {
		p.s.logf("instance-control: demo snapshot: %v", err)
		return false
	}
	return p.ready.Load()
}

func (p *demoSnapshotSupervisor) initialize(ctx context.Context) error {
	p.ready.Store(false)
	var err error
	if recovery, ok := p.s.DemoBuilder.(interface {
		RecoverSnapshots(context.Context, func(context.Context) error) error
	}); ok {
		err = recovery.RecoverSnapshots(ctx, p.reap)
	} else {
		err = p.reap(ctx)
	}
	if err != nil {
		return err
	}
	// Missing installation prerequisites refuse claims without blocking builds
	// once recovery has proved no helper or mounted scratch remains.
	return p.checkReadiness(ctx)
}

func (p *demoSnapshotSupervisor) reap(ctx context.Context) error {
	raw, err := p.s.Systemctl(ctx, "list-units", "--all", "--plain", "--no-legend", "carlos-demo-snapshot@*.service")
	if err != nil {
		return err
	}
	ids := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		id, ok := strings.CutPrefix(fields[0], "carlos-demo-snapshot@")
		if !ok || !strings.HasSuffix(id, ".service") {
			return democlaim.ErrSnapshot
		}
		id = strings.TrimSuffix(id, ".service")
		if !demobuild.ValidJobID(id) {
			return democlaim.ErrSnapshot
		}
		ids[id] = true
	}
	dir, err := instancefs.OpenDirBeneath(p.root, ".")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		entries, err := dir.ReadDir(-1)
		dir.Close()
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !demobuild.ValidJobID(entry.Name()) || !entry.IsDir() {
				return democlaim.ErrSnapshot
			}
			ids[entry.Name()] = true
		}
	}
	for id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err = p.cleanup(id); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (p *demoSnapshotSupervisor) checkReadiness(ctx context.Context) error {
	root, err := instancefs.OpenRootBeneath(p.root, ".")
	if err != nil {
		return err
	}
	defer root.Close()
	st, err := root.Stat(".")
	if err != nil || st.Mode().Perm() != 0700 || !snapshotRootOwned(st) {
		return democlaim.ErrSnapshot
	}
	// A valid, never-started instance resolves the installed template. Refuse
	// capability when its effective restrictions or entry point are missing.
	if err = p.assertUnit(ctx, strings.Repeat("A", 43)); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.ready.Store(true)
	return nil
}
