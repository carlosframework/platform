package consolebackup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
)

const (
	// pollEvery is how often the database is looked at for new writes. An
	// app's is 10 s, because it is copied once more as it goes to sleep; a
	// console never sleeps, so this is what a dead host can lose.
	pollEvery = time.Second
	// proveEvery is how often a whole sync is forced and waited for: what
	// LastGood means.
	proveEvery = time.Minute
	proveLimit = 45 * time.Second
	// tickEvery is how often the count goes up: the age from which an older
	// file of the same database put in its place is known to be behind.
	tickEvery = 10 * time.Minute
	// startLimit ends a start that is stuck, and cutKeep is when what one
	// that was cut off left is deleted: by then nothing writes there.
	startLimit = 15 * time.Minute
	cutKeep    = time.Hour
	// retryEvery spaces the attempts to start copying.
	retryEvery = time.Minute
	// daemonFresh is how recently another litestream's files beside the
	// database must have changed for it to count as running.
	daemonFresh = time.Hour
)

// State is what the copying is doing.
type State string

const (
	Starting State = "starting" // not copying yet, nothing wrong yet
	Copying  State = "copying"
	Refused  State = "refused" // the copy is another database's; a person decides
	Failing  State = "failing" // tried, and will try again
)

// Status is the runner's state for the alert and the backups page.
type Status struct {
	State State
	// LastGood is when every change so far was last known to be in the
	// bucket; zero when that has not happened since the console started.
	LastGood time.Time
	Started  time.Time
	// Problem is the last error in the operator's words, "" while copying.
	Problem string
}

// Config is what a Runner copies and where to.
type Config struct {
	DB     string // the database file
	Bucket string // the deployment bucket
	Region string // "" resolves as the AWS SDK does
	Store  release.Store
	Now    func() time.Time
	Logf   func(string, ...any)

	retry, prove, tick, keep time.Duration     // tests shorten them
	step                     func(name string) // tests: runs between the steps of a start or a restore
}

func (c *Config) defaults() {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
	if c.retry == 0 {
		c.retry = retryEvery
	}
	if c.prove == 0 {
		c.prove = proveEvery
	}
	if c.tick == 0 {
		c.tick = tickEvery
	}
	if c.keep == 0 {
		c.keep = lease.SnapshotRetention
	}
	if c.step == nil {
		c.step = func(string) {}
	}
}

// refusal is a reason only a person can clear.
type refusal struct{ msg string }

func (r *refusal) Error() string { return r.msg }

// waiting is a start that is put off until a lock is free.
type waiting struct{ msg string }

func (w *waiting) Error() string { return w.msg }

// overdueAfter is how long the copy may be behind before a person is told. A
// server that died leaves its lock for up to lease.LeaseTTL, which a restore
// waits out, so it is longer than that.
const overdueAfter = 20 * time.Minute

// Overdue is whether a person should look: the copy was refused, or no
// change has been known to reach the bucket for overdueAfter.
func (s Status) Overdue(now time.Time) bool {
	if s.Started.IsZero() {
		return false
	}
	since := s.Started
	if s.LastGood.After(since) {
		since = s.LastGood
	}
	return s.State == Refused || now.Sub(since) > overdueAfter
}

// Runner copies one database until it is stopped.
type Runner struct {
	cfg  Config
	done chan struct{}

	mu      sync.Mutex
	st      Status
	cancel  context.CancelFunc // nil until Start
	stopCtx context.Context    // bounds the last sync; set by Stop
	last    error              // why the last session ended; read once done is closed
}

// New is a Runner that has not started. A nil Runner, a console that keeps
// no copy, can be started and stopped too.
func New(cfg Config) *Runner {
	cfg.defaults()
	return &Runner{cfg: cfg, done: make(chan struct{}), st: Status{State: Starting}}
}

// Start begins copying in the background. It never fails and never waits:
// whatever goes wrong is in Status and is tried again.
func (r *Runner) Start() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cancel != nil || r.stopCtx != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.st.Started = cancel, r.cfg.Now()
	go r.run(ctx)
}

// Status is the current state.
func (r *Runner) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.st
}

// Stop copies what is left, releases the copy's lock so the next console
// starts copying at once, and returns when that is done or ctx ends. Call it
// when nothing writes the database any more.
func (r *Runner) Stop(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	if r.stopCtx == nil {
		r.stopCtx = ctx
	}
	cancel := r.cancel
	r.mu.Unlock()
	if cancel == nil {
		return errors.New("copying had not started")
	}
	cancel()
	select {
	case <-r.done:
		return r.last
	case <-ctx.Done():
		return fmt.Errorf("the last copy did not finish: %w", ctx.Err())
	}
}

func (r *Runner) set(state State, problem error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setLocked(state, problem)
}

func (r *Runner) setLocked(state State, problem error) {
	msg := ""
	if problem != nil {
		msg = problem.Error()
	}
	if msg != "" && (state != r.st.State || msg != r.st.Problem) {
		r.cfg.Logf("console: database copy: %s: %s", state, msg)
	}
	if state == Copying && r.st.State != Copying {
		r.cfg.Logf("console: database copy: copying to %s/%s", r.cfg.Bucket, Prefix)
	}
	r.st.State, r.st.Problem = state, msg
}

func (r *Runner) good(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setLocked(Copying, nil)
	r.st.LastGood = at
}

func (r *Runner) run(ctx context.Context) {
	defer close(r.done)
	for {
		err := r.session(ctx)
		var no *refusal
		var wait *waiting
		r.last = err
		if errors.As(err, &no) || ctx.Err() != nil && r.Status().State == Refused {
			r.last = nil // nothing of this database's was due to be copied
		}
		if ctx.Err() != nil {
			return
		}
		switch {
		case errors.As(err, &no):
			r.set(Refused, err)
		case errors.As(err, &wait):
			r.set(Starting, err)
		default:
			r.set(Failing, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.cfg.retry):
		}
	}
}

// session is one copy: from making its id to another console's taking over,
// the loss of its lock, or ctx ending, which is the console stopping and
// answers nil.
func (r *Runner) session(ctx context.Context) error {
	c := r.cfg
	if err := otherCopier(c.DB, c.Now()); err != nil {
		return err
	}
	from, err := agree(ctx, c)
	if err != nil {
		return err
	}
	// From here to the end of the start, so that one held up for long, in a
	// suspended server say, writes nothing once what it left is deleted.
	sctx, cancel := context.WithTimeout(ctx, startLimit)
	defer cancel()
	c.step("agreed")
	// With the lock of the copy it takes over from, so that nobody adds to
	// that one meanwhile: what agree sees now is how it ends.
	var held *lease.Held
	if from.o.ID != "" {
		if held, err = lockOf(sctx, c, from.o.ID); err != nil {
			return err
		}
		defer unlock(ctx, held)
		was := from.o.ID
		if from, err = agree(sctx, c); err != nil {
			return err
		}
		if from.o.ID != was {
			return errTaken
		}
	}
	o, etag, err := take(sctx, c, from.o, from.etag)
	if err != nil {
		return err
	}
	c.step("named")
	// Marked before the records go: agree needs the one or the other.
	m := mark{ID: o.Next, Prev: o.ID, Pos: from.end, Seq: max(o.Seq, from.m.Seq) + 1, At: c.Now()}
	if err := writeMark(sctx, c.DB, m); err != nil {
		return err
	}
	if err := dropRecords(c.DB); err != nil {
		return err
	}
	c.step("marked")
	rep, err := replicate(sctx, c, c.DB, o.Next)
	if err != nil {
		return err
	}
	c.step("copied")
	if held != nil {
		err = held.Err()
	}
	if err == nil {
		_, err = putOwner(sctx, c.Store, o.publish(c.Now(), m.Seq), etag)
	}
	if err != nil {
		abandon(rep)
		return err
	}
	if held != nil {
		unlock(ctx, held)
	}
	c.step("taken")
	return r.copy(ctx, rep, m.ID)
}

// lockOf takes the lock of the copy under id. Another console that copies
// there has it, and so for up to lease.LeaseTTL has one that died.
func lockOf(ctx context.Context, c Config, id string) (*lease.Held, error) {
	held, err := lease.Acquire(ctx, c.Bucket, idPrefix(id), c.Region)
	var other *lease.HeldError
	if errors.As(err, &other) {
		return nil, &waiting{fmt.Sprintf("A console that is running, or that ended without stopping, holds the copy until %s. Copying starts once it is free",
			other.ExpiresAt.UTC().Format(time.RFC3339))}
	}
	return held, err
}

// unlock gives a lock back, ctx ended or not. Twice does nothing more.
func unlock(ctx context.Context, held *lease.Held) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = held.Release(rctx) // nobody waits for it for long: it runs out
}

// take names a new id in owner.json, which was o at etag, so that a copy can
// be made under it.
func take(ctx context.Context, c Config, o owner, etag string) (owner, string, error) {
	o, err := tidy(ctx, c, o)
	if err != nil {
		return owner{}, "", err
	}
	o.Next = newID()
	etag, err = putOwner(ctx, c.Store, o, etag)
	return o, etag, err
}

// tidy is o with no id being made, every copy in the bucket named, and the
// past ones that are due deleted. Every write of owner.json but the one that
// publishes an id goes through it. Copies that nothing names, because
// owner.json was lost or a start wrote after its own was deleted, become the
// oldest of the past ones: a restore looks there last, and they go in time.
func tidy(ctx context.Context, c Config, o owner) (owner, error) {
	ids, err := strays(ctx, c)
	if err != nil {
		return owner{}, err
	}
	now := c.Now().UTC().Truncate(time.Second)
	o = o.end(now)
	for _, id := range ids {
		if id != o.ID && !slices.ContainsFunc(o.Past, func(p past) bool { return p.ID == id }) {
			o.Past = slices.Insert(o.Past, 0, past{ID: id, Until: now})
		}
	}
	o.Past = prune(ctx, c, o.Past)
	return o, nil
}

// replicate starts copying the database at path under id. A whole image of it
// is in the bucket when it returns.
func replicate(ctx context.Context, c Config, path, id string) (*lease.Replicator, error) {
	held, err := lease.Acquire(ctx, c.Bucket, idPrefix(id), c.Region)
	if err != nil {
		return nil, err
	}
	held.SetMonitorInterval(pollEvery)
	rep, err := held.Replicate(ctx, path, 0)
	if err != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return nil, errors.Join(err, held.Release(rctx))
	}
	return rep, nil
}

// errTaken is another copy made the current one.
var errTaken = errors.New("another console took the copy over")

// tick checks that id is still the current one, deletes the past copies that
// are due and raises the count, in the database and then in the bucket, so
// the database is never the one behind. A crash between the two leaves it
// ahead, which agrees.
func (r *Runner) tick(ctx context.Context, id string) error {
	o, etag, found, err := readOwner(ctx, r.cfg.Store)
	if err != nil {
		return err
	}
	if !found || o.ID != id {
		return errTaken
	}
	m, err := readMark(ctx, r.cfg.DB)
	if err != nil {
		return err
	}
	if o, err = tidy(ctx, r.cfg, o); err != nil {
		return err
	}
	o.Seq, o.At = max(o.Seq, m.Seq)+1, r.cfg.Now().UTC().Truncate(time.Second)
	if err := writeMark(ctx, r.cfg.DB, mark{ID: id, Seq: o.Seq, At: o.At}); err != nil {
		return err
	}
	_, err = putOwner(ctx, r.cfg.Store, o, etag)
	return err
}

// prune deletes the past copies that ended longer ago than a copy goes back,
// and what starts that were cut off left, and answers the ones that remain.
// None can become the current one again, whatever happens to owner.json. What
// it cannot delete it leaves for the next time.
func prune(ctx context.Context, c Config, all []past) (left []past) {
	for _, p := range all {
		keep := c.keep
		if p.Cut {
			keep = min(keep, cutKeep)
		}
		if c.Now().Sub(p.Until) <= keep {
			left = append(left, p)
			continue
		}
		keys, err := c.Store.List(ctx, idPrefix(p.ID)+"/")
		for _, k := range keys {
			if err == nil {
				err = c.Store.Delete(ctx, k)
			}
		}
		if err != nil {
			c.Logf("console: database copy: delete the copy that ended %s: %v", p.Until.Format(time.RFC3339), err)
			left = append(left, p)
		}
	}
	return left
}

// copy watches a running replicator until the lock is lost or ctx ends.
func (r *Runner) copy(ctx context.Context, rep *lease.Replicator, id string) error {
	every := time.NewTicker(r.cfg.prove)
	defer every.Stop()
	var ticked time.Time // so the first good sync is followed by one
	for {
		at := r.cfg.Now()
		sctx, cancel := context.WithTimeout(ctx, proveLimit)
		err := rep.SyncAndWait(sctx)
		cancel()
		if err == nil && time.Since(ticked) >= r.cfg.tick {
			tctx, cancel := context.WithTimeout(ctx, proveLimit)
			if err = r.tick(tctx, id); err == nil {
				ticked = time.Now()
			}
			cancel()
		}
		switch {
		case ctx.Err() != nil:
			return r.finish(rep)
		case errors.Is(err, errTaken):
			abandon(rep)
			return err
		case err == nil:
			r.good(at)
		default:
			r.set(Failing, err)
		}
		select {
		case <-ctx.Done():
			return r.finish(rep)
		case <-rep.Lost():
			err := rep.Err()
			abandon(rep)
			return fmt.Errorf("lost the copy's lock: %w", err)
		case <-every.C:
		}
	}
}

// abandon ends rep and sends nothing more: the copy may be another's now.
func abandon(rep *lease.Replicator) {
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	rep.Abandon(gone)
}

func (r *Runner) finish(rep *lease.Replicator) error {
	r.mu.Lock()
	ctx := r.stopCtx
	r.mu.Unlock()
	if err := rep.Err(); err != nil {
		abandon(rep)
		return fmt.Errorf("lost the copy's lock: %w", err)
	}
	if err := rep.Close(ctx); err != nil {
		return err
	}
	r.cfg.Logf("console: database copy: stopped, and up to date")
	return nil
}

// chooseCopy is what clears a refusal between two databases.
const chooseCopy = "To go back to the copy, stop the console and run: console restore. To keep this database and replace the copy, stop the console and run: console restore -adopt"

// errOlder is a database that lacks changes its own copy has.
var errOlder = &refusal{"This database is older than its copy in the bucket, so it isn't copied. " + chooseCopy}

// base is what a start takes over from.
type base struct {
	o    owner // zero, or with no ID, when there is no copy yet
	etag string
	end  ltx.TXID // the last change in the copy
	m    mark     // the database's
}

// agree is the bucket's owner, when this database may take over from it: it
// has every change its copy has. The replicator writes each to its records on
// this disk before it sends it, so records that end before the copy does are
// a disk put back from an earlier time, and so are none at all. A start that
// was cut off has dropped them, and its mark says where the copy ended then:
// one that has gone on since has another console at work.
func agree(ctx context.Context, c Config) (base, error) {
	o, etag, found, err := readOwner(ctx, c.Store)
	if err != nil {
		return base{}, err
	}
	m, err := readMark(ctx, c.DB)
	if err != nil {
		return base{}, err
	}
	if o.ID == "" {
		if lost, err := noOwner(ctx, c, o, found); err != nil {
			return base{}, err
		} else if lost {
			return base{}, &refusal{"The bucket holds a copy that doesn't say which console database it belongs to, so this one isn't copied. " + chooseCopy}
		}
		return base{o: o, etag: etag, m: m}, nil
	}
	var here ltx.TXID
	switch o.ID {
	case m.ID:
		if here, err = recordsEnd(c.DB); err != nil {
			return base{}, err
		}
	case m.Prev:
		here = m.Pos
	default:
		return base{}, &refusal{fmt.Sprintf("The copy in the bucket belongs to another console database (on %s since %s), so this one isn't copied. %s",
			nameOr(o.Host, "an unnamed server"), o.Since.UTC().Format(time.RFC3339), chooseCopy)}
	}
	end, err := copyEnd(ctx, c, o.ID)
	if err != nil {
		return base{}, err
	}
	if m.Seq < o.Seq || here < end {
		return base{}, errOlder
	}
	return base{o: o, etag: etag, end: end, m: m}, nil
}

// noOwner is whether there are copies and nothing says which is the current
// one. owner.json is written before the first of them, so it was lost.
func noOwner(ctx context.Context, c Config, o owner, found bool) (bool, error) {
	if found {
		return o.lost(), nil
	}
	ids, err := strays(ctx, c)
	return len(ids) > 0, err
}

// strays are the ids there are copies under.
func strays(ctx context.Context, c Config) (ids []string, err error) {
	keys, err := c.Store.List(ctx, Prefix+"/")
	for _, k := range keys {
		id, _, _ := strings.Cut(strings.TrimPrefix(k, Prefix+"/"), "/")
		if idRE.MatchString(id) && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, err
}

// copyEnd is the last change in the copy under id.
func copyEnd(ctx context.Context, c Config, id string) (ltx.TXID, error) {
	keys, err := c.Store.List(ctx, idPrefix(id)+"/")
	return newest(keys), err
}

// recordsEnd is the last change in the replicator's records of the database
// at db, 0 when there are none.
func recordsEnd(db string) (ltx.TXID, error) {
	var here []string
	err := filepath.WalkDir(recordsDir(db), func(path string, _ os.DirEntry, err error) error {
		here = append(here, path)
		return err
	})
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return newest(here), err
}

// newest is the last change in the replicator's files among names.
func newest(names []string) (last ltx.TXID) {
	for _, n := range names {
		if _, to, err := ltx.ParseFilename(filepath.Base(n)); err == nil {
			last = max(last, to)
		}
	}
	return last
}

func nameOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// otherCopier refuses when a separate litestream is copying the same file:
// each would move the write-ahead log on under the other.
func otherCopier(db string, now time.Time) error {
	dir := filepath.Join(filepath.Dir(db), "."+filepath.Base(db)+"-litestream")
	var newest time.Time
	err := filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err == nil && fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
		return nil // a file gone since the listing is a copier at work: its directory says so
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if now.Sub(newest) < daemonFresh {
		return &refusal{fmt.Sprintf("Another litestream is copying this database (%s changed at %s). Stop it, or unset CONSOLE_DB_BACKUP",
			dir, newest.UTC().Format(time.RFC3339))}
	}
	return nil
}
