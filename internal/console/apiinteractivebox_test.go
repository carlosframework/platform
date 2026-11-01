package console

// The console's box door and the splice (rootfs apps Plan 6 Task 11): GET
// /api/box/interactive/{id}, its refusals before the upgrade, the fleet
// box's credential, one box per session, and the splice that carries frames
// both ways until one end goes. Every test goes through the real console
// (newConsoleFixture's NewServer, its mux and serveAdmitted), the real
// session door for the CLI leg and a real WebSocket for the box. Account
// bah (and baj as another account), app shop, host shop.example.com.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// boxURL is the box door for session id.
func (fx *interactiveFx) boxURL(id string) string {
	return fx.ts.URL + interactive.AttachPathPrefix + id
}

// ixSessionGrant is the session open on host: its id and its grant, read
// from the bucket and verified under the release key, as a box reads it.
func ixSessionGrant(t *testing.T, fx *interactiveFx, host string) (string, interactive.Grant) {
	t.Helper()
	rec, _ := ixRecord(t, fx, host)
	if rec.Interactive == nil {
		t.Fatalf("no session marker on %s", host)
	}
	wire, _, err := fx.rel.Get(context.Background(), interactive.GrantKey(fx.acct, "shop", rec.Interactive.ID))
	if err != nil {
		t.Fatalf("the grant: %v", err)
	}
	g, err := interactive.VerifyGrant(fx.pub, wire, time.Now())
	if err != nil {
		t.Fatalf("the grant: %v", err)
	}
	return rec.Interactive.ID, g
}

// boxHeader is a platform box's attach headers.
func boxHeader(token string) http.Header {
	return http.Header{interactive.HeaderToken: {token}, "X-Carlos-Box": {"box-1"}}
}

// fleetHeader is a fleet box's attach headers: the session token and the
// fleet credential, the store door's two headers.
func fleetHeader(token, name, bearer string) http.Header {
	h := http.Header{interactive.HeaderToken: {token}, "Carlos-Tunnel-Name": {name}}
	if bearer != "" {
		h.Set("Authorization", "Bearer "+bearer)
	}
	return h
}

// boxDial dials the box door for id with hdr, as a box does. The
// connection is closed when the test ends.
func boxDial(t *testing.T, fx *interactiveFx, id string, hdr http.Header) (*websocket.Conn, error) {
	t.Helper()
	wsURL, err := interactive.WebSocketURL(fx.boxURL(id))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, err := interactive.Dial(ctx, wsURL, fx.ts.URL, hdr)
	if err == nil {
		t.Cleanup(func() { ws.Close() })
	}
	return ws, err
}

// boxProbe is the door's answer to a WebSocket upgrade request for id
// with hdr: its status and body. It is for refusals: a 101 is closed at
// once (and claims the session).
func boxProbe(t *testing.T, fx *interactiveFx, id string, hdr http.Header) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, fx.boxURL(id), nil)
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
	if res.StatusCode == http.StatusSwitchingProtocols {
		return res.StatusCode, ""
	}
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// boxRefused wants http.NotFound's answer for id with hdr, and no upgrade
// for a real dial either.
func boxRefused(t *testing.T, fx *interactiveFx, what, id string, hdr http.Header) {
	t.Helper()
	if code, body := boxProbe(t, fx, id, hdr); code != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("%s: %d %q, want http.NotFound's 404", what, code, body)
	}
	if ws, err := boxDial(t, fx, id, hdr); err == nil {
		ws.Close()
		t.Fatalf("%s: the dial upgraded", what)
	}
}

// ixFrameOf reads the next frame that is not a keepalive, within 10 s.
func ixFrameOf(ws *websocket.Conn) (byte, []byte, error) {
	for {
		kind, payload, err := ixRecv(ws)
		if err != nil || kind != interactive.KindAlive {
			return kind, payload, err
		}
	}
}

// boxWant reads the next frame that is not a keepalive and wants kind.
func boxWant(t *testing.T, ws *websocket.Conn, kind byte) []byte {
	t.Helper()
	k, p, err := ixFrameOf(ws)
	if err != nil || k != kind {
		t.Fatalf("frame %q (%q) %v, want %q", k, p, err, kind)
	}
	return p
}

// boxAttach dials the box door and wants the Open the CLI sent.
func boxAttach(t *testing.T, fx *interactiveFx, id string, hdr http.Header) (*websocket.Conn, interactive.Open) {
	t.Helper()
	ws, err := boxDial(t, fx, id, hdr)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	var o interactive.Open
	if err := json.Unmarshal(boxWant(t, ws, interactive.KindOpen), &o); err != nil {
		t.Fatal(err)
	}
	return ws, o
}

// endOf decodes an End frame's payload.
func endOf(t *testing.T, p []byte) interactive.End {
	t.Helper()
	var e interactive.End
	if err := json.Unmarshal(p, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

// boxEnd sends the box's End.
func boxEnd(t *testing.T, ws *websocket.Conn, e interactive.End) {
	t.Helper()
	if err := interactive.SendJSON(ws, interactive.KindEnd, e); err != nil {
		t.Fatal(err)
	}
}

// ixStartOn opens a waiting session on host as token.
func ixStartOn(t *testing.T, fx *interactiveFx, host, token string) *websocket.Conn {
	t.Helper()
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(host), token)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ixSendOpen(t, ws, ixOpenArgv())
	ixWantWaiting(t, ws)
	return ws
}

// hubAttached reports whether the hub holds id with a box attached.
func hubAttached(h *interactiveHub, id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.byID[id]
	return s != nil && s.attached
}

// ixStillWaits proves the CLI's session is still open and unattached: the
// hub holds it active and the console answers its keepalive.
//
// A refused dial may have claimed the attach first (a failed upgrade
// releases it only after the box has its answer), so this waits on the
// hub's change for the session to be active and unattached; a claim that is
// never released fails it.
func ixStillWaits(t *testing.T, fx *interactiveFx, cli *websocket.Conn, id string) {
	t.Helper()
	h := fx.srv.interactive
	ixWaitHubUntil(t, h, id+" active and unattached", func() bool {
		return hubState(h, id) == "active" && !hubAttached(h, id)
	})
	if err := interactive.Send(cli, interactive.KindAlive, nil); err != nil {
		t.Fatal(err)
	}
	if k, _, err := ixRecv(cli); err != nil || k != interactive.KindAlive {
		t.Fatalf("the CLI's keepalive: %q %v", k, err)
	}
}

// ixFinish ends a spliced session from the box with exited 0 and wants the
// CLI to get it, then the n-th interactive-end row.
func ixFinish(t *testing.T, fx *interactiveFx, cli, box *websocket.Conn, n int) {
	t.Helper()
	boxEnd(t, box, interactive.End{Reason: interactive.EndExited})
	if e := endOf(t, boxWant(t, cli, interactive.KindEnd)); e.Reason != interactive.EndExited {
		t.Fatalf("CLI end %+v", e)
	}
	ixWaitEvents(t, fx, "interactive-end", n)
}

func TestBoxDoorRefusesWithoutTheToken(t *testing.T) {
	fx := newIxFx(t, "code-ixb-token")
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	other, _, _ := interactive.MintToken()
	for _, c := range []struct {
		what string
		id   string
		hdr  http.Header
	}{
		{"no token", id, http.Header{"X-Carlos-Box": {"box-1"}}},
		{"empty token", id, boxHeader("")},
		{"wrong token", id, boxHeader(other)},
		{"the token as a bearer", id, http.Header{"Authorization": {"Bearer " + g.Token}}},
		{"unknown id", "tty_aaaaaaaaaaaaaaaaaaaaaaaaaa", boxHeader(g.Token)},
		{"bad id", "tty_short", boxHeader(g.Token)},
		{"upper-case id", strings.ToUpper(id), boxHeader(g.Token)},
	} {
		boxRefused(t, fx, c.what, c.id, c.hdr)
		ixStillWaits(t, fx, cli, id)
	}
	box, o := boxAttach(t, fx, id, boxHeader(g.Token))
	if strings.Join(o.Argv, " ") != "bin/rails db:migrate:status" {
		t.Fatalf("open %+v", o)
	}
	ixFinish(t, fx, cli, box, 1)
}

func TestBoxDoorOnAHostClaimConsole(t *testing.T) {
	fx := newIxFx(t, "code-ixb-claim")
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	fx.srv.cfg.HostClaim = true
	code, body := boxProbe(t, fx, id, boxHeader(g.Token))
	fx.srv.cfg.HostClaim = false
	if code != http.StatusConflict || interactiveError(t, body) != claimInteractiveUnsupportedMsg {
		t.Fatalf("%d %q, want 409 RFS-6-C35", code, body)
	}
	ixStillWaits(t, fx, cli, id)
	box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
	ixFinish(t, fx, cli, box, 1)
}

// A session only reserved (its CAS landed, not yet active) is not one a
// box may attach to: the same 404 as an unknown id (finding 10).
func TestBoxDoorRefusesAReservedSession(t *testing.T) {
	fx := newIxFx(t, "code-ixb-reserved")
	h := fx.srv.interactive
	var probed atomic.Bool
	h.afterAdmit = func(id string) {
		wire, _, err := fx.rel.Get(context.Background(), interactive.GrantKey(fx.acct, "shop", id))
		if err != nil {
			t.Errorf("the grant at afterAdmit: %v", err)
			return
		}
		g, err := interactive.VerifyGrant(fx.pub, wire, time.Now())
		if err != nil {
			t.Errorf("the grant: %v", err)
			return
		}
		if st := hubState(h, id); st != "reserved" {
			t.Errorf("hub: %q at afterAdmit, want reserved", st)
		}
		if code, body := boxProbe(t, fx, id, boxHeader(g.Token)); code != http.StatusNotFound || body != "404 page not found\n" {
			t.Errorf("a reserved session: %d %q, want 404", code, body)
		}
		probed.Store(true)
	}
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	h.afterAdmit = nil
	if !probed.Load() {
		t.Fatal("afterAdmit never ran")
	}
	id, g := ixSessionGrant(t, fx, ixHost)
	box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
	ixFinish(t, fx, cli, box, 1)
}

// ixFleetWorld places shop.example.com on fleet/home, owned by owner, with
// box b1 active and b2 detached, and fleet away (bah's) with box a1. It
// returns the three boxes' bearer tokens.
func ixFleetWorld(t *testing.T, fx *interactiveFx, owner string) (b1, b2, a1 string) {
	t.Helper()
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	mint := func() (string, string) {
		plain, hash, err := mintFleetToken()
		if err != nil {
			t.Fatal(err)
		}
		return plain, hash
	}
	for _, f := range []registry.Fleet{{Name: "home", Account: owner, Bucket: "home-data"}, {Name: "away", Account: fx.acct, Bucket: "away-data"}} {
		if ok, err := reg.CreateFleet(f); err != nil || !ok {
			t.Fatalf("create fleet %s: %v %v", f.Name, ok, err)
		}
	}
	var h1, h2, ha string
	b1, h1 = mint()
	b2, h2 = mint()
	a1, ha = mint()
	for _, b := range []registry.FleetBox{{Fleet: "home", Label: "b1", TokenHash: h1}, {Fleet: "home", Label: "b2", TokenHash: h2}, {Fleet: "away", Label: "a1", TokenHash: ha}} {
		if err := reg.AddFleetBox(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.SetFleetBoxStatus("home", "b2", "detached"); err != nil {
		t.Fatal(err)
	}
	no := false
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "fleet/home"})
	return b1, b2, a1
}

func TestBoxDoorNeedsTheFleetsOwnCredential(t *testing.T) {
	fx := newIxFx(t, "code-ixb-fleet")
	b1, b2, a1 := ixFleetWorld(t, fx, fx.acct)
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	for _, c := range []struct {
		what string
		hdr  http.Header
	}{
		{"no credential", boxHeader(g.Token)},
		{"a name and no bearer", fleetHeader(g.Token, "home/b1", "")},
		{"a bearer with no name", fleetHeader(g.Token, "", b1)},
		{"a bearer without its Bearer prefix", http.Header{interactive.HeaderToken: {g.Token}, "Carlos-Tunnel-Name": {"home/b1"}, "Authorization": {b1}}},
		{"the right box with another box's bearer", fleetHeader(g.Token, "home/b1", a1)},
		{"the fleet name alone", fleetHeader(g.Token, "home", b1)},
		{"an unknown box", fleetHeader(g.Token, "home/b9", b1)},
		{"another fleet's box", fleetHeader(g.Token, "away/a1", a1)},
		{"another fleet's box under this fleet's name", fleetHeader(g.Token, "home/a1", a1)},
		{"a detached box", fleetHeader(g.Token, "home/b2", b2)},
		{"the right box without the session token", fleetHeader("", "home/b1", b1)},
	} {
		boxRefused(t, fx, c.what, id, c.hdr)
		ixStillWaits(t, fx, cli, id)
	}
	box, _ := boxAttach(t, fx, id, fleetHeader(g.Token, "home/b1", b1))
	boxEnd(t, box, interactive.End{Reason: interactive.EndExited, Box: "claimed-by-the-box"})
	if e := endOf(t, boxWant(t, cli, interactive.KindEnd)); e.Reason != interactive.EndExited || e.Box != "b1" {
		t.Fatalf("CLI end %+v, want exited from b1, the fleet name's label", e)
	}
	if d := ixEndRow(t, ixWaitEvents(t, fx, "interactive-end", 1)[0]); d.Box != "b1" {
		t.Fatalf("end row %+v, want box b1", d)
	}
}

// failingOwners is the registry with FleetOwners failing; owners, when
// set, is still returned beside the error.
type failingOwners struct {
	consoleRegistry
	owners map[string]string
}

func (f failingOwners) FleetOwners() (map[string]string, error) {
	return f.owners, errors.New("injected fleet owners failure")
}

func TestBoxDoorRefusesAFleetOfAnotherAccount(t *testing.T) {
	fx := newIxFx(t, "code-ixb-owner")
	baj := domains.Sqid(8)
	b1, _, a1 := ixFleetWorld(t, fx, baj)
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	boxRefused(t, fx, "home belongs to baj", id, fleetHeader(g.Token, "home/b1", b1))
	ixStillWaits(t, fx, cli, id)
	cli.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)

	// The same session shape on bah's own fleet away: refused while the
	// owners cannot be read, attached once they can.
	no := false
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "fleet/away"})
	cli = ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g = ixSessionGrant(t, fx, ixHost)
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	for what, owners := range map[string]map[string]string{"no owners": nil, "owners beside the error": {"away": fx.acct}} {
		fx.srv.interactive.boxRegistry = func() (consoleRegistry, error) { return failingOwners{reg, owners}, nil }
		boxRefused(t, fx, "FleetOwners failing, "+what, id, fleetHeader(g.Token, "away/a1", a1))
		ixStillWaits(t, fx, cli, id)
	}
	fx.srv.interactive.boxRegistry = func() (consoleRegistry, error) { return nil, errors.New("injected registry open failure") }
	boxRefused(t, fx, "the registry not opening", id, fleetHeader(g.Token, "away/a1", a1))
	fx.srv.interactive.boxRegistry = nil
	box, _ := boxAttach(t, fx, id, fleetHeader(g.Token, "away/a1", a1))
	ixFinish(t, fx, cli, box, 2)
}

func TestBoxDoorTakesOneBox(t *testing.T) {
	fx := newIxFx(t, "code-ixb-one")
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
	if code, body := boxProbe(t, fx, id, boxHeader(g.Token)); code != http.StatusConflict {
		t.Fatalf("a second attach: %d %q, want 409", code, body)
	}
	if ws, err := boxDial(t, fx, id, boxHeader(g.Token)); err == nil {
		ws.Close()
		t.Fatal("a second attach upgraded")
	}
	// The first box still carries the session.
	if err := interactive.Send(box, interactive.KindData, []byte("hello\r\n")); err != nil {
		t.Fatal(err)
	}
	if p := boxWant(t, cli, interactive.KindData); string(p) != "hello\r\n" {
		t.Fatalf("CLI data %q", p)
	}
	ixFinish(t, fx, cli, box, 1)
}

// A dial whose upgrade fails (no subprotocol) does not take the session:
// the right box still attaches after it.
func TestBoxDoorAFailedUpgradeLeavesTheSessionFree(t *testing.T) {
	fx := newIxFx(t, "code-ixb-noproto")
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	code, _, _ := rawReqHeader(t, http.MethodGet, fx.boxURL(id), "", "", map[string]string{interactive.HeaderToken: g.Token,
		"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="})
	if code == http.StatusSwitchingProtocols || code == http.StatusNotFound || code == http.StatusConflict {
		t.Fatalf("an upgrade with no subprotocol answered %d", code)
	}
	ixStillWaits(t, fx, cli, id)
	box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
	ixFinish(t, fx, cli, box, 1)
}

func TestBoxDoorRefusesAnEndedSessionBeforeItsPickupBy(t *testing.T) {
	fx, clock := newIxLtFx(t, "code-ixb-ended")
	h := fx.srv.interactive
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
	held, ok, _ := fx.srv.lifetimesAdmit(context.Background(), true)
	if !ok {
		t.Fatal("the test's legacy unit was not admitted")
	}
	released := false
	t.Cleanup(func() {
		if !released {
			held.done()
		}
	})
	ixCutover(t, fx)
	boxEnd(t, box, interactive.End{Reason: interactive.EndExited})
	if e := endOf(t, boxWant(t, cli, interactive.KindEnd)); e.Reason != interactive.EndExited {
		t.Fatalf("CLI end %+v", e)
	}
	ixWaitHub(t, h, id, "pending")
	if rec, _ := ixRecord(t, fx, ixHost); rec.Interactive == nil || rec.Interactive.ID != id {
		t.Fatalf("marker %+v, want %s kept while draining", rec.Interactive, id)
	}
	if !g.PickupBy.After(time.Now()) {
		t.Fatal("the grant's PickupBy has passed: the test proves nothing")
	}
	boxRefused(t, fx, "an ended session, pending", id, boxHeader(g.Token))
	if st := hubState(h, id); st != "pending" {
		t.Fatalf("hub: %q after the refused dial, want pending", st)
	}
	held.done()
	released = true
	ixActivate(t, fx, clock)
	if !ixSweep(fx) {
		t.Fatal("the sweep pass was not admitted after activation")
	}
	if st := hubState(h, id); st != "ended" {
		t.Fatalf("hub: %q after the sweep, want ended", st)
	}
	boxRefused(t, fx, "an ended session, finished", id, boxHeader(g.Token))
	if st := hubState(h, id); st != "ended" {
		t.Fatalf("hub: %q, want ended (never active again)", st)
	}
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 1 || ixEndRow(t, evs[0]).Reason != interactive.EndExited {
		t.Fatalf("end rows %+v, want one exited", evs)
	}
}

func TestSpliceCarriesBothWays(t *testing.T) {
	fx := newIxFx(t, "code-ixb-splice")
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	box, o := boxAttach(t, fx, id, boxHeader(g.Token))
	if want := ixOpenArgv(); o.Schema != 1 || strings.Join(o.Argv, " ") != strings.Join(want.Argv, " ") || o.Process != "" ||
		o.Term != want.Term || o.Cols != want.Cols || o.Rows != want.Rows {
		t.Fatalf("the box's Open %+v, want the CLI's %+v", o, want)
	}
	if !hubAttached(fx.srv.interactive, id) {
		t.Fatal("the hub does not have the session attached")
	}
	// CLI to box: data and a resize.
	if err := interactive.Send(cli, interactive.KindData, []byte("puts 1\r")); err != nil {
		t.Fatal(err)
	}
	if p := boxWant(t, box, interactive.KindData); string(p) != "puts 1\r" {
		t.Fatalf("box data %q", p)
	}
	if err := interactive.Send(cli, interactive.KindResize, interactive.ResizePayload(120, 40)); err != nil {
		t.Fatal(err)
	}
	if p := boxWant(t, box, interactive.KindResize); !bytes.Equal(p, interactive.ResizePayload(120, 40)) {
		t.Fatalf("box resize %v", p)
	}
	// A keepalive is answered on its own leg, never forwarded.
	if err := interactive.Send(cli, interactive.KindAlive, nil); err != nil {
		t.Fatal(err)
	}
	if k, _, err := ixRecv(cli); err != nil || k != interactive.KindAlive {
		t.Fatalf("the CLI's keepalive: %q %v", k, err)
	}
	if err := interactive.Send(box, interactive.KindAlive, nil); err != nil {
		t.Fatal(err)
	}
	if k, _, err := ixRecv(box); err != nil || k != interactive.KindAlive {
		t.Fatalf("the box's keepalive: %q %v", k, err)
	}
	// An Open from the CLI after the start is not a terminal frame: dropped.
	ixSendOpen(t, cli, ixOpenArgv())
	// Box to CLI: status, data and the end.
	for _, st := range []string{interactive.StateStarting, interactive.StateStarted} {
		if err := interactive.SendJSON(box, interactive.KindStatus, interactive.Status{State: st}); err != nil {
			t.Fatal(err)
		}
		if state, end, err := ixNext(cli); err != nil || end != nil || state != st {
			t.Fatalf("CLI status %q %+v %v, want %s", state, end, err, st)
		}
	}
	if err := interactive.Send(box, interactive.KindData, []byte("1\r\n=> nil\r\n")); err != nil {
		t.Fatal(err)
	}
	if p := boxWant(t, cli, interactive.KindData); string(p) != "1\r\n=> nil\r\n" {
		t.Fatalf("CLI data %q", p)
	}
	if err := interactive.Send(cli, interactive.KindData, []byte("exit\r")); err != nil {
		t.Fatal(err)
	}
	if p := boxWant(t, box, interactive.KindData); string(p) != "exit\r" {
		t.Fatalf("box data %q (the dropped Open reached it?)", p)
	}
	started := time.Now().UTC().Add(-time.Second).Truncate(time.Second)
	ended := time.Now().UTC().Truncate(time.Second)
	boxEnd(t, box, interactive.End{Reason: interactive.EndExited, Exit: 3, Started: started, Ended: ended})
	e := endOf(t, boxWant(t, cli, interactive.KindEnd))
	if e.Reason != interactive.EndExited || e.Exit != 3 || e.Box != "box-1" || !e.Started.Equal(started) || !e.Ended.Equal(ended) {
		t.Fatalf("CLI end %+v", e)
	}
	d := ixEndRow(t, ixWaitEvents(t, fx, "interactive-end", 1)[0])
	if d.ID != id || d.Reason != interactive.EndExited || d.Exit != 3 || d.Box != "box-1" {
		t.Fatalf("end row %+v", d)
	}
	if rec, _ := ixRecord(t, fx, ixHost); rec.Interactive != nil {
		t.Fatalf("marker %+v left", rec.Interactive)
	}
	if gs := ixGrants(t, fx); len(gs) != 0 {
		t.Fatalf("grants %v left", gs)
	}
	ixWaitHub(t, fx.srv.interactive, id, "ended")

	// carlos console: the box gets the Open as the CLI sent it, Process
	// console and no argv, never the resolved command.
	no := false
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "uk"})
	shipShopRootfs(t, fx, "r1", []string{"bin/rails", "console"})
	console := interactive.Open{Schema: 1, Process: release.ProcessConsole, Term: "xterm-256color", Cols: 100, Rows: 30}
	cli = ixStart(t, fx, fx.alice, console)
	id, g = ixSessionGrant(t, fx, ixHost)
	box, o = boxAttach(t, fx, id, boxHeader(g.Token))
	if o.Process != release.ProcessConsole || o.Argv != nil || o.Cols != 100 || o.Rows != 30 {
		t.Fatalf("the box's Open %+v, want Process console and no argv", o)
	}
	ixFinish(t, fx, cli, box, 2)
}

// End follows every output frame the console accepted (fix round 1, P1):
// the box sends its last output and its End back to back, and the CLI reads
// every byte before the End, every time.
func TestSpliceEndFollowsEveryOutputFrame(t *testing.T) {
	fx := newIxFx(t, "code-ixb-order")
	chunk := bytes.Repeat([]byte("y"), interactive.MaxFrame-1)
	const frames = 8
	for round := 1; round <= 4; round++ {
		cli := ixStart(t, fx, fx.alice, ixOpenArgv())
		id, g := ixSessionGrant(t, fx, ixHost)
		box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
		go func() {
			for i := 0; i < frames; i++ {
				if interactive.Send(box, interactive.KindData, chunk) != nil {
					return
				}
			}
			_ = interactive.SendJSON(box, interactive.KindEnd, interactive.End{Reason: interactive.EndExited})
		}()
		got := 0
		for {
			k, p, err := ixFrameOf(cli)
			if err != nil {
				t.Fatalf("round %d: CLI after %d bytes: %v", round, got, err)
			}
			if k == interactive.KindData {
				got += len(p)
				continue
			}
			if k != interactive.KindEnd {
				t.Fatalf("round %d: CLI frame %q", round, k)
			}
			if want := frames * len(chunk); got != want {
				t.Fatalf("round %d: the End came after %d bytes of %d", round, got, want)
			}
			break
		}
		ixWaitEvents(t, fx, "interactive-end", round)
	}
}

func TestSpliceAppliesBackpressure(t *testing.T) {
	fx := newIxFx(t, "code-ixb-pressure")
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	box, _ := boxAttach(t, fx, id, boxHeader(g.Token))

	const total = 64 << 20
	const chunk = 32 << 10
	var sent atomic.Int64
	pushed := make(chan error, 1)
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	go func() {
		buf := bytes.Repeat([]byte("x"), chunk)
		_ = box.SetWriteDeadline(time.Time{})
		for sent.Load() < total {
			if err := interactive.Send(box, interactive.KindData, buf); err != nil {
				pushed <- err
				return
			}
			sent.Add(chunk)
		}
		pushed <- nil
	}()
	// The CLI reads nothing: once the transport's buffers are full, the
	// box's Send blocks and the count stops.
	deadline := time.Now().Add(30 * time.Second)
	last, still := int64(-1), 0
	for still < 4 {
		if time.Now().After(deadline) {
			t.Fatalf("the box's sends never stalled: %d bytes sent", sent.Load())
		}
		time.Sleep(150 * time.Millisecond)
		if n := sent.Load(); n == last {
			still++
		} else {
			last, still = n, 0
		}
	}
	if last >= total {
		t.Fatalf("the box sent all %d bytes to a CLI that reads nothing", total)
	}
	runtime.GC()
	var during runtime.MemStats
	runtime.ReadMemStats(&during)
	if grew := int64(during.HeapAlloc) - int64(before.HeapAlloc); grew > 4<<20 {
		t.Fatalf("the heap grew %d bytes while the box pushed %d (stalled), want under 4 MiB", grew, last)
	}
	t.Logf("stalled after %d bytes; heap %d -> %d", last, before.HeapAlloc, during.HeapAlloc)
	// The CLI reads again: every byte arrives, in order and whole.
	var got int64
	for got < total {
		k, p, err := ixFrameOf(cli)
		if err != nil || k != interactive.KindData {
			t.Fatalf("CLI frame %q %v after %d bytes", k, err, got)
		}
		if bytes.IndexFunc(p, func(r rune) bool { return r != 'x' }) >= 0 {
			t.Fatalf("CLI data corrupted after %d bytes", got)
		}
		got += int64(len(p))
	}
	if err := <-pushed; err != nil {
		t.Fatal(err)
	}
	if got != total {
		t.Fatalf("CLI got %d bytes, want %d", got, total)
	}
	ixFinish(t, fx, cli, box, 1)
}

func TestCLIGoneHangsUpTheBox(t *testing.T) {
	t.Run("the box answers", func(t *testing.T) {
		fx := newIxFx(t, "code-ixb-hangup")
		cli := ixStart(t, fx, fx.alice, ixOpenArgv())
		id, g := ixSessionGrant(t, fx, ixHost)
		box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
		cli.Close()
		if e := endOf(t, boxWant(t, box, interactive.KindEnd)); e.Reason != interactive.EndHangup {
			t.Fatalf("box end %+v, want hangup", e)
		}
		boxEnd(t, box, interactive.End{Reason: interactive.EndHangup, Exit: 129})
		d := ixEndRow(t, ixWaitEvents(t, fx, "interactive-end", 1)[0])
		if d.ID != id || d.Reason != interactive.EndHangup || d.Exit != 129 || d.Box != "box-1" {
			t.Fatalf("end row %+v, want the box's hangup End", d)
		}
	})
	t.Run("the box does not answer", func(t *testing.T) {
		fx := newIxFx(t, "code-ixb-hangup-quiet")
		fx.srv.interactive.hangupWait = 300 * time.Millisecond
		cli := ixStart(t, fx, fx.alice, ixOpenArgv())
		id, g := ixSessionGrant(t, fx, ixHost)
		box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
		cli.Close()
		if e := endOf(t, boxWant(t, box, interactive.KindEnd)); e.Reason != interactive.EndHangup {
			t.Fatalf("box end %+v, want hangup", e)
		}
		d := ixEndRow(t, ixWaitEvents(t, fx, "interactive-end", 1)[0])
		if d.ID != id || d.Reason != interactive.EndHangup || d.Box != "box-1" {
			t.Fatalf("end row %+v, want hangup", d)
		}
	})
}

func TestBoxGoneEndsTheCLIAsLost(t *testing.T) {
	fx := newIxFx(t, "code-ixb-lost")
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
	box.Close()
	e := endOf(t, boxWant(t, cli, interactive.KindEnd))
	if e.Reason != interactive.EndLost || e.Box != "box-1" || e.Ended.IsZero() {
		t.Fatalf("CLI end %+v, want lost from box-1", e)
	}
	d := ixEndRow(t, ixWaitEvents(t, fx, "interactive-end", 1)[0])
	if d.ID != id || d.Reason != interactive.EndLost || d.Box != "box-1" {
		t.Fatalf("end row %+v", d)
	}
}

// ixChatter sends a keepalive on ws every 50 ms until stop closes.
func ixChatter(ws *websocket.Conn, stop <-chan struct{}) {
	go func() {
		t := time.NewTicker(50 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if interactive.Send(ws, interactive.KindAlive, nil) != nil {
					return
				}
			}
		}
	}()
}

func TestSilentLegIsLost(t *testing.T) {
	short := func(fx *interactiveFx) {
		fx.srv.interactive.keepaliveEvery = 50 * time.Millisecond
		fx.srv.interactive.keepaliveLost = 400 * time.Millisecond
	}
	t.Run("both legs talking outlive KeepaliveLost", func(t *testing.T) {
		fx := newIxFx(t, "code-ixb-chatty")
		short(fx)
		cli := ixStart(t, fx, fx.alice, ixOpenArgv())
		id, g := ixSessionGrant(t, fx, ixHost)
		box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
		// Before either leg says anything, the console's own keepalives
		// arrive on both, every KeepaliveEvery.
		var wg sync.WaitGroup
		for name, ws := range map[string]*websocket.Conn{"cli": cli, "box": box} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				alive := 0
				until := time.Now().Add(300 * time.Millisecond)
				for {
					_ = ws.SetReadDeadline(until)
					k, _, err := interactive.Receive(ws)
					if err != nil {
						break
					}
					if k == interactive.KindAlive {
						alive++
					}
				}
				if alive < 3 {
					t.Errorf("%s: %d keepalives from the console in 300 ms, want one every 50 ms", name, alive)
				}
			}()
		}
		wg.Wait()
		if t.Failed() {
			t.FailNow()
		}
		stop := make(chan struct{})
		ixChatter(cli, stop)
		ixChatter(box, stop)
		// Read both legs for three times KeepaliveLost: only keepalives, the
		// console's own among them.
		for name, ws := range map[string]*websocket.Conn{"cli": cli, "box": box} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				until := time.Now().Add(1200 * time.Millisecond)
				for time.Now().Before(until) {
					_ = ws.SetReadDeadline(until)
					k, _, err := interactive.Receive(ws)
					if err != nil {
						if ne, ok := err.(interface{ Timeout() bool }); ok && ne.Timeout() {
							return
						}
						t.Errorf("%s: %v", name, err)
						return
					}
					if k != interactive.KindAlive {
						t.Errorf("%s: frame %q, want only keepalives", name, k)
						return
					}
				}
			}()
		}
		wg.Wait()
		close(stop)
		if st := hubState(fx.srv.interactive, id); st != "active" {
			t.Fatalf("hub: %q, want the session still open", st)
		}
		if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
			t.Fatalf("the session ended: %+v", evs)
		}
	})
	t.Run("a silent box is lost", func(t *testing.T) {
		fx := newIxFx(t, "code-ixb-silent-box")
		short(fx)
		cli := ixStart(t, fx, fx.alice, ixOpenArgv())
		id, g := ixSessionGrant(t, fx, ixHost)
		boxAttach(t, fx, id, boxHeader(g.Token))
		stop := make(chan struct{})
		defer close(stop)
		ixChatter(cli, stop)
		alive := 0
		until := time.Now().Add(10 * time.Second)
		for {
			if time.Now().After(until) {
				t.Fatal("no End within 10 s of a silent box")
			}
			k, p, err := ixRecv(cli)
			if err != nil {
				t.Fatalf("CLI: %v", err)
			}
			if k == interactive.KindAlive {
				alive++
				continue
			}
			if k != interactive.KindEnd {
				t.Fatalf("CLI frame %q", k)
			}
			if e := endOf(t, p); e.Reason != interactive.EndLost {
				t.Fatalf("CLI end %+v, want lost", e)
			}
			break
		}
		if alive < 3 {
			t.Fatalf("the CLI got %d keepalives before the end, want the console's own every 50 ms", alive)
		}
		if d := ixEndRow(t, ixWaitEvents(t, fx, "interactive-end", 1)[0]); d.Reason != interactive.EndLost {
			t.Fatalf("end row %+v", d)
		}
	})
	t.Run("a silent CLI hangs up the box", func(t *testing.T) {
		fx := newIxFx(t, "code-ixb-silent-cli")
		short(fx)
		ixStart(t, fx, fx.alice, ixOpenArgv())
		id, g := ixSessionGrant(t, fx, ixHost)
		box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
		stop := make(chan struct{})
		defer close(stop)
		ixChatter(box, stop)
		if e := endOf(t, boxWant(t, box, interactive.KindEnd)); e.Reason != interactive.EndHangup {
			t.Fatalf("box end %+v, want hangup", e)
		}
		boxEnd(t, box, interactive.End{Reason: interactive.EndHangup, Exit: 129})
		if d := ixEndRow(t, ixWaitEvents(t, fx, "interactive-end", 1)[0]); d.Reason != interactive.EndHangup {
			t.Fatalf("end row %+v", d)
		}
	})
}

func TestSpliceEndsAtTheLimit(t *testing.T) {
	fx := newIxFx(t, "code-ixb-limit")
	fx.srv.interactive.maxDuration = 300 * time.Millisecond
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
	if e := endOf(t, boxWant(t, box, interactive.KindEnd)); e.Reason != interactive.EndLimit {
		t.Fatalf("box end %+v, want limit", e)
	}
	if e := endOf(t, boxWant(t, cli, interactive.KindEnd)); e.Reason != interactive.EndLimit || e.Box != "box-1" {
		t.Fatalf("CLI end %+v, want limit", e)
	}
	if d := ixEndRow(t, ixWaitEvents(t, fx, "interactive-end", 1)[0]); d.Reason != interactive.EndLimit {
		t.Fatalf("end row %+v", d)
	}
}

// A platform box's X-Carlos-Box is used only in the End and the audit row,
// and only when it has a box name's shape.
func TestBoxDoorDropsAMalformedBoxLabel(t *testing.T) {
	fx := newIxFx(t, "code-ixb-label")
	for i, label := range []string{"box 1", strings.Repeat("b", 65), "-box", "box\"1"} {
		cli := ixStart(t, fx, fx.alice, ixOpenArgv())
		id, g := ixSessionGrant(t, fx, ixHost)
		box, _ := boxAttach(t, fx, id, http.Header{interactive.HeaderToken: {g.Token}, "X-Carlos-Box": {label}})
		boxEnd(t, box, interactive.End{Reason: interactive.EndExited})
		if e := endOf(t, boxWant(t, cli, interactive.KindEnd)); e.Box != "" {
			t.Fatalf("%q: CLI end %+v, want no box", label, e)
		}
		if d := ixEndRow(t, ixWaitEvents(t, fx, "interactive-end", i+1)[0]); d.Box != "" {
			t.Fatalf("%q: end row %+v, want no box", label, d)
		}
	}
}

// A box upgraded for a session that ends before it is handed over (here,
// its pickup window closes) gives up: its connection is closed with no Open.
func TestBoxDoorGivesUpOnASessionThatEnds(t *testing.T) {
	fx := newIxFx(t, "code-ixb-handoff")
	h := fx.srv.interactive
	h.pickupWindow = time.Second
	release := make(chan struct{})
	h.beforeHandoff = func(string) { <-release }
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	box, err := boxDial(t, fx, id, boxHeader(g.Token))
	if err != nil {
		t.Fatal(err)
	}
	if e := endOf(t, boxWant(t, cli, interactive.KindEnd)); e.Reason != interactive.EndExpired {
		t.Fatalf("CLI end %+v, want expired", e)
	}
	ixWaitHub(t, h, id, "ended")
	close(release)
	if k, p, err := ixRecv(box); err == nil {
		t.Fatalf("the box got %q %q, want its connection closed", k, p)
	} else if ne, ok := err.(interface{ Timeout() bool }); ok && ne.Timeout() {
		t.Fatal("the box door still holds the connection")
	}
	ixWaitEvents(t, fx, "interactive-end", 1)
}

// fleetIdentityOK's rule, on the registry the door reads.
func TestFleetIdentityOK(t *testing.T) {
	fx := newIxFx(t, "code-ixb-identity")
	b1, b2, a1 := ixFleetWorld(t, fx, fx.acct)
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what                 string
		reg                  consoleRegistry
		name, token, account string
		want                 bool
	}{
		{"the right box", reg, "home/b1", b1, fx.acct, true},
		{"another account", reg, "home/b1", b1, domains.Sqid(8), false},
		{"a detached box", reg, "home/b2", b2, fx.acct, false},
		{"another fleet", reg, "away/a1", a1, fx.acct, false},
		{"a wrong token", reg, "home/b1", a1, fx.acct, false},
		{"no token", reg, "home/b1", "", fx.acct, false},
		{"no label", reg, "home/", b1, fx.acct, false},
		{"a label with a slash", reg, "home/b1/x", b1, fx.acct, false},
		{"owners failing", failingOwners{reg, map[string]string{"home": fx.acct}}, "home/b1", b1, fx.acct, false},
	} {
		if got := fleetIdentityOK(c.reg, c.name, c.token, "home", c.account); got != c.want {
			t.Errorf("%s: %v, want %v", c.what, got, c.want)
		}
	}
}
