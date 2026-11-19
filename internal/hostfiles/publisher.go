package hostfiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/release"
)

// ErrSuperseded means another writer replaced the manifest. The caller
// stops publishing: it is no longer this host's executor, or two
// publishers were started for one host.
var ErrSuperseded = errors.New("hostfiles: another writer published this manifest")

// CommitRecoveryReadError identifies a failed manifest read after a CAS
// conflict. Callers must distinguish this from an unsuccessful write.
type CommitRecoveryReadError struct{ Err error }

func (e *CommitRecoveryReadError) Error() string { return e.Err.Error() }
func (e *CommitRecoveryReadError) Unwrap() error { return e.Err }

// RefreshRequiredError means a manifest PUT may have applied. No further
// staging or commit is admitted until Refresh or a new Open reads storage.
type RefreshRequiredError struct{ Err error }

func (e *RefreshRequiredError) Error() string { return "hostfiles: refresh required: " + e.Err.Error() }
func (e *RefreshRequiredError) Unwrap() error { return e.Err }

// Publisher stages changes and commits them as one manifest revision. It
// is safe for concurrent use.
type Publisher struct {
	s      release.Store
	prefix string

	mu    sync.Mutex
	man   Manifest
	etag  string
	next  int64 // the last sequence number handed out; man.Seq is the last committed
	dirty bool
	// stale refuses mutations until Refresh has read the bucket again.
	stale *RefreshRequiredError
	// committed is the sha256 of the manifest body last committed, or read
	// at Open: the body behind man.Seq. "" while there is none.
	// committedBody is that body itself, nil while there is none.
	committed     string
	committedBody []byte
}

func Open(ctx context.Context, s release.Store, prefix string) (*Publisher, error) {
	if err := checkPrefix(prefix); err != nil {
		return nil, err
	}
	m, raw, etag, found, err := loadRaw(ctx, s, prefix)
	if err != nil {
		return nil, err
	}
	// A manifest written before the path cap may hold a path past it. No
	// reader accepts it (checkManifest), and no Commit could ever write it
	// again, so it is refused here, terminally, rather than continued into
	// a publisher whose every commit fails. An operator replaces it.
	if err := manifestWithinCap(m); err != nil {
		return nil, fmt.Errorf("hostfiles: open %s: the manifest cannot be continued, an operator must replace it: %w", prefix, err)
	}
	p := &Publisher{s: s, prefix: prefix, man: m, etag: etag, next: m.Seq}
	if found {
		p.committed, p.committedBody = sum(raw), raw
	}
	return p, nil
}

// Refresh discards staged changes and replaces the baseline with the bucket's
// current manifest. A failed read leaves the publisher stale. Callers must
// validate and stage their candidates again after this succeeds.
func (p *Publisher) Refresh(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	fresh, err := Open(ctx, p.s, p.prefix)
	if err != nil {
		return err
	}
	p.man, p.etag, p.next, p.dirty = fresh.man, fresh.etag, fresh.next, false
	p.committed, p.committedBody, p.stale = fresh.committed, fresh.committedBody, nil
	return nil
}

// RefreshRequired reports whether a commit left the bucket outcome unknown.
func (p *Publisher) RefreshRequired() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stale != nil {
		return p.stale
	}
	return nil
}

// RestorableWithinCap is the check a caller makes before it starts work
// that will need m restored (a move's cut, the claim's files backfill):
// every entry path of m, live, tombstoned or skipped, within the tree's
// length cap. A manifest that fails it is ErrTooDeep: no reader accepts
// it, so an operator replaces it before anything that needs it starts
// (#236, Paul's ruling of 2026-10-15).
func RestorableWithinCap(m Manifest) error { return manifestWithinCap(m) }

// manifestWithinCap holds every entry path of m to withinTreeCap, the cap
// the readers apply: Open refuses to continue a manifest that fails it,
// and Commit refuses to write one.
func manifestWithinCap(m Manifest) error {
	for path := range m.Entries {
		if err := withinTreeCap(path); err != nil {
			return err
		}
	}
	return nil
}

// OpenAt is a publisher over the manifest bytes a caller already read and
// checked, with the token the store answered for them: the publisher's
// baseline and its compare-and-swap token are exactly those, never a
// second read (Task 6 fix round 2, finding 2). A manifest replaced at the
// key after that read makes the first Commit fail (ErrSuperseded) rather
// than publish over bytes nobody checked.
func OpenAt(s release.Store, prefix string, body []byte, etag string) (*Publisher, error) {
	if s == nil {
		return nil, errors.New("hostfiles: open: no store")
	}
	if err := checkPrefix(prefix); err != nil {
		return nil, err
	}
	if etag == "" {
		return nil, fmt.Errorf("hostfiles: open %s at its read bytes: no token", prefix)
	}
	m, err := decode(prefix, body)
	if err != nil {
		return nil, err
	}
	// The same terminal refusal as Open's: a manifest past the path cap
	// cannot be continued.
	if err := manifestWithinCap(m); err != nil {
		return nil, fmt.Errorf("hostfiles: open %s: the manifest cannot be continued, an operator must replace it: %w", prefix, err)
	}
	return &Publisher{s: s, prefix: prefix, man: m, etag: etag, next: m.Seq, committed: sum(body), committedBody: append([]byte(nil), body...)}, nil
}

// Baseline is a manifest as a publisher continues from it: its exact
// bytes and the token the store answered for them, or Found false for a
// prefix known to hold no manifest. A caller that already holds one (it
// read the manifest to restore from it, or kept it from its own last
// commit) opens a publisher on it with OpenBaseline, with no read.
type Baseline struct {
	Found bool
	Body  []byte
	ETag  string
}

// OpenBaseline is a publisher continuing from b with no read: OpenAt over
// b's bytes and token, or, for a prefix known to hold no manifest, an
// empty one whose first commit is a create (it fails ErrSuperseded if a
// manifest appeared meanwhile, as Open's would).
func OpenBaseline(s release.Store, prefix string, b Baseline) (*Publisher, error) {
	if b.Found {
		return OpenAt(s, prefix, b.Body, b.ETag)
	}
	if s == nil {
		return nil, errors.New("hostfiles: open: no store")
	}
	if err := checkPrefix(prefix); err != nil {
		return nil, err
	}
	return &Publisher{s: s, prefix: prefix, man: Manifest{V: ManifestVersion, Entries: map[string]Entry{}, Platform: map[string]Entry{}}}, nil
}

// FenceManifest is the files fence of an HA take (region HA storage
// generations §7), made before the wake serves. With a manifest (b.Found)
// it rewrites b's manifest unchanged but for lock_generation = lockGen,
// If-Match b.ETag: every other field, unknown ones included, is kept
// byte for byte. With none it creates an empty manifest stamped with
// lockGen, If-None-Match: *. Either way a predecessor's late write, made
// against the manifest it last saw (or create-only, when it saw none),
// then fails its condition. A lost race is release.ErrCASConflict and
// writes nothing. The result is the fence's own write as a Baseline: the
// wake's publisher continues from it (OpenBaseline), with no read.
func FenceManifest(ctx context.Context, s release.Store, prefix string, b Baseline, lockGen int64) (Baseline, error) {
	if s == nil {
		return Baseline{}, errors.New("hostfiles: fence: no store")
	}
	if err := checkPrefix(prefix); err != nil {
		return Baseline{}, err
	}
	if lockGen <= 0 {
		return Baseline{}, fmt.Errorf("hostfiles: fence %s: lock generation %d", prefix, lockGen)
	}
	var body []byte
	if b.Found {
		if b.ETag == "" {
			return Baseline{}, fmt.Errorf("hostfiles: fence %s: a manifest without its token", prefix)
		}
		if _, err := decode(prefix, b.Body); err != nil {
			return Baseline{}, fmt.Errorf("hostfiles: fence: %w", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b.Body, &fields); err != nil {
			return Baseline{}, fmt.Errorf("hostfiles: fence %s: %w", prefix, err)
		}
		stamp, err := json.Marshal(lockGen)
		if err != nil {
			return Baseline{}, err
		}
		fields["lock_generation"] = stamp
		if body, err = json.Marshal(fields); err != nil {
			return Baseline{}, fmt.Errorf("hostfiles: fence %s: %w", prefix, err)
		}
	} else {
		var err error
		body, err = json.Marshal(Manifest{V: ManifestVersion, Entries: map[string]Entry{}, Platform: map[string]Entry{}, LockGeneration: lockGen})
		if err != nil {
			return Baseline{}, err
		}
	}
	etag, err := s.Put(ctx, ManifestKey(prefix), body, b.ETag) // "" when absent: create-only
	if err != nil {
		return Baseline{}, fmt.Errorf("hostfiles: fence %s: %w", ManifestKey(prefix), err)
	}
	return Baseline{Found: true, Body: body, ETag: etag}, nil
}

// Baseline is the manifest last committed (or opened on), as OpenBaseline
// takes it: Found false while there is none.
func (p *Publisher) Baseline() Baseline {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.committedBody == nil {
		return Baseline{}
	}
	return Baseline{Found: true, Body: append([]byte(nil), p.committedBody...), ETag: p.etag}
}

// BaselineGen is the revision a publisher opened on b would name
// (OpenBaseline, then Gen), with no publisher: "<seq>:<sha256 of b's
// exact bytes>", or "0:" for no manifest. It refuses what OpenBaseline
// refuses: a bad prefix, a found baseline with no token, bytes that do
// not decode, and a manifest past the path cap. It reads nothing, stages
// nothing and opens nothing a caller could continue, so a raw secret
// item in b is not its concern: a wake that continues from b opens its
// own publisher.
func BaselineGen(prefix string, b Baseline) (string, error) {
	if err := checkPrefix(prefix); err != nil {
		return "", err
	}
	if !b.Found {
		return "0:", nil
	}
	if b.ETag == "" {
		return "", fmt.Errorf("hostfiles: open %s at its read bytes: no token", prefix)
	}
	m, err := decode(prefix, b.Body)
	if err != nil {
		return "", err
	}
	if err := manifestWithinCap(m); err != nil {
		return "", fmt.Errorf("hostfiles: open %s: the manifest cannot be continued, an operator must replace it: %w", prefix, err)
	}
	return fmt.Sprintf("%d:%s", m.Seq, sum(b.Body)), nil
}

// ReadBaseline is the manifest at prefix as it is now (one GET), as Open
// would take it and Baseline return it, with no publisher: Found false
// when there is none. It refuses what Open refuses. Like BaselineGen it
// is for a caller that only compares or fences the manifest.
func ReadBaseline(ctx context.Context, s release.Store, prefix string) (Baseline, error) {
	if s == nil {
		return Baseline{}, errors.New("hostfiles: open: no store")
	}
	if err := checkPrefix(prefix); err != nil {
		return Baseline{}, err
	}
	m, raw, etag, found, err := loadRaw(ctx, s, prefix)
	if err != nil {
		return Baseline{}, err
	}
	if err := manifestWithinCap(m); err != nil {
		return Baseline{}, fmt.Errorf("hostfiles: open %s: the manifest cannot be continued, an operator must replace it: %w", prefix, err)
	}
	if !found {
		return Baseline{}, nil
	}
	return Baseline{Found: true, Body: append([]byte(nil), raw...), ETag: etag}, nil
}

func sum(body []byte) string {
	h := sha256.Sum256(body)
	return hex.EncodeToString(h[:])
}

// put writes body as the next immutable object under this publisher's own
// prefix and returns its entry, whose Object is the full key. Callers hold
// p.mu.
func (p *Publisher) put(ctx context.Context, body []byte, mode uint32, torn bool) (Entry, error) {
	sha := sum(body)
	seq := p.next + 1
	key := p.prefix + objectKey(seq, sha)
	if _, err := p.s.Put(ctx, key, body, ""); err != nil && !errors.Is(err, release.ErrCASConflict) {
		// A conflict means this exact key exists: the same sequence number
		// and the same hash, left by an attempt that crashed before its
		// commit. The bytes are the ones we were about to write.
		return Entry{}, err
	}
	p.next = seq
	return Entry{Object: key, SHA256: sha, Size: int64(len(body)), Mode: mode & 0o777, Seq: seq, Torn: torn}, nil
}

// Stage records path's content. Content identical to what is already
// staged or committed takes no sequence number and writes nothing.
//
// Stated limit (region HA P1a): Stage holds the publisher's lock across
// its object PUT, so every other call on the publisher (a platform item's
// stage, a commit) waits behind an upload already in flight. A region HA
// host's one-second platform publication can therefore be late by at
// most one app object upload. The final publish at release still makes a
// complete pass, so a clean marker is unaffected. A follow-up separates
// the uploads from the lock.
func (p *Publisher) Stage(ctx context.Context, path string, body []byte, mode uint32, torn bool) error {
	clean, err := CleanPath(path)
	if err != nil {
		return err
	}
	if err := withinTreeCap(clean); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stale != nil {
		return p.stale
	}
	if cur, ok := p.man.Entries[clean]; ok && !cur.Deleted && cur.Skipped == "" &&
		cur.SHA256 == sum(body) && cur.Mode == mode&0o777 && cur.Torn == torn {
		return nil
	}
	e, err := p.put(ctx, body, mode, torn)
	if err != nil {
		return err
	}
	p.man.Entries[clean], p.dirty = e, true
	return nil
}

// StageSkipped records that path exists but was not published, and why.
func (p *Publisher) StageSkipped(path, why string) error {
	clean, err := CleanPath(path)
	if err != nil {
		return err
	}
	if err := withinTreeCap(clean); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stale != nil {
		return p.stale
	}
	if cur, ok := p.man.Entries[clean]; ok && cur.Skipped == why {
		return nil
	}
	p.next++
	p.man.Entries[clean], p.dirty = Entry{Seq: p.next, Skipped: why}, true
	return nil
}

// StageDelete records that path is gone. Deleting a path the manifest never
// had, or already has as deleted, is a no-op.
func (p *Publisher) StageDelete(path string) error {
	clean, err := CleanPath(path)
	if err != nil {
		return err
	}
	if err := withinTreeCap(clean); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stale != nil {
		return p.stale
	}
	if cur, ok := p.man.Entries[clean]; !ok || cur.Deleted {
		return nil
	}
	p.next++
	p.man.Entries[clean], p.dirty = Entry{Seq: p.next, Deleted: true}, true
	return nil
}

// StagePlatform records a platform-managed item (wake state, an env file).
// It shares the manifest's ordering but is never written into the files
// directory by Restore.
func (p *Publisher) StagePlatform(ctx context.Context, name string, body []byte) error {
	if name == "" || strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("hostfiles: platform item %q is not a plain name", name)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stale != nil {
		return p.stale
	}
	if cur, ok := p.man.Platform[name]; ok && cur.SHA256 == sum(body) {
		return nil
	}
	e, err := p.put(ctx, body, 0o600, false)
	if err != nil {
		return err
	}
	p.man.Platform[name], p.dirty = e, true
	return nil
}

// Commit publishes everything staged as one manifest revision and returns
// its sequence number. With nothing staged it returns the current one. An
// uncertain commit requires Refresh and restaging against the re-read baseline;
// ErrSuperseded means another writer won.
func (p *Publisher) Commit(ctx context.Context) (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stale != nil {
		return 0, p.stale
	}
	if !p.dirty {
		return p.man.Seq, nil
	}
	// The readers refuse a manifest with a path past the cap
	// (checkManifest), so none is written: Open refuses to continue one and
	// Stage refuses to add one; this is the last line before the store.
	if err := manifestWithinCap(p.man); err != nil {
		return 0, err
	}
	out := p.man
	out.Seq = p.next
	body, err := json.Marshal(out)
	if err != nil {
		return 0, fmt.Errorf("hostfiles: marshal manifest: %w", err)
	}
	etag, err := p.s.Put(ctx, ManifestKey(p.prefix), body, p.etag)
	if errors.Is(err, release.ErrCASConflict) {
		// Only the exact body this attempt wrote can acknowledge this commit.
		// Earlier uncertain writes require Refresh and caller validation instead
		// of adopting an inflight body and publishing new candidates over it.
		cur, curEtag, gerr := p.s.Get(ctx, ManifestKey(p.prefix))
		switch {
		case gerr != nil:
			err = &CommitRecoveryReadError{Err: gerr}
		case bytes.Equal(cur, body):
			err, etag = nil, curEtag
		default:
			// This PUT did not apply, and a different body won. Preserve the
			// terminal ownership refusal; it must not trigger automatic refresh.
			return 0, fmt.Errorf("%w: %s", ErrSuperseded, p.prefix)
		}
	}
	if err != nil {
		p.stale = &RefreshRequiredError{Err: err}
		return 0, p.stale
	}
	p.man.Seq, p.etag, p.dirty = out.Seq, etag, false
	p.committed, p.committedBody = sum(body), body
	return out.Seq, nil
}

// Gen names the manifest revision last committed (or read at Open):
// "<seq>:<sha256 hex of its exact body>". A region HA release marker
// carries it as files_gen, and the keep decision compares it with the
// local record's. With no manifest committed yet it is "0:".
func (p *Publisher) Gen() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return fmt.Sprintf("%d:%s", p.man.Seq, p.committed)
}

// SetOrigins sets the manifest's carried origin set (Manifest.Origins),
// sorted and deduplicated. The same set is not a change; a different one
// goes out with the next Commit.
func (p *Publisher) SetOrigins(origins []string) {
	set := map[string]bool{}
	for _, o := range origins {
		if o != "" {
			set[o] = true
		}
	}
	out := make([]string, 0, len(set))
	for o := range set {
		out = append(out, o)
	}
	sort.Strings(out)
	p.mu.Lock()
	defer p.mu.Unlock()
	if slices.Equal(out, p.man.Origins) {
		return
	}
	p.man.Origins, p.dirty = out, true
}

func (p *Publisher) Dirty() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.dirty }

func (p *Publisher) Seq() int64 { p.mu.Lock(); defer p.mu.Unlock(); return p.man.Seq }

// Paths lists every path the manifest holds as present: published or
// skipped, not deleted.
func (p *Publisher) Paths() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for path, e := range p.man.Entries {
		if !e.Deleted {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

// pending is the last sequence number handed out, committed or not.
func (p *Publisher) pending() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.next
}
