package edge

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/imagewire"
	"github.com/carlosframework/platform/internal/imagewire/imagewiretest"
)

// One image helper job against the stub helper on a real unix socket (edge
// image resize plan 1, Task 8). Not acceptance: nothing here serves a
// request. Tests that shorten imageJobTimeout are not parallel.

const imgJobOpts = "w=80,h=80,fit=cover"

var (
	imgJobSourceKey  = assetcache.Key{Account: "abc", App: "shop", Gen: "g1", Host: "shop.example.com", Path: "/media/a.jpg"}
	imgJobVariantKey = assetcache.Key{Account: "abc", App: "shop", Gen: "g1", Host: "shop.example.com", Path: "img:v1|" + imgJobOpts + "|webp|stub-1|/media/a.jpg"}
)

// imgJob is a store holding one source, and the jobs run over it.
type imgJob struct {
	dir    string
	store  *assetcache.Store
	fs     *countingFS
	src    *assetcache.Entry
	helper imageHelper
	class  imageurl.Class
	// conn is the last job's connection, as the edge holds it.
	conn   *imgConn
	onRead func(n int)

	mu       sync.Mutex
	releases []bool
	closedAt []bool // whether conn was already closed at each release
}

// imgConn records the edge's close and half-close.
type imgConn struct {
	*net.UnixConn
	onRead             func(n int) // before the nth Read, from 1; may be nil
	mu                 sync.Mutex
	closed, halfClosed bool
	reads              int
}

func (c *imgConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	c.reads++
	n := c.reads
	c.mu.Unlock()
	if c.onRead != nil {
		c.onRead(n)
	}
	return c.UnixConn.Read(p)
}

// WriteTo hides UnixConn's, so every read is seen.
func (c *imgConn) WriteTo(w io.Writer) (int64, error) {
	return io.Copy(w, struct{ io.Reader }{c})
}

func (c *imgConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return c.UnixConn.Close()
}

func (c *imgConn) CloseWrite() error {
	c.mu.Lock()
	c.halfClosed = true
	c.mu.Unlock()
	return c.UnixConn.CloseWrite()
}

func (c *imgConn) state() (closed, halfClosed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed, c.halfClosed
}

// The reads of a job: the reply frame's length, its body, then the payload.
const imgPayloadRead = 3

// dialFunc is a helper that is one function.
type dialFunc func(ctx context.Context) (net.Conn, error)

func (f dialFunc) startWorker(ctx context.Context) (net.Conn, error) { return f(ctx) }

// countingFS counts free-space samples, which every reservation attempt
// takes.
type countingFS struct {
	bigFS
	samples atomic.Int64
}

func (f *countingFS) Space(dir string) (total, free uint64, err error) {
	f.samples.Add(1)
	return f.bigFS.Space(dir)
}

type imgDialer struct {
	j    *imgJob
	sock string
}

func (d imgDialer) startWorker(ctx context.Context) (net.Conn, error) {
	conn, err := unixHelper(d.sock).startWorker(ctx)
	if err != nil {
		return nil, err
	}
	d.j.conn = &imgConn{UnixConn: conn.(*net.UnixConn), onRead: d.j.onRead}
	return d.j.conn, nil
}

func newImgJob(t *testing.T, sock string, source []byte) *imgJob {
	t.Helper()
	j := &imgJob{dir: t.TempDir(), class: imageurl.ClassWebP, fs: &countingFS{}}
	store, err := assetcache.Open(assetcache.Config{Dir: j.dir, Budget: 1 << 30, FS: j.fs})
	if err != nil {
		t.Fatal(err)
	}
	j.store = store
	f, err := store.Reserve(imgJobSourceKey, int64(len(source)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(source); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := f.Commit(assetcache.Meta{Key: imgJobSourceKey, Lifetime: time.Hour, Expires: now.Add(time.Hour), StoredAt: now}, false); err != nil {
		t.Fatal(err)
	}
	src, ok := store.Get(imgJobSourceKey)
	if !ok {
		t.Fatal("the source is not in the store")
	}
	j.src = src
	j.helper = imgDialer{j: j, sock: sock}
	return j
}

func (j *imgJob) run(ctx context.Context) (imagewire.Reply, *imageOutput, bool, error) {
	return (&Edge{}).runImageJob(ctx, j.helper, imagewiretest.Engine, j.src, imgJobOpts, j.class, imgJobVariantKey, j.store, func(proven bool) {
		closed := false
		if j.conn != nil {
			closed, _ = j.conn.state()
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		j.releases = append(j.releases, proven)
		j.closedAt = append(j.closedAt, closed)
	})
}

// requireSettled: one release, proven as wanted, before the edge closed the
// connection, which it then did; nothing reserved, and no file in the store
// beyond the source's.
func (j *imgJob) requireSettled(t *testing.T, proven bool) {
	t.Helper()
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.releases) != 1 || j.releases[0] != proven {
		t.Errorf("releases = %v, want one, proven %v", j.releases, proven)
	}
	if j.conn != nil {
		if len(j.closedAt) > 0 && j.closedAt[0] {
			t.Error("the connection was closed before the release")
		}
		if closed, _ := j.conn.state(); !closed {
			t.Error("the connection was left open")
		}
	}
	if n := j.store.Stats().Reserved; n != 0 {
		t.Errorf("%d bytes still reserved", n)
	}
	// The source's reader is closed: a deleted source's bytes are still
	// counted while one is open.
	j.store.Delete(imgJobSourceKey)
	if n := j.store.Stats().Retired; n != 0 {
		t.Errorf("%d bytes of the source still held by an open reader", n)
	}
	files, err := os.ReadDir(j.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.Contains(f.Name(), ".tmp-") || strings.HasPrefix(f.Name(), imgJobVariantKey.ID()) {
			t.Errorf("%s was left in the store", f.Name())
		}
	}
}

// requireInvalid: the job failed as a broken helper, not as busy.
func (j *imgJob) requireInvalid(t *testing.T, want string) {
	t.Helper()
	j.requireInvalidCtx(t, context.Background(), want)
}

func (j *imgJob) requireInvalidCtx(t *testing.T, ctx context.Context, want string) {
	t.Helper()
	rep, fill, busy, err := j.run(ctx)
	if rep.Status != imagewire.StatusInvalid || fill != nil || busy || err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("job = %+v, fill %v, busy %v, %v; want invalid, saying %q", rep, fill != nil, busy, err, want)
	}
}

func always(b imagewiretest.Behaviour) func(imagewire.Request, []byte) imagewiretest.Behaviour {
	return func(imagewire.Request, []byte) imagewiretest.Behaviour { return b }
}

func stubJob(t *testing.T, b imagewiretest.Behaviour) *imgJob {
	t.Helper()
	sock, _ := imagewiretest.Serve(t, genSockDir(t), always(b))
	return newImgJob(t, sock, []byte("source bytes"))
}

// cancelledJob is a job whose context is cancelled once the worker has read
// the whole request, so the edge is waiting for the reply.
func cancelledJob(t *testing.T, b imagewiretest.Behaviour) (*imgJob, context.Context) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sock, _ := imagewiretest.Serve(t, genSockDir(t), func(imagewire.Request, []byte) imagewiretest.Behaviour {
		cancel()
		return b
	})
	return newImgJob(t, sock, []byte("source bytes")), ctx
}

func shortImageJobs(t *testing.T, d time.Duration) {
	t.Helper()
	was := imageJobTimeout
	imageJobTimeout = d
	t.Cleanup(func() { imageJobTimeout = was })
}

func TestHelperResizedIsReadIntoAReservation(t *testing.T) {
	source := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB, past any socket buffer
	var got imagewire.Request
	var gotSource []byte
	sock, jobs := imagewiretest.Serve(t, genSockDir(t), func(q imagewire.Request, src []byte) imagewiretest.Behaviour {
		got, gotSource = q, src
		return imagewiretest.Resize
	})
	j := newImgJob(t, sock, source)
	var reservedAt []int64 // the bytes reserved before each read
	j.onRead = func(int) { reservedAt = append(reservedAt, j.store.Stats().Reserved) }
	rep, fill, busy, err := j.run(context.Background())
	if len(reservedAt) < imgPayloadRead || reservedAt[imgPayloadRead-2] != 0 || reservedAt[imgPayloadRead-1] == 0 {
		t.Errorf("reserved before each read = %v, want nothing for the header and the reservation before the first output byte", reservedAt)
	}
	if err != nil || busy || rep.Status != imagewire.StatusResized || rep.Type != "image/webp" || fill == nil {
		t.Fatalf("job = %+v, fill %v, busy %v, %v", rep, fill != nil, busy, err)
	}
	want := imagewire.Request{V: 1, Op: imagewire.OpTransform, Options: imgJobOpts, Class: "webp", SrcLen: int64(len(source))}
	if got != want || !bytes.Equal(gotSource, source) || jobs.Load() != 1 {
		t.Fatalf("the worker read %+v and %d bytes over %d jobs", got, len(gotSource), jobs.Load())
	}
	if j.store.Stats().Reserved == 0 {
		t.Fatal("the output holds no reservation")
	}
	if _, halfClosed := j.conn.state(); halfClosed {
		t.Error("the edge told a worker that had finished to stop")
	}
	now := time.Now()
	if err := fill.Commit(assetcache.Meta{Key: imgJobVariantKey, Lifetime: time.Hour, Expires: now.Add(time.Hour), StoredAt: now}, false); err != nil {
		t.Fatal(err)
	}
	v, ok := j.store.Get(imgJobVariantKey)
	if !ok {
		t.Fatal("the variant is not in the store")
	}
	r, err := v.Open(false)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	body, err := io.ReadAll(r)
	if wantBody, _ := imagewiretest.Output(want, source); err != nil || string(body) != wantBody {
		t.Fatalf("the variant = %q, %v, want %q", body, err, wantBody)
	}
}

func TestHelperStatusesPassThrough(t *testing.T) {
	for b, status := range map[imagewiretest.Behaviour]string{
		imagewiretest.Passthrough: imagewire.StatusPassthrough,
		imagewiretest.TooLarge:    imagewire.StatusTooLarge,
		imagewiretest.Invalid:     imagewire.StatusInvalid,
	} {
		j := stubJob(t, b)
		rep, fill, busy, err := j.run(context.Background())
		if err != nil || busy || fill != nil || rep.Status != status {
			t.Errorf("%s: job = %+v, fill %v, busy %v, %v", status, rep, fill != nil, busy, err)
		}
		j.requireSettled(t, true)
	}
}

func TestHelperOverstatedLengthAborts(t *testing.T) {
	j := stubJob(t, imagewiretest.Overstate)
	j.requireInvalid(t, "short of its declared")
	j.requireSettled(t, true)
}

func TestHelperOverrunAborts(t *testing.T) {
	j := stubJob(t, imagewiretest.Overrun)
	j.requireInvalid(t, "past its declared")
	j.requireSettled(t, true)
}

// TestHelperBytesAfterABodylessReplyAbort: passthrough with anything after
// it is not a passthrough.
func TestHelperBytesAfterABodylessReplyAbort(t *testing.T) {
	j := stubJob(t, imagewiretest.TrailingPassthrough)
	j.requireInvalid(t, "past its declared")
	j.requireSettled(t, true)
}

func TestHelperStallAbortsAtTheDeadline(t *testing.T) {
	shortImageJobs(t, 2*time.Second)
	j := stubJob(t, imagewiretest.Stall)
	start := time.Now()
	j.requireInvalid(t, "read the reply")
	if took := time.Since(start); took < imageJobTimeout {
		t.Errorf("gave up after %v, before the job's %v", took, imageJobTimeout)
	}
	if _, halfClosed := j.conn.state(); !halfClosed {
		t.Error("the stalled worker was not told to stop")
	}
	j.requireSettled(t, true) // it exits when its input ends
}

func TestHelperExitEarlyIsInvalid(t *testing.T) {
	j := stubJob(t, imagewiretest.ExitEarly)
	j.requireInvalid(t, "read the reply")
	j.requireSettled(t, true)
}

func TestHelperGarbageIsInvalid(t *testing.T) {
	j := stubJob(t, imagewiretest.Garbage)
	j.requireInvalid(t, "read the reply")
	j.requireSettled(t, true)
}

// TestHelperAnswersOnlyTheClassAsked: the worker's type becomes the
// visitor's Content-Type, so only the class's own is taken.
func TestHelperAnswersOnlyTheClassAsked(t *testing.T) {
	j := stubJob(t, imagewiretest.WrongType)
	j.requireInvalid(t, "with type")
	j.requireSettled(t, true)
	for _, c := range []struct {
		class     imageurl.Class
		mediaType string
		want      bool
	}{
		{imageurl.ClassAVIF, "image/avif", true}, {imageurl.ClassWebP, "image/webp", true},
		{imageurl.ClassJPEG, "image/jpeg", true}, {imageurl.ClassPNG, "image/png", true},
		{imageurl.ClassLegacy, "image/jpeg", true}, {imageurl.ClassLegacy, "image/png", true},
		{imageurl.ClassLegacy, "image/webp", false}, {imageurl.ClassWebP, "image/jpeg", false},
		{imageurl.ClassLegacy, "image/legacy", false}, {"svg+xml", "image/svg+xml", false}, {imageurl.ClassPNG, "", false},
	} {
		if got := imageTypeAllowed(c.class, c.mediaType); got != c.want {
			t.Errorf("imageTypeAllowed(%s, %q) = %v", c.class, c.mediaType, got)
		}
	}
}

// TestHelperRefusedConnectionIsBusy (Review Focus 2): a connection closed
// before the request was read says nothing about the image.
func TestHelperRefusedConnectionIsBusy(t *testing.T) {
	sources := map[string]int{"past the socket buffer": 8 << 20}
	if runtime.GOOS == "linux" {
		// The request fits the buffer, so every write works; Linux resets a
		// connection closed with input unread.
		sources["inside the socket buffer"] = 12
	}
	for name, n := range sources {
		t.Run(name, func(t *testing.T) {
			j := newImgJob(t, imagewiretest.ServeRefusing(t, genSockDir(t)), make([]byte, n))
			rep, fill, busy, err := j.run(context.Background())
			if !busy || fill != nil || rep.Status != "" || !errors.Is(err, errImageHelperGone) {
				t.Fatalf("job = %+v, fill %v, busy %v, %v, want busy", rep, fill != nil, busy, err)
			}
			j.requireSettled(t, true)
		})
	}
}

func TestHelperThatIsNotThereIsBusy(t *testing.T) {
	j := newImgJob(t, filepath.Join(genSockDir(t), "none.sock"), []byte("source"))
	rep, fill, busy, err := j.run(context.Background())
	if !busy || fill != nil || rep.Status != "" || err == nil {
		t.Fatalf("job = %+v, fill %v, busy %v, %v, want busy", rep, fill != nil, busy, err)
	}
	j.requireSettled(t, false) // a dial that failed is not proof
}

// TestHelperSourceGoneStartsNoWorker: the source left the store after the
// caller looked it up.
func TestHelperSourceGoneStartsNoWorker(t *testing.T) {
	j := stubJob(t, imagewiretest.Resize)
	if !j.store.Delete(imgJobSourceKey) {
		t.Fatal("the source was not there to delete")
	}
	rep, fill, busy, err := j.run(context.Background())
	if !busy || fill != nil || rep.Status != "" || !errors.Is(err, errImageSource) {
		t.Fatalf("job = %+v, fill %v, busy %v, %v, want busy", rep, fill != nil, busy, err)
	}
	if j.conn != nil {
		t.Error("a worker was started for a source that has gone")
	}
	j.requireSettled(t, true)
}

func TestHelperDeclaredLengthOverCapIsRefusedBeforeReading(t *testing.T) {
	j := stubJob(t, imagewiretest.OverCap) // waits to be told to stop: reading on would time out
	before := j.fs.samples.Load()
	start := time.Now()
	j.requireInvalid(t, "the most is")
	if n := j.fs.samples.Load() - before; n != 0 {
		t.Errorf("%d reservation attempts for a length over the cap", n)
	}
	if took := time.Since(start); took > imageJobTimeout/2 {
		t.Errorf("refused after %v: the body was read", took)
	}
	j.requireSettled(t, true)
}

// A picture another engine made is refused before any reservation is
// tried, not reserved and then given back: the free-space counter, which
// every attempt samples, does not move (Task 6 R3 P3-1).
func TestHelperFromAnotherEngineReservesNothing(t *testing.T) {
	j := stubJob(t, imagewiretest.OtherEngine)
	before := j.fs.samples.Load()
	rep, fill, busy, err := j.run(context.Background())
	if !busy || fill != nil || rep.Status != "" || !errors.Is(err, errImageEngine) {
		t.Fatalf("job = %+v, fill %v, busy %v, %v, want busy from another engine", rep, fill != nil, busy, err)
	}
	if n := j.fs.samples.Load() - before; n != 0 {
		t.Errorf("%d reservation attempts for another engine's picture", n)
	}
	j.requireSettled(t, true)
}

func TestHelperDeclaredLengthOverReservationIsInvalid(t *testing.T) {
	j := stubJob(t, imagewiretest.Resize)
	// A store with no room for anything: the variant's, not the source's.
	full, err := assetcache.Open(assetcache.Config{Dir: t.TempDir(), Budget: 1, FS: bigFS{}})
	if err != nil {
		t.Fatal(err)
	}
	source := j.store
	j.store = full
	j.requireInvalid(t, "reserve")
	if n := full.Stats().Reserved; n != 0 {
		t.Errorf("%d bytes reserved in the full store", n)
	}
	j.store = source
	j.requireSettled(t, true)
}

// TestHelperCancelledCallerAborts: the caller's context ends the job at
// once, and the worker is still told to stop and waited for.
func TestHelperCancelledCallerAborts(t *testing.T) {
	j, ctx := cancelledJob(t, imagewiretest.Stall)
	start := time.Now()
	j.requireInvalidCtx(t, ctx, "read the reply")
	if took := time.Since(start); took > imageJobTimeout/2 {
		t.Errorf("a cancelled job took %v", took)
	}
	j.requireSettled(t, true)
}

// TestHelperCancelledBeforeTheEndIsNotResized: the whole output has arrived
// and the caller's context ends before the connection does. The end coming
// after that does not make it a result.
func TestHelperCancelledBeforeTheEndIsNotResized(t *testing.T) {
	for name, at := range map[string]int{"before the payload": imgPayloadRead, "before the end": imgPayloadRead + 1} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			j := stubJob(t, imagewiretest.Resize)
			j.onRead = func(n int) {
				if n == at {
					cancel()
				}
			}
			if rep, fill, _, err := j.run(ctx); fill != nil || err == nil || rep.Status == imagewire.StatusResized {
				t.Fatalf("job = %+v, fill %v, %v, want it aborted", rep, fill != nil, err)
			}
			j.requireSettled(t, true)
		})
	}
}

// TestHelperFailedDialIsUnproven: a failed dial may have connected, and a
// connection starts a worker, so no failure frees the slot.
func TestHelperFailedDialIsUnproven(t *testing.T) {
	// The path leads to a listener bound elsewhere: unixdial connects, then
	// refuses the peer.
	dir := genSockDir(t)
	real, _ := imagewiretest.Serve(t, dir, nil)
	link := filepath.Join(dir, "link.sock")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for name, dial := range map[string]dialFunc{
		"a peer bound elsewhere":           unixHelper(link).startWorker,
		"a context that ended in the dial": func(context.Context) (net.Conn, error) { return nil, context.DeadlineExceeded },
		"the control channel":              unixHelper(controlsock.Dir + "/x.sock").startWorker,
	} {
		t.Run(name, func(t *testing.T) {
			j := newImgJob(t, "", []byte("source"))
			j.helper = dial
			if rep, fill, busy, err := j.run(context.Background()); !busy || fill != nil || rep.Status != "" || err == nil {
				t.Fatalf("job = %+v, fill %v, busy %v, %v, want busy", rep, fill != nil, busy, err)
			}
			j.requireSettled(t, false)
		})
	}
}

// TestHelperPanicSettlesEverything: a panic anywhere in the job goes on up,
// and leaves no slot, reservation, file, reader or connection behind.
func TestHelperPanicSettlesEverything(t *testing.T) {
	run := func(t *testing.T, j *imgJob) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		_, _, _, _ = j.run(context.Background())
	}
	t.Run("in the dial", func(t *testing.T) {
		j := newImgJob(t, "", []byte("source"))
		j.helper = dialFunc(func(context.Context) (net.Conn, error) { panic("dial") })
		run(t, j)
		j.requireSettled(t, false) // it may have connected
	})
	t.Run("reading the output", func(t *testing.T) {
		j := stubJob(t, imagewiretest.Resize)
		j.onRead = func(n int) {
			if n == imgPayloadRead {
				if j.store.Stats().Reserved == 0 {
					t.Error("nothing is reserved yet; the test is about a reservation")
				}
				panic("read")
			}
		}
		run(t, j)
		j.requireSettled(t, true)
	})
}

// TestAbortHalfClosesAndWaitsForEOF: the slot is released when the worker's
// own end closes, not when the edge gives up.
func TestAbortHalfClosesAndWaitsForEOF(t *testing.T) {
	j, ctx := cancelledJob(t, imagewiretest.SlowExit)
	start := time.Now()
	j.requireInvalidCtx(t, ctx, "read the reply")
	if took := time.Since(start); took < imagewiretest.SlowExitDelay {
		t.Errorf("released after %v, before the worker could have exited", took)
	}
	if _, halfClosed := j.conn.state(); !halfClosed {
		t.Error("the worker was not told to stop")
	}
	j.requireSettled(t, true)
}

// TestNoEOFReportsUnproven: a worker that outlives the grace leaves its exit
// unproven, whether it never answered or answered in full, and it gets one
// grace, not a second when the job fails for waiting.
func TestNoEOFReportsUnproven(t *testing.T) {
	j, ctx := cancelledJob(t, imagewiretest.IgnoreEOF)
	j.requireInvalidCtx(t, ctx, "read the reply")
	j.requireSettled(t, false)

	j = stubJob(t, imagewiretest.Linger)
	start := time.Now()
	j.requireInvalid(t, "did not end")
	if took, grace := time.Since(start), imagewire.WorkerExitGrace+time.Second; took < grace || took >= 2*grace {
		t.Errorf("waited %v for a lingering worker, want the one %v", took, grace)
	}
	j.requireSettled(t, false)
}

// TestReleaseCalledExactlyOnceOnEveryPath: the paths the tests above do not
// settle, and a resized one whose caller then aborts.
func TestReleaseCalledExactlyOnceOnEveryPath(t *testing.T) {
	j := stubJob(t, imagewiretest.Resize)
	_, fill, _, err := j.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	fill.Abort()
	j.requireSettled(t, true)

	ended, cancel := context.WithCancel(context.Background())
	cancel()
	j = stubJob(t, imagewiretest.Resize)
	if _, fill, busy, err := j.run(ended); !busy || fill != nil || err == nil {
		t.Fatalf("a job under an ended context: fill %v, busy %v, %v", fill != nil, busy, err)
	}
	j.requireSettled(t, true)

	// No fill slot in the store: busy, with the worker already answering.
	j = stubJob(t, imagewiretest.Resize)
	var held []*assetcache.Fill
	for i := 0; ; i++ {
		k := imgJobSourceKey
		k.Path = "/media/" + string(rune('a'+i)) + ".png"
		f, err := j.store.Reserve(k, 1)
		if errors.Is(err, assetcache.ErrBusy) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, f)
	}
	rep, fill, busy, err := j.run(context.Background())
	if !busy || fill != nil || rep.Status != "" || !errors.Is(err, assetcache.ErrBusy) {
		t.Fatalf("job = %+v, fill %v, busy %v, %v, want busy", rep, fill != nil, busy, err)
	}
	for _, f := range held {
		f.Abort()
	}
	j.requireSettled(t, true)
}
