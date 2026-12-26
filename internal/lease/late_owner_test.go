package lease

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// Orders of events around uploads still in flight from earlier owners of a
// database. TestMeasureLateUploads runs a seeded sample of them, on
// different trees to compare them (LM_N, LM_SEED, LM_SHARD=i/n). The store's
// compaction and snapshot monitors run, as in production. Every line says
// what was in flight and whether it landed; a case where nothing was is not
// counted.

type lmUpload struct {
	level  int
	lo, hi ltx.TXID
	raw    []byte
}

func (u *lmUpload) String() string {
	if u == nil {
		return "-"
	}
	return fmt.Sprintf("L%d[%d-%d]", u.level, u.lo, u.hi)
}

// lmWire is one process's connection to the store.
type lmWire struct {
	litestream.ReplicaClient
	mu     sync.Mutex
	pass   int  // uploads (level 0 and 9) let through; -1 is all
	l9     bool // snapshots always pass
	hold   bool // the next one after those is held, in flight
	merged bool // a compaction's can be the one
	held   *lmUpload
	onHold func()
	first  func() // before the process's first level-0 upload

	noMerges bool          // its compactions are refused
	gate     chan struct{} // its level-1 compactions wait here before they read
	merges   chan struct{} // told when a level-1 file is stored
}

var errLMDown = errors.New("no route to host")

// LTXFiles holds a level-1 compaction at the gate, before it has read what it
// merges. Only a compaction lists level 0 from a position; everything else
// lists all of it. The listing of its own level before that isn't held: it
// can be made under a lock the start's first sync takes.
func (c *lmWire) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	if level == 0 && seek > 0 && c.gate != nil {
		select {
		case <-c.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.ReplicaClient.LTXFiles(ctx, level, seek, useMetadata)
}

func (c *lmWire) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if c.noMerges && level > 0 && level < litestream.SnapshotLevel {
		return nil, errLMDown
	}
	info, err := c.write(ctx, level, lo, hi, r)
	if level == 1 && err == nil && c.merges != nil {
		select {
		case c.merges <- struct{}{}:
		default:
		}
	}
	return info, err
}

func (c *lmWire) write(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level == 0 {
		c.mu.Lock()
		f := c.first
		c.first = nil
		c.mu.Unlock()
		if f != nil {
			f()
		}
	}
	c.mu.Lock()
	if c.pass < 0 || (c.l9 && level != 0) || (level > 0 && level < litestream.SnapshotLevel && c.pass > 0) {
		c.mu.Unlock()
		return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
	}
	if c.pass > 0 {
		c.pass--
		c.mu.Unlock()
		return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
	}
	defer c.mu.Unlock()
	if !c.hold || c.held != nil || (level > 0 && level < litestream.SnapshotLevel && !c.merged) {
		return nil, errLMDown
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	c.held = &lmUpload{level, lo, hi, raw}
	if c.onHold != nil {
		c.onHold()
	}
	return nil, errLMDown
}

func (c *lmWire) set(pass int, hold bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pass, c.hold = pass, hold
}

func (c *lmWire) got() *lmUpload {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}

// lmLand stores u, under the store's own rule: a level-0 file of a range is
// only ever created.
func lmLand(replica string, u *lmUpload) string {
	p := filepath.Join(replica, "ltx", fmt.Sprint(u.level), ltx.FormatFilename(u.lo, u.hi))
	if u.level == 0 && u.lo < u.hi {
		if _, err := os.Stat(p); err == nil {
			return "refused"
		}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		panic(err)
	}
	tmp := p + ".late"
	if err := os.WriteFile(tmp, u.raw, 0o644); err != nil {
		panic(err)
	}
	if err := os.Rename(tmp, p); err != nil {
		panic(err)
	}
	return "landed"
}

// lmCopyBox is a box's disk at this instant, as a killed process leaves it.
func lmCopyBox(from, to string) error {
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	return filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		if strings.HasSuffix(p, "-shm") || strings.HasSuffix(p, ".tmp") {
			return nil
		}
		raw, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			return nil
		} else if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), raw, 0o644)
	})
}

type lmCase struct {
	ahead   int  // how far the snapshot is ahead of level 0
	u1      int  // the first owner's upload in flight: when it lands
	second  int  // 0 none, 1 the same box again, 2 a new box
	sent    int  // the second owner's uploads that arrive before the one in flight
	u2      int  // when that one lands
	merged  bool // it can be a compaction's
	swap    bool // the second lands before the first, at the same moment
	same    bool // the last owner is on the same box as the one before
	pre     bool // its process has written before it replicates
	slow    bool // its first upload takes long enough for the monitors to run
	during  bool // its monitor compacts level 1 while its first upload is under way, and not before
	before  int  // its rows before the late ones land
	daily   bool // its daily snapshot runs before they land
	compact int  // level-1 compaction: 0 none, 1 before they land, 2 after, 3 both
	after   int
}

const ( // when an upload in flight lands
	lmNever = iota
	lmPre   // before the last owner starts
	lmMid   // while its first upload is under way
	lmPost  // after its first rows
)

func lmPick(r *rand.Rand) lmCase {
	c := lmCase{ahead: []int{0, 1, 1, 3, 6}[r.Intn(5)], u1: r.Intn(4), second: r.Intn(3), sent: []int{0, 0, 1, 3}[r.Intn(4)],
		swap: r.Intn(2) == 0, same: r.Intn(2) == 0, pre: r.Intn(2) == 0, before: []int{1, 4, 12}[r.Intn(3)],
		daily: r.Intn(3) == 0, compact: r.Intn(4), after: []int{0, 3}[r.Intn(2)]}
	c.u2 = 1 + r.Intn(3)
	if c.second == 0 {
		c.u2, c.sent = lmNever, 0
		if c.u1 == lmNever {
			c.u1 = 1 + r.Intn(3)
		}
	}
	c.merged = r.Intn(5) == 0
	c.slow = (c.u1 == lmMid || c.u2 == lmMid) && r.Intn(2) == 0
	return c
}

func TestMeasureLateUploads(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("LM_N"))
	if n == 0 {
		t.Skip("set LM_N")
	}
	seed, _ := strconv.ParseInt(os.Getenv("LM_SEED"), 10, 64)
	shard, of := 0, 1
	_, _ = fmt.Sscanf(os.Getenv("LM_SHARD"), "%d/%d", &shard, &of)
	only := os.Getenv("LM_ONLY")
	shutdownSyncTimeout.Store(int64(50 * time.Millisecond))
	defer shutdownSyncTimeout.Store(int64(litestream.DefaultShutdownSyncTimeout))
	rng := rand.New(rand.NewSource(seed))
	for i := range n {
		c := lmPick(rng)
		if i%of != shard || (only != "" && only != fmt.Sprint(i)) {
			continue
		}
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			out := lmRun(t, c)
			fmt.Printf("LM|%d|%+v|%s\n", i, c, out)
		})
	}
}

// Orders that lose rows on one numbering or another. Every one has to have
// had its uploads in flight, and landed them.
func TestLateUploadsNamed(t *testing.T) {
	shutdownSyncTimeout.Store(int64(50 * time.Millisecond))
	defer shutdownSyncTimeout.Store(int64(litestream.DefaultShutdownSyncTimeout))
	for name, c := range map[string]lmCase{
		"level again when the second lands":           {ahead: 1, u1: lmPre, second: 1, u2: lmPost, same: true, pre: true, before: 1},
		"with a compaction before":                    {ahead: 1, u1: lmPre, second: 1, u2: lmPost, same: true, pre: true, before: 1, compact: 1, after: 3},
		"with a compaction after":                     {ahead: 1, u1: lmPre, second: 1, u2: lmPost, same: true, pre: true, before: 4, compact: 2, after: 3},
		"a compaction during the start":               {ahead: 3, second: 1, u2: lmMid, pre: true, during: true, before: 1},
		"a compaction during the start, the same box": {ahead: 3, second: 1, u2: lmMid, same: true, pre: true, during: true, before: 1, after: 3},
	} {
		t.Run(name, func(t *testing.T) {
			out := lmRun(t, c)
			if !strings.HasPrefix(out, "ok|then ok|then ok|") || !strings.Contains(out, "ed,") && !strings.Contains(out, "ed|") ||
				c.during && !strings.Contains(out, "compacted meanwhile") {
				t.Error(out)
			} else {
				t.Log(out)
			}
		})
	}
}

func lmRun(t *testing.T, c lmCase) string {
	ctx := context.Background()
	replica := t.TempDir()
	useContinuityDir(t)
	box := t.TempDir()
	path := func() string { return filepath.Join(box, "app.db") }
	seedDB(t, path())
	backend := &lockStore{}
	start := func(ctx context.Context, w *lmWire) (*Replicator, error) {
		h := localHeld(t, backend, 10*time.Second)
		h.replicaClient = w
		return h.Replicate(ctx, path(), 0)
	}
	// An earlier owner's compaction would leave a level 1 file too young for
	// the last owner's to follow.
	wire := func() *lmWire {
		return &lmWire{ReplicaClient: serialFile(replica), pass: -1, noMerges: c.during}
	}
	restore := func() error {
		box = t.TempDir()
		ok, err := restoreFrom(ctx, lsfile.NewReplicaClient(replica), path(), 0)
		if err == nil && !ok {
			err = errors.New("nothing there")
		}
		return err
	}
	exec := func(app *sql.DB, q string) {
		if _, err := app.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	ins := func(app *sql.DB, who string, i int) {
		exec(app, fmt.Sprintf(`INSERT INTO t (body) VALUES ('%s %d' || hex(zeroblob(6000)))`, who, i))
	}
	kill := func(app *sql.DB, r *Replicator, copied string) {
		app.Close()
		if r != nil {
			r.Abandon(ctx)
		}
		box, backend = copied, &lockStore{}
	}

	// The first owner: healthy, then its uploads stop with one in flight.
	w1 := wire()
	app := openWakeApp(t, path())
	r, err := start(ctx, w1)
	if err != nil {
		t.Fatal(err)
	}
	exec(app, `CREATE TABLE only_old (body TEXT)`)
	exec(app, `INSERT INTO only_old (body) VALUES ('at first')`)
	exec(app, `CREATE TABLE only_new (body TEXT)`)
	exec(app, `INSERT INTO only_new (body) VALUES ('at first')`)
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	w1.mu.Lock()
	w1.pass, w1.hold, w1.l9 = 0, c.u1 != lmNever, true
	w1.mu.Unlock()
	for i := range 6 {
		ins(app, "first", i)
		if err := r.db.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		if i+1 == c.ahead {
			if _, err := r.db.Snapshot(ctx); err != nil {
				t.Fatal(err)
			}
		}
		_ = r.db.Replica.Sync(ctx) // refused, or held
	}
	exec(app, `UPDATE only_old SET body = 'after the snapshot'`)
	if err := r.db.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	disk := t.TempDir()
	if err := lmCopyBox(box, disk); err != nil {
		t.Fatal(err)
	}
	kill(app, r, disk)
	u1 := w1.got()

	// The second owner is lost with one upload in flight too: at its start,
	// or once it runs.
	var u2 *lmUpload
	if c.second != 0 {
		if c.second == 2 {
			if err := restore(); err != nil {
				return "UNCOUNTED|the second owner could not restore"
			}
		}
		disk := t.TempDir()
		w2, was := wire(), box
		w2.pass, w2.hold, w2.merged = c.sent, true, c.merged
		lctx, die := context.WithCancel(ctx)
		w2.onHold = func() {
			if err := lmCopyBox(was, disk); err != nil {
				t.Errorf("copy: %v", err)
			}
			go die()
		}
		app := openWakeApp(t, path())
		exec(app, `INSERT INTO t (body) VALUES ('second, before it replicates')`)
		r, err := start(lctx, w2)
		for i := 0; err == nil && w2.got() == nil && i < 12; i++ {
			ins(app, "second", i)
			if serr := r.db.Sync(ctx); serr != nil {
				break
			}
			_ = r.db.Replica.Sync(ctx)
		}
		die()
		u2 = w2.got()
		if u2 == nil {
			kill(app, r, was)
			return fmt.Sprintf("UNCOUNTED|the second owner had nothing in flight (%v)", err)
		}
		kill(app, r, disk)
	}
	if c.u1 != lmNever && u1 == nil {
		return "UNCOUNTED|the first owner had nothing in flight"
	}

	var said []string
	landed := map[*lmUpload]bool{}
	landAt := func(when int) {
		one := func(at int, u *lmUpload) {
			if at != when || u == nil {
				return
			}
			if landed[u] {
				t.Fatalf("%s landed twice", u)
			}
			landed[u] = true
			said = append(said, u.String()+" "+lmLand(replica, u))
		}
		if c.swap {
			one(c.u2, u2)
			one(c.u1, u1)
		} else {
			one(c.u1, u1)
			one(c.u2, u2)
		}
	}
	result := func(s string) string { return s + "|" + strings.Join(said, ", ") + "|" + lmListing(replica) }

	// The last owner.
	if !c.same {
		if err := restore(); err != nil {
			return "UNCOUNTED|the last owner could not restore, before anything landed"
		}
	}
	landAt(lmPre)
	w := wire()
	if c.during {
		w.noMerges, w.gate, w.merges = false, make(chan struct{}), make(chan struct{}, 1)
	}
	w.first = func() { // a start that waits on no upload sends it with the first row
		landAt(lmMid)
		if c.during {
			close(w.gate)
			select {
			case <-w.merges:
				said = append(said, "compacted meanwhile")
			case <-time.After(15 * time.Second):
				said = append(said, "NO COMPACTION meanwhile")
			}
		}
		if c.slow {
			time.Sleep(1300 * time.Millisecond) // the monitors retry after 1 s
		}
	}
	app = openWakeApp(t, path())
	if c.pre {
		exec(app, `INSERT INTO t (body) VALUES ('last, before it replicates')`)
		exec(app, `UPDATE only_new SET body = 'by the last owner'`)
	}
	defer app.Close()
	starts := 0
	for r = nil; r == nil && starts < 3; starts++ {
		sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		r, err = start(sctx, w)
		cancel()
		backend = &lockStore{}
	}
	if r == nil {
		return result("STUCK: " + strings.ReplaceAll(err.Error(), "\n", " "))
	}
	compact := func() {
		for _, lvl := range []int{1, 2} {
			if err := CompactForTest(r, lvl); err != nil && !errors.Is(err, litestream.ErrNoCompaction) {
				said = append(said, fmt.Sprintf("L%d compaction: %v", lvl, err))
			}
		}
	}
	row := func(i int) error {
		ins(app, "last", i)
		return r.SyncAndWait(ctx)
	}
	bad := func(err error) string {
		r.Abandon(ctx)
		return result("STUCK: " + strings.ReplaceAll(err.Error(), "\n", " "))
	}
	for i := range c.before {
		if err := row(i); err != nil {
			return bad(err)
		}
	}
	if c.daily {
		if _, err := r.db.Snapshot(ctx); err != nil {
			return bad(err)
		}
	}
	if c.compact&1 != 0 {
		compact()
	}
	landAt(lmPost)
	if c.compact&2 != 0 {
		compact()
	}
	for i := range c.after {
		if err := row(c.before + i); err != nil {
			return bad(err)
		}
	}
	if err := r.SyncAndWait(ctx); err != nil {
		return bad(err)
	}
	if (u1 != nil) != landed[u1] || (u2 != nil) != landed[u2] {
		return "UNCOUNTED|an upload in flight never landed"
	}
	verdict := lmCompare(t, path(), replica)
	if _, err := r.db.Snapshot(ctx); err != nil {
		return bad(err)
	}
	verdict += "|then " + lmCompare(t, path(), replica)
	compact()
	verdict += "|then " + lmCompare(t, path(), replica)
	app.Close()
	if err := r.Close(ctx); err != nil {
		return result("STUCK: close: " + strings.ReplaceAll(err.Error(), "\n", " "))
	}
	if starts > 1 {
		said = append(said, fmt.Sprintf("%d starts", starts))
	}
	return result(verdict)
}

// lmCompare restores the backup and compares every row with the live copy.
func lmCompare(t *testing.T, live, replica string) string {
	out := filepath.Join(t.TempDir(), "restored.db")
	if ok, err := restoreFrom(context.Background(), lsfile.NewReplicaClient(replica), out, 0); err != nil || !ok {
		return "UNRESTORABLE"
	}
	a, err := lmDump(live)
	if err != nil {
		t.Fatal(err)
	}
	b, err := lmDump(out)
	if err != nil {
		return "CORRUPT"
	}
	if a != b {
		return "LOST"
	}
	return "ok"
}

func lmDump(path string) (string, error) {
	d, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return "", err
	}
	defer d.Close()
	var ok string
	if err := d.QueryRow(`PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
		return "", fmt.Errorf("%s %v", ok, err)
	}
	h := sha256.New()
	for _, tab := range []string{"t", "only_old", "only_new"} {
		rows, err := d.Query(`SELECT rowid, body FROM ` + tab + ` ORDER BY rowid`)
		if err != nil {
			return "", err
		}
		for rows.Next() {
			var id int64
			var b string
			if err := rows.Scan(&id, &b); err != nil {
				rows.Close()
				return "", err
			}
			fmt.Fprintf(h, "%s %d %s\n", tab, id, b)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func lmListing(replica string) string {
	var s string
	for _, lvl := range []int{0, 1, 2, litestream.SnapshotLevel} {
		ents, _ := os.ReadDir(filepath.Join(replica, "ltx", fmt.Sprint(lvl)))
		for _, e := range ents {
			if lo, hi, err := ltx.ParseFilename(e.Name()); err == nil {
				s += fmt.Sprintf(" L%d[%d-%d]", lvl, lo, hi)
			}
		}
	}
	return s
}
