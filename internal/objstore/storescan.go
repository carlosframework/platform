package objstore

import (
	"context"
	"errors"
	"path"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/release"
)

// scanInFlight is how many requests the name scan keeps in flight at most,
// across every scan in the process (#1653 A-minimal): ten creates at once
// still put at most this many scan requests in flight, not ten times it.
const scanInFlight = 32

// scanSlots is the one semaphore every scan's requests share. A request
// holds a slot only while it is being made (a listing's pages one after
// another), never while waiting on another request, so a scan cannot
// deadlock on its own slots. Each scan also runs its work on at most
// scanInFlight goroutines of its own, so a deployment of many stores
// queues its reads rather than parking a goroutine for each.
var scanSlots = make(chan struct{}, scanInFlight)

// errScanMatch is how a goroutine that found the bucket stops the scan.
// It never leaves storeNamingBucket.
var errScanMatch = errors.New("objstore: a store record names the bucket")

// storeNamingBucket scans every store record in the deployment for one other
// than (acct, app, env) that names bucket. Every FIRST grant pays for it, not
// only an operator's adopt: an adopt made before claims existed can hold a
// name shaped exactly like another account's minted one (#191), and nothing
// but the record says so. It walks with ListDirs, as mail.SweepLegacyRecords
// does, so it never lists a release artifact; a re-run skips it, because by
// then the walk holds the claim.
//
// It makes the requests it always has: the apps/ listing, each account's
// app listing, each app's store listing (on a claim-enabled store, with the
// strict listing's read of every listed record), then the app-level record
// and every environment record. Since #1653 (A-minimal, design §3) they run
// concurrently, by level, on at most scanInFlight workers and bounded by
// scanSlots across every scan: each account's listing is queued once apps/
// is listed, and each app's store listing, then its records, once its
// account's listing returns. A listing's later pages still follow its
// earlier ones. It counts them on ctx's trace (Step 0).
//
// It fails closed. The first error or match cancels the rest and drops
// what is still queued; the scan waits for every worker and answers that: a match is taken, an error is
// the error. Either refuses the grant, so with both found, either answer
// will do. "Not taken" is answered only when every listing page and every
// read has succeeded and none matched. On a scan that completes without a
// match over a tree that does not change meanwhile, it makes exactly the
// requests the sequential scan made; a match or an error may stop it with a
// different number made.
func storeNamingBucket(ctx context.Context, s release.Store, bucket, acct, app, env string) (taken bool, err error) {
	st := scanStatsFor(ctx)
	defer func() { st.finish(taken, err) }()
	_, strict := s.(release.AppMutationRunner)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	n := &nameScan{ctx: ctx, cancel: cancel, s: s, strict: strict, st: st,
		bucket: bucket, acct: acct, app: app, env: env}
	n.ready = sync.NewCond(&n.mu)
	n.spawn(n.root)
	for range scanInFlight {
		n.wg.Add(1)
		go n.work()
	}
	n.wg.Wait()
	switch {
	case n.first == nil:
		return false, nil
	case n.first == errScanMatch:
		return true, nil
	}
	return false, n.first
}

// nameScan is one storeNamingBucket run.
type nameScan struct {
	ctx    context.Context
	cancel context.CancelFunc
	s      release.Store
	strict bool
	st     *scanStats

	bucket, acct, app, env string

	wg sync.WaitGroup // the workers

	mu      sync.Mutex
	ready   *sync.Cond     // on mu: work queued, or the scan is over
	queue   []func() error // work not started yet
	pending int            // work queued or running
	first   error          // the first match or error, which ends the scan
}

// spawn queues f for a worker. f's error stops the scan.
func (n *nameScan) spawn(f func() error) {
	n.mu.Lock()
	n.queue = append(n.queue, f)
	n.pending++
	n.mu.Unlock()
	n.ready.Signal()
}

// work runs queued work until the scan is over: every piece of work done,
// or a match or an error found. Work is not started on a context already
// done, and that counts as an error, so that work skipped for a cancelled
// context is never mistaken for work done.
func (n *nameScan) work() {
	defer n.wg.Done()
	for {
		f, ok := n.next()
		if !ok {
			return
		}
		err := n.ctx.Err()
		if err == nil {
			err = f()
		}
		n.done(err)
	}
}

// next is the next piece of work, waiting for one while any is still
// running; false once the scan is over. Work still queued when a match or
// an error ends the scan is never started.
func (n *nameScan) next() (func() error, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for len(n.queue) == 0 && n.pending > 0 && n.first == nil {
		n.ready.Wait()
	}
	if n.first != nil || len(n.queue) == 0 {
		return nil, false
	}
	f := n.queue[0]
	n.queue[0] = nil
	n.queue = n.queue[1:]
	return f, true
}

// done ends one piece of work. Its error, the first, ends the scan and
// cancels every request in flight; the scan is also over when nothing is
// queued or running.
func (n *nameScan) done(err error) {
	n.mu.Lock()
	n.pending--
	if err != nil && n.first == nil {
		n.first = err
	}
	over := n.first != nil || n.pending == 0
	n.mu.Unlock()
	if err != nil {
		n.cancel()
	}
	if over {
		n.ready.Broadcast()
	}
}

// request makes one request (or one listing's pages) holding a slot.
func (n *nameScan) request(f func(ctx context.Context) error) error {
	select {
	case scanSlots <- struct{}{}:
	case <-n.ctx.Done():
		return n.ctx.Err()
	}
	defer func() { <-scanSlots }()
	if err := n.ctx.Err(); err != nil {
		return err
	}
	return f(n.ctx)
}

// root lists apps/ and starts each valid account's listing.
func (n *nameScan) root() error {
	var accts []string
	if err := n.request(func(ctx context.Context) error {
		var pages int
		var err error
		accts, pages, err = listDirsCounted(ctx, n.s, "apps/")
		n.st.pages[0].Add(int64(pages))
		return err
	}); err != nil {
		return err
	}
	for _, acctPrefix := range accts {
		a := path.Base(strings.TrimSuffix(acctPrefix, "/"))
		if !release.ValidAccount(a) {
			continue
		}
		n.st.accounts.Add(1)
		n.spawn(func() error { return n.account(a, acctPrefix) })
	}
	return nil
}

// account lists one account's apps and starts each valid app's stores.
func (n *nameScan) account(a, acctPrefix string) error {
	var apps []string
	if err := n.request(func(ctx context.Context) error {
		var pages int
		var err error
		apps, pages, err = listDirsCounted(ctx, n.s, acctPrefix)
		n.st.pages[1].Add(int64(pages))
		return err
	}); err != nil {
		return err
	}
	for _, appPrefix := range apps {
		p := path.Base(strings.TrimSuffix(appPrefix, "/"))
		if !release.ValidApp(p) {
			continue
		}
		n.st.apps.Add(1)
		n.spawn(func() error { return n.stores(a, p) })
	}
	return nil
}

// stores lists one app's stores and starts a read of each record: the
// app's own, whether or not it exists, and each environment's. On a strict
// store every listed key is checked before any read starts, and each listed
// record is read once to validate it (StrictStoreEnvironments) before its
// read as a record that may name the bucket.
func (n *nameScan) stores(a, p string) error {
	prefix := StoresPrefix(a, p)
	var keys []string
	if err := n.request(func(ctx context.Context) error {
		var pages int
		var err error
		keys, pages, err = listCounted(ctx, n.s, prefix)
		n.st.pages[2].Add(int64(pages))
		return err
	}); err != nil {
		return err
	}
	envs, err := scanStoreNames(a, p, prefix, keys, n.strict, n.st)
	if err != nil {
		return err
	}
	n.spawn(func() error { return n.record(a, p, "", false) })
	for _, e := range envs {
		n.spawn(func() error { return n.record(a, p, e, n.strict) })
	}
	return nil
}

// record validates one listed record when validate is set, then reads it
// as the scan does: a record other than the grant's own that names the
// bucket stops the scan with errScanMatch.
func (n *nameScan) record(a, p, e string, validate bool) error {
	if validate {
		if err := n.request(func(ctx context.Context) error { return scanValidate(ctx, n.s, a, p, e, n.st) }); err != nil {
			return err
		}
	}
	if a == n.acct && p == n.app && e == n.env {
		return nil
	}
	var named bool
	if err := n.request(func(ctx context.Context) error {
		var err error
		named, err = scanRecordNames(ctx, n.s, a, p, e, n.bucket, n.st)
		return err
	}); err != nil {
		return err
	}
	if named {
		return errScanMatch
	}
	return nil
}

// scanStoreNames names the environments a listing of one app's stores
// found, as StoreEnvironments does. On a claim-enabled store (strict)
// every listed key must be a store record's, and one that is not is a
// refusal (StrictStoreEnvironments); the listed records are then each
// validated by scanValidate.
func scanStoreNames(a, p, prefix string, keys []string, strict bool, st *scanStats) ([]string, error) {
	if !strict {
		envs := looseStoreNames(prefix, keys)
		st.stores.Add(int64(len(envs)))
		return envs, nil
	}
	envs := make([]string, 0, len(keys))
	seen := map[string]bool{}
	for _, key := range keys {
		name, err := strictStoreName(a, p, prefix, key)
		if err != nil {
			st.badKeys.Add(1)
			return nil, err
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		envs = append(envs, name)
	}
	st.stores.Add(int64(len(envs)))
	return envs, nil
}

// scanValidate is the strict listing's read of one listed record: it must
// be there and valid (StrictStoreEnvironments).
func scanValidate(ctx context.Context, s release.Store, a, p, e string, st *scanStats) error {
	st.strictGets.Add(1)
	rec, _, err := StrictGetIn(ctx, s, a, p, e)
	if err != nil {
		return err
	}
	if rec == nil {
		st.strictAbsent.Add(1)
		return listedAbsent(KeyIn(a, p, e))
	}
	st.strictFound.Add(1)
	return nil
}

// scanRecordNames reads one store record and reports whether it names
// bucket. An absent record names nothing.
func scanRecordNames(ctx context.Context, s release.Store, a, p, e, bucket string, st *scanStats) (bool, error) {
	st.gets.Add(1)
	rec, _, err := GetIn(ctx, s, a, p, e)
	if err != nil {
		return false, err
	}
	if rec == nil {
		st.absent.Add(1)
		return false, nil
	}
	st.found.Add(1)
	b, _ := recordNames(a, rec)
	return b == bucket, nil
}

// finish records the scan's outcome.
func (s *scanStats) finish(taken bool, err error) {
	switch {
	case err != nil:
		s.result.Store("error")
	case taken:
		s.result.Store("match")
	default:
		s.result.Store("none")
	}
}
