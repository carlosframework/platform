package activator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Durability 3a, the escrow of every other activator host (spec §5.4, plan
// 3a choices 5 to 9 and 12). A host that is not HA publishes its env file
// and the trio (<host>.env, <host>/instance.key, <host>/report.token) as
// sealed platform items of its files manifest, the same items an HA host
// publishes, so a box that has lost them puts the sealed copy back instead
// of minting new secrets.
//
//   - Eligible is not ready. A host is eligible from its row and the box's
//     layout facts alone (escrowEligible). Readiness splits three ways
//     (escrowModeOf, the controller's ruling of 2026-10-31). With a files
//     store and a sealing key, everything below. With a files store and no
//     key, the bucket is read: an escrow there (any sealed item) means no
//     restore, no mint and no first launch; none there, and the host
//     launches and mints as before 3a, with nothing published. With no
//     files store, as before 3a. An eligible host's scheduled ticks only
//     read, in every case.
//   - Authority is the host's instance lease (fix round 1, P1-1 and P1-2):
//     a box publishes a host's escrow, at a launch or in the sweep, and
//     mints its secrets, only while it holds that lease, the one its wake
//     acquired (Acquire records it). A box that does not serve the host
//     never replaces its escrow with its own local bytes.
//   - The ledger (<data>/.escrow/<host>.json, the last committed manifest)
//     is a publication baseline, never recovery or mint evidence. What this
//     process knows the bucket holds for a host has one source,
//     escrowState.known, fed only by learnBucket: a manifest this process
//     read from the bucket, or one a commit of this process actually
//     wrote. A ledger opened as a baseline, a no-op commit on it, a stage
//     never feed it (escrow_known_guard_test.go holds every writer to
//     this; fix round 4). A trio file absent here is looked for in the
//     bucket unless that source holds the host's manifest without it (the
//     first such decision after a start reads once; P2-6). A missing env
//     file, and a mint, always read the bucket; one launch's preparation
//     shares that one read (escrowPrep).
//   - A read of an escrowed host's manifest or sealed env that fails
//     refuses the launch (errEscrowUnreadable, fix round 4); the launch
//     never goes on as if the bucket had answered. The trio is held to the
//     escrow before any such read, by digest alone.
//   - An escrowed instance.key or report.token, and each escrowed variable
//     the activator mints into the env (CARLOS_ADMIN_TOKEN,
//     CARLOS_INSTANCE_KEY), is write-once: a local copy that differs from
//     the escrow (a fresh mint, a stale file, after a restart or not) stops
//     the launch with an alert, every time it is found, and a conflict
//     marker (<data>/.escrow/<host>.conflict), when it can be written,
//     refuses every later launch until an operator removes it. Every other
//     env line stays editable.
//   - A launch reads the env once (captureLaunchEnv), publishes and
//     acknowledges exactly those bytes, and launches with the env parsed
//     from them.
//   - Absence never deletes an escrow: a missing file is restored, never
//     published as gone.
//   - A failed escrow write holds a host's first launch only.

// ErrEscrowNotReady refuses a restore, a mint and a first launch of an
// eligible host on a box that cannot read or write its sealed copy, and of
// one whose escrow does not open with this box's key.
var ErrEscrowNotReady = errors.New("activator: this box cannot read or write the instance's sealed copy (no files store or no CARLOS_SECRETS_KEY)")

// errEscrowUnreadable is a failure to read an escrowed host's manifest or
// sealed env from the bucket (a fetch, an envelope that does not open, a
// manifest that does not parse). For an escrowed host it refuses the
// launch (fix round 4): the launch never goes on as if the read had
// answered.
var errEscrowUnreadable = errors.New("activator: the host's escrow in the bucket could not be read")

// errEscrowNoLease refuses an escrow publication or a mint on a box that
// does not hold the host's instance lease.
var errEscrowNoLease = errors.New("activator: this box does not hold the host's lease, so it neither escrows nor mints the host's secrets")

// EscrowEvery is the sweep's period: a change to an escrowed file is
// escrowed within this, plus the sweep's own time.
const EscrowEvery = 30 * time.Second

const (
	// escrowSweepCap is the most hosts one sweep publishes; the rest are
	// deferred and come first in the next sweep.
	escrowSweepCap = 256
	// escrowSweepWorkers is how many publishes a sweep runs at once.
	escrowSweepWorkers = 8
)

// escrowHooks are test seams, nil in production: afterCapture runs once a
// launch has captured its env and before it publishes it; afterReread once
// a superseded publish has read the bucket again, before it publishes
// again.
var escrowHooks struct {
	afterCapture func(host string)
	afterReread  func(host string)
	beforeCommit func(host string)
}

// writeEscrowLedger keeps base as host's ledger (a test seam).
var writeEscrowLedger = writeEscrowLedgerFile

// removeEscrowLedger removes host's ledger (a test seam).
var removeEscrowLedger = func(dataDir, host string) error {
	return removeIfThere(filepath.Join(dataDir, ".escrow"), host+".json")
}

// writeEscrowMarker persists host's conflict marker (a test seam).
var writeEscrowMarker = func(dataDir, host string, body []byte) error {
	if _, err := instancefs.EnsureDirBeneath(dataDir, ".escrow", 0o700); err != nil {
		return err
	}
	return writeFileDurably(escrowConflictPath(dataDir, host), body)
}

// EscrowSweepReport is one sweep's outcome: hosts whose publish committed,
// hosts with nothing to publish, hosts left for the next sweep by the cap,
// and hosts whose publish failed, sorted.
type EscrowSweepReport struct {
	Published, Unchanged, Deferred int
	Failing                        []string
}

// statStamp is what decides "unchanged" for one escrowed file without
// reading it: absent, or its size, mtime, ctime and inode.
type statStamp struct {
	absent             bool
	size, mtime, ctime int64
	ino                uint64
}

// escrowPrep is one launch's preparation's read of the bucket: the
// restore, both producers' mint decisions and the launch share it, so a
// first preparation costs one manifest GET. ensureAdminTokenFor begins
// one, escrowedLaunchEnv ends it, and a new launch always begins its own.
type escrowPrep struct {
	at    time.Time
	read  bool
	m     hostfiles.Manifest
	found bool
}

// escrowState is one host's escrow on this box. op serializes the host's
// operations on its publisher. Every other field is read and written under
// escrowBook.mu.
type escrowState struct {
	op sync.Mutex

	pub  *hostfiles.Publisher
	seal *hostfiles.ItemSealer
	// stamps is each escrowed file's stamp as the publisher last staged it,
	// by item; an item without one is read by the next publish.
	stamps map[string]statStamp
	// ledgerUntrusted: a commit's ledger write failed and the stale ledger
	// could not be removed either, so this process never reads it: it reads
	// the bucket for the host instead.
	ledgerUntrusted bool
	// fromBucket: the next open reads the bucket, never the ledger (the
	// ledger could not be written after a commit).
	fromBucket bool
	// known is the host's manifest as this process last saw it in the
	// bucket: its own read, or a commit of its own that wrote. Nil until
	// then. Only learnBucket sets it (escrow_known_guard_test.go), and only
	// it, never the ledger, decides that an escrowed trio file absent here
	// need not be looked for: ledger absence is never trusted across a
	// process boundary (fix rounds 3 and 4).
	known *hostfiles.Manifest
	// prep is the preparation in progress, nil between launches.
	prep *escrowPrep
	// offLogged: this process has said once that escrow is off for the
	// host (escrowOff).
	offLogged bool
	// absence: a stateless host's escrow records, as of this process's
	// last publish under authority, which trio files are absent here
	// (escrowAbsentItem; #511 drill 1, R21b). Until it does, the sweep
	// publishes the host even with no file changed, so an escrow an older
	// build wrote is upgraded by its coordinator's next sweep or launch.
	absence bool
}

// escrowBook is the backend's escrow state: one escrowState per host, the
// instance leases this backend's Acquire handed out, and the sweep's
// round-robin cursor, under one mutex.
type escrowBook struct {
	mu     sync.Mutex
	hosts  map[string]*escrowState
	leases map[string]*execLease
	cursor string
	// capOverride replaces escrowSweepCap when set (tests only).
	capOverride int
}

func (k *escrowBook) state(host string) *escrowState {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.hosts == nil {
		k.hosts = map[string]*escrowState{}
	}
	st := k.hosts[host]
	if st == nil {
		st = &escrowState{}
		k.hosts[host] = st
	}
	return st
}

func (k *escrowBook) with(f func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	f()
}

// install makes pub the host's publisher, with no stamps: every file is
// read by the next publish.
func (k *escrowBook) install(st *escrowState, pub *hostfiles.Publisher, seal *hostfiles.ItemSealer) {
	k.with(func() { st.pub, st.seal, st.stamps, st.fromBucket = pub, seal, nil, false })
}

// drop forgets st's publisher and stamps; the host's next operation opens
// from the bucket.
func (k *escrowBook) drop(st *escrowState) {
	k.with(func() {
		st.pub, st.stamps, st.fromBucket = nil, nil, true
		st.known = nil
		st.prep = nil
	})
}

func (k *escrowBook) sweepCap() int {
	if k.capOverride > 0 {
		return k.capOverride
	}
	return escrowSweepCap
}

// noteLease records the instance lease Acquire handed out for host; the
// latest one is the one that counts.
func (k *escrowBook) noteLease(host string, l *execLease) {
	k.with(func() {
		if k.leases == nil {
			k.leases = map[string]*execLease{}
		}
		k.leases[host] = l
	})
}

// holdsLease reports whether this box holds host's instance lease now: the
// last one its Acquire handed out is neither released, lost nor past its
// safety deadline, asked of whichever handle owns it (execLease.heldNow,
// the lease's own state; no request).
func (b *ExecBackend) holdsLease(host string) bool {
	var l *execLease
	b.escrow.with(func() { l = b.escrow.leases[host] })
	return l != nil && l.heldNow()
}

// beginPrep starts a launch's preparation for host: the reads it makes are
// shared until endPrep or the next beginPrep.
func (b *ExecBackend) beginPrep(host string) {
	st := b.escrow.state(host)
	b.escrow.with(func() { st.prep = &escrowPrep{at: time.Now()} })
}

func (b *ExecBackend) endPrep(host string) {
	st := b.escrow.state(host)
	b.escrow.with(func() { st.prep = nil })
}

// prepRead is the manifest the preparation in progress has read, ok false
// when none has been read or none is in progress. A preparation older than
// haSecretsBudget, one a launch abandoned, shares nothing.
func (b *ExecBackend) prepRead(host string) (m hostfiles.Manifest, found, ok bool) {
	st := b.escrow.state(host)
	b.escrow.with(func() {
		p := st.prep
		if p != nil && p.read && time.Since(p.at) < haSecretsBudget {
			m, found, ok = p.m, p.found, true
		}
	})
	return m, found, ok
}

// notePrepRead keeps m, a manifest just read from the bucket, as the
// preparation's read.
func (b *ExecBackend) notePrepRead(st *escrowState, m hostfiles.Manifest, found bool) {
	b.escrow.with(func() {
		if st.prep != nil {
			st.prep.read, st.prep.m, st.prep.found = true, m, found
		}
	})
}

// learnBucket keeps m as what this process knows the bucket holds for
// st's host (escrowState.known). It is the one writer of that knowledge,
// and it is called from exactly two kinds of place: after a read of the
// host's manifest from the bucket in this process (bucketManifest,
// openEscrowLocked's open from the bucket, escrowReread), and after a
// commit of this process that actually wrote (publishEscrowLocked). A
// ledger opened as a baseline, a commit that wrote nothing and a stage
// never reach it: escrow_known_guard_test.go holds the package to that.
func (b *ExecBackend) learnBucket(st *escrowState, m hostfiles.Manifest) {
	b.escrow.with(func() { st.known = &m })
}

// bucketManifest is rt's files manifest as the bucket holds it: the
// preparation's read when there is one and fresh is false, else one GET.
// With a sealing key the read opens the host's publisher on it
// (hostfiles.Open), so the launch's publish continues from it with no
// second read; without one it is a plain load. A read that fails is
// errEscrowUnreadable.
func (b *ExecBackend) bucketManifest(ctx context.Context, rt registry.Route, fresh bool) (hostfiles.Manifest, bool, error) {
	if !fresh {
		if m, found, ok := b.prepRead(rt.Host); ok {
			return m, found, nil
		}
	}
	prefix := b.filesPrefix(rt.Host)
	st := b.escrow.state(rt.Host)
	var (
		m     hostfiles.Manifest
		found bool
	)
	if seal, err := b.sealerFor(rt); err == nil {
		st.op.Lock()
		pub, err := hostfiles.Open(ctx, b.FilesStore, prefix)
		if err != nil {
			st.op.Unlock()
			return m, false, fmt.Errorf("%w: %w", errEscrowUnreadable, err)
		}
		b.escrow.install(st, pub, seal)
		st.op.Unlock()
		base := pub.Baseline()
		if m, err = baselineManifest(base); err != nil {
			return m, false, fmt.Errorf("%w: %w", errEscrowUnreadable, err)
		}
		found = base.Found
	} else {
		var err error
		if m, found, err = hostfiles.Load(ctx, b.FilesStore, prefix); err != nil {
			return m, false, fmt.Errorf("%w: %w", errEscrowUnreadable, err)
		}
	}
	b.learnBucket(st, m)
	b.noteRawSecrets(rt.Host, m)
	b.notePrepRead(st, m, found)
	return m, found, nil
}

// pubLayout is the classifier's layout for l: only flat and nested rows
// are escrowed.
func pubLayout(l Layout) (pubclass.Layout, bool) {
	switch l {
	case LayoutFlat:
		return pubclass.Flat, true
	case LayoutNested:
		return pubclass.Nested, true
	}
	return 0, false
}

// escrowEligible reports whether rt's secrets are escrowed, from the row
// and the box's layout facts alone (plan 3a choice 5): an exec or rootfs
// instance the activator launches here, on the flat or nested layout, not
// HA, not a replica, not a sidecar, not held, not unit-backed, under this
// box's hibernate prefix, with a host and app a sealer can bind. An HA host
// whose row does not say so is the caller's to rule out first (haHostNow).
func (b *ExecBackend) escrowEligible(rt registry.Route) bool {
	return b.escrowEligibleAt(rt, b.pathsFor(rt).layout)
}

func (b *ExecBackend) escrowEligibleAt(rt registry.Route, l Layout) bool {
	if rt.IsDemo() || b.Cfg.Bucket == "" || !ActivatorManaged(rt) || rt.Unit != "" || rt.IsSidecar() ||
		rt.HA || rt.Replica || rt.HoldOp != "" || registry.IsHold(rt.Status) ||
		!controlname.ValidHostShape(rt.Host) || !release.ValidApp(rt.App) {
		return false
	}
	_, ok := pubLayout(l)
	return ok
}

// escrowMode is how far this box can take an eligible host's escrow
// (the controller's readiness ruling, 2026-10-31).
type escrowMode uint8

const (
	// escrowOn: a files store and a usable sealing key. Everything as the
	// escrow is built.
	escrowOn escrowMode = iota
	// escrowNoKey: a files store and no usable sealing key. The bucket is
	// read: an escrow there refuses restore, mint and a first launch (a
	// rebuilt box with an escrow and no key, P1-1); none there, and the host
	// launches and mints as before 3a, with nothing published.
	escrowNoKey
	// escrowNoStore: no files store, so no bucket to ask: the host
	// launches and mints as before 3a.
	escrowNoStore
)

// escrowModeOf is this box's escrow mode for rt.
func (b *ExecBackend) escrowModeOf(rt registry.Route) escrowMode {
	switch {
	case b.FilesStore == nil:
		return escrowNoStore
	case b.escrowReady(rt) != nil:
		return escrowNoKey
	}
	return escrowOn
}

// escrowOff says once per host per process that escrow is off for it, and
// why.
func (b *ExecBackend) escrowOff(rt registry.Route, why string) {
	st := b.escrow.state(rt.Host)
	said := true
	b.escrow.with(func() { said, st.offLogged = st.offLogged, true })
	if !said {
		log.Printf("activator: %s: escrow is off: %s; the host launches and mints as before, and nothing of it is published", rt.Host, why)
	}
}

const (
	whyNoStore = "this box has no files store"
	whyNoKey   = "this box has no CARLOS_SECRETS_KEY to seal with, and the bucket holds no escrow for the host"
)

// manifestEscrowed reports whether m holds an escrow: any sealed item, or
// the cutover marker the first sealed commit leaves.
func manifestEscrowed(m hostfiles.Manifest) bool {
	for _, e := range m.Platform {
		if e.Sealed != "" {
			return true
		}
	}
	_, ok := m.Platform[hostfiles.CutoverItem]
	return ok
}

// escrowKeylessRefusal is the refusal on a box with no sealing key whose
// bucket holds an escrow for the host.
func escrowKeylessRefusal(err error) error {
	return fmt.Errorf("%w: the bucket holds an escrow for the host and this box has no key to open it", err)
}

// keylessEscrowed answers, on a box with a files store and no sealing key,
// whether the bucket holds an escrow for rt: the preparation's read, or
// one GET when fresh or when there is none.
func (b *ExecBackend) keylessEscrowed(ctx context.Context, rt registry.Route, fresh bool) (bool, error) {
	m, found, err := b.bucketManifest(ctx, rt, fresh)
	if err != nil {
		return false, err
	}
	return found && manifestEscrowed(m), nil
}

// escrowReady is nil when this box can read and write rt's sealed copy: a
// files store, a key, and a sealer for the row. Anything else wraps
// ErrEscrowNotReady.
func (b *ExecBackend) escrowReady(rt registry.Route) error {
	if b.FilesStore == nil || b.EscrowKeys.P256() == nil {
		return ErrEscrowNotReady
	}
	if _, err := b.sealerFor(rt); err != nil {
		return fmt.Errorf("%w: %v", ErrEscrowNotReady, err)
	}
	return nil
}

// escrowLedgerPath is host's ledger: <dataDir>/.escrow/<host>.json, in a
// directory of mode 0700, the file 0600.
func escrowLedgerPath(dataDir, host string) string {
	return filepath.Join(dataDir, ".escrow", host+".json")
}

// escrowConflictPath is host's conflict marker, beside its ledger.
func escrowConflictPath(dataDir, host string) string {
	return filepath.Join(dataDir, ".escrow", host+".conflict")
}

// escrowConflict is the refusal while host's conflict marker exists: nil
// when there is none.
func (b *ExecBackend) escrowConflict(host string) error {
	path := escrowConflictPath(b.DataDir, host)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return newEscrowAlert("ALERT: %s: escrow: the host's local secrets differ from its escrow in the bucket; every launch of the host on this box is refused until an operator settles them against the escrow and removes %s", host, path)
}

// escrowAlert is an escrow refusal an operator has to act on. Its text is
// unchanged, "ALERT: " first (operators and tests read it), but callers
// recognise one by type with isEscrowAlert, never by that prefix: an alert
// errors.Join puts second (stageEscrowReads joins a SealedOpenError ahead of
// one), or one wrapped with context, does not start with it.
type escrowAlert struct{ msg string }

func (e *escrowAlert) Error() string { return e.msg }

// newEscrowAlert formats an escrowAlert exactly as fmt.Errorf would.
func newEscrowAlert(format string, args ...any) error {
	return &escrowAlert{msg: fmt.Sprintf(format, args...)}
}

// isEscrowAlert reports whether err is, wraps or joins an escrowAlert.
func isEscrowAlert(err error) bool {
	var a *escrowAlert
	return errors.As(err, &a)
}

// writeEscrowConflict persists host's conflict marker, durably.
func (b *ExecBackend) writeEscrowConflict(host string, names []string) error {
	body := fmt.Sprintf("host %s\nvariables %s\nat %s\n", host, strings.Join(names, " "), time.Now().UTC().Format(time.RFC3339))
	return writeEscrowMarker(b.DataDir, host, []byte(body))
}

// writeEscrowLedgerFile keeps base, the manifest just committed, as host's
// ledger, durably.
func writeEscrowLedgerFile(dataDir, host string, base hostfiles.Baseline) error {
	if !base.Found {
		return errors.New("no manifest to keep")
	}
	if _, err := instancefs.EnsureDirBeneath(dataDir, ".escrow", 0o700); err != nil {
		return err
	}
	body, err := json.Marshal(filesBaselineFile{V: 1, ETag: base.ETag, Body: base.Body})
	if err != nil {
		return err
	}
	return writeFileDurably(escrowLedgerPath(dataDir, host), body)
}

// readEscrowLedger is host's ledger; ok is false when there is none or it
// cannot be read, and the caller reads the bucket instead.
func readEscrowLedger(dataDir, host string) (hostfiles.Baseline, bool) {
	raw, err := readCappedFile(escrowLedgerPath(dataDir, host), maxBaselineBytes)
	if err != nil {
		return hostfiles.Baseline{}, false
	}
	var f filesBaselineFile
	if err := json.Unmarshal(raw, &f); err != nil || f.V != 1 || f.ETag == "" || len(f.Body) == 0 {
		return hostfiles.Baseline{}, false
	}
	return hostfiles.Baseline{Found: true, Body: f.Body, ETag: f.ETag}, true
}

// baselineManifest is base's manifest, empty when there is none.
func baselineManifest(base hostfiles.Baseline) (hostfiles.Manifest, error) {
	m := hostfiles.Manifest{V: hostfiles.ManifestVersion, Entries: map[string]hostfiles.Entry{}, Platform: map[string]hostfiles.Entry{}}
	if !base.Found {
		return m, nil
	}
	if err := json.Unmarshal(base.Body, &m); err != nil {
		return m, fmt.Errorf("the files manifest: %w", err)
	}
	if m.Platform == nil {
		m.Platform = map[string]hostfiles.Entry{}
	}
	return m, nil
}

// escrowedIn reports whether base holds a sealed env item.
func escrowedIn(base hostfiles.Baseline) bool {
	m, err := baselineManifest(base)
	if err != nil {
		return false
	}
	_, ok := m.Platform[hostfiles.SealedEnvItem]
	return ok
}

// ledgerFor is host's ledger as this process may use it: none while it is
// untrusted (a commit's ledger write and the stale ledger's removal both
// failed).
func (b *ExecBackend) ledgerFor(host string) (hostfiles.Baseline, bool) {
	st := b.escrow.state(host)
	untrusted := false
	b.escrow.with(func() { untrusted = st.ledgerUntrusted })
	if untrusted {
		return hostfiles.Baseline{}, false
	}
	return readEscrowLedger(b.DataDir, host)
}

// ledgerEscrowed reports whether host's ledger holds a sealed env item:
// this box has escrowed the host before. It decides only that a launch
// may go ahead without a fresh escrow write, never a restore or a mint.
func (b *ExecBackend) ledgerEscrowed(host string) bool {
	base, ok := b.ledgerFor(host)
	return ok && escrowedIn(base)
}

// escrowStampRacy is how recent a file's change may be for its stamp not
// to be trusted: a file changed again within one timestamp tick of the
// read, at the same size, would keep the stamp the read took. A stamp
// that recent is not kept, so the next sweep reads the file again (a local
// read; the keyed digest makes an unchanged one cost no request).
const escrowStampRacy = 2 * time.Second

// readStamped opens rel beneath dir with no link followed and without
// blocking on a FIFO (the open ReadBeneathLimitOrAbsent makes), and
// stamps it. It reads the bytes, at most haEnvReadLimit, only when the
// stamp is not prev. absent is decided beneath the one descriptor. keep is
// false for a stamp too recent to trust (escrowStampRacy).
func readStamped(dir, rel string, prev *statStamp) (st statStamp, body []byte, unchanged, keep bool, err error) {
	now := time.Now()
	f, absent, err := instancefs.OpenBeneathOrAbsent(dir, rel)
	if err != nil {
		return statStamp{}, nil, false, false, err
	}
	if absent {
		st = statStamp{absent: true}
		return st, nil, prev != nil && *prev == st, true, nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return statStamp{}, nil, false, false, err
	}
	st = stampOf(fi)
	if prev != nil && *prev == st {
		return st, nil, true, true, nil
	}
	cutoff := now.Add(-escrowStampRacy).UnixNano()
	keep = st.mtime < cutoff && st.ctime < cutoff
	if fi.Size() > haEnvReadLimit {
		return statStamp{}, nil, false, false, fmt.Errorf("%w: %s over %d bytes", instancefs.ErrTooLarge, filepath.Join(dir, rel), haEnvReadLimit)
	}
	body, err = io.ReadAll(io.LimitReader(f, haEnvReadLimit+1))
	if err != nil {
		return statStamp{}, nil, false, false, err
	}
	if len(body) > haEnvReadLimit {
		return statStamp{}, nil, false, false, fmt.Errorf("%w: %s over %d bytes", instancefs.ErrTooLarge, filepath.Join(dir, rel), haEnvReadLimit)
	}
	return st, body, false, keep, nil
}

// openEscrowLocked is st's publisher, opened when it has none: from the
// ledger (no read), else from the bucket (one GET). st.op is held.
func (b *ExecBackend) openEscrowLocked(ctx context.Context, rt registry.Route, st *escrowState) (*hostfiles.Publisher, *hostfiles.ItemSealer, error) {
	var (
		pub        *hostfiles.Publisher
		seal       *hostfiles.ItemSealer
		fromBucket bool
	)
	b.escrow.with(func() { pub, seal, fromBucket = st.pub, st.seal, st.fromBucket })
	if pub != nil && seal != nil {
		return pub, seal, nil
	}
	seal, err := b.sealerFor(rt)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrEscrowNotReady, err)
	}
	prefix := b.filesPrefix(rt.Host)
	if !fromBucket {
		if base, ok := b.ledgerFor(rt.Host); ok {
			if p, err := hostfiles.OpenBaseline(b.FilesStore, prefix, base); err == nil {
				pub = p
			}
		}
	}
	if pub == nil {
		if pub, err = hostfiles.Open(ctx, b.FilesStore, prefix); err != nil {
			return nil, nil, fmt.Errorf("%w: %w", errEscrowUnreadable, err)
		}
		m, err := baselineManifest(pub.Baseline())
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", errEscrowUnreadable, err)
		}
		b.learnBucket(st, m)
		b.noteRawSecrets(rt.Host, m)
	}
	b.escrow.install(st, pub, seal)
	return pub, seal, nil
}

// escrowPublish is one publish's outcome: the manifest the publisher holds
// after it (committed, or as it was), whether this publish committed
// anything, and whether the host has a committed escrow.
type escrowPublish struct {
	base      hostfiles.Baseline
	seal      *hostfiles.ItemSealer
	committed bool
	exists    bool
}

// publishEscrow stages env (bytes the caller captured; nil: read the file)
// and the trio read from disk, and commits. An absent file stages nothing
// (choice 9). exists: the host has a committed escrow after the call. Only
// a box holding the host's lease publishes.
func (b *ExecBackend) publishEscrow(ctx context.Context, rt registry.Route, env []byte) (exists bool, err error) {
	r, err := b.publishEscrowAt(ctx, rt, b.pathsFor(rt), env)
	return r.exists, err
}

func (b *ExecBackend) publishEscrowAt(ctx context.Context, rt registry.Route, p instancePaths, env []byte) (escrowPublish, error) {
	if err := b.escrowReady(rt); err != nil {
		return escrowPublish{exists: b.ledgerEscrowed(rt.Host)}, err
	}
	if err := b.escrowConflict(rt.Host); err != nil {
		return escrowPublish{exists: b.ledgerEscrowed(rt.Host)}, err
	}
	if !b.holdsEscrowAuthority(rt) {
		return escrowPublish{exists: b.ledgerEscrowed(rt.Host)}, errEscrowNoLease
	}
	lay, ok := pubLayout(p.layout)
	if !ok {
		return escrowPublish{exists: b.ledgerEscrowed(rt.Host)}, fmt.Errorf("not escrowed: the row's layout is %s", p.layout)
	}
	st := b.escrow.state(rt.Host)
	st.op.Lock()
	defer st.op.Unlock()
	return b.publishEscrowLocked(ctx, rt, p, lay, st, env)
}

// escrowRead is one escrowed file as a publish found it.
type escrowRead struct {
	rel   pubclass.SealedRel
	plain []byte
	stamp *statStamp // nil: none to keep (the launch's capture, a refusal, a stamp too recent)
	stage bool
	// absent: the file is not here (a trio file the app never wrote).
	absent bool
}

// escrowAbsentItem is the platform item that records, for a stateless
// host, that r's file was absent when its coordinator published (#511
// drill 1, R21b): its plaintext is {"v":1}, never a secret. The platform
// writes neither trio file: its instance key is CARLOS_INSTANCE_KEY in
// <host>.env (ensureInstanceKey), escrowed in env.sealed or rendered from
// the configuration, one source for every copy (R21c's recorded case).
// instance.key and report.token exist only when the app writes them. An
// escrow is complete for a joining copy when every trio item is either
// published or recorded absent (escrowComplete). A published item wins
// over its marker, and the coordinator removes the marker when it
// publishes the item.
func escrowAbsentItem(r pubclass.SealedRel) string { return hostfiles.SealedAbsentItem(r) }

// escrowComplete reports whether m holds everything a joining copy needs:
// the sealed env, and each other sealed item published or recorded
// absent. A manifest from an older build, which records no absence, is
// complete only with every item published, as before.
func escrowComplete(m hostfiles.Manifest, lay pubclass.Layout, host string) bool {
	for _, rel := range pubclass.SealedRels(lay, host) {
		if _, ok := m.Platform[rel.Item()]; ok {
			continue
		}
		if _, absent := m.Platform[escrowAbsentItem(rel)]; !absent || rel.Item() == hostfiles.SealedEnvItem {
			return false
		}
	}
	return true
}

func (b *ExecBackend) publishEscrowLocked(ctx context.Context, rt registry.Route, p instancePaths, lay pubclass.Layout, st *escrowState, env []byte) (escrowPublish, error) {
	var (
		pub    *hostfiles.Publisher
		stamps map[string]statStamp
	)
	b.escrow.with(func() {
		pub = st.pub
		stamps = make(map[string]statStamp, len(st.stamps))
		for k, v := range st.stamps {
			stamps[k] = v
		}
	})
	// Read first: a host with nothing to stage opens nothing and makes no
	// request.
	var (
		reads   []escrowRead
		refused []error
	)
	for _, r := range pubclass.SealedRels(lay, rt.Host) {
		item := r.Item()
		if item == hostfiles.SealedEnvItem && env != nil {
			reads = append(reads, escrowRead{rel: r, plain: env, stage: true})
			continue
		}
		var prev *statStamp
		if s, ok := stamps[item]; ok {
			prev = &s
		}
		s, body, unchanged, keepStamp, err := readStamped(p.dataDir, filepath.FromSlash(r.Rel()), prev)
		stamp := &s
		if !keepStamp {
			stamp = nil
		}
		switch {
		case err != nil:
			// Nothing is published for this item, and no stamp is kept, so
			// the next sweep tries it again.
			refused = append(refused, fmt.Errorf("%s: %w", r.Rel(), err))
			reads = append(reads, escrowRead{rel: r})
		case unchanged || s.absent:
			// Absent stages nothing: absence never deletes an escrow. A
			// stateless host records it (escrowAbsentItem) below.
			reads = append(reads, escrowRead{rel: r, stamp: stamp, absent: s.absent})
		default:
			reads = append(reads, escrowRead{rel: r, plain: body, stamp: stamp, stage: true})
		}
	}
	staging := pub != nil && pub.Dirty()
	for _, r := range reads {
		staging = staging || r.stage
	}
	// A stateless host's escrow says which trio files are absent (R21b):
	// until this process has recorded it, the publish opens the escrow to
	// check, and stages a marker for each absent file it lacks.
	markAbsence := rt.Stateless
	if markAbsence {
		b.escrow.with(func() { staging = staging || !st.absence })
	}
	// keep records what was read: an item with a stamp is the publisher's
	// as of that stamp; the launch's capture, or a refused item, leaves
	// none, so the next sweep reads it.
	keep := func() {
		b.escrow.with(func() {
			if st.stamps == nil {
				st.stamps = map[string]statStamp{}
			}
			for _, r := range reads {
				if r.stamp != nil {
					st.stamps[r.rel.Item()] = *r.stamp
				} else {
					delete(st.stamps, r.rel.Item())
				}
			}
		})
	}
	if !staging {
		out := escrowPublish{exists: b.ledgerEscrowed(rt.Host)}
		if pub != nil {
			out.base = pub.Baseline()
			out.exists = escrowedIn(out.base)
		}
		keep()
		return out, errors.Join(refused...)
	}
	pub, seal, err := b.openEscrowLocked(ctx, rt, st)
	if err != nil {
		return escrowPublish{exists: b.ledgerEscrowed(rt.Host)}, err
	}
	before := pub.Baseline()
	out := escrowPublish{base: before, seal: seal, exists: escrowedIn(before)}
	if err := b.stageEscrowReads(ctx, rt, p, pub, seal, reads); err != nil {
		return out, err
	}
	decided := len(refused) == 0
	if markAbsence {
		m, err := baselineManifest(before)
		if err != nil {
			return out, fmt.Errorf("%w: %w", errEscrowUnreadable, err)
		}
		for _, r := range reads {
			item := r.rel.Item()
			if item == hostfiles.SealedEnvItem {
				continue
			}
			marker := escrowAbsentItem(r.rel)
			_, published := m.Platform[item]
			_, marked := m.Platform[marker]
			switch {
			case r.absent && !published && !marked:
				if err := pub.StageSealedAbsent(ctx, r.rel); err != nil {
					return out, err
				}
			case r.stage && marked:
				if err := pub.StagePlatformDelete(marker); err != nil {
					return out, err
				}
			}
		}
	}
	// Any raw secret an older box published under this prefix goes in the
	// same commit (manifest only, no object deleted).
	if err := pub.DropRawSecrets(rawSecretEntries); err != nil {
		return out, err
	}
	// The lease again, under the operation lock, just before the
	// compare-and-swap (fix round 2, P1-2): a box that lost it since the
	// early check commits nothing, and its staged state is dropped. What
	// remains is the moment between this check and the put, in which a
	// box that has just lost the lease could still commit an env; the trio
	// and the env's secrets cannot change (write-once), and the new
	// holder's next commit meets this one's CAS and decides again.
	if escrowHooks.beforeCommit != nil {
		escrowHooks.beforeCommit(rt.Host)
	}
	if !b.holdsEscrowAuthority(rt) {
		b.escrow.drop(st)
		return out, errEscrowNoLease
	}
	if _, err := pub.Commit(ctx); err != nil {
		// A failed PUT may already have landed. Never retry staged bytes
		// against the old baseline: reopen the bucket and check divergence.
		b.escrow.drop(st)
		var readErr *hostfiles.CommitRecoveryReadError
		if errors.As(err, &readErr) {
			return out, fmt.Errorf("%w: %w", errEscrowUnreadable, err)
		}
		return out, err
	}
	after := pub.Baseline()
	out.base, out.exists = after, escrowedIn(after)
	out.committed = before.ETag != after.ETag || before.Found != after.Found
	keep()
	if markAbsence && decided {
		b.escrow.with(func() { st.absence = true })
	}
	if !out.committed {
		// Nothing was written (the staged bytes were already escrowed), so
		// nothing was learned about the bucket: a publisher opened from the
		// ledger has only the ledger's word, which is never knowledge.
		return out, errors.Join(refused...)
	}
	// A commit that wrote: the compare-and-swap held, so the bucket was at
	// this publisher's baseline and now holds what it committed.
	wrote, err := baselineManifest(after)
	if err != nil {
		return out, fmt.Errorf("%w: %w", errEscrowUnreadable, err)
	}
	b.learnBucket(st, wrote)
	b.keepLedger(rt.Host, st, after)
	return out, errors.Join(refused...)
}

// stageEscrowReads is the shared write-once gate for HA and non-HA
// publication. Check every candidate against the committed baseline before
// any StageSealed call can upload bytes. An envelope that cannot open here
// leaves a conflict marker; a transient storage read failure only refuses.
func (b *ExecBackend) stageEscrowReads(ctx context.Context, rt registry.Route, p instancePaths, pub *hostfiles.Publisher, seal *hostfiles.ItemSealer, reads []escrowRead) error {
	if err := b.escrowConflict(rt.Host); err != nil {
		return err
	}
	// Both retained HA publishers and non-HA publishers must judge the
	// manifest that actually landed, never an uncertain commit's old baseline.
	if pub.RefreshRequired() != nil {
		if err := pub.Refresh(ctx); err != nil {
			return fmt.Errorf("%w: refresh publisher: %w", errEscrowUnreadable, err)
		}
	}
	m, err := baselineManifest(pub.Baseline())
	if err != nil {
		return fmt.Errorf("%w: %w", errEscrowUnreadable, err)
	}
	b.noteRawSecrets(rt.Host, m)
	diverged, err := b.escrowDivergence(ctx, rt, m, reads, seal)
	if err != nil {
		var unopened *hostfiles.SealedOpenError
		if errors.As(err, &unopened) {
			return errors.Join(err, b.escrowConflictFound(rt, p, []string{hostfiles.SealedEnvItem}))
		}
		return err
	}
	if len(diverged) > 0 {
		return b.escrowConflictFound(rt, p, diverged)
	}
	for _, r := range reads {
		if r.stage {
			if err := pub.StageSealed(ctx, r.rel, r.plain, seal); err != nil {
				return err
			}
		}
	}
	return nil
}

// escrowMintedVars are the variables the activator itself mints into a
// host's <host>.env (ensureAdminToken, ensureInstanceKey): once escrowed,
// write-once like the trio (fix round 3). Every other env line stays
// editable.
var escrowMintedVars = []string{"CARLOS_ADMIN_TOKEN", InstanceKeyVar}

// escrowDivergence names what this publish would replace in the escrow m
// holds with other bytes. An escrowed instance.key or report.token is
// write-once (fix round 2), decided by its keyed digest with no request,
// and decided first: a divergent trio file is the verdict before any read
// of the bucket is attempted (fix round 4). So is each escrowed minted
// variable of the env (escrowMintedVars): when the env itself changed (its
// digest differs) the sealed env is read (one GET) and a minted variable
// whose local value is not the escrowed one, missing included, diverges.
func (b *ExecBackend) escrowDivergence(ctx context.Context, rt registry.Route, m hostfiles.Manifest, reads []escrowRead, seal *hostfiles.ItemSealer) ([]string, error) {
	changed := func(r escrowRead) bool {
		if !r.stage {
			return false
		}
		item := r.rel.Item()
		e, ok := m.Platform[item]
		return ok && e.Sealed != "" && e.PlainMAC != seal.MAC(item, r.plain)
	}
	var diverged []string
	for _, r := range reads {
		if r.rel.Item() != hostfiles.SealedEnvItem && changed(r) {
			diverged = append(diverged, r.rel.Rel())
		}
	}
	if len(diverged) > 0 {
		return diverged, nil
	}
	for _, r := range reads {
		if r.rel.Item() != hostfiles.SealedEnvItem || !changed(r) {
			continue
		}
		d, err := b.envDivergence(ctx, rt, m, r.plain)
		if err != nil {
			return nil, err
		}
		diverged = append(diverged, d...)
	}
	return diverged, nil
}

// envDivergence names each escrowed minted variable of m's sealed env that
// local, an env file's bytes, does not carry with the same value.
func (b *ExecBackend) envDivergence(ctx context.Context, rt registry.Route, m hostfiles.Manifest, local []byte) ([]string, error) {
	escrowed, found, err := b.escrowEnvOf(ctx, rt, m)
	if err != nil || !found {
		return nil, err
	}
	theirs, ours := parseEnvBytes(escrowed), parseEnvBytes(local)
	var diverged []string
	for _, name := range escrowMintedVars {
		if v := theirs[name]; v != "" && ours[name] != v {
			diverged = append(diverged, name)
		}
	}
	return diverged, nil
}

// escrowConflictFound is the refusal for a divergence: an alert, and the
// host's conflict marker written if it can be. The refusal holds whether
// or not the marker was written, since every later launch finds the same
// divergence.
func (b *ExecBackend) escrowConflictFound(rt registry.Route, p instancePaths, diverged []string) error {
	path := escrowConflictPath(b.DataDir, rt.Host)
	if err := b.writeEscrowConflict(rt.Host, diverged); err != nil {
		log.Printf("activator: %s: escrow: the conflict marker %s was not written: %v (the launch stays refused while the divergence lasts)", rt.Host, path, err)
	}
	err := newEscrowAlert("ALERT: %s: escrow: %s differs from what the host's escrow in the bucket holds, and an escrowed instance.key, report.token or platform-minted env variable is never replaced; the bucket's copy came first, so this launch stops and the local files (%s and the files directory) are left for an operator; every launch of the host on this box is refused until the operator settles them against the escrow and removes %s",
		rt.Host, strings.Join(diverged, " and "), p.envFile, path)
	log.Print(err)
	return err
}

// keepLedger writes after, the manifest just committed, as host's ledger.
// A write that fails removes the stale ledger, so the next restore reads
// the bucket; a removal that fails too marks the ledger untrusted for this
// process. Either way the host's next publish opens from the bucket.
func (b *ExecBackend) keepLedger(host string, st *escrowState, after hostfiles.Baseline) {
	err := writeEscrowLedger(b.DataDir, host, after)
	if err == nil {
		b.escrow.with(func() { st.ledgerUntrusted = false })
		return
	}
	b.escrow.drop(st)
	if rerr := removeEscrowLedger(b.DataDir, host); rerr != nil {
		b.escrow.with(func() { st.ledgerUntrusted = true })
		log.Printf("activator: %s: escrow: the ledger was not written (%v) and the stale one could not be removed (%v); this agent reads the bucket for the host instead", host, err, rerr)
		return
	}
	log.Printf("activator: %s: escrow: the ledger was not written (%v) and the stale one was removed; the host's next restore and publish read the bucket", host, err)
}

// restoreEscrowIfMissing writes each escrowed file whose local copy is
// absent from the bucket's sealed item, never over a present file. The
// mode decides first (P2-5): with no files store it does nothing; with no
// sealing key it restores nothing, refuses while the bucket holds an
// escrow for the host (unless the host has a ledger here and its env file
// is here), and otherwise lets the launch go on as before 3a. With a key,
// a missing env file always reads the bucket; a missing trio file reads it
// unless this process has itself seen the bucket's manifest for the host
// (its own read or its own commit) and that manifest holds no such item:
// the ledger's word is never taken (fix round 3), so the first such
// decision after a start costs one GET, and a file that never existed
// costs none after it (P2-6). The read is the preparation's, which the
// producers' mint decisions then share. A trio file that cannot be checked
// (a link, a FIFO) is not missing: there is nothing to restore into it.
func (b *ExecBackend) restoreEscrowIfMissing(ctx context.Context, rt registry.Route, p instancePaths) (err error) {
	defer func() {
		if rt.Stateless && err != nil {
			err = fmt.Errorf("%w: %w", errStatelessSecretsWaiting, err)
		}
	}()
	if err := b.escrowConflict(rt.Host); err != nil {
		return err
	}
	switch b.escrowModeOf(rt) {
	case escrowNoStore:
		b.escrowOff(rt, whyNoStore)
		return nil
	case escrowNoKey:
		ready := b.escrowReady(rt)
		escrowed, err := b.keylessEscrowed(ctx, rt, false)
		switch {
		case err != nil:
			return fmt.Errorf("%w: %v", ready, err)
		case !escrowed:
			b.escrowOff(rt, whyNoKey)
			return nil
		}
		f, absent, err := instancefs.OpenBeneathOrAbsent(p.dataDir, rt.Host+".env")
		if err == nil && !absent {
			f.Close()
			if b.ledgerEscrowed(rt.Host) {
				logPerFile("escrow-not-ready", rt.Host, fmt.Sprintf("activator: %s: escrow: %v; launching on the local env this box escrowed before", rt.Host, ready))
				return nil
			}
		}
		return escrowKeylessRefusal(ready)
	}
	lay, ok := pubLayout(p.layout)
	if !ok {
		return fmt.Errorf("escrow: not restored: the row's layout is %s", p.layout)
	}
	st := b.escrow.state(rt.Host)
	var known *hostfiles.Manifest
	b.escrow.with(func() { known = st.known })
	rels := pubclass.SealedRels(lay, rt.Host)
	missing := map[string]bool{}
	need := false
	for _, r := range rels {
		f, absent, err := instancefs.OpenBeneathOrAbsent(p.dataDir, filepath.FromSlash(r.Rel()))
		if err != nil {
			continue
		}
		if !absent {
			f.Close()
			continue
		}
		missing[r.Item()] = true
		switch {
		case r.Item() == hostfiles.SealedEnvItem, known == nil:
			need = true
		default:
			if _, ok := known.Platform[r.Item()]; ok {
				need = true
			}
		}
	}
	if !need {
		return nil
	}
	m, _, err := b.bucketManifest(ctx, rt, false)
	if err != nil {
		return fmt.Errorf("escrow: %w", err)
	}
	seal, err := b.sealerFor(rt)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrEscrowNotReady, err)
	}
	prefix := b.filesPrefix(rt.Host)
	for _, r := range rels {
		if !missing[r.Item()] {
			continue
		}
		if _, ok := m.Platform[r.Item()]; !ok {
			continue
		}
		plain, err := hostfiles.ReadSealed(ctx, b.FilesStore, prefix, m, r.Item(), nil, seal)
		if err != nil {
			return fmt.Errorf("%w: the escrow in the bucket does not open here: %v", ErrEscrowNotReady, err)
		}
		dir, name := p.dataDir, filepath.FromSlash(r.Rel())
		if sub, base, ok := strings.Cut(r.Rel(), "/"); ok {
			if _, err := instancefs.EnsureDirBeneath(p.dataDir, sub, 0o700); err != nil {
				return fmt.Errorf("escrow: restore %s: %w", r.Rel(), err)
			}
			dir, name = filepath.Join(p.dataDir, sub), base
		}
		wrote, err := writeIfAbsent(dir, name, plain)
		if err != nil {
			return fmt.Errorf("escrow: restore %s: %w", r.Rel(), err)
		}
		if wrote {
			log.Printf("activator: %s: escrow: restored %s from the bucket", rt.Host, r.Rel())
		}
	}
	return nil
}

// escrowRestoreSuffix names the temporary a restore writes before it moves
// it into place.
const escrowRestoreSuffix = ".escrow-restore"

// writeIfAbsent writes data at name under dir, mode 0600, only if nothing
// is there: a temporary written beside it is renamed with no replace, so a
// file that appeared since the check is kept and the temporary dropped.
func writeIfAbsent(dir, name string, data []byte) (bool, error) {
	tmp := "." + name + escrowRestoreSuffix
	if err := instancefs.WriteAtomic(dir, tmp, data, 0o600); err != nil {
		return false, err
	}
	if err := instancefs.RenameBetweenNoReplace(dir, tmp, dir, name); err != nil {
		_ = removeIfThere(dir, tmp)
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	return true, syncDirIfThere(dir)
}

// escrowMintGuard is an eligible host's mint decision. With no files store
// it is nil, and the producer mints as before 3a. With no sealing key it
// refuses (ErrEscrowNotReady) while the bucket holds an escrow for the host
// and lets the mint go ahead while it holds none. With a key it refuses
// every mint while the host's conflict marker exists, or while this box
// does not hold the host's lease (wrapping ErrInstanceKeyDeferred: the
// next launch, under the lease, mints); otherwise it reads the bucket's
// manifest when a producer would mint (never the ledger), at most once,
// and refuses, wrapping ErrInstanceKeyDeferred, when the escrowed env holds
// the variable; an escrow that does not open with this box's key refuses
// as not ready does. fresh false shares the preparation's read; a mint
// outside a launch (the backfill) passes fresh.
func (b *ExecBackend) escrowMintGuard(ctx context.Context, rt registry.Route, fresh bool) mintGuard {
	guard := b.escrowMintGuardWithAuthority(ctx, rt, fresh)
	if !rt.Stateless {
		return guard
	}
	return func(name string) error {
		if !b.holdsEscrowAuthority(rt) {
			return fmt.Errorf("%w: %w", errStatelessSecretsWaiting, ErrInstanceKeyDeferred)
		}
		if err := b.escrowReady(rt); err != nil {
			return err
		}
		if guard != nil {
			return guard(name)
		}
		return nil
	}
}

func (b *ExecBackend) escrowMintGuardWithAuthority(ctx context.Context, rt registry.Route, fresh bool) mintGuard {
	switch b.escrowModeOf(rt) {
	case escrowNoStore:
		return nil
	case escrowNoKey:
		ready := b.escrowReady(rt)
		return func(name string) error {
			escrowed, err := b.keylessEscrowed(ctx, rt, fresh)
			switch {
			case err != nil:
				return fmt.Errorf("refusing to mint %s: %w: %v", name, ready, err)
			case escrowed:
				return fmt.Errorf("refusing to mint %s: %w", name, escrowKeylessRefusal(ready))
			}
			b.escrowOff(rt, whyNoKey)
			return nil
		}
	}
	var (
		once    sync.Once
		env     map[string]string
		verdict error
	)
	read := func() {
		if err := b.escrowConflict(rt.Host); err != nil {
			verdict = err
			return
		}
		if !b.holdsEscrowAuthority(rt) {
			verdict = fmt.Errorf("%w: %w", ErrInstanceKeyDeferred, errEscrowNoLease)
			return
		}
		m, found, err := b.bucketManifest(ctx, rt, fresh)
		if err != nil {
			verdict = fmt.Errorf("refusing to mint: %w", err)
			return
		}
		if !found {
			return
		}
		escrowed, ok, err := b.escrowEnvOf(ctx, rt, m)
		switch {
		case err != nil:
			verdict = fmt.Errorf("refusing to mint: %w", err)
		case ok:
			env = parseEnvBytes(escrowed)
		}
	}
	return func(name string) error {
		once.Do(read)
		if verdict != nil {
			return verdict
		}
		if env[name] != "" {
			return fmt.Errorf("%w: the host's escrow in the bucket holds %s and the local env file lacks it, so nothing is minted beside it", ErrInstanceKeyDeferred, name)
		}
		return nil
	}
}

// escrowEnvOf opens m's sealed env item, found false when m holds none. A
// fetch that fails, or an envelope that does not open here, is
// errEscrowUnreadable: the caller never goes on as if it had read it.
func (b *ExecBackend) escrowEnvOf(ctx context.Context, rt registry.Route, m hostfiles.Manifest) ([]byte, bool, error) {
	if _, ok := m.Platform[hostfiles.SealedEnvItem]; !ok {
		return nil, false, nil
	}
	seal, err := b.sealerFor(rt)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %v", ErrEscrowNotReady, err)
	}
	plain, err := hostfiles.ReadSealed(ctx, b.FilesStore, b.filesPrefix(rt.Host), m, hostfiles.SealedEnvItem, nil, seal)
	if err != nil {
		return nil, false, fmt.Errorf("%w: the sealed env: %w", errEscrowUnreadable, err)
	}
	return plain, true, nil
}

// errEscrowWriter is the alert a second supersession raises.
func errEscrowWriter(host string) error {
	return newEscrowAlert("ALERT: %s: escrow: another writer publishes this host's escrow", host)
}

// escrowReread is a superseded publish's second look: the bucket's
// manifest read again and made the host's publisher (stamps dropped, so
// every file is read again), and the env's minted variables held to it
// (envDivergence) before the caller retries; the retry's publish holds
// the trio to it too (escrowDivergence).
func (b *ExecBackend) escrowReread(ctx context.Context, rt registry.Route, p instancePaths) error {
	st := b.escrow.state(rt.Host)
	st.op.Lock()
	defer st.op.Unlock()
	seal, err := b.sealerFor(rt)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrEscrowNotReady, err)
	}
	pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		return fmt.Errorf("%w: read again: %w", errEscrowUnreadable, err)
	}
	m, err := baselineManifest(pub.Baseline())
	if err != nil {
		return fmt.Errorf("%w: %w", errEscrowUnreadable, err)
	}
	b.escrow.install(st, pub, seal)
	b.learnBucket(st, m)
	b.noteRawSecrets(rt.Host, m)
	if escrowHooks.afterReread != nil {
		escrowHooks.afterReread(rt.Host)
	}
	// Before the preparation runs again: a minted variable the bucket now
	// escrows with another value is a conflict (fix round 3).
	local, absent, err := instancefs.ReadBeneathLimitOrAbsent(p.dataDir, rt.Host+".env", haEnvReadLimit)
	if err != nil {
		return fmt.Errorf("escrow: read the env file: %w", err)
	}
	if absent {
		return nil
	}
	diverged, err := b.envDivergence(ctx, rt, m, local)
	if err != nil {
		return err
	}
	if len(diverged) > 0 {
		return b.escrowConflictFound(rt, p, diverged)
	}
	return nil
}

// escrowedLaunchEnv is launchEnvLayer for an eligible host, and the end of
// its preparation. The mode decides first. With no files store, and with
// no sealing key while the bucket holds no escrow (the preparation's read),
// the launch is as before 3a (instanceEnvLayer). With no key and an escrow,
// a host this box escrowed before launches on its local env, logged, and
// any other is refused. With a key: refused while the host's conflict
// marker exists or this box does not hold its lease; otherwise the env is
// captured once (captureLaunchEnv), those bytes published and, once the
// commit lands, acknowledged (SealedAcknowledged), and the env parsed from
// them handed back. A publish that meets another writer reads the bucket
// again and starts the preparation over from the restore, once; a second
// one fails the launch with an alert. A publish that could not read the
// host's manifest or sealed env from the bucket, or whose escrow does not
// open here, refuses the launch (fix round 4): an escrowed host is never
// launched on the local files alone because the bucket did not answer. A
// failed write holds only a first launch (a host never escrowed).
func (b *ExecBackend) escrowedLaunchEnv(ctx context.Context, rt registry.Route) (map[string]string, instancekey.Layer, error) {
	defer b.endPrep(rt.Host)
	if rt.Stateless && !b.holdsEscrowAuthority(rt) {
		return b.followerEscrowEnv(ctx, rt)
	}
	if rt.Stateless {
		if err := b.escrowReady(rt); err != nil {
			return nil, instancekey.LayerNone, err
		}
	}
	for attempt := 0; ; attempt++ {
		p := b.pathsFor(rt)
		if err := b.escrowConflict(rt.Host); err != nil {
			return nil, instancekey.LayerNone, err
		}
		switch b.escrowModeOf(rt) {
		case escrowNoStore:
			b.escrowOff(rt, whyNoStore)
			return b.instanceEnvLayer(rt)
		case escrowNoKey:
			ready := b.escrowReady(rt)
			escrowed, err := b.keylessEscrowed(ctx, rt, false)
			switch {
			case err != nil:
				return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: %w: %v", rt.Host, ready, err)
			case !escrowed:
				b.escrowOff(rt, whyNoKey)
				return b.instanceEnvLayer(rt)
			case b.ledgerEscrowed(rt.Host):
				logPerFile("escrow-not-ready", rt.Host, fmt.Sprintf("activator: %s: escrow: %v; launching on the local env this box escrowed before", rt.Host, ready))
				return b.instanceEnvLayer(rt)
			}
			return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: %w", rt.Host, escrowKeylessRefusal(ready))
		}
		if !b.holdsEscrowAuthority(rt) {
			return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: %w", rt.Host, errEscrowNoLease)
		}
		c, err := b.captureLaunchEnv(rt)
		if err != nil {
			return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: %w", rt.Host, err)
		}
		if escrowHooks.afterCapture != nil {
			escrowHooks.afterCapture(rt.Host)
		}
		r, err := b.publishEscrowAt(ctx, rt, p, c.own)
		switch {
		case errors.Is(err, hostfiles.ErrSuperseded):
			if attempt > 0 {
				err := errEscrowWriter(rt.Host)
				log.Print(err)
				return nil, instancekey.LayerNone, err
			}
			if err := b.escrowReread(ctx, rt, p); err != nil {
				return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: %w", rt.Host, err)
			}
			// The preparation again, from the restore: the bucket's copy
			// may be the one to launch with now.
			if err := b.ensureAdminTokenFor(ctx, rt, p); err != nil {
				return nil, instancekey.LayerNone, fmt.Errorf("admin token for %s: %w", rt.Host, err)
			}
			if _, err := b.ensureInstanceKeyFor(ctx, rt, p); err != nil {
				return nil, instancekey.LayerNone, fmt.Errorf("instance key for %s: %w", rt.Host, err)
			}
			continue
		case isEscrowAlert(err):
			return nil, instancekey.LayerNone, err
		case errors.Is(err, errEscrowNoLease):
			// The lease was lost on the way to the commit, and nothing was
			// committed: this box no longer serves the host.
			return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: the host's lease was lost before its escrow was committed, so it is not launched here: %w", rt.Host, err)
		case errors.Is(err, errEscrowUnreadable), errors.Is(err, ErrEscrowNotReady):
			// The bucket did not answer, or its escrow does not open here:
			// fail closed. The local files are not launched on the strength
			// of a read that never happened.
			return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: the launch is refused rather than go on without the host's escrow: %w", rt.Host, err)
		case err != nil && !r.exists:
			return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: escrow the host's secrets before its first launch: %w", rt.Host, err)
		case err != nil:
			log.Printf("activator: %s: escrow: %v (launching; the next sweep escrows it again)", rt.Host, err)
			return c.env, c.layer, nil
		}
		m, err := baselineManifest(r.base)
		if err != nil {
			return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: %w", rt.Host, err)
		}
		if !hostfiles.SealedAcknowledged(m, hostfiles.SealedEnvItem, c.own, r.seal) {
			return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: the escrow does not hold the env this launch read", rt.Host)
		}
		return c.env, c.layer, nil
	}
}

// haKnown is the HA classification as far as memory answers it, no read:
// known is false when only a record read could tell (a lifetime index miss
// on a box with a record source). The sweep leaves such a host to its
// launches, which classify it with the read.
func (b *ExecBackend) haKnown(rt registry.Route) (ha, known bool) {
	if s, ok := b.haWakes.get(rt.Host); ok {
		return s.ha, true
	}
	if haLegacyRoute(rt) {
		return false, true
	}
	if rt.HA {
		return true, true
	}
	if b.Lifetimes != nil {
		if e, ok := b.Lifetimes.Lookup(rt.Host); ok {
			if e.HA {
				return true, true
			}
			if e.ID != "" {
				return false, true
			}
		}
	}
	return false, b.Cfg.Record == nil
}

// escrowChanged reports whether rt's escrow may need a publish: a pending
// commit, no stamps, or a file whose stamp moved. It reads no file's
// bytes and makes no request.
func (b *ExecBackend) escrowChanged(rt registry.Route, p instancePaths, lay pubclass.Layout) bool {
	st := b.escrow.state(rt.Host)
	var (
		pub    *hostfiles.Publisher
		stamps map[string]statStamp
	)
	b.escrow.with(func() {
		pub = st.pub
		stamps = make(map[string]statStamp, len(st.stamps))
		for k, v := range st.stamps {
			stamps[k] = v
		}
	})
	if pub != nil && pub.Dirty() {
		return true
	}
	// A stateless host whose escrow does not yet record its absent trio
	// files, on the box that may publish it (R21b).
	absence := true
	b.escrow.with(func() { absence = st.absence })
	if rt.Stateless && !absence && b.holdsEscrowAuthority(rt) {
		return true
	}
	for _, r := range pubclass.SealedRels(lay, rt.Host) {
		prev, ok := stamps[r.Item()]
		if !ok {
			return true
		}
		s, err := stampAt(p.dataDir, filepath.FromSlash(r.Rel()))
		if err != nil || s != prev {
			return true
		}
	}
	return false
}

// stampAt is rel's stamp beneath dir, the open readStamped makes.
func stampAt(dir, rel string) (statStamp, error) {
	f, absent, err := instancefs.OpenBeneathOrAbsent(dir, rel)
	if err != nil {
		return statStamp{}, err
	}
	if absent {
		return statStamp{absent: true}, nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return statStamp{}, err
	}
	return stampOf(fi), nil
}

// sweepTally is one sweep's report, written by the dispatcher and its
// workers through one lock.
type sweepTally struct {
	mu  sync.Mutex
	rep EscrowSweepReport
}

func (s *sweepTally) add(f func(r *EscrowSweepReport)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.rep)
}

// EscrowSweep publishes the escrow of every eligible host in rows whose
// lease this box holds and whose files changed: in host order from the
// host after the cursor (the last host it published), wrapping round; a
// host whose stamps are unchanged costs no read. A host whose lease this
// box does not hold is skipped: its local copy is not the serving one. Up
// to escrowSweepWorkers publishes run at once, and at most escrowSweepCap
// hosts are published; the rest are deferred and come first next time. A
// box that is not ready publishes nothing.
func (b *ExecBackend) EscrowSweep(ctx context.Context, rows []registry.Route) EscrowSweepReport {
	var tally sweepTally
	if b.FilesStore == nil || b.EscrowKeys.P256() == nil {
		return tally.rep
	}
	// The layout from the rows in hand: one registry read per sweep, not
	// one per row.
	in := b.layoutInputs()
	in.Peers = func() ([]registry.Route, error) { return rows, nil }
	type cand struct {
		rt  registry.Route
		p   instancePaths
		lay pubclass.Layout
	}
	var cands []cand
	seen := map[string]bool{}
	for _, rt := range rows {
		if seen[rt.Host] {
			continue
		}
		l, reason := Classify(rt, in)
		lay, ok := pubLayout(l)
		if !ok || !b.escrowEligibleAt(rt, l) {
			continue
		}
		if ha, known := b.haKnown(rt); ha || !known {
			continue
		}
		if !b.holdsEscrowAuthority(rt) {
			continue
		}
		seen[rt.Host] = true
		// The host's held baseline, as every sweep sees it: no request.
		var held *hostfiles.Publisher
		st := b.escrow.state(rt.Host)
		b.escrow.with(func() { held = st.pub })
		b.noteRawBaseline(rt.Host, held)
		if b.escrowConflict(rt.Host) != nil {
			tally.add(func(r *EscrowSweepReport) { r.Failing = append(r.Failing, rt.Host) })
			continue
		}
		cands = append(cands, cand{rt: rt, p: b.pathsAt(rt, l, reason), lay: lay})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].rt.Host < cands[j].rt.Host })
	var cursor string
	b.escrow.with(func() { cursor = b.escrow.cursor })
	start := sort.Search(len(cands), func(i int) bool { return cands[i].rt.Host > cursor })
	order := append(append([]cand(nil), cands[start:]...), cands[:start]...)

	limit := b.escrow.sweepCap()
	sem := make(chan struct{}, escrowSweepWorkers)
	var (
		wg   sync.WaitGroup
		last string
		sent int
	)
	for _, c := range order {
		if ctx.Err() != nil {
			break
		}
		if !b.escrowChanged(c.rt, c.p, c.lay) {
			tally.add(func(r *EscrowSweepReport) { r.Unchanged++ })
			continue
		}
		if sent >= limit {
			tally.add(func(r *EscrowSweepReport) { r.Deferred++ })
			continue
		}
		sent++
		last = c.rt.Host
		sem <- struct{}{}
		wg.Add(1)
		go func(c cand) {
			defer wg.Done()
			defer func() { <-sem }()
			hctx, cancel := context.WithTimeout(ctx, haSecretsBudget)
			defer cancel()
			committed, err := b.sweepPublish(hctx, c.rt, c.p)
			switch {
			case err != nil:
				tally.add(func(r *EscrowSweepReport) { r.Failing = append(r.Failing, c.rt.Host) })
				// A failure that repeats every sweep (a file the tenant made
				// unreadable, say) is said once an hour; an alert every time.
				if isEscrowAlert(err) {
					log.Print(err)
				} else {
					logPerFile("escrow", c.rt.Host, fmt.Sprintf("activator: %s: escrow: %v (retried every sweep)", c.rt.Host, err))
				}
			case committed:
				tally.add(func(r *EscrowSweepReport) { r.Published++ })
			default:
				tally.add(func(r *EscrowSweepReport) { r.Unchanged++ })
			}
		}(c)
	}
	wg.Wait()
	if last != "" {
		b.escrow.with(func() { b.escrow.cursor = last })
	}
	tally.mu.Lock()
	defer tally.mu.Unlock()
	rep := tally.rep
	sort.Strings(rep.Failing)
	return rep
}

// sweepPublish is the sweep's publish of one host: on another writer's
// commit it reads the bucket, decides again, and publishes once more; a
// second conflict is the alert.
func (b *ExecBackend) sweepPublish(ctx context.Context, rt registry.Route, p instancePaths) (bool, error) {
	r, err := b.publishEscrowAt(ctx, rt, p, nil)
	if errors.Is(err, hostfiles.ErrSuperseded) {
		if err := b.escrowReread(ctx, rt, p); err != nil {
			return false, err
		}
		r, err = b.publishEscrowAt(ctx, rt, p, nil)
		if errors.Is(err, hostfiles.ErrSuperseded) {
			return false, errEscrowWriter(rt.Host)
		}
	}
	return r.committed, err
}

// SecretsEscrowed reports whether rt's secrets live in the bucket and are
// minted only on a launch: HA, or eligible for escrow (ready or not). A
// scheduled tick only reads such a host's token.
func (b *ExecBackend) SecretsEscrowed(ctx context.Context, rt registry.Route) (bool, error) {
	ha, err := b.haHostNow(ctx, rt)
	if err != nil {
		return false, err
	}
	return ha || b.escrowEligible(rt), nil
}

// escrowSweeper is the Backend capability the Service's escrow sweep and
// SecretsEscrowed ask (ExecBackend's; SplitBackend forwards to its exec
// half).
type escrowSweeper interface {
	EscrowSweep(ctx context.Context, rows []registry.Route) EscrowSweepReport
	SecretsEscrowed(ctx context.Context, rt registry.Route) (bool, error)
}

func (b *SplitBackend) EscrowSweep(ctx context.Context, rows []registry.Route) EscrowSweepReport {
	if s, ok := b.Exec.(escrowSweeper); ok {
		return s.EscrowSweep(ctx, rows)
	}
	return EscrowSweepReport{}
}

func (b *SplitBackend) SecretsEscrowed(ctx context.Context, rt registry.Route) (bool, error) {
	if s, ok := b.Exec.(escrowSweeper); ok {
		return s.SecretsEscrowed(ctx, rt)
	}
	return b.IsHA(ctx, rt)
}

// EscrowSweep runs the backend's escrow sweep over rows (internal/host's
// escrowLoop, every EscrowEvery). A backend with no escrow does nothing.
func (a *Service) EscrowSweep(ctx context.Context, rows []registry.Route) EscrowSweepReport {
	if a != nil {
		if s, ok := a.backend.(escrowSweeper); ok {
			return s.EscrowSweep(ctx, rows)
		}
	}
	return EscrowSweepReport{}
}

// SecretsEscrowed is the backend's SecretsEscrowed for the rest of the box
// (internal/host's scheduled ticks): IsHA on a Service whose backend has
// no escrow.
func (a *Service) SecretsEscrowed(ctx context.Context, rt registry.Route) (bool, error) {
	if a != nil {
		if s, ok := a.backend.(escrowSweeper); ok {
			return s.SecretsEscrowed(ctx, rt)
		}
	}
	return a.IsHA(ctx, rt)
}
