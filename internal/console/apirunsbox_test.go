package console

// The run door and the console's relay (rootfs apps Plan 6 Task 16, ruling
// R7): a run on a fleet instance is admitted with a grant, its box dials
// /api/box/runs/{id}, and the console makes the run's bucket writes. Every
// test goes through the real console (newConsoleFixture's NewServer and
// serveAdmitted), the real run admission and a real WebSocket for the box,
// played by the test. Account bah (baj as another account), app shop, host
// shop.example.com on bah's fleet home (ixFleetWorld).

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

// runFleetFx is bah's shop with shop.example.com, a rootfs instance on
// bah's fleet home, and b1 the bearer of home's active box b1.
func runFleetFx(t *testing.T, code string) (*interactiveFx, string) {
	t.Helper()
	fx := newInteractiveFx(t, 7, code)
	b1, _, _ := ixFleetWorld(t, fx, fx.acct)
	t.Cleanup(func() { fx.srv.runRelays.relays.Wait() })
	return fx, b1
}

// runFleetRecord puts shop.example.com back as ixFleetWorld left it, with
// no run.
func runFleetRecord(t *testing.T, fx *interactiveFx) {
	t.Helper()
	no := false
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "fleet/home"})
}

// postFleetRun admits a run of meta on shop.example.com as alice and
// returns its id.
func postFleetRun(t *testing.T, fx *interactiveFx, meta runs.Meta) string {
	t.Helper()
	status, body := postRun(t, fx.runsURL(ixHost), fx.alice, meta, nil)
	if status != http.StatusAccepted {
		t.Fatalf("create: %d %s, want 202", status, body)
	}
	var c runs.Created
	if err := json.Unmarshal([]byte(body), &c); err != nil {
		t.Fatal(err)
	}
	return c.ID
}

// runGrant reads run id's grant from the bucket and verifies it under the
// release key, as a box does.
func runGrant(t *testing.T, fx *interactiveFx, id string) interactive.Grant {
	t.Helper()
	wire, _, err := fx.rel.Get(context.Background(), interactive.RunGrantKey(fx.acct, "shop", id))
	if err != nil {
		t.Fatalf("the run's grant: %v", err)
	}
	g, err := interactive.VerifyGrant(fx.pub, wire, time.Now())
	if err != nil {
		t.Fatalf("the run's grant: %v", err)
	}
	return g
}

func (fx *interactiveFx) runBoxURL(id string) string {
	return fx.ts.URL + interactive.RunAttachPathPrefix + id
}

// runBoxDial dials the run door for id with hdr at RunMaxFrame, as a box
// does. The connection is closed when the test ends.
func runBoxDial(t *testing.T, fx *interactiveFx, id string, hdr http.Header) (*websocket.Conn, error) {
	t.Helper()
	wsURL, err := interactive.WebSocketURL(fx.runBoxURL(id))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, err := interactive.DialFrame(ctx, wsURL, fx.ts.URL, hdr, interactive.RunMaxFrame)
	if err == nil {
		t.Cleanup(func() { ws.Close() })
	}
	return ws, err
}

// runBoxProbe is the door's answer to an upgrade request for id with hdr.
func runBoxProbe(t *testing.T, fx *interactiveFx, id string, hdr http.Header) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, fx.runBoxURL(id), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = hdr.Clone()
	var key [16]byte
	_, _ = rand.Read(key[:])
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString(key[:]))
	req.Header.Set("Sec-WebSocket-Protocol", interactive.Subprotocol)
	req.Header.Set("Origin", fx.ts.URL)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func runBoxRefused(t *testing.T, fx *interactiveFx, what, id string, hdr http.Header) {
	t.Helper()
	if code, body := runBoxProbe(t, fx, id, hdr); code != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("%s: %d %q, want http.NotFound's 404", what, code, body)
	}
	if ws, err := runBoxDial(t, fx, id, hdr); err == nil {
		ws.Close()
		t.Fatalf("%s: the dial upgraded", what)
	}
}

// runHello sends a hello.
func runHello(t *testing.T, ws *websocket.Conn, h interactive.RunHello) {
	t.Helper()
	raw, _ := json.Marshal(h)
	if err := interactive.SendFrame(ws, interactive.KindOpen, raw, interactive.RunMaxFrame); err != nil {
		t.Fatal(err)
	}
}

// runPicked reads the console's RunPicked.
func runPicked(t *testing.T, ws *websocket.Conn) interactive.RunPicked {
	t.Helper()
	var p interactive.RunPicked
	if err := json.Unmarshal(boxWant(t, ws, interactive.KindStatus), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func runChunk(t *testing.T, ws *websocket.Conn, seq uint64, stream string, body []byte) {
	t.Helper()
	if err := interactive.SendFrame(ws, interactive.KindData, interactive.RunChunk(seq, stream[0], body), interactive.RunMaxFrame); err != nil {
		t.Fatal(err)
	}
}

// runEndAck sends the box's End and wants the console's End naming the
// stored result.
func runEndAck(t *testing.T, ws *websocket.Conn, res runs.Result) runs.Result {
	t.Helper()
	raw, _ := json.Marshal(res)
	if err := interactive.SendFrame(ws, interactive.KindEnd, raw, interactive.RunMaxFrame); err != nil {
		t.Fatal(err)
	}
	var got runs.Result
	if err := json.Unmarshal(boxWant(t, ws, interactive.KindEnd), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// runPick dials as b1, says hello as box-a/b00t and wants picked.
func runPick(t *testing.T, fx *interactiveFx, id, bearer string) *websocket.Conn {
	t.Helper()
	g := runGrant(t, fx, id)
	ws, err := runBoxDial(t, fx, id, fleetHeader(g.Token, "home/b1", bearer))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	runHello(t, ws, interactive.RunHello{Schema: 1, Run: id, Box: "box-a", Boot: "b00t"})
	if p := runPicked(t, ws); p.State != interactive.RunStatePicked || p.Box != "box-a" || p.Boot != "b00t" || p.Deadline.IsZero() {
		t.Fatalf("RunPicked %+v, want picked for box-a/b00t with a deadline", p)
	}
	return ws
}

// runState waits up to 10 s for the record's run to reach want.
func runState(t *testing.T, fx *interactiveFx, want string) provision.RunState {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rec, _ := ixRecord(t, fx, ixHost)
		if r := rec.ActiveRun; r != nil && r.State == want {
			return *r
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %+v, want %s", rec.ActiveRun, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func runResultOf(t *testing.T, fx *interactiveFx, id string) *runs.Result {
	t.Helper()
	res, err := runs.ReadResult(context.Background(), fx.rel, fx.acct, "shop", id)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestRunDoorAdmitsAFleetInstance(t *testing.T) {
	fx, _ := runFleetFx(t, "code-rb-admit")
	id := postFleetRun(t, fx, okMeta())
	g := runGrant(t, fx, id)
	if g.Kind != interactive.KindRun || g.ID != id || g.Account != fx.acct || g.App != "shop" || g.Host != ixHost ||
		g.Attach != fx.ts.URL+"/api/box/runs/"+id || g.By != "alice@keymail.dev" || g.Token == "" {
		t.Fatalf("grant %+v", g)
	}
	req, err := runs.ReadRequest(context.Background(), fx.rel, fx.acct, "shop", id)
	if err != nil || g.Incarnation != req.Incarnation {
		t.Fatalf("grant incarnation %q, request %+v %v", g.Incarnation, req, err)
	}
	if rel := fx.srv.runRelays.lookup(id); rel == nil || rel.fleet != "home" || rel.attached {
		t.Fatalf("relay %+v, want one waiting for fleet home", rel)
	}
	if r := runState(t, fx, provision.RunQueued); r.ID != id {
		t.Fatalf("queued %+v", r)
	}
	// A platform-box record gets no grant and no relay.
	putAcctShopRecord(t, fx, provision.Record{Host: "plain.example.com", Region: "uk"})
	status, body := postRun(t, fx.runsURL("plain.example.com"), fx.alice, okMeta(), nil)
	if status != http.StatusAccepted {
		t.Fatalf("a platform record: %d %s", status, body)
	}
	var c runs.Created
	_ = json.Unmarshal([]byte(body), &c)
	if _, _, err := fx.rel.Get(context.Background(), interactive.RunGrantKey(fx.acct, "shop", c.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a platform run has a grant: %v", err)
	}
	if fx.srv.runRelays.lookup(c.ID) != nil {
		t.Fatal("a platform run has a relay")
	}
}

// A run on a fleet is refused without the release signing key, with
// today's sentence and nothing left behind.
func TestRunDoorRefusesAFleetRunWithoutTheKey(t *testing.T) {
	fx := newInteractiveFxWith(t, 7, "code-rb-nokey", consoleFixtureOptions{WithKey: false})
	ixFleetWorld(t, fx, fx.acct)
	status, body := postRun(t, fx.runsURL(ixHost), fx.alice, okMeta(), nil)
	if status != http.StatusBadGateway || errorOf(t, body) != runRecordFailedMsg {
		t.Fatalf("no key: %d %s", status, body)
	}
	if rec, _ := ixRecord(t, fx, ixHost); rec.ActiveRun != nil {
		t.Fatalf("the record names a run: %+v", rec.ActiveRun)
	}
	if keys, _ := fx.rel.List(context.Background(), runs.RunsPrefix(fx.acct, "shop")); len(keys) != 0 {
		t.Fatalf("left behind: %v", keys)
	}
}

func TestBoxRunDoorNeedsTheFleetsOwnCredential(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-rb-cred")
	t.Cleanup(func() { fx.srv.runRelays.relays.Wait() })
	b1, b2, a1 := ixFleetWorld(t, fx, fx.acct)
	id := postFleetRun(t, fx, okMeta())
	g := runGrant(t, fx, id)
	for _, c := range []struct {
		what string
		hdr  http.Header
	}{
		{"no credential", boxHeader(g.Token)},
		{"a name and no bearer", fleetHeader(g.Token, "home/b1", "")},
		{"a bearer with no name", fleetHeader(g.Token, "", b1)},
		{"a bearer without its Bearer prefix", http.Header{interactive.HeaderToken: {g.Token}, "Carlos-Tunnel-Name": {"home/b1"}, "Authorization": {b1}}},
		{"the right box with another bearer", fleetHeader(g.Token, "home/b1", a1)},
		{"the fleet name alone", fleetHeader(g.Token, "home", b1)},
		{"an unknown box", fleetHeader(g.Token, "home/b9", b1)},
		{"another fleet's box", fleetHeader(g.Token, "away/a1", a1)},
		{"another fleet's box under this fleet's name", fleetHeader(g.Token, "home/a1", a1)},
		{"a detached box", fleetHeader(g.Token, "home/b2", b2)},
		{"the right box without the run token", fleetHeader("", "home/b1", b1)},
		{"the right box with another run token", fleetHeader(g.Token+"x", "home/b1", b1)},
	} {
		runBoxRefused(t, fx, c.what, id, c.hdr)
	}
	runBoxRefused(t, fx, "a session id", "tty_aaaaaaaaaaaaaaaaaaaaaaaaaa", fleetHeader(g.Token, "home/b1", b1))
	runBoxRefused(t, fx, "an unknown run", "run_aaaaaaaaaaaaaaaaaaaaaaaaaa", fleetHeader(g.Token, "home/b1", b1))
	if r := runState(t, fx, provision.RunQueued); r.ID != id {
		t.Fatalf("the refusals moved the run: %+v", r)
	}
	ws := runPick(t, fx, id, b1)
	// One box per run.
	if code, body := runBoxProbe(t, fx, id, fleetHeader(g.Token, "home/b1", b1)); code != http.StatusConflict {
		t.Fatalf("a second box: %d %q, want 409", code, body)
	}
	runEndAck(t, ws, runs.Result{Exit: 0, Box: "box-a"})
	runState(t, fx, provision.RunDone)
}

func TestBoxRunDoorRefusesAFleetOfAnotherAccount(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-rb-owner")
	t.Cleanup(func() { fx.srv.runRelays.relays.Wait() })
	// home belongs to baj, so the record's fleet is not bah's own.
	b1, _, a1 := ixFleetWorld(t, fx, domains.Sqid(8))
	id := postFleetRun(t, fx, okMeta())
	g := runGrant(t, fx, id)
	runBoxRefused(t, fx, "home belongs to baj", id, fleetHeader(g.Token, "home/b1", b1))
	// On bah's own fleet away: refused while the owners cannot be read,
	// carried once they can.
	no := false
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "fleet/away"})
	id = postFleetRun(t, fx, okMeta())
	g = runGrant(t, fx, id)
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	fx.srv.runRelays.boxRegistry = func() (consoleRegistry, error) { return failingOwners{reg, map[string]string{"away": fx.acct}}, nil }
	runBoxRefused(t, fx, "FleetOwners failing", id, fleetHeader(g.Token, "away/a1", a1))
	fx.srv.runRelays.boxRegistry = nil
	ws, err := runBoxDial(t, fx, id, fleetHeader(g.Token, "away/a1", a1))
	if err != nil {
		t.Fatalf("away/a1: %v", err)
	}
	runHello(t, ws, interactive.RunHello{Schema: 1, Run: id, Box: "a1", Boot: "boot"})
	if p := runPicked(t, ws); p.State != interactive.RunStatePicked {
		t.Fatalf("away/a1: %+v", p)
	}
	runEndAck(t, ws, runs.Result{Box: "a1"})
	runState(t, fx, provision.RunDone)
}

func TestRelayWritesWhatTheBoxWouldHave(t *testing.T) {
	fx, b1 := runFleetFx(t, "code-rb-writes")
	id := postFleetRun(t, fx, okMeta())
	if r := runState(t, fx, provision.RunQueued); r.ID != id {
		t.Fatal(r)
	}
	ws := runPick(t, fx, id, b1)
	if r := runState(t, fx, provision.RunPicked); r.Box != "box-a" || r.BootID != "b00t" {
		t.Fatalf("picked %+v", r)
	}
	out, errOut := []byte("hello\n"), []byte("oops\n")
	runChunk(t, ws, 1, runs.StreamOut, out)
	runChunk(t, ws, 2, runs.StreamErr, errOut)
	started := time.Now().UTC().Truncate(time.Second)
	box := runs.Result{Exit: 0, Box: "box-a", Started: started, Ended: started.Add(time.Second), LastSeq: 2}
	if got := runEndAck(t, ws, box); got != box {
		t.Fatalf("the console's End %+v, want %+v", got, box)
	}
	runState(t, fx, provision.RunDone)

	// What bucketRunSink writes for the same inputs: StorePut per chunk and
	// WriteResult, into a bucket of its own.
	want := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	put := runs.StorePut(want, fx.acct, "shop", id)
	if put(ctx, 1, runs.StreamOut, out) != nil || put(ctx, 2, runs.StreamErr, errOut) != nil ||
		runs.WriteResult(ctx, want, fx.acct, "shop", id, box) != nil {
		t.Fatal("the bucket sink's writes")
	}
	for _, key := range []string{
		runs.ChunkKey(fx.acct, "shop", id, 1, runs.StreamOut),
		runs.ChunkKey(fx.acct, "shop", id, 2, runs.StreamErr),
		runs.ResultKey(fx.acct, "shop", id),
	} {
		a, _, aerr := fx.rel.Get(ctx, key)
		b, _, berr := want.Get(ctx, key)
		if aerr != nil || berr != nil || !bytes.Equal(a, b) {
			t.Errorf("%s: relay %q %v, bucket sink %q %v", key, a, aerr, b, berr)
		}
	}
	if keys, _ := runs.ListChunks(ctx, fx.rel, fx.acct, "shop", id, 0, 0); len(keys) != 2 {
		t.Fatalf("chunks %v, want 2", keys)
	}
}

func TestRelayCarriesAFullSizedChunk(t *testing.T) {
	fx, b1 := runFleetFx(t, "code-rb-full")
	id := postFleetRun(t, fx, okMeta())
	ws := runPick(t, fx, id, b1)
	full := bytes.Repeat([]byte("f"), runs.ChunkBytes)
	runChunk(t, ws, 1, runs.StreamOut, full)
	// One byte more than a full chunk, hand-built past the box's own bound:
	// the door's receive refuses it (websocket.ErrFrameTooLarge) and the
	// run ends as lost after the first chunk.
	over := interactive.RunChunk(2, 'o', append(bytes.Clone(full), 'x'))
	if err := interactive.SendFrame(ws, interactive.KindData, over, interactive.RunMaxFrame+1); err != nil {
		t.Fatal(err)
	}
	r := runState(t, fx, provision.RunDone)
	got, _, err := fx.rel.Get(context.Background(), runs.ChunkKey(fx.acct, "shop", id, 1, runs.StreamOut))
	if err != nil || !bytes.Equal(got, full) {
		t.Fatalf("the full chunk: %d bytes %v, want %d", len(got), err, len(full))
	}
	res := runResultOf(t, fx, id)
	if res == nil || res.Interrupted != runs.InterruptedLost || res.LastSeq != 1 || r.Box != "box-a" {
		t.Fatalf("result %+v run %+v, want lost after chunk 1", res, r)
	}
}

func TestRunPickupUsesTheBoxBootNotTheIncarnation(t *testing.T) {
	fx, b1 := runFleetFx(t, "code-rb-boot")
	id := postFleetRun(t, fx, okMeta())
	req, err := runs.ReadRequest(context.Background(), fx.rel, fx.acct, "shop", id)
	if err != nil {
		t.Fatal(err)
	}
	ws := runPick(t, fx, id, b1)
	r := runState(t, fx, provision.RunPicked)
	if r.Box != "box-a" || r.BootID != "b00t" || r.BootID == req.Incarnation {
		t.Fatalf("picked %+v (incarnation %q), want box-a under boot b00t", r, req.Incarnation)
	}
	// The finish is the hello's: a record moved to another boot is not
	// finished by this relay.
	if _, err := provision.SetRecordRun(context.Background(), fx.rel, fx.acct, "shop", ixHost, func(rec *provision.Record) error {
		rec.ActiveRun.BootID = req.Incarnation
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runEndAck(t, ws, runs.Result{Box: "box-a"})
	fx.srv.runRelays.relays.Wait()
	if r := runState(t, fx, provision.RunPicked); r.BootID != req.Incarnation {
		t.Fatalf("run %+v: the relay finished a run of another boot", r)
	}
}

func TestRunHelloIsChecked(t *testing.T) {
	fx, b1 := runFleetFx(t, "code-rb-hello")
	for name, mutate := range map[string]func(*interactive.RunHello){
		"another run's id": func(h *interactive.RunHello) { h.Run = "run_aaaaaaaaaaaaaaaaaaaaaaaaaa" },
		"an empty boot":    func(h *interactive.RunHello) { h.Boot = "" },
		"an empty box":     func(h *interactive.RunHello) { h.Box = "" },
		"a 129-byte box":   func(h *interactive.RunHello) { h.Box = strings.Repeat("b", 129) },
		"a 129-byte boot":  func(h *interactive.RunHello) { h.Boot = strings.Repeat("b", 129) },
		"schema 2":         func(h *interactive.RunHello) { h.Schema = 2 },
	} {
		runFleetRecord(t, fx)
		id := postFleetRun(t, fx, okMeta())
		_, before := ixRecord(t, fx, ixHost)
		g := runGrant(t, fx, id)
		ws, err := runBoxDial(t, fx, id, fleetHeader(g.Token, "home/b1", b1))
		if err != nil {
			t.Fatalf("%s: dial %v", name, err)
		}
		h := interactive.RunHello{Schema: 1, Run: id, Box: "box-a", Boot: "b00t"}
		mutate(&h)
		runHello(t, ws, h)
		if k, p, err := ixFrameOf(ws); err == nil {
			t.Fatalf("%s: the console answered %q %s, want the connection closed", name, k, p)
		}
		fx.srv.runRelays.relays.Wait()
		if _, after := ixRecord(t, fx, ixHost); !bytes.Equal(before, after) {
			t.Fatalf("%s: the record changed:\n%s\n%s", name, before, after)
		}
	}
	// A 128-byte box and boot are taken.
	runFleetRecord(t, fx)
	id := postFleetRun(t, fx, okMeta())
	g := runGrant(t, fx, id)
	ws, err := runBoxDial(t, fx, id, fleetHeader(g.Token, "home/b1", b1))
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("b", 128)
	runHello(t, ws, interactive.RunHello{Schema: 1, Run: id, Box: long, Boot: long})
	if p := runPicked(t, ws); p.State != interactive.RunStatePicked {
		t.Fatalf("128 bytes: %+v", p)
	}
	runEndAck(t, ws, runs.Result{Box: long})
	runState(t, fx, provision.RunDone)
}

func TestRelayLostAfterPickupEndsTheRunAsLost(t *testing.T) {
	fx, b1 := runFleetFx(t, "code-rb-lost")
	id := postFleetRun(t, fx, okMeta())
	ws := runPick(t, fx, id, b1)
	runChunk(t, ws, 1, runs.StreamOut, []byte("partial\n"))
	// The chunk lands before the drop is noticed: the frames are read in
	// order, so wait for it, then drop.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, err := fx.rel.Get(context.Background(), runs.ChunkKey(fx.acct, "shop", id, 1, runs.StreamOut)); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the chunk never landed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ws.Close()
	r := runState(t, fx, provision.RunDone)
	res := runResultOf(t, fx, id)
	if res == nil || res.Interrupted != runs.InterruptedLost || res.LastSeq != 1 || res.Box != "box-a" || r.Box != "box-a" || r.BootID != "b00t" {
		t.Fatalf("result %+v run %+v, want lost after chunk 1 under box-a/b00t", res, r)
	}
}

// A chunk out of order is not stored, and ends the run as lost.
func TestRelayRefusesAChunkOutOfOrder(t *testing.T) {
	fx, b1 := runFleetFx(t, "code-rb-order")
	id := postFleetRun(t, fx, okMeta())
	ws := runPick(t, fx, id, b1)
	runChunk(t, ws, 2, runs.StreamOut, []byte("skipped one"))
	runState(t, fx, provision.RunDone)
	if res := runResultOf(t, fx, id); res == nil || res.Interrupted != runs.InterruptedLost || res.LastSeq != 0 {
		t.Fatalf("result %+v, want lost with no chunk", res)
	}
	if keys, _ := runs.ListChunks(context.Background(), fx.rel, fx.acct, "shop", id, 0, 0); len(keys) != 0 {
		t.Fatalf("chunks %v, want none", keys)
	}
}

func TestForgedRunGrantExpiresTheRun(t *testing.T) {
	fx, _ := runFleetFx(t, "code-rb-forged")
	id := postFleetRun(t, fx, okMeta())
	g := runGrant(t, fx, id)
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	forged, err := interactive.SignGrant(other, g)
	if err != nil {
		t.Fatal(err)
	}
	key := interactive.RunGrantKey(fx.acct, "shop", id)
	_, etag, err := fx.rel.Get(context.Background(), key)
	if err != nil || release.DeleteIfMatch(context.Background(), fx.rel, key, etag) != nil {
		t.Fatalf("replace the grant: %v", err)
	}
	if _, err := fx.rel.Put(context.Background(), key, forged, ""); err != nil {
		t.Fatal(err)
	}
	wire, _, _ := fx.rel.Get(context.Background(), interactive.RunGrantKey(fx.acct, "shop", id))
	if _, err := interactive.VerifyGrant(fx.pub, wire, time.Now()); !errors.Is(err, interactive.ErrGrantSignature) {
		t.Fatalf("a box's verify of the forged grant: %v, want ErrGrantSignature", err)
	}
	// The box dials nothing; at the pickup window the sweep expires the run
	// with today's result, and forgets its relay.
	r := runState(t, fx, provision.RunQueued)
	fx.srv.runSweep(context.Background(), r.Deadline.Add(time.Second))
	runState(t, fx, provision.RunExpired)
	if res := runResultOf(t, fx, id); res == nil || res.Refused != runs.RefusedExpired {
		t.Fatalf("result %+v, want refused expired", res)
	}
	if fx.srv.runRelays.lookup(id) != nil {
		t.Fatal("the expired run's relay is still waiting")
	}
}

func TestRunRelayHoldsNoUnitAcrossACutover(t *testing.T) {
	fx, clock := newIxLtFx(t, "code-rb-cutover")
	t.Cleanup(func() { fx.srv.runRelays.relays.Wait() })
	b1, _, _ := ixFleetWorld(t, fx, fx.acct)
	g := fx.srv.cutover
	id := postFleetRun(t, fx, okMeta())
	ws := runPick(t, fx, id, b1)
	runChunk(t, ws, 1, runs.StreamOut, []byte("before\n"))
	steps := hookSteps(t)
	ixCutover(t, fx)
	select {
	case <-g.drainedCh():
	case <-time.After(5 * time.Second):
		t.Fatal("the drain did not close: the relay holds a unit")
	}
	// Chunks still land while the gate drains: runs/ is not record work.
	runChunk(t, ws, 2, runs.StreamOut, []byte("during\n"))
	ack := runEndAck(t, ws, runs.Result{Exit: 0, Box: "box-a", LastSeq: 2})
	if ack.LastSeq != 2 {
		t.Fatalf("the console's End %+v", ack)
	}
	if res := runResultOf(t, fx, id); res == nil || res.LastSeq != 2 {
		t.Fatalf("result.json during draining: %+v, want it written at once", res)
	}
	// The finish is refused while draining: still picked.
	time.Sleep(300 * time.Millisecond)
	if r := runState(t, fx, provision.RunPicked); r.ID != id {
		t.Fatal(r)
	}
	ixActivate(t, fx, clock)
	runState(t, fx, provision.RunDone)
	fx.srv.runRelays.relays.Wait()
	var on []stepSeen
	for _, s := range steps() {
		if s.mode == cutoverOn {
			on = append(on, s)
		}
	}
	if len(on) != 1 || !on[0].judged || !on[0].own {
		t.Fatalf("the finish's admitted steps %+v, want one judged unit of its own", on)
	}
}

// runBudgetClass names a store request of a fleet run by what it touches.
func runBudgetClass(path string) string {
	switch {
	case strings.HasSuffix(path, "/"+release.ChangeIndexKey):
		return "index"
	case strings.HasSuffix(path, "/"+release.SerialKey):
		return "serial"
	case strings.Contains(path, "/control/host-incarnations/"):
		return "slot"
	case strings.Contains(path, "/instances/"):
		return "record"
	case strings.HasSuffix(path, "/grant.json"):
		return "grant"
	case strings.HasSuffix(path, "/request.json"):
		return "request"
	case strings.HasSuffix(path, "/result.json"):
		return "result"
	case strings.Contains(path, "/out/"):
		return "chunk"
	}
	return "other " + path
}

// TestRunRelayRequestBudget counts, at the production deployment store's
// wire (an s3fake behind NewDeploymentS3Store, change index on), the
// console's store requests a fleet run adds beyond today's admission: the
// grant PUT at admission, then from the box's dial to the finish the
// request.json GET, the pickup and the finish (each a judged or legacy read,
// a conditional PUT and the index bump), one PUT per chunk and the result
// PUT. Judged: 13 beyond the chunks; legacy: 11. Anything more is a defect.
func TestRunRelayRequestBudget(t *testing.T) {
	type counts map[string]int
	for _, c := range []struct {
		name   string
		judged bool
		relay  counts
		total  int
	}{
		{"legacy", false, counts{"GET request": 1, "GET record": 2, "PUT record": 2, "GET index": 2, "PUT index": 2, "PUT chunk": 2, "PUT result": 1}, 11},
		{"judged", true, counts{"GET request": 1, "GET record": 2, "GET slot": 2, "PUT record": 2, "GET index": 2, "PUT index": 2, "PUT chunk": 2, "PUT result": 1}, 13},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := useLifetimesClock(t)
			lat := &perfLatency{}
			fx := newInteractiveFxWith(t, 7, "code-rb-budget", consoleFixtureOptions{WithKey: true, S3: lat})
			t.Cleanup(func() { fx.srv.runRelays.relays.Wait() })
			b1, _, _ := ixFleetWorld(t, fx, fx.acct)
			if c.judged {
				turnLifetimesOn(t, fx.srv, clock)
			}
			var mu sync.Mutex
			var log []string
			lat.Fake().OnRequest(func(r *http.Request) (int, <-chan struct{}) {
				mu.Lock()
				log = append(log, r.Method+" "+r.URL.Path)
				mu.Unlock()
				return 0, nil
			})
			id := postFleetRun(t, fx, okMeta())
			mu.Lock()
			grants := 0
			for _, l := range log {
				if method, path, _ := strings.Cut(l, " "); runBudgetClass(path) == "grant" {
					if method != http.MethodPut {
						t.Errorf("admission: %s", l)
					}
					grants++
				}
			}
			before := len(log)
			mu.Unlock()
			if grants != 1 {
				t.Fatalf("admission wrote %d grant requests, want 1 PUT", grants)
			}
			ws := runPick(t, fx, id, b1)
			runChunk(t, ws, 1, runs.StreamOut, []byte("one\n"))
			runChunk(t, ws, 2, runs.StreamOut, []byte("two\n"))
			runEndAck(t, ws, runs.Result{Box: "box-a", LastSeq: 2})
			fx.srv.runRelays.relays.Wait()
			got := counts{}
			stable := time.Now().Add(5 * time.Second)
			for {
				mu.Lock()
				got = counts{}
				for _, l := range log[before:] {
					method, path, _ := strings.Cut(l, " ")
					got[method+" "+runBudgetClass(path)]++
				}
				mu.Unlock()
				if runEqualCounts(got, c.relay) || time.Now().After(stable) {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			lat.Fake().OnRequest(nil)
			if !runEqualCounts(got, c.relay) {
				t.Fatalf("the relay's requests %v, want %v", got, c.relay)
			}
			n := 0
			for k, v := range got {
				if k != "PUT chunk" {
					n += v
				}
			}
			if n+grants != c.total {
				t.Fatalf("%d requests beyond the chunks, want %d", n+grants, c.total)
			}
		})
	}
}

func runEqualCounts(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// TestCutoverWitnessControlsAreTagged holds the cutover witnesses' console
// controls to their rule (Task 16, rev 4): the file is built only with the
// witness build tag; it declares exactly the three controls; each
// is the testing.Testing() guard and one call (or assignment) of its
// production function; and the tag is named nowhere else but the two
// witnesses' file and the gate script.
func TestCutoverWitnessControlsAreTagged(t *testing.T) {
	// Built from two halves, so this file does not name the tag itself.
	tag := "carlos_cutover" + "_witness"
	src, err := os.ReadFile("cutover_witness_controls.go")
	if err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(string(src), "\n"); first != "//go:build "+tag {
		t.Fatalf("first line %q, want the build tag", first)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "cutover_witness_controls.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"UseLifetimesClockForTest":  "lifetimesNow",
		"LifetimesWatchOnceForTest": "lifetimesWatchOnce",
		"RunSweepPassForTest":       "lifetimesIteration",
	}
	var names []string
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		names = append(names, fn.Name.Name)
		target, ok := want[fn.Name.Name]
		if !ok {
			t.Errorf("an extra function %s", fn.Name.Name)
			continue
		}
		body := fn.Body.List
		guard, ok := body[0].(*ast.IfStmt)
		if !ok || !strings.Contains(nodeText(src, guard.Cond), "testing.Testing()") {
			t.Errorf("%s: the first statement is not the testing.Testing() guard", fn.Name.Name)
		}
		rest := ""
		for _, st := range body[1:] {
			rest += nodeText(src, st) + "\n"
		}
		if !strings.Contains(rest, target) {
			t.Errorf("%s does not reach %s", fn.Name.Name, target)
		}
		// Beyond the guard: the one call or assignment, and for the clock
		// its restore.
		if limit := map[bool]int{true: 3, false: 1}[fn.Name.Name == "UseLifetimesClockForTest"]; len(body)-1 != limit {
			t.Errorf("%s has %d statements after its guard, want %d", fn.Name.Name, len(body)-1, limit)
		}
		if fn.Name.Name == "RunSweepPassForTest" && !strings.Contains(rest, "s.runSweepPass(ctx, now, false)") {
			t.Errorf("RunSweepPassForTest does not run one pass as StartRunSweep does")
		}
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "LifetimesWatchOnceForTest,RunSweepPassForTest,UseLifetimesClockForTest" {
		t.Fatalf("declared %v", names)
	}
	// The tag is named only by the controls, the witnesses and the gate.
	root := filepath.Join("..", "..")
	allowed := map[string]bool{
		filepath.Join("internal", "console", "cutover_witness_controls.go"): true,
		"run_cutover_witness_test.go":                                       true,
		filepath.Join(".amadan", "test-gate.sh"):                            true,
	}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", ".claude", ".superpowers", "docs":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, ".sh") && d.Name() != "Makefile" {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte(tag)) && !allowed[rel] {
			t.Errorf("%s names the tag %s", rel, tag)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	gate, err := os.ReadFile(filepath.Join(root, ".amadan", "test-gate.sh"))
	if err != nil || !bytes.Contains(gate, []byte("start cutover-witness go test -count=1 -timeout 30m -tags "+tag+" -run '^TestQueuedFleetRunAtACutoverExpires' .")) {
		t.Fatalf("the gate has no cutover-witness job: %v", err)
	}
}

func nodeText(src []byte, n ast.Node) string {
	return string(src[n.Pos()-1 : n.End()-1])
}

// shiftedRelayClock puts the run hub on a clock shift ahead of real time,
// which the test moves (R1 P1).
func shiftedRelayClock(fx *interactiveFx) *atomic.Int64 {
	var shift atomic.Int64
	fx.srv.runRelays.now = func() time.Time { return time.Now().Add(time.Duration(shift.Load())) }
	return &shift
}

// R1 P1: the console picks a fleet run only within the grant's pickup
// window. A box that attached in time but whose pickup lands past the
// window picks nothing: the run stays queued, and expires as any queued
// run does.
func TestRunRelayPickupPastTheWindowIsRefused(t *testing.T) {
	fx, b1 := runFleetFx(t, "code-rb-late")
	shift := shiftedRelayClock(fx)
	id := postFleetRun(t, fx, okMeta())
	g := runGrant(t, fx, id)
	ws, err := runBoxDial(t, fx, id, fleetHeader(g.Token, "home/b1", b1))
	if err != nil {
		t.Fatalf("a dial within the window: %v", err)
	}
	// Attached at about 0 s; the pickup comes 61 s after admission.
	fx.srv.runRelays.afterHello = func(string) { shift.Store(int64(runs.PickupWindow + time.Second)) }
	_, before := ixRecord(t, fx, ixHost)
	runHello(t, ws, interactive.RunHello{Schema: 1, Run: id, Box: "box-a", Boot: "b00t"})
	if p := runPicked(t, ws); p.State != interactive.RunStateNotPicked {
		t.Fatalf("a pickup past the window: %+v, want not picked", p)
	}
	fx.srv.runRelays.relays.Wait()
	if _, after := ixRecord(t, fx, ixHost); !bytes.Equal(before, after) {
		t.Fatalf("the record changed:\n%s\n%s", before, after)
	}
	if res := runResultOf(t, fx, id); res != nil {
		t.Fatalf("a result %+v", res)
	}
	r := runState(t, fx, provision.RunQueued)
	fx.srv.runSweep(context.Background(), r.Deadline.Add(time.Second))
	runState(t, fx, provision.RunExpired)
	if res := runResultOf(t, fx, id); res == nil || res.Refused != runs.RefusedExpired {
		t.Fatalf("result %+v, want refused expired", res)
	}
}

// R1 P1: a run's token replayed past its grant's pickup window gets the
// door's 404 and no upgrade, before any sweep has pruned the run.
func TestRunDoorRefusesATokenPastItsWindow(t *testing.T) {
	fx, b1 := runFleetFx(t, "code-rb-replay")
	shift := shiftedRelayClock(fx)
	id := postFleetRun(t, fx, okMeta())
	g := runGrant(t, fx, id)
	shift.Store(int64(runs.PickupWindow + time.Second))
	if fx.srv.runRelays.lookup(id) == nil {
		t.Fatal("the run's relay was pruned: the door's own check is not what is tested")
	}
	runBoxRefused(t, fx, "an expired token", id, fleetHeader(g.Token, "home/b1", b1))
	if r := runState(t, fx, provision.RunQueued); r.Box != "" {
		t.Fatalf("run %+v, want queued and never picked", r)
	}
}
