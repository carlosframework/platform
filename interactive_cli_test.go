package main

// carlos run -it and carlos console (rootfs apps Plan 6 Task 13): the
// parse, the session's bridge, its exit codes and lines, and the terminal
// restored on every way out. The session tests run runSession against a
// fake terminal and an httptest WebSocket server playing the console; the
// end-to-end tests at the bottom run it against a real console.Server and
// its session door (Task 10). Account bah, app shop, host shop.example.com.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

const ixCLIHost = "shop.example.com"

// eventLog is the order of what a session did to the terminal and printed
// on stderr: "raw", "restore", and "err: <text>" for each stderr write.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(e string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *eventLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// stderr is every stderr write, joined.
func (l *eventLog) stderr() string {
	var b strings.Builder
	for _, e := range l.all() {
		if s, ok := strings.CutPrefix(e, "err: "); ok {
			b.WriteString(s)
		}
	}
	return b.String()
}

func (l *eventLog) count(e string) int {
	n := 0
	for _, got := range l.all() {
		if got == e {
			n++
		}
	}
	return n
}

// stderrLog logs each write as an "err: " event.
type stderrLog struct{ l *eventLog }

func (w stderrLog) Write(p []byte) (int, error) {
	w.l.add("err: " + string(p))
	return len(p), nil
}

// lockedBuffer is a bytes.Buffer safe to read while a session writes it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// fakeTerm is a terminal whose size the test sets and whose resizes it
// fires; MakeRaw and its restore are logged.
type fakeTerm struct {
	log        *eventLog
	notTerm    bool
	restoreErr []error // each restore takes the next; none left is success
	mu         sync.Mutex
	cols, rows uint16
	resizes    chan struct{}
}

func newFakeTerm(l *eventLog, cols, rows uint16) *fakeTerm {
	return &fakeTerm{log: l, cols: cols, rows: rows, resizes: make(chan struct{}, 1)}
}

func (f *fakeTerm) IsTerminal() bool { return !f.notTerm }

func (f *fakeTerm) MakeRaw() (func() error, error) {
	f.log.add("raw")
	return func() error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.restoreErr) > 0 {
			err := f.restoreErr[0]
			f.restoreErr = f.restoreErr[1:]
			f.log.add("restore failed")
			return err
		}
		f.log.add("restore")
		return nil
	}, nil
}

func (f *fakeTerm) Size() (uint16, uint16, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cols, f.rows, nil
}

func (f *fakeTerm) Resizes() (<-chan struct{}, func()) { return f.resizes, func() {} }

func (f *fakeTerm) resize(cols, rows uint16) {
	f.mu.Lock()
	f.cols, f.rows = cols, rows
	f.mu.Unlock()
	f.resizes <- struct{}{}
}

// fakeDoor is an httptest server playing the console's session door at
// /api/cli/apps/bah/shop/instances/shop.example.com/interactive. It checks
// the bearer, reads the Open and hands the connection to script.
type fakeDoor struct {
	url   string
	dials int
	mu    sync.Mutex
}

func newFakeDoor(t *testing.T, script func(t *testing.T, ws *websocket.Conn, open interactive.Open)) *fakeDoor {
	t.Helper()
	d := &fakeDoor{}
	ws := interactive.NewServer(func(ws *websocket.Conn) {
		defer ws.Close()
		_ = ws.SetDeadline(time.Now().Add(10 * time.Second))
		kind, payload, err := interactive.Receive(ws)
		if err != nil || kind != interactive.KindOpen {
			t.Errorf("first frame: %q, %v", kind, err)
			return
		}
		var o interactive.Open
		if err := json.Unmarshal(payload, &o); err != nil {
			t.Errorf("open: %v", err)
			return
		}
		script(t, ws, o)
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.dials++
		d.mu.Unlock()
		if r.URL.Path != "/api/cli/apps/bah/shop/instances/"+ixCLIHost+"/interactive" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("dialled %s with %q", r.URL.Path, r.Header.Get("Authorization"))
			http.NotFound(w, r)
			return
		}
		ws.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	d.url = srv.URL
	return d
}

func (d *fakeDoor) doorURL() string {
	return d.url + "/api/cli/apps/bah/shop/instances/" + ixCLIHost + "/interactive"
}

func sendStatus(ws *websocket.Conn, state string) error {
	return interactive.SendJSON(ws, interactive.KindStatus, interactive.Status{State: state})
}

func sendEnd(ws *websocket.Conn, e interactive.End) error {
	return interactive.SendJSON(ws, interactive.KindEnd, e)
}

// started sends the three states a session passes through.
func started(t *testing.T, ws *websocket.Conn) {
	t.Helper()
	for _, s := range []string{interactive.StateWaiting, interactive.StateStarting, interactive.StateStarted} {
		if err := sendStatus(ws, s); err != nil {
			t.Errorf("status %s: %v", s, err)
		}
	}
}

// nextFrame is the CLI's next frame that is not a keepalive.
func nextFrame(ws *websocket.Conn) (byte, []byte, error) {
	for {
		kind, payload, err := interactive.Receive(ws)
		if err != nil || kind != interactive.KindAlive {
			return kind, payload, err
		}
	}
}

// pipeInput is a sessionInput over an io.Pipe: Stop closes the pipe, after
// delay, and returned records that a Read has returned since.
type pipeInput struct {
	*io.PipeReader
	log      *eventLog // "stop", when set
	delay    time.Duration
	closed   []string // "after its reader" or "while reading", per Close
	returned chan struct{}
	once     sync.Once
}

func newPipeInput(r *io.PipeReader) *pipeInput {
	return &pipeInput{PipeReader: r, returned: make(chan struct{})}
}

func (p *pipeInput) Read(b []byte) (int, error) {
	n, err := p.PipeReader.Read(b)
	if err != nil {
		p.once.Do(func() { close(p.returned) })
	}
	return n, err
}

// Close records that the session closed its input, and whether its reader
// had returned by then.
func (p *pipeInput) Close() error {
	select {
	case <-p.returned:
		p.closed = append(p.closed, "after its reader")
	default:
		p.closed = append(p.closed, "while reading")
	}
	return nil
}

func (p *pipeInput) Stop() {
	if p.log != nil {
		p.log.add("stop")
	}
	go func() {
		time.Sleep(p.delay)
		p.PipeReader.CloseWithError(errInputStopped)
	}()
}

// sessionRig is one runSession: its terminal, stdin, stdout, signals and
// event log.
type sessionRig struct {
	log  *eventLog
	term *fakeTerm
	inW  *io.PipeWriter
	out  *lockedBuffer
	sig  chan os.Signal
	c    sessionClient
}

func newRig(t *testing.T) *sessionRig {
	t.Helper()
	l := &eventLog{}
	inR, inW := io.Pipe()
	t.Cleanup(func() { inW.Close() })
	r := &sessionRig{log: l, term: newFakeTerm(l, 120, 40), inW: inW, out: &lockedBuffer{}, sig: make(chan os.Signal, 1)}
	in := newPipeInput(inR)
	in.log = l
	r.c = sessionClient{dial: interactive.Dial, term: r.term, in: in, out: r.out, errw: stderrLog{l}, signals: r.sig}
	return r
}

func (r *sessionRig) run(url, origin string, open interactive.Open) int {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return runSession(ctx, r.c, url, origin, "tok", ixCLIHost, "shop", open)
}

func argvOpen(argv ...string) interactive.Open {
	return interactive.Open{Schema: 1, Argv: argv}
}

func TestRunConsoleTakesNoCommand(t *testing.T) {
	const c11 = "carlos console takes no command. it opens the console process the app's manifest declares. to run another command: carlos run -it --app <app> --instance <host> -- <command>"
	for _, args := range [][]string{
		{"--app", "shop", "--instance", ixCLIHost, "--", "bin/rails", "console"},
		{"--app", "shop", "--instance", ixCLIHost, "sh"},
		{"--app", "shop", "--instance", ixCLIHost, "--"},
	} {
		if _, err := parseConsoleArgs(args, io.Discard); err == nil || err.Error() != c11 {
			t.Errorf("%q: %v, want RFS-6-C11", args, err)
		}
	}
	o, err := parseConsoleArgs([]string{"-a", "shop", "--instance", ixCLIHost}, io.Discard)
	if err != nil || o.app != "shop" || o.instance != ixCLIHost {
		t.Fatalf("parseConsoleArgs = %+v, %v", o, err)
	}
	if _, err := parseConsoleArgs([]string{"--app", "shop"}, io.Discard); !errors.Is(err, errRunUsage) {
		t.Errorf("no --instance: %v, want the usage", err)
	}
	var help strings.Builder
	parseConsoleArgs([]string{"-h"}, &help)
	for _, want := range []string{"usage: carlos console --app <app> --instance <host>\n", "the app whose console to open", "the instance to open it on"} {
		if !strings.Contains(help.String(), want) {
			t.Errorf("-h lacks %q:\n%s", want, help.String())
		}
	}
}

func TestSessionRefusesWithoutATerminal(t *testing.T) {
	r := newRig(t)
	r.term.notTerm = true
	dialled := false
	r.c.dial = func(context.Context, string, string, http.Header) (*websocket.Conn, error) {
		dialled = true
		return nil, errors.New("no")
	}
	if code := r.run("http://127.0.0.1:1/x", "http://127.0.0.1:1", argvOpen("sh")); code != 2 || dialled {
		t.Fatalf("code %d, dialled %v", code, dialled)
	}
	if got, want := r.log.stderr(), "carlos run -it needs a terminal. run it from an interactive shell, or leave out -it to run the command without one\n"; got != want {
		t.Fatalf("stderr %q, want RFS-6-C06", got)
	}
}

func TestSessionSendsOpenAndBridges(t *testing.T) {
	for env, wantTerm := range map[string]string{"": interactive.DefaultTerm, "screen-256color": "screen-256color", "bad term!": interactive.DefaultTerm} {
		t.Run("TERM="+env, func(t *testing.T) {
			t.Setenv("TERM", env)
			r := newRig(t)
			r.c.alive = 10 * time.Millisecond
			opened := make(chan interactive.Open, 1)
			door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
				opened <- o
				started(t, ws)
				// Keepalives come, and the keystrokes as KindData.
				var got []byte
				alive := 0
				for alive == 0 || len(got) < len("ls\r") {
					kind, p, err := interactive.Receive(ws)
					switch {
					case err != nil:
						t.Errorf("receive: %v", err)
						return
					case kind == interactive.KindAlive:
						alive++
					case kind == interactive.KindData:
						got = append(got, p...)
					default:
						t.Errorf("frame %q", kind)
					}
				}
				if string(got) != "ls\r" {
					t.Errorf("stdin arrived as %q", got)
				}
				interactive.Send(ws, interactive.KindData, []byte("Gemfile\r\n"))
				sendEnd(ws, interactive.End{Reason: interactive.EndExited, Exit: 0})
			})
			go r.inW.Write([]byte("ls\r"))
			if code := r.run(door.doorURL(), door.url, argvOpen("bin/rails", "console")); code != 0 {
				t.Fatalf("code %d; stderr %q", code, r.log.stderr())
			}
			o := <-opened
			want := interactive.Open{Schema: 1, Argv: []string{"bin/rails", "console"}, Term: wantTerm, Cols: 120, Rows: 40}
			if o.Schema != want.Schema || !slices.Equal(o.Argv, want.Argv) || o.Process != "" || o.Term != want.Term || o.Cols != 120 || o.Rows != 40 {
				t.Fatalf("Open = %+v, want %+v", o, want)
			}
			if r.out.String() != "Gemfile\r\n" {
				t.Errorf("stdout %q", r.out.String())
			}
			wantErr := ixCLIHost + ": waiting for its box to open the session\n" +
				ixCLIHost + ": starting the session. a sleeping instance wakes first\n" +
				ixCLIHost + ": connected. the session ends when the command exits\n"
			if got := r.log.stderr(); got != wantErr {
				t.Errorf("stderr %q, want C13 to C15", got)
			}
			// The status lines come before raw mode, and raw mode is undone.
			ev := r.log.all()
			if i := slices.Index(ev, "raw"); i < 3 || ev[len(ev)-1] != "restore" || r.log.count("restore") != 1 {
				t.Errorf("events %q", ev)
			}
		})
	}
}

func TestSessionForwardsResizes(t *testing.T) {
	r := newRig(t)
	door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
		started(t, ws)
		// The session is started: the window changes.
		r.term.resize(100, 30)
		kind, p, err := nextFrame(ws)
		if c, rows, ok := interactive.ParseResize(p); err != nil || kind != interactive.KindResize || !ok || c != 100 || rows != 30 {
			t.Errorf("frame %q %v %v; want resize 100x30", kind, p, err)
		}
		sendEnd(ws, interactive.End{Reason: interactive.EndExited, Exit: 4})
	})
	if code := r.run(door.doorURL(), door.url, argvOpen("sh")); code != 4 {
		t.Fatalf("code %d; stderr %q", code, r.log.stderr())
	}
}

func TestSessionExitCodes(t *testing.T) {
	const h = ixCLIHost
	for _, tc := range []struct {
		e    interactive.End
		code int
		line string
	}{
		{interactive.End{Reason: interactive.EndExited, Exit: 0}, 0, ""},
		{interactive.End{Reason: interactive.EndExited, Exit: 42}, 42, ""},
		{interactive.End{Reason: interactive.EndIdle}, 124, h + ": the session ended after 30 minutes without a keystroke"},
		{interactive.End{Reason: interactive.EndLimit}, 124, h + ": the session ended at its 6 hour limit"},
		{interactive.End{Reason: interactive.EndInterrupted, Detail: "the instance was restarted"}, 125, h + ": the session was interrupted: the instance was restarted"},
		{interactive.End{Reason: interactive.EndReplaced}, 125, h + ": the session was interrupted: a newer session on the same instance replaced it"},
		{interactive.End{Reason: interactive.EndLost}, 125, h + ": the connection to its box dropped, so the session was closed"},
		// RFS-6-C71 to C73 as C21's reason.
		{interactive.End{Reason: interactive.EndHangup}, 125, h + ": the session was interrupted: your connection to the console closed"},
		{interactive.End{Reason: interactive.EndInterrupted}, 125, h + ": the session was interrupted: the box ended it without saying why"},
		{interactive.End{Reason: "evicted", Detail: "x"}, 125, h + ": the session was interrupted: the box gave a reason this version of carlos does not know (evicted)"},
		{interactive.End{Reason: interactive.EndCancelled}, 130, h + ": the session was cancelled before it started"},
		{interactive.End{Reason: interactive.EndExpired}, 3, h + ": no box opened the session within 60 seconds. its box may be running an older release, or may not reach the console"},
		{interactive.End{Reason: interactive.EndRefused, Refused: runs.RefusedFlat}, 3, h + ": the box is not on the nested layout yet, so it cannot open a session"},
		{interactive.End{Reason: interactive.EndRefused, Refused: runs.RefusedClaim}, 3, h + ": the box has host claims armed. it cannot open a session yet"},
		{interactive.End{Reason: interactive.EndRefused, Refused: runs.RefusedWake, Detail: "the image could not be fetched"}, 3, h + ": the instance did not wake. the image could not be fetched"},
		{interactive.End{Reason: interactive.EndRefused, Refused: interactive.RefusedOff}, 3, "interactive sessions are off for shop. an owner can turn them on with carlos apps set shop --interactive on"},
		{interactive.End{Reason: interactive.EndRefused, Refused: runs.RefusedIncarnation}, 3, h + " was deleted and created again after this session was requested. the session did not start"},
		{interactive.End{Reason: interactive.EndRefused, Refused: runs.RefusedImport}, 3, h + " is an import that is not committed yet. the session did not start"},
		{interactive.End{Reason: interactive.EndRefused, Refused: interactive.RefusedBusy}, 3, h + ": its box is still closing the last session. try again in a minute"},
		{interactive.End{Reason: interactive.EndRefused, Refused: "quota"}, 3, "carlos run: the box did not open the session: quota"},
		// The console's refusals carry its sentence, busy and import too.
		{interactive.End{Reason: interactive.EndRefused, Detail: "the session request is malformed"}, 2, "the session request is malformed"},
		{interactive.End{Reason: interactive.EndRefused, Refused: interactive.RefusedBusy, Detail: h + " already has an interactive session open, started by alice@example.com"}, 2, h + " already has an interactive session open, started by alice@example.com"},
		{interactive.End{Reason: interactive.EndRefused, Refused: runs.RefusedImport, Detail: "an import sentence"}, 2, "an import sentence"},
	} {
		code, line := sessionExit(h, "shop", tc.e)
		if code != tc.code || line != tc.line {
			t.Errorf("sessionExit(%+v) = %d, %q; want %d, %q", tc.e, code, line, tc.code, tc.line)
		}
	}
}

// panicReader panics on its first read: a fault in the stdin copier.
type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("copier fault") }

func (panicReader) Stop() {}

func (panicReader) Close() error { return nil }

// TestSessionRestoresTheTerminalOnEveryExit (Review Focus 1): whichever way
// a started session ends, the terminal is restored exactly once, and before
// the last line.
func TestSessionRestoresTheTerminalOnEveryExit(t *testing.T) {
	const c17 = "lost the connection to %s. the box closes the session within two minutes\n"
	for _, tc := range []struct {
		name  string
		code  int
		last  string // the last stderr line, "" for none
		setup func(r *sessionRig)
		door  func(t *testing.T, r *sessionRig, ws *websocket.Conn)
	}{
		{name: "End exited", code: 0, door: func(t *testing.T, r *sessionRig, ws *websocket.Conn) {
			sendEnd(ws, interactive.End{Reason: interactive.EndExited})
		}},
		{name: "End refused after started", code: 3, last: ixCLIHost + ": the box has host claims armed. it cannot open a session yet\n",
			door: func(t *testing.T, r *sessionRig, ws *websocket.Conn) {
				sendEnd(ws, interactive.End{Reason: interactive.EndRefused, Refused: runs.RefusedClaim})
			}},
		{name: "connection dropped", code: 1, last: c17, door: func(t *testing.T, r *sessionRig, ws *websocket.Conn) {
			ws.Close()
		}},
		{name: "connection silent", code: 1, last: c17,
			setup: func(r *sessionRig) { r.c.lost = 200 * time.Millisecond },
			door: func(t *testing.T, r *sessionRig, ws *websocket.Conn) {
				// The door says nothing; the CLI gives up after lost.
				start := time.Now()
				nextFrame(ws)
				if d := time.Since(start); d > 3*time.Second {
					t.Errorf("the CLI waited %s on a silent console", d)
				}
			}},
		{name: "SIGTERM", code: 128 + int(syscall.SIGTERM), last: ixCLIHost + ": the session ended because carlos received SIGTERM\n", door: func(t *testing.T, r *sessionRig, ws *websocket.Conn) {
			r.sig <- syscall.SIGTERM
			// The CLI closes the connection.
			if _, _, err := nextFrame(ws); err == nil {
				t.Error("the connection stayed open after SIGTERM")
			}
		}},
		{name: "SIGHUP", code: 128 + int(syscall.SIGHUP), last: ixCLIHost + ": the session ended because carlos received SIGHUP\n", door: func(t *testing.T, r *sessionRig, ws *websocket.Conn) {
			r.sig <- syscall.SIGHUP
			nextFrame(ws)
		}},
		// RFS-6-C74 for a SIGINT from outside (raw mode sends Ctrl-C as a
		// byte, so this one came from kill).
		{name: "outside SIGINT", code: 128 + int(syscall.SIGINT), last: ixCLIHost + ": the session ended because carlos received SIGINT\n", door: func(t *testing.T, r *sessionRig, ws *websocket.Conn) {
			r.sig <- os.Interrupt
			nextFrame(ws)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
				started(t, ws)
				// Raw mode is on before the door goes on.
				for deadline := time.Now().Add(5 * time.Second); r.log.count("raw") == 0 && time.Now().Before(deadline); {
					time.Sleep(5 * time.Millisecond)
				}
				tc.door(t, r, ws)
			})
			code := r.run(door.doorURL(), door.url, argvOpen("sh"))
			if code != tc.code {
				t.Fatalf("code %d, want %d; stderr %q", code, tc.code, r.log.stderr())
			}
			ev := r.log.all()
			if r.log.count("restore") != 1 {
				t.Fatalf("restored %d times: %q", r.log.count("restore"), ev)
			}
			last := strings.ReplaceAll(tc.last, "%s", door.url)
			i := slices.Index(ev, "restore")
			switch {
			case last == "" && i != len(ev)-1:
				t.Fatalf("events after the restore: %q", ev)
			case last != "" && (i != len(ev)-2 || ev[len(ev)-1] != "err: "+last):
				t.Fatalf("events %q; want restore, then %q", ev, last)
			}
		})
	}

	t.Run("a panic in the stdin copier", func(t *testing.T) {
		r := newRig(t)
		r.c.in = panicReader{}
		door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
			started(t, ws)
			nextFrame(ws)
		})
		var p any
		func() {
			defer func() { p = recover() }()
			r.run(door.doorURL(), door.url, argvOpen("sh"))
		}()
		if p != "copier fault" {
			t.Fatalf("recovered %v, want the copier's panic", p)
		}
		if ev := r.log.all(); r.log.count("restore") != 1 || ev[len(ev)-1] != "restore" {
			t.Fatalf("events %q; want one restore, last", ev)
		}
	})
}

// TestSessionCtrlCBeforeStarted: a Ctrl-C while the session waits, in
// cooked mode, closes the connection and exits 130 with RFS-6-C23; raw mode
// was never entered.
func TestSessionCtrlCBeforeStarted(t *testing.T) {
	r := newRig(t)
	r.c.errw = io.MultiWriter(stderrLog{r.log}, interruptOnWaiting(r.sig))
	closed := make(chan error, 1)
	door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
		sendStatus(ws, interactive.StateWaiting)
		_, _, err := nextFrame(ws)
		closed <- err
	})
	if code := r.run(door.doorURL(), door.url, argvOpen("sh")); code != 130 {
		t.Fatalf("code %d; stderr %q", code, r.log.stderr())
	}
	if err := <-closed; err == nil {
		t.Fatal("the connection stayed open")
	}
	if got, want := r.log.stderr(), ixCLIHost+": waiting for its box to open the session\n"+ixCLIHost+": the session was cancelled before it started\n"; got != want {
		t.Fatalf("stderr %q, want %q", got, want)
	}
	if r.log.count("raw") != 0 || r.log.count("restore") != 0 {
		t.Fatalf("events %q", r.log.all())
	}
}

// TestSessionDialFailures: a refusal before the upgrade prints the door's
// sentence and exits 2, from the one dial (no second request); a dial that
// fails is RFS-6-C16, exit 1.
func TestSessionDialFailures(t *testing.T) {
	const off = "interactive sessions are off for shop. an owner can turn them on with carlos apps set shop --interactive on"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		code   int
		want   string
	}{
		{"a JSON refusal", http.StatusConflict, `{"error":"` + off + `"}`, 2, off + "\n"},
		{"the rate", http.StatusTooManyRequests, `{"error":"too many"}`, 2, "too many\n"},
		{"a 503 the console explains", http.StatusServiceUnavailable, `{"error":"interactive sessions need this console to hold the release signing key"}`, 2,
			"interactive sessions need this console to hold the release signing key\n"},
		{"the membership 404", http.StatusNotFound, "404 page not found\n", 2, errMembershipNotFound.Error() + "\n"},
		{"a 502 nobody explains", http.StatusBadGateway, "bad gateway", 1, "could not open a session connection to %s: unexpected response (status 502)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n++
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			r := newRig(t)
			if code := r.run(srv.URL+"/door", srv.URL, argvOpen("sh")); code != tc.code {
				t.Fatalf("code %d, want %d; stderr %q", code, tc.code, r.log.stderr())
			}
			if got, want := r.log.stderr(), strings.ReplaceAll(tc.want, "%s", srv.URL); got != want || n != 1 {
				t.Fatalf("stderr %q after %d requests; want %q after 1", got, n, want)
			}
		})
	}
	t.Run("nothing listening", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		u := "http://" + ln.Addr().String()
		ln.Close()
		r := newRig(t)
		if code := r.run(u+"/door", u, argvOpen("sh")); code != 1 {
			t.Fatalf("code %d", code)
		}
		if got := r.log.stderr(); !strings.HasPrefix(got, "could not open a session connection to "+u+": ") {
			t.Fatalf("stderr %q, want RFS-6-C16", got)
		}
	})
}

func TestConsoleSendsTheConsoleProcess(t *testing.T) {
	if o := consoleOpen(); o.Schema != 1 || o.Process != release.ProcessConsole || o.Argv != nil {
		t.Fatalf("consoleOpen() = %+v", o)
	}
	r := newRig(t)
	opened := make(chan interactive.Open, 1)
	door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
		opened <- o
		sendEnd(ws, interactive.End{Reason: interactive.EndExited})
	})
	if code := r.run(door.doorURL(), door.url, consoleOpen()); code != 0 {
		t.Fatalf("code %d", code)
	}
	if o := <-opened; o.Process != release.ProcessConsole || o.Argv != nil || o.Normalized().Check() != nil {
		t.Fatalf("Open = %+v", o)
	}
}

// ---- end to end, against a real console --------------------------------

// ixConsole is a real console.Server on httptest: account bah (Sqid 7)
// owned by paul@keymail.dev, app shop, a hibernating instance at
// shop.example.com on channel stable (which serves nothing yet), and a
// signed-in CLI token.
type ixConsole struct {
	url   string
	token string
	store release.Store
	acct  string
	cst   *console.Store
}

// sessionRows waits until every interactive-start row has its
// interactive-end row, and returns the end rows' details.
func (c *ixConsole) sessionRows(t *testing.T) []string {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		evs, err := c.cst.Events(7, "shop", 100)
		if err != nil {
			t.Fatal(err)
		}
		starts := 0
		var ends []string
		for _, e := range evs {
			switch e.Action {
			case "interactive-start":
				starts++
			case "interactive-end":
				ends = append(ends, e.Detail)
			}
		}
		if starts == len(ends) {
			return ends
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d sessions started, %d ended", starts, len(ends))
		}
	}
}

func newIxConsole(t *testing.T) *ixConsole {
	t.Helper()
	tmp := t.TempDir()
	cst, err := console.Open(filepath.Join(tmp, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	store := release.NewDirStore(filepath.Join(tmp, "store"))
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	srv, err = console.NewServer(console.Config{Origin: ts.URL, Keymail: "http://keymail.invalid",
		Registry: filepath.Join(tmp, "registry.db"), Releases: store, ReleasePub: pub, Key: priv, AppScheme: "http"}, cst)
	if err != nil {
		t.Fatal(err)
	}
	const id, owner = 7, "paul@keymail.dev"
	sqid := domains.Sqid(id)
	now := time.Now()
	if err := cst.CreateAccount(id, sqid, "Shop", owner, now); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(id, "shop", owner, now); err != nil {
		t.Fatal(err)
	}
	if err := console.WriteAccountManifest(context.Background(), store, id, sqid, "Shop", now); err != nil {
		t.Fatal(err)
	}
	yes := true
	body, _ := json.Marshal(provision.Record{Host: ixCLIHost, App: "shop", Account: sqid, Channel: "stable", Region: "uk",
		Hibernate: &yes, CreatedAt: now.UTC()})
	if _, err := store.Put(context.Background(), provision.RecordKey(sqid, "shop", ixCLIHost), body, ""); err != nil {
		t.Fatal(err)
	}
	token, _ := e2eDeviceLogin(t, ts.URL, cst, owner, "e2e@laptop")
	c := &ixConsole{url: ts.URL, token: token, store: store, acct: sqid, cst: cst}
	// Every session's end is written before the store closes.
	t.Cleanup(func() { c.sessionRows(t) })
	return c
}

func (c *ixConsole) run(t *testing.T, r *sessionRig, open interactive.Open) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	u := c.url + apiPath(apiAcct{Seg: c.acct}, "shop", "/instances/"+ixCLIHost+"/interactive")
	return runSession(ctx, r.c, u, c.url, c.token, ixCLIHost, "shop", open)
}

// TestSessionAgainstTheConsole: the CLI against the real session door.
// Sessions off: the refusal before the upgrade, RFS-6-C27, exit 2. On, and
// carlos console on a release with no console process: the door's End after
// the upgrade, RFS-6-C33, exit 2. On, and a command: the session waits for
// a passkey approval, its link and code printed, until Ctrl-C (exit 130);
// with passkey approval off, it waits for a box (RFS-6-C13) until Ctrl-C,
// which exits 130 with RFS-6-C23.
func TestSessionAgainstTheConsole(t *testing.T) {
	c := newIxConsole(t)

	r := newRig(t)
	if code := c.run(t, r, argvOpen("sh")); code != 2 {
		t.Fatalf("off: code %d; stderr %q", code, r.log.stderr())
	}
	if got, want := r.log.stderr(), "interactive sessions are off for shop. an owner can turn them on with carlos apps set shop --interactive on\n"; got != want {
		t.Fatalf("off: stderr %q, want RFS-6-C27", got)
	}

	if _, err := appconfig.SetInteractive(context.Background(), c.store, c.acct, "shop", true); err != nil {
		t.Fatal(err)
	}
	r = newRig(t)
	if code := c.run(t, r, consoleOpen()); code != 2 {
		t.Fatalf("console: code %d; stderr %q", code, r.log.stderr())
	}
	want := fmt.Sprintf("%s runs a release that declares no console process. add a console entry to processes in the app's manifest, or name the command: carlos run -it --app %s --instance %s -- <command>\n", ixCLIHost, "shop", ixCLIHost)
	if got := r.log.stderr(); got != want {
		t.Fatalf("console: stderr %q, want RFS-6-C33", got)
	}

	// Gated, the default (passkey gate spec §6.1): the console asks for an
	// approval, and the CLI prints its link and code; Ctrl-C cancels.
	r = newRig(t)
	var once sync.Once
	r.c.errw = io.MultiWriter(stderrLog{r.log}, writerFunc(func(p []byte) {
		if strings.Contains(string(p), "/sessions/approve?code=") {
			once.Do(func() { r.sig <- os.Interrupt })
		}
	}))
	if code := c.run(t, r, argvOpen("sh")); code != 130 {
		t.Fatalf("gated: code %d; stderr %q", code, r.log.stderr())
	}
	prompt := strings.SplitN(r.log.stderr(), "\n", 2)[0]
	if want := strings.SplitN(fmt.Sprintf(sessionApprovalMsg, ixCLIHost, "", ""), "\n", 2)[0]; prompt != want ||
		!strings.Contains(r.log.stderr(), "\nopen "+c.url+"/sessions/approve?code=") ||
		!strings.HasSuffix(r.log.stderr(), fmt.Sprintf(sessionCancelledMsg, ixCLIHost)+"\n") {
		t.Fatalf("gated: stderr %q", r.log.stderr())
	}
	// An owner's approved opt-out: the session goes straight to its box.
	life, _, err := c.cst.AppLifetime(context.Background(), 7, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.cst.PutInteractivePolicy(context.Background(), life, console.InteractivePolicy{PasskeyOff: true}, "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}

	r = newRig(t)
	r.c.errw = io.MultiWriter(stderrLog{r.log}, interruptOnWaiting(r.sig))
	if code := c.run(t, r, argvOpen("bin/rails", "console")); code != 130 {
		t.Fatalf("waiting: code %d; stderr %q", code, r.log.stderr())
	}
	if got, want := r.log.stderr(), ixCLIHost+": waiting for its box to open the session\n"+ixCLIHost+": the session was cancelled before it started\n"; got != want {
		t.Fatalf("waiting: stderr %q", got)
	}
	// The console saw the CLI go: the session ended as cancelled, and the
	// instance is free for the next one, which is admitted and waits too.
	if ends := c.sessionRows(t); len(ends) != 1 || !strings.Contains(ends[0], `"reason":"cancelled"`) {
		t.Fatalf("end rows %q, want one cancelled", ends)
	}
	r = newRig(t)
	r.c.errw = io.MultiWriter(stderrLog{r.log}, interruptOnWaiting(r.sig))
	if code := c.run(t, r, argvOpen("sh")); code != 130 {
		t.Fatalf("second session: code %d; stderr %q", code, r.log.stderr())
	}
}

// interruptOnWaiting is a stderr that sends sig an interrupt once the
// waiting line (RFS-6-C13) is written.
func interruptOnWaiting(sig chan os.Signal) io.Writer {
	var once sync.Once
	return writerFunc(func(p []byte) {
		if strings.Contains(string(p), "waiting for its box") {
			once.Do(func() { sig <- os.Interrupt })
		}
	})
}

type writerFunc func([]byte)

func (f writerFunc) Write(p []byte) (int, error) { f(p); return len(p), nil }

// TestSessionRestoreFailure (fix round 1, P2 1): a restore that fails is
// tried again and only a success counts. A restore that keeps failing
// prints one diagnostic before the last line; the exit code is the End's.
func TestSessionRestoreFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		errs  []error
		diag  bool
		calls int
	}{
		{"fails once", []error{errors.New("EINTR")}, false, 2},
		{"keeps failing", []error{errors.New("EIO"), errors.New("EIO"), errors.New("EIO"), errors.New("EIO")}, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.term.restoreErr = tc.errs
			door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
				started(t, ws)
				for deadline := time.Now().Add(5 * time.Second); r.log.count("raw") == 0 && time.Now().Before(deadline); {
					time.Sleep(5 * time.Millisecond)
				}
				sendEnd(ws, interactive.End{Reason: interactive.EndIdle})
			})
			if code := r.run(door.doorURL(), door.url, argvOpen("sh")); code != 124 {
				t.Fatalf("code %d", code)
			}
			ev := r.log.all()
			calls := r.log.count("restore") + r.log.count("restore failed")
			diag := "err: carlos could not put your terminal back to normal: EIO. run reset to fix it\n"
			last := "err: " + ixCLIHost + ": the session ended after 30 minutes without a keystroke\n"
			switch {
			case calls != tc.calls:
				t.Fatalf("%d restore calls, want %d: %q", calls, tc.calls, ev)
			case ev[len(ev)-1] != last:
				t.Fatalf("last event %q, want the C19 line", ev[len(ev)-1])
			case tc.diag && (r.log.count(diag) != 1 || ev[len(ev)-2] != diag):
				t.Fatalf("events %q; want one diagnostic, before the last line", ev)
			case !tc.diag && r.log.count("restore") != 1:
				t.Fatalf("events %q; want the retry to restore", ev)
			}
		})
	}
}

// TestSessionJoinsItsStdinReader (fix round 1, P2 2): a session's stdin
// never closes; its end stops the reader and waits for it, so runSession
// returns only once the reader has.
func TestSessionJoinsItsStdinReader(t *testing.T) {
	r := newRig(t)
	in := r.c.in.(*pipeInput)
	in.delay = 100 * time.Millisecond // the reader takes a while to notice
	door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
		started(t, ws)
		for deadline := time.Now().Add(5 * time.Second); r.log.count("raw") == 0 && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		sendEnd(ws, interactive.End{Reason: interactive.EndExited})
	})
	if code := r.run(door.doorURL(), door.url, argvOpen("sh")); code != 0 {
		t.Fatalf("code %d", code)
	}
	select {
	case <-in.returned:
	default:
		t.Fatal("runSession returned with its stdin reader still in Read")
	}
	// Fix round 2: the reader is told to stop before the terminal is
	// restored, and the input is closed only after the reader returned.
	ev := r.log.all()
	stop, restore := slices.Index(ev, "stop"), slices.Index(ev, "restore")
	if stop < 0 || restore < 0 || stop > restore || !slices.Equal(in.closed, []string{"after its reader"}) {
		t.Fatalf("events %q, input closed %q; want stop, then restore, then the input closed once after its reader", ev, in.closed)
	}
}

// failWriter fails every write.
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("EIO") }

// shortWriter writes one byte less than asked, with no error.
type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return max(len(p)-1, 0), nil }

// TestSessionEndsOnAFailedWrite (fix round 1, P2 5): output the terminal
// will not take ends the session, exit 1, through the same cleanup.
func TestSessionEndsOnAFailedWrite(t *testing.T) {
	for name, w := range map[string]io.Writer{"an error": failWriter{}, "a short write": shortWriter{}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.c.out = w
			closed := make(chan error, 1)
			door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
				started(t, ws)
				interactive.Send(ws, interactive.KindData, []byte("hello"))
				_, _, err := nextFrame(ws)
				closed <- err
			})
			if code := r.run(door.doorURL(), door.url, argvOpen("sh")); code != 1 {
				t.Fatalf("code %d; stderr %q", code, r.log.stderr())
			}
			if err := <-closed; err == nil {
				t.Fatal("the connection stayed open")
			}
			if ev := r.log.all(); r.log.count("restore") != 1 || ev[len(ev)-1] != "restore" {
				t.Fatalf("events %q; want one restore, last", ev)
			}
		})
	}
}

// TestHelpListsConsole: carlos help lists carlos console (RFS-6-C70) right
// after carlos run.
func TestHelpListsConsole(t *testing.T) {
	var b strings.Builder
	usage(&b)
	want := "  run             run one of your app's commands against one instance, as that instance\n" +
		"  console         open the console process your app's manifest declares, on one instance, in a terminal session\n"
	if !strings.Contains(b.String(), want) {
		t.Fatalf("carlos help lacks the console line after run:\n%s", b.String())
	}
}

// ---- the interactive passkey gate (spec 2026-12-03 §7.1, §7.6) -----------

// TestSessionOpenSendsApprove: every Open this CLI sends says it can show
// the approval prompt, carlos console's too.
func TestSessionOpenSendsApprove(t *testing.T) {
	for _, open := range []interactive.Open{argvOpen("sh"), consoleOpen()} {
		r := newRig(t)
		opened := make(chan interactive.Open, 1)
		door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
			opened <- o
			sendEnd(ws, interactive.End{Reason: interactive.EndExited})
		})
		if code := r.run(door.doorURL(), door.url, open); code != 0 {
			t.Fatalf("code %d", code)
		}
		if o := <-opened; o.Approve != 1 {
			t.Fatalf("Open = %+v, want Approve 1", o)
		}
	}
}

// approvalStatus is a Status frame of the passkey gate.
func approvalStatus(ws *websocket.Conn, state string) error {
	return interactive.SendJSON(ws, interactive.KindStatus, interactive.Status{State: state,
		URL: "https://console.example/sessions/approve?code=WXYZ-2345", Code: "WXYZ-2345", Expires: time.Now().Add(10 * time.Minute)})
}

// TestSessionPrintsApprovalPrompt: Status approval prints the prompt with
// the link and the code; the keepalives go on while it waits; then the
// session runs as before.
func TestSessionPrintsApprovalPrompt(t *testing.T) {
	r := newRig(t)
	r.c.alive = 10 * time.Millisecond
	door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
		if err := approvalStatus(ws, interactive.StateApproval); err != nil {
			t.Errorf("status: %v", err)
			return
		}
		for i := 0; i < 2; i++ {
			if kind, _, err := interactive.Receive(ws); err != nil || kind != interactive.KindAlive {
				t.Errorf("while waiting for approval: frame %q, %v; want keepalives", kind, err)
				return
			}
		}
		started(t, ws)
		sendEnd(ws, interactive.End{Reason: interactive.EndExited})
	})
	if code := r.run(door.doorURL(), door.url, argvOpen("sh")); code != 0 {
		t.Fatalf("code %d; stderr %q", code, r.log.stderr())
	}
	want := fmt.Sprintf(sessionApprovalMsg, ixCLIHost, "https://console.example/sessions/approve?code=WXYZ-2345", "WXYZ-2345") + "\n" +
		fmt.Sprintf(sessionWaitingMsg, ixCLIHost) + "\n"
	if got := r.log.stderr(); !strings.HasPrefix(got, want) {
		t.Fatalf("stderr %q, want it to start %q", got, want)
	}
}

// TestSessionApprovalDocsSample: docs/site/cli.md's sample of the approval
// prompt is the prompt this CLI prints, byte for byte.
func TestSessionApprovalDocsSample(t *testing.T) {
	cli, err := os.ReadFile("docs/site/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	want := "```text\n" + fmt.Sprintf(sessionApprovalMsg, "shop.example.com", "https://console.example.com/sessions/approve?code=WXYZ-2345", "WXYZ-2345") + "\n```\n"
	if !strings.Contains(string(cli), want) {
		t.Fatalf("docs/site/cli.md has no sample reading\n%s", want)
	}
}

// TestSessionOwnerApprovalLine: Status owner-approval prints the line with
// the link to send another owner; Ctrl-C while it waits cancels, 130.
func TestSessionOwnerApprovalLine(t *testing.T) {
	r := newRig(t)
	var once sync.Once
	r.c.errw = io.MultiWriter(stderrLog{r.log}, writerFunc(func(p []byte) {
		if strings.Contains(string(p), "another owner") {
			once.Do(func() { r.sig <- os.Interrupt })
		}
	}))
	door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
		approvalStatus(ws, interactive.StateApproval)
		approvalStatus(ws, interactive.StateOwnerApproval)
		nextFrame(ws)
	})
	if code := r.run(door.doorURL(), door.url, argvOpen("sh")); code != 130 {
		t.Fatalf("code %d; stderr %q", code, r.log.stderr())
	}
	want := fmt.Sprintf(sessionApprovalMsg, ixCLIHost, "https://console.example/sessions/approve?code=WXYZ-2345", "WXYZ-2345") + "\n" +
		fmt.Sprintf(sessionOwnerApprovalMsg, ixCLIHost, "https://console.example/sessions/approve?code=WXYZ-2345", "WXYZ-2345") + "\n" +
		fmt.Sprintf(sessionCancelledMsg, ixCLIHost) + "\n"
	if got := r.log.stderr(); got != want {
		t.Fatalf("stderr %q\nwant   %q", got, want)
	}
}

// TestSessionLimitSentenceUsesDetail: an app's own limit ends with its
// words in Detail (§7.6); with none, the 6 hour sentence as before. The
// passkey gate's refusals print their Detail and exit 2.
func TestSessionLimitSentenceUsesDetail(t *testing.T) {
	for _, tc := range []struct {
		e    interactive.End
		code int
		line string
	}{
		{interactive.End{Reason: interactive.EndLimit, Detail: "shop's 30-minute session limit"}, 124, fmt.Sprintf(sessionAppLimitMsg, ixCLIHost, "shop's 30-minute session limit")},
		{interactive.End{Reason: interactive.EndLimit}, 124, fmt.Sprintf(sessionLimitMsg, ixCLIHost)},
	} {
		if code, line := sessionExit(ixCLIHost, "shop", tc.e); code != tc.code || line != tc.line {
			t.Errorf("sessionExit(%+v) = %d, %q; want %d, %q", tc.e, code, line, tc.code, tc.line)
		}
	}
	for _, refused := range []string{interactive.RefusedApprovalNeeded, interactive.RefusedApprovalDenied, interactive.RefusedApprovalExpired,
		interactive.RefusedApprovalUnavailable, interactive.RefusedApprovalLimit, interactive.RefusedApprovalRevoked} {
		e := interactive.End{Reason: interactive.EndRefused, Refused: refused, Detail: "the console's sentence for " + refused}
		if code, line := sessionExit(ixCLIHost, "shop", e); code != 2 || line != e.Detail {
			t.Errorf("%s: %d, %q; want 2 and the Detail", refused, code, line)
		}
	}
}

// TestSessionPrintsANewerBuildNotice: Status superseded, once the session
// has started, prints one line naming the build now live and the build the
// session keeps (#2090), on a line of its own in the raw terminal, and the
// session goes on. Before the start, or without its builds, it is ignored.
func TestSessionPrintsANewerBuildNotice(t *testing.T) {
	r := newRig(t)
	door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
		superseded := interactive.Status{State: interactive.StateSuperseded, Build: "v1", Live: "v2"}
		interactive.SendJSON(ws, interactive.KindStatus, superseded) // before the start: ignored
		started(t, ws)
		interactive.SendJSON(ws, interactive.KindStatus, interactive.Status{State: interactive.StateSuperseded})
		interactive.SendJSON(ws, interactive.KindStatus, superseded)
		interactive.Send(ws, interactive.KindData, []byte("still here"))
		sendEnd(ws, interactive.End{Reason: interactive.EndExited})
	})
	if code := r.run(door.doorURL(), door.url, argvOpen("sh")); code != 0 {
		t.Fatalf("code %d; stderr %q", code, r.log.stderr())
	}
	line := fmt.Sprintf(sessionSupersededMsg, ixCLIHost, "v2", "v1")
	if got := r.log.stderr(); strings.Count(got, line) != 1 || !strings.Contains(got, "\r\n"+line+"\r\n") {
		t.Fatalf("stderr %q, want %q once, on its own line", got, line)
	}
	if got := r.out.String(); got != "still here" {
		t.Fatalf("stdout %q", got)
	}
}

// TestSessionPrintsARestartNotice: the same build on both sides is a
// restart or a config change, and gets its own line (#2090).
func TestSessionPrintsARestartNotice(t *testing.T) {
	r := newRig(t)
	door := newFakeDoor(t, func(t *testing.T, ws *websocket.Conn, o interactive.Open) {
		started(t, ws)
		interactive.SendJSON(ws, interactive.KindStatus, interactive.Status{State: interactive.StateSuperseded, Build: "v1", Live: "v1"})
		sendEnd(ws, interactive.End{Reason: interactive.EndExited})
	})
	if code := r.run(door.doorURL(), door.url, argvOpen("sh")); code != 0 {
		t.Fatalf("code %d; stderr %q", code, r.log.stderr())
	}
	line := fmt.Sprintf(sessionRestartedMsg, ixCLIHost)
	if got := r.log.stderr(); !strings.Contains(got, "\r\n"+line+"\r\n") || strings.Contains(got, "is now live") {
		t.Fatalf("stderr %q, want %q on its own line", got, line)
	}
}
