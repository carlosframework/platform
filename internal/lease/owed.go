package lease

// Release obligations (r3.3): a release marker this process could not
// write. They are lease's own, not the caller's. Each is on disk, fsynced,
// before the *ObligationError that reports it is returned, so no caller
// can drop one and a restart finds it again. An obligation ends only when
// its marker PUT succeeds or answers 412 (the lease it released is no
// longer ours). Expiry never ends one: an expired HA lock is not free to
// another box, so the marker is what lets the host go.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
)

// ErrObligationVoid is RetryObligation's answer when the marker's
// condition fails: the lock changed since the lease it releases, so there
// is nothing of ours left to release.
var ErrObligationVoid = errors.New("lease: the marker's lease is no longer ours")

// ErrNoObligationStore refuses an HA acquire before SetObligationDir: a
// failed release of the lease it would take could not be kept.
var ErrNoObligationStore = errors.New("lease: no obligation store; HA acquire refused")

// errNotLanded is an attempt at a take in doubt that found the lock as it
// was before the take: nothing to release, yet.
var errNotLanded = errors.New("lease: the take has not landed")

// Obligation is one owed marker write: Body to s3://Bucket/Key, If-Match
// ETag, signed for Region.
//
// Sent, when set, is a renewal this process sent without getting the
// answer: a lock that is exactly Sent is released too, whatever its ETag
// (#2178).
//
// With Takes the obligation is one for takes in doubt instead: ETag is the
// lock they were all conditional on ("" for none), Body and Sent are unset,
// and only a lock that is exactly what one of them sent is released, with
// that one's marker. There can be several, as in an outage one wake follows
// another.
type Obligation struct {
	Bucket, Region, Key, ETag string
	Body                      []byte
	Sent                      []byte
	Takes                     []OwedTake
}

// OwedTake is a take in doubt: the lock it sent, and the marker that
// releases it. The marker is its own: two takes over one lock can differ in
// generation name and bound.
type OwedTake struct {
	Sent, Marker []byte
	at           time.Time // when it was owed (owedNow)
}

// markerOver is the marker to write over body, a lock read at o's key, nil
// when it is not one this obligation's process sent.
func (o Obligation) markerOver(body []byte) []byte {
	if len(o.Sent) > 0 && bytes.Equal(body, o.Sent) {
		return o.Body
	}
	for _, t := range o.Takes {
		if bytes.Equal(body, t.Sent) {
			return t.Marker
		}
	}
	return nil
}

// ObligationError reports a release whose marker write failed. The
// obligation is already persisted (unless Err says it is pending in
// memory only) and lease retries it: RetryPending, and AcquireHA before
// it reads that key's lock.
type ObligationError struct {
	Obligation Obligation
	Err        error
}

func (e *ObligationError) Error() string {
	return fmt.Sprintf("lease: release marker owed for s3://%s/%s (If-Match %s): %v", e.Obligation.Bucket, e.Obligation.Key, e.Obligation.ETag, e.Err)
}

func (e *ObligationError) Unwrap() error { return e.Err }

// Retry spacing for a pending obligation: a minute after it failed,
// doubling to ten minutes. AcquireHA's retry of its own key ignores it.
const (
	owedFirstRetry = time.Minute
	owedMaxRetry   = 10 * time.Minute
)

// takeLandsWithin is how long after a take failed it can still land. S3
// refuses a request signed over 15 minutes from its own clock, so one from
// a box whose clock is 15 minutes ahead can be admitted for 30; the rest is
// margin. A lock read later than that, and still as it was before the take,
// ends the doubt.
//
// It is also the only thing that ever drops a take while its condition
// holds: one dropped for any other reason, a count say, could still land
// and be nobody's. A take is under a kilobyte, so even a wake that fails ten
// times a second all that time keeps a few megabytes.
const takeLandsWithin = 35 * time.Minute

type owedEntry struct {
	o       Obligation
	onDisk  bool
	next    time.Time     // RetryPending skips it until then
	backoff time.Duration // the wait after the next failure is twice this, at most owedMaxRetry
}

// owed is the process's obligation store. dir is "" until SetObligationDir.
var owed struct {
	mu      sync.Mutex
	dir     string
	pending map[string]*owedEntry // by obligationID
}

// owedNow is the store's clock (a test seam for the retry spacing).
var owedNow = time.Now

func obligationID(bucket, key string) string {
	sum := sha256.Sum256([]byte(bucket + "/" + key))
	return hex.EncodeToString(sum[:])
}

// obligationFile is an obligation's on-disk form.
type obligationFile struct {
	V      int    `json:"v"`
	Bucket string `json:"bucket"`
	Region string `json:"region"`
	Key    string `json:"key"`
	ETag   string `json:"etag"`
	Body   []byte `json:"body"`
	// Sent is Obligation.Sent. A release before #2178 ignores it, and
	// retries the marker on ETag alone as it always did.
	Sent []byte `json:"sent,omitempty"`
}

// SetObligationDir names the directory obligations are kept in, creating
// it, and loads every obligation already there as pending. The agent calls
// it once at start, before any HA acquire. A file it cannot read is an
// error, and the store stays unset: an obligation is never dropped
// because it could not be read.
func SetObligationDir(dir string) error {
	if dir == "" {
		return errors.New("lease: an empty obligation directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("lease: obligation directory: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("lease: obligation directory: %w", err)
	}
	loaded := map[string]Obligation{}
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue // a directory, or a temporary file a crash left before its rename
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("lease: obligation %s: %w", name, err)
		}
		var f obligationFile
		if err := json.Unmarshal(raw, &f); err != nil {
			return fmt.Errorf("lease: obligation %s: %w", name, err)
		}
		if f.V != 1 || f.Bucket == "" || f.Key == "" || f.ETag == "" || len(f.Body) == 0 || obligationID(f.Bucket, f.Key)+".json" != name {
			return fmt.Errorf("lease: obligation %s is not one this package wrote", name)
		}
		loaded[strings.TrimSuffix(name, ".json")] = Obligation{Bucket: f.Bucket, Region: f.Region, Key: f.Key, ETag: f.ETag, Body: f.Body, Sent: f.Sent}
	}
	owed.mu.Lock()
	defer owed.mu.Unlock()
	if owed.pending == nil {
		owed.pending = map[string]*owedEntry{}
	}
	for id, o := range loaded {
		if _, ok := owed.pending[id]; !ok {
			owed.pending[id] = &owedEntry{o: o, onDisk: true}
		}
	}
	owed.dir = dir
	return nil
}

// RestartObligationsForTest is an agent restart as the obligation store
// sees it, for tests outside this package: the pending set in memory is
// dropped and dir is loaded again (SetObligationDir), so only what was
// persisted survives. Production code never calls it.
func RestartObligationsForTest(dir string) error {
	owed.mu.Lock()
	owed.pending, owed.dir = nil, ""
	owed.mu.Unlock()
	return SetObligationDir(dir)
}

// ProcessStateForTest snapshots this process's lease state, the box
// SetSelf named and the obligation store (its directory and what is
// pending), and returns the function that puts it back: for tests outside
// this package that set them, so one test's box and store never leak into
// the next. Production code never calls it.
func ProcessStateForTest() (restore func()) {
	s := self.Load()
	owed.mu.Lock()
	dir, pending := owed.dir, maps.Clone(owed.pending)
	owed.mu.Unlock()
	return func() {
		self.Store(s)
		owed.mu.Lock()
		owed.dir, owed.pending = dir, pending
		owed.mu.Unlock()
	}
}

func ObligationStoreReady() bool { return obligationStoreSet() }

func obligationStoreSet() bool {
	owed.mu.Lock()
	defer owed.mu.Unlock()
	return owed.dir != ""
}

// owe records o as pending, writes it to the store and returns the
// *ObligationError reporting cause. A write that fails leaves it pending
// in memory, and the error says so; RetryPending writes it again.
func owe(o Obligation, cause error) error {
	owed.mu.Lock()
	defer owed.mu.Unlock()
	if owed.pending == nil {
		owed.pending = map[string]*owedEntry{}
	}
	e := &owedEntry{o: o, next: owedNow().Add(owedFirstRetry), backoff: owedFirstRetry}
	owed.pending[obligationID(o.Bucket, o.Key)] = e
	if err := persistLocked(o); err != nil {
		return &ObligationError{Obligation: o, Err: fmt.Errorf("%w; the obligation is pending in memory only, not on disk: %v", cause, err)}
	}
	e.onDisk = true
	return &ObligationError{Obligation: o, Err: cause}
}

// oweTakes records open, an acquire's takes over one lock that failed and
// may have landed or may still land, so that the lock one wrote is
// released: by this process's next acquire of the key, or by RetryPending.
// Nothing ran under any of them.
//
// It is kept in memory only. A restarted agent has acquired nothing yet, so
// the same-box proof takes the lock once it has run out; and an earlier
// release reading the file would write the marker over the lock the take
// was conditional on.
func oweTakes(bucket, region, key string, base hafresh.Marker, me hafresh.Self, open []sentTake) {
	now := owedNow()
	o := Obligation{Bucket: bucket, Region: region, Key: key, ETag: open[0].view.ETag}
	for _, s := range open {
		marker, err := hafresh.MarkerBody(s.lease.Generation, unusedMarker(baseOf(base, me), s.genName, s.view))
		if err != nil {
			log.Printf("lease: %s: a take in doubt cannot be owed its release: %v", key, err)
			continue
		}
		o.Takes = append(o.Takes, OwedTake{Sent: s.body, Marker: marker, at: now})
	}
	if len(o.Takes) == 0 {
		return
	}
	owed.mu.Lock()
	defer owed.mu.Unlock()
	if owed.pending == nil {
		owed.pending = map[string]*owedEntry{}
	}
	id := obligationID(bucket, key)
	if e := owed.pending[id]; e != nil && len(e.o.Takes) > 0 && e.o.ETag == o.ETag {
		// Oldest first. Only the entry pending is ever added to, under
		// owed.mu, so the one it replaces still reads its own takes.
		kept := e.o.Takes
		for len(kept) > 0 && now.Sub(kept[0].at) > takeLandsWithin {
			kept = kept[1:]
		}
		o.Takes = append(kept, o.Takes...)
	}
	owed.pending[id] = &owedEntry{o: o, next: now.Add(owedFirstRetry), backoff: owedFirstRetry}
	log.Printf("lease: %s: a take failed and may have landed; its release is owed until the lock says", key)
}

// persistLocked writes o's file: a temporary file, fsynced, renamed into
// place, and the directory fsynced. owed.mu is held.
func persistLocked(o Obligation) error {
	if owed.dir == "" {
		return ErrNoObligationStore
	}
	data, err := json.Marshal(obligationFile{V: 1, Bucket: o.Bucket, Region: o.Region, Key: o.Key, ETag: o.ETag, Body: o.Body, Sent: o.Sent})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(owed.dir, ".owed-*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	serr := tmp.Sync()
	cerr := tmp.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(owed.dir, obligationID(o.Bucket, o.Key)+".json")); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return syncDir(owed.dir)
}

// discharge removes the obligation e, if it is still the pending one for
// its key: its file first, then the entry. A file that cannot be removed
// keeps the entry pending; its next retry answers 412 and tries again.
func discharge(e *owedEntry) error {
	owed.mu.Lock()
	defer owed.mu.Unlock()
	id := obligationID(e.o.Bucket, e.o.Key)
	if owed.pending[id] != e {
		return nil // replaced by a newer obligation for the key, or already gone
	}
	if owed.dir != "" && len(e.o.Takes) == 0 {
		if err := os.Remove(filepath.Join(owed.dir, id+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("lease: remove settled obligation: %w", err)
		}
		if err := syncDir(owed.dir); err != nil {
			return fmt.Errorf("lease: remove settled obligation: %w", err)
		}
	}
	delete(owed.pending, id)
	return nil
}

// failed spaces e's next retry after a failed attempt.
func failed(e *owedEntry) {
	owed.mu.Lock()
	defer owed.mu.Unlock()
	e.backoff = min(2*e.backoff, owedMaxRetry)
	if e.backoff <= 0 {
		e.backoff = owedFirstRetry
	}
	e.next = owedNow().Add(e.backoff)
}

func pendingFor(bucket, key string) *owedEntry {
	owed.mu.Lock()
	defer owed.mu.Unlock()
	return owed.pending[obligationID(bucket, key)]
}

// supersede ends the doubt about the takes in e, if any: a later take of the
// same key has won, so the lock they were all conditional on is gone.
func supersede(e *owedEntry) {
	if e != nil && len(e.o.Takes) > 0 {
		_ = discharge(e) // no file to remove: it cannot fail
	}
}

// settle is one retry of e: discharged on success or ErrObligationVoid,
// else spaced out and returned as its *ObligationError.
func settle(ctx context.Context, e *owedEntry) error {
	asked := owedNow() // before the read: a take can land while it answers
	err := RetryObligation(ctx, e.o)
	if err == nil || errors.Is(err, ErrObligationVoid) {
		return discharge(e)
	}
	if errors.Is(err, errNotLanded) {
		if last := e.o.Takes[len(e.o.Takes)-1]; asked.Sub(last.at) > takeLandsWithin {
			return discharge(e)
		}
		failed(e)
		return nil // nothing is owed yet, and a new take is conditional on the same lock
	}
	failed(e)
	return &ObligationError{Obligation: e.o, Err: err}
}

// RetryObligation writes o's marker again, If-Match its ETag: nil once it
// lands, ErrObligationVoid if the condition fails (412), or the error. It
// never reads the lock's expiry. It does not change the pending set;
// RetryPending and AcquireHA do.
func RetryObligation(ctx context.Context, o Obligation) error {
	client, _, err := newLeaserClient(ctx, o.Region)
	if err != nil {
		return err
	}
	return putMarker(ctx, client, o)
}

// PendingObligations is every obligation not yet settled, by key.
func PendingObligations() []Obligation {
	owed.mu.Lock()
	defer owed.mu.Unlock()
	out := make([]Obligation, 0, len(owed.pending))
	for _, e := range owed.pending {
		out = append(out, e.o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bucket+"/"+out[i].Key < out[j].Bucket+"/"+out[j].Key })
	return out
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil // no directory fsync there; the agent that relies on this runs on Linux
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	serr := d.Sync()
	return errors.Join(serr, d.Close())
}

// RetryPending retries every pending obligation that is due, one PUT
// each: a minute after it failed, then doubling, to at most ten minutes
// apart. One that lands, or answers 412, is discharged (its file goes);
// any other answer keeps it and is returned. An obligation still pending
// in memory only is written to the store again first.
func RetryPending(ctx context.Context) error {
	var errs []error
	owed.mu.Lock()
	now := owedNow()
	var due []*owedEntry
	for _, e := range owed.pending {
		if !e.onDisk && len(e.o.Takes) == 0 && owed.dir != "" {
			if err := persistLocked(e.o); err != nil {
				errs = append(errs, &ObligationError{Obligation: e.o, Err: fmt.Errorf("still pending in memory only, not on disk: %w", err)})
			} else {
				e.onDisk = true
			}
		}
		if !now.Before(e.next) {
			due = append(due, e)
		}
	}
	owed.mu.Unlock()
	sort.Slice(due, func(i, j int) bool { return due[i].o.Bucket+"/"+due[i].o.Key < due[j].o.Bucket+"/"+due[j].o.Key })
	for _, e := range due {
		if err := settle(ctx, e); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
