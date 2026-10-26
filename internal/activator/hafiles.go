package activator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/registry"
)

// Region HA P1a, files publication (spec §8.2): while an HA host is awake
// its entry owns one publisher of the host's files, under its hibernate
// prefix's files/0/. The H6 trio (instance.key and report.token at the
// root of the files directory, and <host>.env as the manifest's env item)
// and the wake state publish within about a second of a change, on every
// plan; the app's files publish as a snapshot every
// files_snapshot_interval (snapshot only in P1a). At sleep the entry stops
// the publisher, joins it, and makes one final full publish (Final), whose
// completeness decides whether the release marker can say clean.

const (
	// haPlatformEvery is the trio's and the wake state's cadence.
	haPlatformEvery = time.Second
	// haSnapshotEvery is files_snapshot_interval's default (spec §8.3):
	// a full publish of the app's files, when the tree changed.
	haSnapshotEvery = 15 * time.Minute
	// haEnvReadLimit bounds the env file read: it is tenant-writable.
	haEnvReadLimit = 1 << 20
)

// haTrio is the H6 trio's members inside the files directory: the instance
// key and the report token, at its root (hostrelocate.InstanceKeyPath).
// The third, <host>.env, lives beside the directory and publishes as the
// env item.
var haTrio = map[string]bool{"instance.key": true, "report.token": true}

// trioOnly is the platform pass's skip: everything but the trio, so a pass
// lists the files directory's root and reads nothing else.
func trioOnly(rel string, isDir bool) bool { return isDir || !haTrio[rel] }

// snapshotSkip is the snapshot pass's skip: the trio, which the platform
// pass owns. A snapshot runs beside platform passes, so it neither stages
// nor tombstones a trio file one of them may be publishing.
func snapshotSkip(rel string, isDir bool) bool { return !isDir && haTrio[rel] }

// syncFilesAt is the one sync of the files tree (a test seam).
var syncFilesAt = hostfiles.SyncDirAt

// hostFiles is one HA host's files publisher, owned by its awake entry.
// One publisher, so every commit is serialized by it. mu guards the
// pass state and is held by a platform pass and by a snapshot's staging
// of the platform items and its commit, never across a snapshot's tree
// read, so the trio's cadence holds while an app snapshot runs. snapMu
// admits one snapshot at a time, and Final takes it before mu.
type hostFiles struct {
	pub   *hostfiles.Publisher
	paths instancePaths
	host  string
	reg   *registry.Registry

	platformEvery, snapshotEvery time.Duration

	snapMu     sync.Mutex
	mu         sync.Mutex
	lastDigest string // the tree digest of the last complete, committed full publish
	final      bool   // Final has run: no pass publishes again
}

// errFilesFinal refuses a pass after Final: the release marker is the
// last write, so nothing publishes once the final publish has been made.
var errFilesFinal = errors.New("the host's files were published for the last time")

// newHostFiles is rt's publisher over pub.
func (b *ExecBackend) newHostFiles(rt registry.Route, pub *hostfiles.Publisher) *hostFiles {
	return &hostFiles{pub: pub, paths: b.pathsFor(rt), host: rt.Host, reg: b.Registry,
		platformEvery: haPlatformEvery, snapshotEvery: haSnapshotEvery}
}

// stageWakeFiles opens this wake's files publisher on a manifest the HA
// restore already holds (hostfiles.OpenBaseline, no read) and keeps it for
// the wake's entry (openHostFiles). A restore that holds none stages
// nothing, and the entry's open reads the manifest. Nil FilesStore stages
// nothing either: the open then fails the wake.
func (b *ExecBackend) stageWakeFiles(rt registry.Route, base hostfiles.Baseline) {
	if b.FilesStore == nil {
		return
	}
	pub, err := hostfiles.OpenBaseline(b.FilesStore, b.filesPrefix(rt.Host), base)
	if err != nil {
		log.Printf("activator: %s: files: %v (the publisher reads the manifest again)", rt.Host, err)
		return
	}
	b.haWakes.setFiles(rt.Host, b.newHostFiles(rt, pub))
}

// filesBaselinePath is where a release keeps the manifest it committed
// last, beside its local record: <db>.release.files.json. It is its own
// file, not part of the record, so the record stays small whatever the
// manifest's size, and one that cannot be read costs a manifest read,
// never a keep.
func filesBaselinePath(p instancePaths) string { return p.dbPath + ".release.files.json" }

// maxBaselineBytes bounds the baseline file's read: it is on ground the
// tenant can write. A bigger manifest is read from the store instead.
const maxBaselineBytes = 32 << 20

// filesBaselineFile is the baseline file's form.
type filesBaselineFile struct {
	V    int    `json:"v"`
	ETag string `json:"etag"`
	Body []byte `json:"body"`
}

// writeFilesBaseline keeps base beside the release record, durably; with
// no manifest (base.Found false) it removes any earlier one.
func writeFilesBaseline(p instancePaths, base hostfiles.Baseline) error {
	path := filesBaselinePath(p)
	if !base.Found {
		return removeIfThere(filepath.Dir(path), filepath.Base(path))
	}
	body, err := json.Marshal(filesBaselineFile{V: 1, ETag: base.ETag, Body: base.Body})
	if err != nil {
		return err
	}
	return writeFileDurably(path, body)
}

// readFilesBaseline is the baseline a release kept: Found false when it
// kept none (the prefix held no manifest).
func readFilesBaseline(p instancePaths) (hostfiles.Baseline, error) {
	raw, err := readCappedFile(filesBaselinePath(p), maxBaselineBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return hostfiles.Baseline{}, nil
	}
	if err != nil {
		return hostfiles.Baseline{}, err
	}
	var f filesBaselineFile
	if err := json.Unmarshal(raw, &f); err != nil || f.V != 1 {
		return hostfiles.Baseline{}, fmt.Errorf("files baseline: not one this box wrote (%v)", err)
	}
	return hostfiles.Baseline{Found: true, Body: f.Body, ETag: f.ETag}, nil
}

// stageKeptFiles stages a kept wake's publisher on the manifest its
// release kept beside the local record (none: the prefix held no
// manifest), but only when that is the revision the marker names (gen,
// which carries the body's hash): the file is on ground the tenant can
// write, and the marker is not. Anything else stages nothing, and the
// entry's open reads the manifest (one GET); the keep stands either way.
func (b *ExecBackend) stageKeptFiles(rt registry.Route, gen string) {
	if b.FilesStore == nil {
		return
	}
	base, err := readFilesBaseline(b.pathsFor(rt))
	if err != nil {
		log.Printf("activator: %s: files: %v; the publisher reads the manifest again", rt.Host, err)
		return
	}
	pub, err := hostfiles.OpenBaseline(b.FilesStore, b.filesPrefix(rt.Host), base)
	if err != nil || pub.Gen() != gen {
		log.Printf("activator: %s: files: the kept manifest is not the marker's (%v); the publisher reads it again", rt.Host, err)
		return
	}
	b.haWakes.setFiles(rt.Host, b.newHostFiles(rt, pub))
}

// wakeFiles is the files publisher this wake's HA restore opened for the
// host, if it opened one: the one the entry will own, which a launch
// before the entry exists publishes through.
func (b *ExecBackend) wakeFiles(host string) (*hostFiles, bool) {
	return b.haWakes.files(host)
}

// openHostFiles is rt's files publisher for its entry: the one this
// wake's HA restore opened on the manifest it held (no request), else one
// opened by reading the manifest (one GET). The store is FilesStore, the
// one the HA restore reads (lease.NewFilesStore in production). Only an
// HA host in the nested layout has one.
func (b *ExecBackend) openHostFiles(ctx context.Context, rt registry.Route) (*hostFiles, error) {
	if b.FilesStore == nil {
		return nil, errors.New("no files store configured")
	}
	p := b.pathsFor(rt)
	if p.layout != LayoutNested {
		return nil, fmt.Errorf("the row's layout is %s, not nested", p.layout)
	}
	if f, ok := b.haWakes.takeFiles(rt.Host); ok {
		return f, nil
	}
	pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		return nil, err
	}
	return b.newHostFiles(rt, pub), nil
}

// Run publishes until ctx ends: the trio and the wake state every
// platformEvery when they changed, and the whole tree every snapshotEvery
// when its digest changed. A snapshot runs beside the platform passes,
// one at a time, and Run waits for it before it returns.
//
// Stated limit (P1a): a platform pass can still wait behind one app object
// upload the snapshot has in flight, since Publisher.Stage holds the
// publisher's lock across its PUT. The delay is bounded by that one
// upload, and the release's final publish is a complete pass, so a clean
// marker is unaffected. A follow-up separates the uploads. A failed pass is
// logged and retried at the next tick; a superseded manifest (another
// writer) stops Run, and Final then fails, so the release is not clean.
func (f *hostFiles) Run(ctx context.Context) {
	platform := time.NewTicker(f.platformEvery)
	defer platform.Stop()
	snapshot := time.NewTicker(f.snapshotEvery)
	defer snapshot.Stop()
	var snapDone chan error // the running snapshot's answer; nil when none runs
	defer func() {
		if snapDone != nil {
			<-snapDone
		}
	}()
	failing := ""
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case <-platform.C:
			err = f.PublishPlatformNow(ctx)
		case <-snapshot.C:
			if snapDone == nil {
				snapDone = make(chan error, 1)
				go func(done chan<- error) { done <- f.publishSnapshot(ctx) }(snapDone)
			}
			continue
		case err = <-snapDone:
			snapDone = nil
		}
		if ctx.Err() != nil || errors.Is(err, errFilesFinal) {
			return
		}
		if errors.Is(err, hostfiles.ErrSuperseded) {
			log.Printf("activator: %s: files: %v; publishing stops, and this release will not be clean", f.host, err)
			return
		}
		switch {
		case err != nil && err.Error() != failing:
			failing = err.Error()
			log.Printf("activator: %s: files publish failing, retrying: %v", f.host, err)
		case err == nil && failing != "":
			failing = ""
			log.Printf("activator: %s: files publish recovered", f.host)
		}
	}
}

// PublishPlatformNow publishes the trio, the env item and the wake state
// now, and commits if anything changed (nothing changed, no request).
func (f *hostFiles) PublishPlatformNow(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.final {
		return errFilesFinal
	}
	if _, _, err := f.syncFiles(ctx, trioOnly); err != nil {
		return err
	}
	if err := f.stageItemsLocked(ctx); err != nil {
		return err
	}
	_, err := f.pub.Commit(ctx)
	return err
}

// publishSnapshot is the snapshot pass: the tree but the trio, then the
// platform items, committed. It is skipped when the tree's metadata
// digest is the one the last complete, committed snapshot recorded (where
// the digest cannot be read, it always runs). A pass that was not
// complete (a file unreadable, replaced or torn, say) records nothing, so
// the next snapshot runs again even if no metadata changed. The tree is
// read without mu, so platform passes go on meanwhile.
func (f *hostFiles) publishSnapshot(ctx context.Context) error {
	f.snapMu.Lock()
	defer f.snapMu.Unlock()
	f.mu.Lock()
	final, last := f.final, f.lastDigest
	f.mu.Unlock()
	if final {
		return errFilesFinal
	}
	digest, derr := treeDigest(hostFilesDir(f.paths, f.host), f.paths.envFile)
	if derr == nil && digest != "" && digest == last {
		return nil
	}
	st, _, err := f.syncFiles(ctx, snapshotSkip)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.final {
		return errFilesFinal
	}
	if err := f.stageItemsLocked(ctx); err != nil {
		return err
	}
	if _, err := f.pub.Commit(ctx); err != nil {
		return err
	}
	if !st.Complete() {
		return fmt.Errorf("the snapshot was not complete (too large %q, not regular %q, unreadable %q, replaced %q, torn %q); the next one runs again",
			st.TooLarge, st.NotRegular, st.Unreadable, st.Retry, st.Torn)
	}
	if derr == nil {
		f.lastDigest = digest
	}
	return nil
}

// Final is the last publish: the whole tree and the platform items,
// committed. gen is the committed revision (Publisher.Gen), the marker's
// files_gen. complete holds only when the pass was complete
// (SyncStats.Complete), the platform items were read and the commit
// landed. A files directory that is absent is complete only while the
// manifest holds no file, since absence proves nothing about one it does.
// After Final no pass publishes.
func (f *hostFiles) Final(ctx context.Context) (gen string, complete bool, err error) {
	f.snapMu.Lock()
	defer f.snapMu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.final = true
	st, present, err := f.syncFiles(ctx, nil)
	if err != nil {
		return f.pub.Gen(), false, err
	}
	complete = st.Complete()
	if !present && len(f.pub.Paths()) > 0 {
		complete = false
		log.Printf("activator: %s: files: the files directory is gone while the manifest holds %d file(s); the release is not clean", f.host, len(f.pub.Paths()))
	}
	if !st.Complete() {
		log.Printf("activator: %s: files: the final publish is not complete (too large %q, not regular %q, unreadable %q, replaced %q, torn %q); the release is not clean",
			f.host, st.TooLarge, st.NotRegular, st.Unreadable, st.Retry, st.Torn)
	}
	if err := f.stageItemsLocked(ctx); err != nil {
		return f.pub.Gen(), false, err
	}
	if _, err := f.pub.Commit(ctx); err != nil {
		return f.pub.Gen(), false, err
	}
	return f.pub.Gen(), complete, nil
}

// baseline is the manifest the publisher last committed, as the release
// keeps it beside its local record (writeFilesBaseline).
func (f *hostFiles) baseline() hostfiles.Baseline { return f.pub.Baseline() }

// syncFiles syncs the files directory (skip as SyncDirAt takes it),
// opened beneath the instance directory without following a link: the
// directory is the tenant's to write. present is false when there is no
// files directory, and nothing is staged then.
func (f *hostFiles) syncFiles(ctx context.Context, skip func(string, bool) bool) (hostfiles.SyncStats, bool, error) {
	root, err := instancefs.OpenDirBeneath(f.paths.dataDir, f.host)
	if errors.Is(err, fs.ErrNotExist) {
		return hostfiles.SyncStats{}, false, nil
	}
	if err != nil {
		return hostfiles.SyncStats{}, false, fmt.Errorf("open the files directory: %w", err)
	}
	defer root.Close()
	st, err := syncFilesAt(ctx, f.pub, root, skip)
	return st, true, err
}

// stageItemsLocked stages the env item (<host>.env, read beneath its
// directory; absent, the item is deleted) and the wake state from the
// registry. f.mu is held.
func (f *hostFiles) stageItemsLocked(ctx context.Context) error {
	dir, name := filepath.Dir(f.paths.envFile), filepath.Base(f.paths.envFile)
	env, absent, err := instancefs.ReadBeneathLimitOrAbsent(dir, name, haEnvReadLimit)
	switch {
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("read %s: %w", name, err)
	case absent || err != nil:
		if err := f.pub.StagePlatformDelete(hostfiles.EnvItem); err != nil {
			return err
		}
	default:
		if err := f.pub.StagePlatform(ctx, hostfiles.EnvItem, env); err != nil {
			return err
		}
	}
	if f.reg == nil {
		return nil
	}
	ws, err := hostfiles.ExportWake(f.reg, f.host)
	if err != nil {
		return fmt.Errorf("wake state: %w", err)
	}
	return hostfiles.StageWake(ctx, f.pub, ws)
}

// haFilesOpener is the Backend capability doWake asks for an HA host's
// files publisher (ExecBackend's; SplitBackend dispatches it).
type haFilesOpener interface {
	openHostFiles(ctx context.Context, rt registry.Route) (*hostFiles, error)
}

// openEntryFiles opens and attaches e's files publisher, for a wake that
// replicates an HA lease. A backend that cannot open one fails the wake:
// an HA host never serves without its files published.
func (a *Service) openEntryFiles(ctx context.Context, e *actEntry, rt registry.Route) error {
	o, ok := a.backend.(haFilesOpener)
	if !ok {
		return errors.New("this backend cannot publish an HA host's files")
	}
	f, err := o.openHostFiles(ctx, rt)
	if err != nil {
		return err
	}
	a.mu.Lock()
	e.files = f
	a.mu.Unlock()
	return nil
}

// startFiles runs e's files publisher on the service's lifetime context
// until stopFiles. A second call, or an entry with no publisher, does
// nothing.
func (a *Service) startFiles(e *actEntry) {
	a.mu.Lock()
	f := e.files
	if f == nil || e.filesDone != nil {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(a.life())
	done := make(chan struct{})
	e.filesStop, e.filesDone = cancel, done
	a.mu.Unlock()
	go func() {
		defer close(done)
		f.Run(ctx)
	}()
}

// stopFiles cancels e's files publisher and waits until it has returned,
// so no pass of it runs after this. With none running it returns at once.
func (a *Service) stopFiles(e *actEntry) {
	a.mu.Lock()
	cancel, done := e.filesStop, e.filesDone
	a.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

// life is the service's lifetime context; Background for a Service not
// built by New.
func (a *Service) life() context.Context {
	if a.lifeCtx == nil {
		return context.Background()
	}
	return a.lifeCtx
}
