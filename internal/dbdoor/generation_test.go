package dbdoor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

// The bound door (spec 2026-11-12 §6.1, generations Task 8). genDoor
// stands in for the console's db door over a replica with generations:
// an unbound read of a host with head.json is refused with 409 and the
// generation to bind; a bound read stays on its generation whatever head
// says now. A retired generation is 410 generation_gone exactly where the
// console says so (apidb.go): an empty bound listing of the snapshot
// level or level 0, a bound GET of a missing file, and a check=1 listing.
// Every other bound listing of it answers what is left, as S3 would. A
// host with no head.json (head == "") is the root layout: its unbound
// listing is answered and names "@root".

var (
	genOne = replicagen.Name(1)
	genTwo = replicagen.Name(2)
)

type genDoor struct {
	t    *testing.T
	mu   sync.Mutex
	head string                           // "" = no head.json
	gens map[string]*lsfile.ReplicaClient // the generations with files
	// retired are the generations neither head nor history names; a
	// generation with no files is retired too.
	retired map[string]bool
	// checkStatus, when set, is the answer to every check=1 listing (a
	// door that cannot read head.json).
	checkStatus int
	// checkBody, when set, is a 200 body every check=1 listing answers
	// with instead of the listing (a door that names the wrong generation,
	// none, or sends a broken body).
	checkBody string
	// atGen is the generation an unbound at-listing resolves to; "" is head.
	atGen string
	// beforeHistory, when set, refuses every at-listing as older than it.
	beforeHistory time.Time
	// name, when set, is the generation a bound listing names (a door
	// that changed generation under the client).
	name string
	reqs []string
	// before and after run around each request, with its index, under mu.
	before, after func(d *genDoor, i int, tail string)
}

func newGenDoor(t *testing.T) *genDoor {
	return &genDoor{t: t, gens: map[string]*lsfile.ReplicaClient{}, retired: map[string]bool{}}
}

// replica writes a replica of batches*Rows rows into gen.
func (d *genDoor) replica(gen string, batches int) {
	dir := d.t.TempDir()
	dbdoortest.Replicate(d.t, dir, batches)
	d.gens[gen] = lsfile.NewReplicaClient(dir)
}

func (d *genDoor) requests() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.reqs...)
}

func (d *genDoor) do(ctx context.Context, tail string, h http.Header) (*http.Response, error) {
	rec := httptest.NewRecorder()
	d.mu.Lock()
	i := len(d.reqs)
	d.reqs = append(d.reqs, tail)
	if d.before != nil {
		d.before(d, i, tail)
	}
	d.mu.Unlock()
	d.serve(ctx, rec, tail, h)
	if d.after != nil {
		d.mu.Lock()
		d.after(d, i, tail)
		d.mu.Unlock()
	}
	return rec.Result(), nil
}

func writeBody(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (d *genDoor) serve(ctx context.Context, w http.ResponseWriter, tail string, h http.Header) {
	path, raw, _ := strings.Cut(tail, "?")
	q, err := url.ParseQuery(raw)
	if err != nil {
		d.t.Errorf("unparseable query %q", raw)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	parts := strings.Split(strings.TrimPrefix(path, "/ltx/"), "/")
	level, err := strconv.Atoi(parts[0])
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	d.mu.Lock()
	head, atGen, before, name := d.head, d.atGen, d.beforeHistory, d.name
	d.mu.Unlock()
	gen := q.Get(GenParam)
	if q.Has(GenParam) && !replicagen.Valid(gen) {
		d.t.Errorf("the client sent an invalid generation %q", gen)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if gen == "" {
		bind := head
		if q.Has(AtParam) {
			if !before.IsZero() {
				writeBody(w, http.StatusGone, GenerationBody{Oldest: &before})
				return
			}
			if atGen != "" {
				bind = atGen
			}
		}
		if bind != "" {
			writeBody(w, http.StatusConflict, GenerationBody{Error: "this carlos is too old", Generation: bind})
			return
		}
		gen = replicagen.Root
	} else if q.Has(AtParam) {
		d.t.Errorf("a bound request also sent at: %s", tail)
	}
	d.mu.Lock()
	rc := d.gens[gen]
	gone := rc == nil || d.retired[gen]
	checkStatus, checkBody := d.checkStatus, d.checkBody
	d.mu.Unlock()
	goneBody := GenerationBody{GenerationGone: gen}
	if len(parts) == 1 {
		if q.Get(CheckParam) == "1" {
			switch {
			case checkStatus != 0:
				w.WriteHeader(checkStatus)
				return
			case checkBody != "":
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, checkBody)
				return
			case gone:
				writeBody(w, http.StatusGone, goneBody)
				return
			}
		}
		named := gen
		if name != "" {
			named = name
		}
		out := ListResponse{Generation: named, Files: []LTXFile{}}
		if rc != nil {
			itr, _ := rc.LTXFiles(ctx, level, 0, false)
			for itr.Next() {
				f := itr.Item()
				out.Files = append(out.Files, LTXFile{Level: level, MinTXID: uint64(f.MinTXID), MaxTXID: uint64(f.MaxTXID), Size: f.Size, CreatedAt: f.CreatedAt})
			}
			itr.Close()
		}
		if len(out.Files) == 0 && (level == MaxLevel || level == 0) && gone {
			writeBody(w, http.StatusGone, goneBody)
			return
		}
		writeBody(w, http.StatusOK, out)
		return
	}
	if rc == nil {
		writeBody(w, http.StatusGone, goneBody)
		return
	}
	lo, hi, err := ParseSpan(parts[1])
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	off, size, err := ParseRange(h.Get("Range"))
	if err != nil {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	body, err := rc.OpenLTXFile(ctx, level, ltx.TXID(lo), ltx.TXID(hi), off, size)
	if errors.Is(err, os.ErrNotExist) {
		if gone {
			writeBody(w, http.StatusGone, goneBody)
			return
		}
		http.NotFound(w, nil)
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer body.Close()
	w.WriteHeader(http.StatusPartialContent)
	_, _ = io.Copy(w, body)
}

func genQuery(tail string) url.Values {
	_, raw, _ := strings.Cut(tail, "?")
	q, _ := url.ParseQuery(raw)
	return q
}

// unbound counts the requests that named no generation.
func unbound(reqs []string) int {
	n := 0
	for _, r := range reqs {
		if !genQuery(r).Has(GenParam) {
			n++
		}
	}
	return n
}

// Corrections to the plan (Astra plan R1 finding 7): a bound read stays
// on its generation after head moves. The first listing is unbound and is
// told the generation to bind; every request after it carries g-1, none
// names g-2, and the restore is all g-1's.
func TestDoorBoundListStaysOnG1AfterSwitch(t *testing.T) {
	d := newGenDoor(t)
	d.replica(genOne, 3)
	d.replica(genTwo, 5)
	d.head = genOne
	d.after = func(d *genDoor, i int, tail string) {
		if i == 1 { // the first bound listing: head moves to g-2
			d.head = genTwo
		}
	}
	got, err := RestoreTo(context.Background(), NewClient(d.do), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(got.Dir)
	if rows := countRows(t, got.Path); rows != 3*dbdoortest.Rows {
		t.Fatalf("restored %d rows, want g-1's %d", rows, 3*dbdoortest.Rows)
	}
	reqs := d.requests()
	if len(reqs) < 3 || genQuery(reqs[0]).Has(GenParam) {
		t.Fatalf("requests = %q, want an unbound first listing", reqs)
	}
	for _, r := range reqs[1:] {
		if g := genQuery(r).Get(GenParam); g != genOne {
			t.Errorf("request %s carries generation %q, want %s", r, g, genOne)
		}
	}
}

// The one restart (Astra plan R1 finding 7): the bound generation is
// gone (retired), so the read restarts once, unbound and then bound to
// the generation head names now. The copy is all g-2's, never mixed.
func TestDoorGenerationGoneRestartsOnceUnboundThenBound(t *testing.T) {
	retire := func(d *genDoor) {
		delete(d.gens, genOne)
		d.head = genTwo
	}
	for _, c := range []struct {
		name string
		set  func(d *genDoor)
	}{
		{"on a listing", func(d *genDoor) {
			d.after = func(d *genDoor, i int, _ string) {
				if i == 1 { // after the first bound listing
					retire(d)
				}
			}
		}},
		{"on a download", func(d *genDoor) {
			d.before = func(d *genDoor, _ int, tail string) {
				path, _, _ := strings.Cut(tail, "?")
				if strings.Count(path, "/") == 3 && d.gens[genOne] != nil { // the first download
					retire(d)
				}
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newGenDoor(t)
			d.replica(genOne, 3)
			d.replica(genTwo, 5)
			d.head = genOne
			c.set(d)
			got, err := RestoreTo(context.Background(), NewClient(d.do), t.TempDir())
			checkG2(t, d, got, err)
		})
	}
}

func checkG2(t *testing.T, d *genDoor, got *Restored, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("restore across a retired generation = %v, want one restart onto g-2", err)
	}
	defer os.RemoveAll(got.Dir)
	if rows := countRows(t, got.Path); rows != 5*dbdoortest.Rows {
		t.Fatalf("restored %d rows, want g-2's %d", rows, 5*dbdoortest.Rows)
	}
	reqs := d.requests()
	if n := unbound(reqs); n != 2 {
		t.Fatalf("%d unbound requests in %q, want two: the first read and its one restart", n, reqs)
	}
	restarted := false
	for _, r := range reqs[1:] {
		switch g := genQuery(r).Get(GenParam); {
		case g == "":
			restarted = true
		case restarted && g != genTwo:
			t.Errorf("after the restart %s carries %q, want %s", r, g, genTwo)
		}
	}
}

// Once, not forever: a generation retired under each attempt ends the
// read as "changed twice" (os.ErrNotExist, the CLI's existing sentence).
func TestDoorGenerationGoneTwiceStops(t *testing.T) {
	d := newGenDoor(t)
	d.replica(genOne, 3)
	d.replica(genTwo, 5)
	d.head = genOne
	d.after = func(d *genDoor, i int, tail string) {
		if g := genQuery(tail).Get(GenParam); g != "" {
			delete(d.gens, g)
			if g == genOne {
				d.head = genTwo
			}
		}
	}
	_, err := RestoreTo(context.Background(), NewClient(d.do), t.TempDir())
	if !errors.Is(err, os.ErrNotExist) || !errors.Is(err, ErrGenerationGone) {
		t.Fatalf("restore = %v, want os.ErrNotExist wrapping ErrGenerationGone", err)
	}
	if n := unbound(d.requests()); n != 2 {
		t.Fatalf("%d unbound requests, want two", n)
	}
}

// A bound listing that names another generation is a door that switched
// under the client: refused, never mixed, and not a restart.
func TestDoorListingNamingAnotherGenerationRefuses(t *testing.T) {
	d := newGenDoor(t)
	d.replica(genOne, 3)
	d.head = genOne
	d.name = genTwo
	_, err := RestoreTo(context.Background(), NewClient(d.do), t.TempDir())
	if !errors.Is(err, ErrGenerationChanged) {
		t.Fatalf("restore = %v, want ErrGenerationChanged", err)
	}
	if n := unbound(d.requests()); n != 1 {
		t.Fatalf("%d unbound requests, want one: no restart", n)
	}
}

// A 409 that names something that is not a generation is not followed.
func TestDoorInvalidGenerationMarkerRefuses(t *testing.T) {
	d := newGenDoor(t)
	d.replica(genOne, 3)
	d.head = "../x"
	_, err := RestoreTo(context.Background(), NewClient(d.do), t.TempDir())
	if err == nil || len(d.requests()) != 1 {
		t.Fatalf("restore = %v after %q, want a refusal after the one listing", err, d.requests())
	}
}

// An as-of read sends at on its unbound listing only, and the door picks
// the generation (a history entry here); every later request is bound.
func TestDoorAtReadSendsAtThenBindsTheGeneration(t *testing.T) {
	d := newGenDoor(t)
	d.replica(genOne, 3)
	d.replica(genTwo, 5)
	d.head = genTwo
	d.atGen = genOne
	at := time.Now().Add(time.Hour).Truncate(time.Second).UTC()
	got, err := RestoreAsOf(context.Background(), NewClient(d.do), t.TempDir(), at.Add(500*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(got.Dir)
	if rows := countRows(t, got.Path); rows != 3*dbdoortest.Rows {
		t.Fatalf("restored %d rows, want g-1's %d", rows, 3*dbdoortest.Rows)
	}
	reqs := d.requests()
	if q := genQuery(reqs[0]); q.Get(AtParam) != at.Format(time.RFC3339Nano) || q.Has(GenParam) {
		t.Fatalf("first request %s, want at=%s (the second the restore reads to) and no gen", reqs[0], at.Format(time.RFC3339Nano))
	}
	for _, r := range reqs[1:] {
		if q := genQuery(r); q.Get(GenParam) != genOne || q.Has(AtParam) {
			t.Errorf("request %s, want gen=%s and no at", r, genOne)
		}
	}
}

// A time before every kept generation is the CLI's own BeforeHistoryError,
// naming the oldest time the door reported.
func TestDoorAtBeforeEveryGenerationIsBeforeHistory(t *testing.T) {
	d := newGenDoor(t)
	d.replica(genOne, 3)
	d.head = genOne
	d.beforeHistory = time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	_, err := RestoreAsOf(context.Background(), NewClient(d.do), t.TempDir(), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	var before *BeforeHistoryError
	if !errors.As(err, &before) || !before.Oldest.Equal(d.beforeHistory) {
		t.Fatalf("restore = %v, want a BeforeHistoryError naming %s", err, d.beforeHistory)
	}
}

// A root-layout host's listing names "@root": the client binds it, so a
// head.json that appears mid-read cannot move the read off the root.
func TestDoorRootListingBindsTheRootGeneration(t *testing.T) {
	d := newGenDoor(t)
	d.replica(replicagen.Root, 3)
	d.replica(genOne, 5)
	d.after = func(d *genDoor, i int, _ string) {
		if i == 0 {
			d.head = genOne
		}
	}
	got, err := RestoreTo(context.Background(), NewClient(d.do), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(got.Dir)
	if rows := countRows(t, got.Path); rows != 3*dbdoortest.Rows {
		t.Fatalf("restored %d rows, want the root's %d", rows, 3*dbdoortest.Rows)
	}
	reqs := d.requests()
	for _, r := range reqs[1:] {
		if !strings.Contains(r, "gen=%40root") {
			t.Errorf("request %s, want gen=%%40root", r)
		}
	}
}

// A console from before generations names none: the client stays on
// today's unbound protocol, byte for byte.
func TestDoorOldConsoleListingKeepsTheUnboundGenerationlessProtocol(t *testing.T) {
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 2)
	door := newTestDoor(t, dir)
	var mu sync.Mutex
	var tails []string
	c := NewClient(func(ctx context.Context, tail string, h http.Header) (*http.Response, error) {
		mu.Lock()
		tails = append(tails, tail)
		mu.Unlock()
		return door.do(ctx, tail, h)
	})
	got, err := RestoreTo(context.Background(), c, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(got.Dir)
	for _, tail := range tails {
		if strings.Contains(tail, "?") {
			t.Errorf("request %s carries a query; an old console's protocol has none", tail)
		}
	}
}

// Astra Task 8 R1 (P2): a generation retired part way through a plan.
// g-1's first file goes with its retirement, so the plan finds no chain. The
// last level is listed just before, so no listing or download is answered
// 410, and the client checks its binding before reporting nothing to
// restore: gone, so it restarts once and restores g-2.
func TestDoorPartialRetirementChecksTheBindingAndRestarts(t *testing.T) {
	d := newGenDoor(t)
	d.replica(genOne, 3)
	d.replica(genTwo, 5)
	d.head = genOne
	if err := os.Remove(d.gens[genOne].LTXFilePath(0, 1, 1)); err != nil {
		t.Fatal(err)
	}
	d.after = func(d *genDoor, i int, _ string) {
		if i == 1+litestream.SnapshotLevel { // the refused unbound one, then every level
			d.retired[genOne] = true
			d.head = genTwo
		}
	}
	got, err := RestoreTo(context.Background(), NewClient(d.do), t.TempDir())
	checkG2(t, d, got, err)
	checks := 0
	for _, r := range d.requests() {
		if genQuery(r).Get(CheckParam) == "1" {
			checks++
			if genQuery(r).Get(GenParam) != genOne {
				t.Errorf("check %s, want it bound to %s", r, genOne)
			}
		}
	}
	if checks != 1 {
		t.Fatalf("%d binding checks, want one", checks)
	}
}

// A live binding that finds no plan is the plain answer, after one check;
// a check the door cannot answer is an error, never "not gone". The gapped
// replica keeps files without their chain start, so the plain answer is
// lease.ErrNoRestorableBackup, never "nothing replicated" (#2053).
func TestDoorBindingCheckOnNoPlan(t *testing.T) {
	gapped := func(t *testing.T) *genDoor {
		d := newGenDoor(t)
		d.replica(genOne, 3)
		d.head = genOne
		if err := os.Remove(d.gens[genOne].LTXFilePath(0, 1, 1)); err != nil {
			t.Fatal(err)
		}
		return d
	}
	t.Run("live", func(t *testing.T) {
		d := gapped(t)
		_, err := RestoreTo(context.Background(), NewClient(d.do), t.TempDir())
		if !errors.Is(err, lease.ErrNoRestorableBackup) || errors.Is(err, ErrNothingReplicated) {
			t.Fatalf("restore = %v, want lease.ErrNoRestorableBackup", err)
		}
		if n := unbound(d.requests()); n != 1 {
			t.Fatalf("%d unbound requests, want one: no restart", n)
		}
	})
	t.Run("unreadable head", func(t *testing.T) {
		d := gapped(t)
		d.checkStatus = http.StatusBadGateway
		_, err := RestoreTo(context.Background(), NewClient(d.do), t.TempDir())
		var door *DoorError
		if errors.Is(err, ErrNothingReplicated) || !errors.As(err, &door) || door.Status != http.StatusBadGateway {
			t.Fatalf("restore = %v, want the check's 502, not nothing replicated", err)
		}
	})
}

// Astra Task 8 R2: a check is accepted only as a listing of the bound
// generation. A 200 naming another generation, naming none, or with a
// body that does not decode is an error, never "still live", and never
// the plain "nothing replicated".
func TestDoorBindingCheckReadsItsListing(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		want error
	}{
		"names another generation": {`{"generation":"` + genTwo + `","files":[]}`, ErrGenerationChanged},
		"names none":               {`{"files":[]}`, ErrGenerationChanged},
		"unreadable":               {`{"generation":"` + genOne + `","files":[`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			d := newGenDoor(t)
			d.replica(genOne, 3)
			d.head = genOne
			if err := os.Remove(d.gens[genOne].LTXFilePath(0, 1, 1)); err != nil {
				t.Fatal(err)
			}
			d.checkBody = c.body
			_, err := RestoreTo(context.Background(), NewClient(d.do), t.TempDir())
			if err == nil || errors.Is(err, ErrNothingReplicated) || (c.want != nil && !errors.Is(err, c.want)) {
				t.Fatalf("restore = %v, want a check error (%v), not nothing replicated", err, c.want)
			}
			if n := unbound(d.requests()); n != 1 {
				t.Fatalf("%d unbound requests, want one: no restart", n)
			}
		})
	}
}

// A bound read that finds no plan lists the replica to tell an empty copy
// from a broken one (#2053), and only then runs its binding check, so the
// check covers that listing (review round 2). When the generation retires
// as that listing is answered, the check finds it retired and the
// read takes its one restart onto the generation head.json names now,
// rather than reporting the retired generation's remains as a broken
// backup.
func TestDoorClassifyingNoPlanRestartsWhenTheGenerationRetires(t *testing.T) {
	d := newGenDoor(t)
	d.replica(genOne, 3)
	d.replica(genTwo, 5)
	d.head = genOne
	if err := os.Remove(d.gens[genOne].LTXFilePath(0, 1, 1)); err != nil {
		t.Fatal(err)
	}
	// The restore lists levels 9 to 0 and finds no plan; the second bound
	// level-0 listing is the classification's. The generation retires
	// as that listing is answered.
	l0 := 0
	d.after = func(d *genDoor, _ int, tail string) {
		if strings.HasPrefix(tail, ListTail(0)+"?") && genQuery(tail).Get(GenParam) == genOne && genQuery(tail).Get(CheckParam) == "" {
			if l0++; l0 == 2 {
				d.retired[genOne] = true
				d.head = genTwo
			}
		}
	}
	got, err := RestoreTo(context.Background(), NewClient(d.do), t.TempDir())
	checkG2(t, d, got, err)
}
