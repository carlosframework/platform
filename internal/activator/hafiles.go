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

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Region HA P1a, files publication (spec §8.2): while an HA host is awake
// its entry owns one publisher of the host's files, under its hibernate
// prefix's files/0/. The H6 trio (<host>.env, and instance.key and
// report.token at the root of the files directory) and the wake state
// publish within about a second of a change, on every plan; the app's
// files publish as a snapshot every files_snapshot_interval (snapshot only
// in P1a). At sleep the entry stops the publisher, joins it, and makes one
// final full publish (Final), whose completeness decides whether the
// release marker can say clean.
//
// The trio never leaves the box raw (durability 3a, #477): each goes as a
// sealed platform item (hostfiles.StageSealed), sealed to the box's own
// CARLOS_SECRETS_KEY and bound to the instance's account and app, and
// every tree pass skips whatever the classifier (pubclass) does not call
// App, so no pass publishes the trio as bytes. A box without the key
// publishes nothing.

const (
	// haPlatformEvery is the trio's and the wake state's cadence.
	haPlatformEvery = time.Second
	// haSnapshotEvery is files_snapshot_interval's default (spec §8.3):
	// a full publish of the app's files, when the tree changed.
	haSnapshotEvery = 15 * time.Minute
	// haEnvReadLimit bounds the env file read: it is tenant-writable.
	haEnvReadLimit = 1 << 20
)

// rawSecretEntries are the trio's raw entries an older box published at the
// files directory's root. The first sealed commit tombstones them in the
// manifest (DropRawSecrets); no object is deleted. Constant names only:
// DropRawSecrets tombstones whatever it is handed.
var rawSecretEntries = []string{"instance.key", "report.token"}

// syncFilesAt is the one sync of the files tree (a test seam).
var syncFilesAt = hostfiles.SyncDirAt

// The detector (durability 3a, Task 5). Rollback works as today, so a box
// rolled back to a release before 3a may publish a host's env raw again
// over a manifest a 3a box sealed. Every manifest this box already holds
// is looked at for that (hostfiles.RawAfterSealed): after each read it
// makes anyway (the HA open and restore, the kept wake's baseline, the
// escrow's bucket reads), on the held baseline before each commit, and on
// each escrowed host's held baseline in every sweep. It reads nothing:
// no request is added.

// rawSecretBook is the detector's memory, in two parts kept apart. last is
// an inspection cache only: the revision last looked at for each host, so
// a held baseline is decoded once per revision rather than once per pass.
// reported is the set of raw revisions already told, per host, and alone
// decides whether a report is made: a revision is told once per process
// however often, in whatever order and from however many goroutines it is
// seen again.
type rawSecretBook struct {
	mu       sync.Mutex
	last     map[string]int64
	reported map[string]map[int64]bool
}

// inspected reports whether host's revision seq is the one last looked
// at. It is a cache hint, never a reporting decision.
func (k *rawSecretBook) inspected(host string, seq int64) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	last, ok := k.last[host]
	return ok && last == seq
}

// look records seq as host's revision last looked at.
func (k *rawSecretBook) look(host string, seq int64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.last == nil {
		k.last = map[string]int64{}
	}
	k.last[host] = seq
}

// claim reports whether this caller is the one to tell host's raw
// revision seq: true exactly once per host and revision, decided under the
// lock, so concurrent observers of one revision make one report.
func (k *rawSecretBook) claim(host string, seq int64) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.reported[host][seq] {
		return false
	}
	if k.reported == nil {
		k.reported = map[string]map[int64]bool{}
	}
	if k.reported[host] == nil {
		k.reported[host] = map[int64]bool{}
	}
	k.reported[host][seq] = true
	return true
}

// noteRawSecrets tells OnRawSecret, once per host and raw revision, of m's
// raw secret items written after the cutover. It reads only m.
func (b *ExecBackend) noteRawSecrets(host string, m hostfiles.Manifest) {
	b.rawSeen.look(host, m.Seq)
	items := hostfiles.RawAfterSealed(m)
	if len(items) == 0 || !b.rawSeen.claim(host, m.Seq) {
		return
	}
	log.Printf("activator: %s: files: ALERT: the manifest at revision %d holds raw secret item(s) %q written after the host's secrets were sealed: a box on an older release published them", host, m.Seq, items)
	if b.OnRawSecret != nil {
		b.OnRawSecret(host, m.Seq, items)
	}
}

// noteRawBaseline is noteRawSecrets on the manifest pub holds: decoded
// only for a revision not looked at yet, so a held baseline costs a map
// lookup per pass.
func (b *ExecBackend) noteRawBaseline(host string, pub *hostfiles.Publisher) {
	if pub == nil || b.rawSeen.inspected(host, pub.Seq()) {
		return
	}
	m, err := baselineManifest(pub.Baseline())
	if err != nil {
		return // the publisher decoded it; this cannot fail, and a look is no gate
	}
	b.noteRawSecrets(host, m)
}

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
	// seal seals and opens the host's secrets (sealerFor); skip is the
	// classifier's verdict on the files directory: only what is App
	// publishes as bytes.
	seal        *hostfiles.ItemSealer
	stageEscrow func(context.Context, *hostfiles.Publisher, []escrowRead) error
	skip        func(rel string, isDir bool) bool
	// noteHeld is the detector's look at the manifest the publisher holds,
	// made before every pass stages anything (stageItemsLocked). Nil: none.
	noteHeld func(*hostfiles.Publisher)

	platformEvery, snapshotEvery time.Duration

	snapMu     sync.Mutex
	mu         sync.Mutex
	lastDigest string // the tree digest of the last complete, committed full publish
	refreshes  uint64 // detects stages discarded while a snapshot walked without mu
	final      bool   // Final has run: no pass publishes again
}

// errFilesFinal refuses a pass after Final: the release marker is the
// last write, so nothing publishes once the final publish has been made.
var errFilesFinal = errors.New("the host's files were published for the last time")

// sealerFor is the sealer of rt's secrets: bound to the route's account
// and app, under the box's own keys (EscrowKeys). No P-256 key, or a route
// the binding refuses, is an error, and nothing of the host publishes.
func (b *ExecBackend) sealerFor(rt registry.Route) (*hostfiles.ItemSealer, error) {
	if b.EscrowKeys.P256() == nil {
		return nil, errors.New("this box has no CARLOS_SECRETS_KEY to seal the host's secrets with; HA publication refuses")
	}
	return hostfiles.NewItemSealer(b.EscrowKeys, appconfig.Binding{Account: release.RouteAccount(rt), App: rt.App}, rt.Host)
}

// newHostFiles is rt's publisher over pub.
func (b *ExecBackend) newHostFiles(rt registry.Route, pub *hostfiles.Publisher) (*hostFiles, error) {
	seal, err := b.sealerFor(rt)
	if err != nil {
		return nil, err
	}
	host := rt.Host
	return &hostFiles{pub: pub, paths: b.pathsFor(rt), host: host, reg: b.Registry,
		seal: seal, skip: pubclass.FilesDirSkip(pubclass.Nested, host),
		stageEscrow: func(ctx context.Context, pub *hostfiles.Publisher, reads []escrowRead) error {
			return b.stageEscrowReads(ctx, rt, b.pathsFor(rt), pub, seal, reads)
		},
		noteHeld:      func(p *hostfiles.Publisher) { b.noteRawBaseline(host, p) },
		platformEvery: haPlatformEvery, snapshotEvery: haSnapshotEvery}, nil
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
	b.noteRawBaseline(rt.Host, pub)
	f, err := b.newHostFiles(rt, pub)
	if err != nil {
		log.Printf("activator: %s: files: %v", rt.Host, err)
		return
	}
	b.haWakes.setFiles(rt.Host, f)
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
	b.noteRawBaseline(rt.Host, pub)
	f, err := b.newHostFiles(rt, pub)
	if err != nil {
		log.Printf("activator: %s: files: %v", rt.Host, err)
		return
	}
	b.haWakes.setFiles(rt.Host, f)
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
	if rt.IsDemo() {
		return nil, errDemoData
	}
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
	// The sealer first: a box that cannot seal reads nothing either.
	if _, err := b.sealerFor(rt); err != nil {
		return nil, err
	}
	pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		return nil, err
	}
	b.noteRawBaseline(rt.Host, pub)
	return b.newHostFiles(rt, pub)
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

// PublishPlatformNow publishes the sealed trio and the wake state now, and
// commits if anything changed (nothing changed, no request). It syncs no
// tree.
func (f *hostFiles) PublishPlatformNow(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.final {
		return errFilesFinal
	}
	if err := f.stageItemsLocked(ctx); err != nil {
		return err
	}
	_, err := f.pub.Commit(ctx)
	return err
}

// publishSnapshot is the snapshot pass: the tree as the classifier admits
// it (f.skip), then the platform items, committed. It is skipped when the
// tree's metadata digest is the one the last complete, committed snapshot
// recorded (where the digest cannot be read, it always runs). A pass that
// was not complete (a file unreadable, replaced or torn, say) records
// nothing, so the next snapshot runs again even if no metadata changed.
// The tree is read without mu, so platform passes go on meanwhile.
func (f *hostFiles) publishSnapshot(ctx context.Context) error {
	f.snapMu.Lock()
	defer f.snapMu.Unlock()
	f.mu.Lock()
	// Refresh before the tree walk: refreshing after it would discard app
	// stages while incorrectly marking the snapshot complete.
	if !f.final {
		if err := f.refreshLocked(ctx); err != nil {
			f.mu.Unlock()
			return err
		}
	}
	final, last, refreshes := f.final, f.lastDigest, f.refreshes
	f.mu.Unlock()
	if final {
		return errFilesFinal
	}
	digest, derr := treeDigest(hostFilesDir(f.paths, f.host), f.paths.envFile)
	if derr == nil && digest != "" && digest == last {
		return nil
	}
	st, _, err := f.syncFiles(ctx)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.final {
		return errFilesFinal
	}
	// A platform commit can fail while the tree is walking. Retry the whole
	// snapshot on the next pass, rather than refresh away its app stages.
	if err := f.pub.RefreshRequired(); err != nil {
		return err
	}
	if f.refreshes != refreshes {
		return errors.New("files publisher refreshed during the snapshot; retry the whole tree")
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

// Final is the last publish: the tree as the classifier admits it
// (f.skip, so never the trio raw) and the platform items, committed. gen
// is the committed revision (Publisher.Gen), the marker's files_gen.
// complete holds only when the pass was complete (SyncStats.Complete),
// the platform items were read and the commit landed. A files directory that is absent is complete only while the
// manifest holds no file, since absence proves nothing about one it does.
// After Final no pass publishes.
func (f *hostFiles) Final(ctx context.Context) (gen string, complete bool, err error) {
	f.snapMu.Lock()
	defer f.snapMu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.final = true
	if err := f.refreshLocked(ctx); err != nil {
		return f.pub.Gen(), false, err
	}
	st, present, err := f.syncFiles(ctx)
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

// refreshLocked drops the cached tree digest with uncertain stages. The
// shared escrow gate will validate the local trio against the fresh baseline.
func (f *hostFiles) refreshLocked(ctx context.Context) error {
	if f.pub.RefreshRequired() == nil {
		return nil
	}
	f.lastDigest = ""
	if err := f.pub.Refresh(ctx); err != nil {
		return fmt.Errorf("%w: refresh files publisher: %w", errEscrowUnreadable, err)
	}
	f.refreshes++
	return nil
}

// baseline is the manifest the publisher last committed, as the release
// keeps it beside its local record (writeFilesBaseline).
func (f *hostFiles) baseline() hostfiles.Baseline { return f.pub.Baseline() }

// syncFiles syncs the files directory with f.skip, the classifier's, so
// no caller can hand it another: only App paths publish, and a path it
// skips (the trio among them) is left as the manifest has it. The
// directory is opened beneath the instance directory without following a
// link: it is the tenant's to write. present is false when there is no
// files directory, and nothing is staged then.
func (f *hostFiles) syncFiles(ctx context.Context) (hostfiles.SyncStats, bool, error) {
	root, err := instancefs.OpenDirBeneath(f.paths.dataDir, f.host)
	if errors.Is(err, fs.ErrNotExist) {
		return hostfiles.SyncStats{}, false, nil
	}
	if err != nil {
		return hostfiles.SyncStats{}, false, fmt.Errorf("open the files directory: %w", err)
	}
	defer root.Close()
	st, err := syncFilesAt(ctx, f.pub, root, f.skip)
	return st, true, err
}

// UnsealableSecrets is which of host's sealed trio a publish could not read,
// by the open and the limit stageItemsLocked reads with: a link, something
// that is not a file, one the box can't read, or one too large. An absent
// one is fine. It opens each and looks at its size, and reads nothing.
func UnsealableSecrets(dataDir, host string) []string {
	var out []string
	for _, r := range pubclass.SealedRels(pubclass.Nested, host) {
		f, absent, err := instancefs.OpenBeneathOrAbsent(dataDir, filepath.FromSlash(r.Rel()))
		if absent || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			out = append(out, r.Rel())
			continue
		}
		info, err := f.Stat()
		f.Close()
		if err != nil || info.Size() > haEnvReadLimit {
			out = append(out, r.Rel())
		}
	}
	return out
}

// stageItemsLocked shows the detector the manifest the publisher holds
// (noteHeld), then stages each of the trio sealed (pubclass.SealedRels:
// <host>.env, <host>/instance.key, <host>/report.token, each read beneath
// the instance directory with no link followed; absent, its sealed item is
// deleted), then drops any raw secret an older box published (the raw env
// item and the raw trio entries, in the manifest only), then the wake
// state from the registry. f.mu is held.
func (f *hostFiles) stageItemsLocked(ctx context.Context) error {
	if err := f.refreshLocked(ctx); err != nil {
		return err
	}
	// The held baseline first: once the pass stages, DropRawSecrets has
	// removed what the detector looks for.
	if f.noteHeld != nil {
		f.noteHeld(f.pub)
	}
	var reads []escrowRead
	for _, r := range pubclass.SealedRels(pubclass.Nested, f.host) {
		rel := filepath.FromSlash(r.Rel())
		plain, absent, err := instancefs.ReadBeneathLimitOrAbsent(f.paths.dataDir, rel, haEnvReadLimit)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read %s: %w", r.Rel(), err)
		}
		reads = append(reads, escrowRead{rel: r, plain: plain, stage: !absent && err == nil})
	}
	if err := f.stageEscrow(ctx, f.pub, reads); err != nil {
		return err
	}
	for _, r := range reads {
		if !r.stage {
			if err := f.pub.StagePlatformDelete(r.rel.Item()); err != nil {
				return err
			}
		}
	}
	// Staged after the sealed items, so the commit that drops a raw
	// secret is the one that carries its sealed form.
	if err := f.pub.DropRawSecrets(rawSecretEntries); err != nil {
		return err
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
