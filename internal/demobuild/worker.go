package demobuild

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const BuildRoot = "/var/lib/carlos-demo-builds"

// Worker belongs to the root service, surviving agent disconnects and restarts.
// An exclusive root-process lock and recovery precede any readiness response.
type Worker struct {
	family        execsandbox.Family
	removeSandbox func(string) error
	retryCleanup  func(context.Context) error
	buildPurge    sync.RWMutex
	purgeUnit     func(context.Context, string) error
	cfg           demo.Config
	box           string
	pub           ed25519.PublicKey
	lock          Lock
	digest, root  string
	slots         chan struct{}
	proof         func(context.Context) error
	prepare       func(context.Context, string, Source) (func() error, error)
	run           func(context.Context, string, Lock) (BuildOutput, error)
	// admit runs before a build is admitted; nil is reconcileBudget, the
	// production check. Unit tests that stand in prepare and run stand this
	// in too.
	admit       func(context.Context) error
	processLock *os.File
	mu          sync.Mutex
	poisoned    bool
	ready       bool
	initMu      sync.Mutex
	initDone    bool

	snapshotPoisoned bool
}

func NewWorker(getenv func(string) string, proof func(context.Context) error, family func() (execsandbox.Family, error)) (*Worker, error) {
	if getenv("CARLOS_DEMO_BUILD_WORKER") == "" {
		return nil, nil
	}
	if family == nil {
		return nil, ErrBuild
	}
	selected, err := family()
	if err != nil {
		return nil, err
	}
	if selected != execsandbox.FamilySystemd && selected != execsandbox.FamilyGVisor {
		return nil, ErrBuild
	}
	boxCfg, err := demo.BoxConfig(getenv)
	if err != nil || !boxCfg.BoxMode() || hostwrite.Enabled(getenv) || runtime.GOOS != "linux" || runtime.GOARCH != "arm64" || os.Geteuid() != 0 {
		return nil, ErrBuild
	}
	cfg, err := demo.LoadConfig(getenv)
	if err != nil || !cfg.BuildWorker {
		return nil, ErrBuild
	}
	box := strings.TrimSpace(getenv("CARLOS_FLEET_BOX"))
	if box == "" {
		var ok bool
		box, ok = strings.CutPrefix(strings.TrimSpace(getenv("CARLOS_TUNNEL_NAME")), cfg.Fleet+"/")
		if !ok {
			return nil, ErrBuild
		}
	}
	if strings.TrimSpace(getenv("CARLOS_FLEET")) != cfg.Fleet || !registry.ValidTunnelName(box) || proof == nil {
		return nil, ErrBuild
	}
	pub, err := release.ParsePublicKey(getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		return nil, ErrBuild
	}
	lock, err := DefaultLock()
	if err != nil {
		return nil, err
	}
	r, err := instancefs.OpenRootBeneath(BuildRoot, ".")
	if err != nil {
		return nil, err
	}
	defer r.Close()
	st, err := r.Stat(".")
	if err != nil || !immutableRootFile(st) || st.Mode().Perm() != 0700 {
		return nil, ErrBuild
	}
	guard, err := lockWorker(BuildRoot)
	if err != nil {
		return nil, err
	}
	// A snapshot helper can outlive instance-control. Only snapshot recovery
	// proves that a previous process left no helper running.
	w := &Worker{family: selected, cfg: cfg, box: box, pub: pub, lock: lock, root: BuildRoot, slots: make(chan struct{}, cfg.BuildConcurrency), proof: proof, processLock: guard, snapshotPoisoned: true}
	w.retryCleanup = w.recover
	w.prepare = w.prepareUnit
	w.run = w.runUnit
	return w, nil
}

// Initialize runs after the control server starts. Readiness and admission stay
// closed until every startup check succeeds, including probe cleanup.
func (w *Worker) Initialize(ctx context.Context) error {
	return w.initialize(ctx, w.recover, func(context.Context) error {
		digest, err := CheckBundle(w.cfg.ToolchainDir, w.lock)
		if err == nil {
			w.digest = digest
		}
		return err
	}, w.probeBundle)
}

func (w *Worker) initialize(ctx context.Context, stages ...func(context.Context) error) error {
	w.initMu.Lock()
	defer w.initMu.Unlock()
	if w.initDone {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, BuildWindow)
	defer cancel()
	for _, stage := range stages {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := stage(ctx); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	w.mu.Lock()
	w.ready = true
	w.mu.Unlock()
	w.initDone = true
	return nil
}

func (w *Worker) available() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ready && !w.poisoned && !w.snapshotPoisoned
}

func (w *Worker) Close() error {
	if w == nil || w.processLock == nil {
		return nil
	}
	return w.processLock.Close()
}

func (w *Worker) Readiness(ctx context.Context) (WorkerReady, error) {
	if err := w.recoverPurge(ctx); err != nil {
		return WorkerReady{}, err
	}
	if !w.available() || w.proof == nil || w.proof(ctx) != nil {
		return WorkerReady{}, ErrBuild
	}
	if err := w.assertBudget(ctx); err != nil {
		return WorkerReady{}, err
	}
	return WorkerReady{Capability: "anonymous-demo-v1", GOARCH: "arm64", BundleSHA256: w.digest, Slots: cap(w.slots)}, nil
}

func (w *Worker) validate(wire []byte) (Job, error) {
	if !w.available() {
		return Job{}, ErrBuild
	}
	j, err := VerifyJob(w.pub, wire, time.Now())
	if err != nil || time.Until(j.Deadline) > BuildWindow+ClockSkew || j.Box != w.box || j.BundleSHA256 != w.digest {
		return Job{}, ErrJob
	}
	d := demo.Descriptor{ID: j.DemoID, Host: j.Host, Lifetime: j.Lifetime, ExpiresAt: j.Deadline.Unix()}
	if w.cfg.ValidateBinding(d, j.Account, j.App, j.Host, j.Lifetime, j.Fleet) != nil {
		return Job{}, ErrJob
	}
	return j, nil
}

func (w *Worker) GrantDeadline(wire []byte) (time.Time, error) {
	j, err := w.validate(wire)
	return j.Deadline, err
}

func (w *Worker) Build(ctx context.Context, wire []byte, source io.Reader) (out BuildOutput, err error) {
	j, err := w.validate(wire)
	if err != nil {
		return out, err
	}
	// Before admission: a budget the kernel does not have yet reaches the
	// slice only while nothing runs in it (budget.go).
	ctx, cancel := context.WithDeadline(ctx, j.Deadline)
	defer cancel()
	admit := w.admit
	if admit == nil {
		admit = w.reconcileBudget
	}
	// A pending budget change waits for running work to finish; the job
	// keeps its place until its own deadline rather than failing.
	for {
		err := admit(ctx)
		if err == nil {
			break
		}
		if !errors.Is(err, errBudgetPending) {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(budgetRetry):
		}
	}
	w.buildPurge.RLock()
	defer w.buildPurge.RUnlock()
	select {
	case w.slots <- struct{}{}:
		defer func() { <-w.slots }()
	default:
		return out, ErrBuild
	}
	if !w.available() || w.proof(ctx) != nil {
		return out, ErrBuild
	}
	if err = w.reserve(j); err != nil {
		return out, err
	}
	original, err := io.ReadAll(io.LimitReader(source, demo.SourceMaxBytes+1))
	if err != nil || len(original) > demo.SourceMaxBytes {
		return out, ErrJob
	}
	digest := sha256.Sum256(original)
	if hex.EncodeToString(digest[:]) != j.SourceSHA256 || ctx.Err() != nil {
		return out, ErrJob
	}
	src, diags, err := ValidateSource(bytes.NewReader(original), w.lock)
	if err != nil {
		return BuildOutput{Diagnostics: diags}, err
	}
	if src.SHA256 != j.SourceSHA256 || ctx.Err() != nil || !time.Now().Before(j.Deadline) {
		return out, ErrJob
	}
	dir := filepath.Join(w.root, j.ID, strconv.FormatUint(uint64(j.Attempt), 10))
	cleanup, err := w.prepare(ctx, dir, src)
	if cleanup != nil {
		defer func() {
			// out may hold the output turn. A cleanup that panics must not
			// take it along, and leaves scratch nobody proved removed.
			cleaned := false
			defer func() {
				if !cleaned {
					w.mu.Lock()
					w.poisoned = true
					w.mu.Unlock()
					out.Release()
				}
			}()
			e := cleanup()
			cleaned = true
			if e != nil {
				w.mu.Lock()
				w.poisoned = true
				w.mu.Unlock()
				out.Release()
				out = BuildOutput{}
				err = errors.Join(err, e)
			}
		}()
	}
	if err != nil {
		return out, err
	}
	return w.run(ctx, dir, w.lock)
}

// A root-owned durable marker forbids a second invocation of this job, even
// after successful scratch cleanup or an agent/root-service restart. Markers
// may be retired only after their signed deadline; no compiler sees them.
func (w *Worker) reserve(j Job) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, err := instancefs.OpenRootBeneath(w.root, ".")
	if err != nil {
		return err
	}
	defer r.Close()
	if err = r.Mkdir("seen", 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if err = w.expireMarkers(); err != nil {
		w.poisoned = true
		return err
	}
	f, err := instancefs.OpenBeneath(w.root, "seen/"+j.ID, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return ErrJob
	}
	b, err := json.Marshal(j)
	if err != nil {
		f.Close()
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	d, err := instancefs.OpenDirBeneath(w.root, "seen")
	if err != nil {
		return err
	}
	defer d.Close()
	if err = d.Sync(); err != nil {
		return err
	}
	parent, err := instancefs.OpenDirBeneath(w.root, ".")
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

func (w *Worker) expireMarkers() error {
	d, err := instancefs.OpenDirBeneath(w.root, "seen")
	if err != nil {
		return err
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return err
	}
	r, err := instancefs.OpenRootBeneath(w.root, "seen")
	if err != nil {
		return err
	}
	defer r.Close()
	for _, e := range entries {
		if !ValidJobID(e.Name()) {
			continue
		}
		f, err := instancefs.OpenBeneath(w.root, "seen/"+e.Name(), os.O_RDONLY, 0)
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(f, MaxJobWire+1))
		f.Close()
		var j Job
		if err != nil || len(b) > MaxJobWire || DecodeMessage(b, &j) != nil || j.ID != e.Name() || j.validate() != nil {
			return ErrBuild
		}
		if !time.Now().Before(j.Deadline) {
			if _, e := os.Lstat(filepath.Join(w.root, j.ID)); !errors.Is(e, os.ErrNotExist) {
				continue
			}
			if err = r.Remove(e.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *Worker) SandboxFamily() execsandbox.Family {
	if w.family == "" {
		return execsandbox.FamilySystemd
	}
	return w.family
}
