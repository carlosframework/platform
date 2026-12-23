package main

// carlos run -it and carlos console (rootfs apps spec §5.10, Plan 6 Task
// 13): a terminal session on one instance, through the console's session
// door (internal/console/apiinteractive.go). The CLI dials the door once,
// sends its Open, prints the session's progress, puts the terminal in raw
// mode when the command starts, and then bridges the keyboard and the
// window size to the session and the session's output to the screen,
// until the session's End. The terminal is restored on every way out
// before the last line is printed.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

const (
	// RFS-6-C06: -it from something that is not a terminal.
	sessionNeedsTerminalMsg = "carlos run -it needs a terminal. run it from an interactive shell, or leave out -it to run the command without one"
	// RFS-6-C08 to C10: carlos console's usage and flags.
	consoleUsage             = "usage: carlos console --app <app> --instance <host>"
	consoleAppFlagUsage      = "the app whose console to open"
	consoleInstanceFlagUsage = "the instance to open it on"
	// RFS-6-C11: carlos console given a command.
	consoleNoCommandMsg = "carlos console takes no command. it opens the console process the app's manifest declares. to run another command: carlos run -it --app <app> --instance <host> -- <command>"
	// RFS-6-C12: carlos console in direct bucket mode.
	consoleDirectModeMsg = "carlos console works only through a signed-in console, and this shell is in direct bucket mode. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then run carlos auth login --console <url>"
	// RFS-6-C13 to C15: the session's Status lines, before raw mode. The
	// host.
	sessionWaitingMsg   = "%s: waiting for its box to open the session"
	sessionStartingMsg  = "%s: starting the session. a sleeping instance wakes first"
	sessionConnectedMsg = "%s: connected. the session ends when the command exits"
	// The session keeps its build after a deploy or restart switched its
	// instance to another (#2090), printed once in the raw terminal: the
	// host, the build now live, the build the session keeps.
	sessionSupersededMsg = "%s: build %s is now live. this session keeps running build %s until it ends"
	// The same after a restart or a config change (the same build on both
	// sides): the host.
	sessionRestartedMsg = "%s: the instance restarted. this session keeps running as it started until it ends"
	// RFS-6-C16: the dial failed. The console, then the error.
	sessionDialMsg = "could not open a session connection to %s: %v"
	// RFS-6-C17: the connection to the console went with no End. The
	// console.
	sessionLostConsoleMsg = "lost the connection to %s. the box closes the session within two minutes"
	// RFS-6-C18 to C31: sessionExit's lines. The host first, where there
	// is one.
	sessionExpiredMsg     = "%s: no box opened the session within 60 seconds. its box may be running an older release, or may not reach the console"
	sessionIdleMsg        = "%s: the session ended after 30 minutes without a keystroke"
	sessionLimitMsg       = "%s: the session ended at its 6 hour limit"
	sessionInterruptedMsg = "%s: the session was interrupted: %s"
	sessionLostBoxMsg     = "%s: the connection to its box dropped, so the session was closed"
	sessionCancelledMsg   = "%s: the session was cancelled before it started"
	sessionFlatMsg        = "%s: the box is not on the nested layout yet, so it cannot open a session"
	sessionClaimMsg       = "%s: the box has host claims armed. it cannot open a session yet"
	sessionWakeMsg        = "%s: the instance did not wake. %s"
	// RFS-6-C27, shared with the console's door: the app, then the app.
	sessionOffMsg         = "interactive sessions are off for %s. an owner can turn them on with carlos apps set %s --interactive on"
	sessionIncarnationMsg = "%s was deleted and created again after this session was requested. the session did not start"
	sessionImportMsg      = "%s is an import that is not committed yet. the session did not start"
	sessionBusyMsg        = "%s: its box is still closing the last session. try again in a minute"
	sessionRefusedMsg     = "carlos run: the box did not open the session: %s"
	// RFS-6-C69, the reason carlos logs gives for a replaced session, is
	// RFS-6-C21's reason here too.
	sessionReplacedWords = "a newer session on the same instance replaced it"
	// RFS-6-C71 to C73, RFS-6-C21's reason for a hangup, for an
	// interruption with no Detail, and for an end code this CLI does not
	// know (the code).
	sessionHangupWords   = "your connection to the console closed"
	sessionNoReasonWords = "the box ended it without saying why"
	sessionUnknownWords  = "the box gave a reason this version of carlos does not know (%s)"
	// RFS-6-C74: carlos itself got a signal after the session started. The
	// host, then the signal's name.
	sessionSignalMsg = "%s: the session ended because carlos received %s"
)

// The interactive passkey gate (spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md
// §7.1, §7.6). Reviewed copy (LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md);
// tests compare against the constants.
const (
	// Status approval: the host, the approve page's link, the code to
	// compare.
	sessionApprovalMsg = "%s needs your approval to open this session.\nopen %s\nand check it shows %s; waiting up to 10 minutes; Ctrl-C cancels"
	// Status owner-approval: the host, the link to send, the code.
	sessionOwnerApprovalMsg = "%s: you approved. the session now waits for another owner of the account. send them %s and ask them to check it shows %s; Ctrl-C cancels"
	// A limit End with the console's Detail, the app's own limit ("shop's
	// 30-minute session limit"): the host, the Detail.
	sessionAppLimitMsg = "%s: the session ended at %s"
)

// sessionDialTimeout bounds the dial: the upgrade, or the door's refusal.
const sessionDialTimeout = 30 * time.Second

// sessionReadBytes is the most one stdin read sends as one KindData frame.
const sessionReadBytes = 4 << 10

// terminal is the user's terminal: stdin and stdout.
type terminal interface {
	// MakeRaw puts the terminal in raw mode; restore puts it back.
	MakeRaw() (restore func() error, err error)
	Size() (cols, rows uint16, err error)
	// Resizes signals each change of the window size (SIGWINCH on unix)
	// until its stop is called.
	Resizes() (<-chan struct{}, func())
	// IsTerminal reports whether stdin and stdout are both a terminal.
	IsTerminal() bool
}

// sessionInput is the keyboard a session reads: Stop makes a Read in
// progress, and every later one, return, so the session's cleanup can stop
// its reader and wait for it.
type sessionInput interface {
	io.Reader
	Stop()
	// Close undoes what reading set up (fdInput's O_NONBLOCK), once the
	// reader has returned.
	Close() error
}

// errInputStopped is a sessionInput's Read after Stop.
var errInputStopped = errors.New("carlos: input stopped")

// restoreFailedMsg is RFS-6-C75, the one line for a terminal left raw: the
// error.
const restoreFailedMsg = "carlos could not put your terminal back to normal: %v. run reset to fix it"

// sessionClient is what runSession runs on: the dial, the terminal, the
// streams and the signals that end a session (SIGINT, SIGTERM, SIGHUP).
type sessionClient struct {
	dial      func(ctx context.Context, url, origin string, h http.Header) (*websocket.Conn, error)
	term      terminal
	in        sessionInput
	out, errw io.Writer
	signals   <-chan os.Signal
	// alive and lost are the keepalive interval and the silence after
	// which the console is lost; 0 is interactive.KeepaliveEvery and
	// interactive.KeepaliveLost.
	alive, lost time.Duration
}

func (c sessionClient) say(line string) { fmt.Fprintln(c.errw, line) }

// consoleOpen is carlos console's Open: the console process, no command.
func consoleOpen() interactive.Open {
	return interactive.Open{Schema: 1, Process: release.ProcessConsole}
}

// sessionOpen is open with the terminal filled in: $TERM (DefaultTerm when
// it is empty or not a terminal type the console takes) and the window's
// size, held within 1 to 1000 (80x24 when it cannot be read), and Approve.
func sessionOpen(open interactive.Open, term terminal) interactive.Open {
	open.Schema = 1
	// This CLI prints the approval prompts (§7.1); a console that gates
	// sessions refuses an Open without it, and an older one ignores it.
	open.Approve = 1
	open.Term = os.Getenv("TERM")
	probe := interactive.Open{Schema: 1, Argv: []string{"x"}, Term: open.Term, Cols: 1, Rows: 1}
	if probe.Check() != nil {
		open.Term = interactive.DefaultTerm
	}
	open.Cols, open.Rows = 0, 0
	if cols, rows, err := term.Size(); err == nil {
		open.Cols, open.Rows = int(min(cols, interactive.MaxCols)), int(min(rows, interactive.MaxRows))
	}
	return open.Normalized()
}

// runSession runs one session through the door at doorURL (http or https)
// on origin's console, as token, and returns the exit code: the command's
// own status, or sessionExit's code for another end. Every line it prints
// goes to c.errw.
func runSession(ctx context.Context, c sessionClient, doorURL, origin, token, host, app string, open interactive.Open) int {
	if err := termSupported(); err != nil {
		c.say(err.Error())
		return 2
	}
	if !c.term.IsTerminal() {
		c.say(sessionNeedsTerminalMsg)
		return 2
	}
	wsURL, err := interactive.WebSocketURL(doorURL)
	if err != nil {
		c.say(fmt.Sprintf(sessionDialMsg, origin, err))
		return 1
	}
	open = sessionOpen(open, c.term)
	ws, code, ok := dialSession(ctx, c, wsURL, origin, token, host)
	if !ok {
		return code
	}
	s := &session{c: c, ws: ws, origin: origin, host: host, app: app, open: open, stop: make(chan struct{})}
	return s.run(ctx)
}

// dialSession dials the door once. A refusal before the upgrade is the
// console's sentence, exit 2 (a 5xx with no sentence is a failed dial); a
// failed dial is RFS-6-C16, exit 1; a signal while it dials cancels the
// session before it started.
func dialSession(ctx context.Context, c sessionClient, wsURL, origin, token, host string) (*websocket.Conn, int, bool) {
	dctx, cancel := context.WithTimeout(ctx, sessionDialTimeout)
	defer cancel()
	type dialed struct {
		ws  *websocket.Conn
		err error
	}
	done := make(chan dialed, 1)
	go func() {
		ws, err := c.dial(dctx, wsURL, origin, http.Header{"Authorization": {"Bearer " + token}})
		done <- dialed{ws, err}
	}()
	var d dialed
	select {
	case d = <-done:
	case <-c.signals:
		cancel()
		if d := <-done; d.ws != nil {
			d.ws.Close()
		}
		c.say(fmt.Sprintf(sessionCancelledMsg, host))
		return nil, 130, false
	}
	if d.err == nil {
		return d.ws, 0, true
	}
	var re *interactive.RefusedError
	if errors.As(d.err, &re) {
		refusal := apiErrorFromBody(re.Status, re.Body)
		if hasJSONError(re.Body) || re.Status >= 400 && re.Status < 500 {
			c.say(refusal.Error())
			return nil, 2, false
		}
		c.say(fmt.Sprintf(sessionDialMsg, origin, refusal))
		return nil, 1, false
	}
	c.say(fmt.Sprintf(sessionDialMsg, origin, d.err))
	return nil, 1, false
}

// session is one dialled session.
type session struct {
	c                 sessionClient
	ws                *websocket.Conn
	origin, host, app string
	open              interactive.Open

	stop     chan struct{} // closed when the session is over
	stopOnce sync.Once
	restore  func() error  // set once raw mode is on
	restored bool          // set only by a restore that succeeded
	warned   bool          // restoreFailedMsg printed
	resizes  func()        // stops the terminal's resizes, once they are watched
	copier   chan struct{} // closed when the stdin copier has returned
}

type sessionFrame struct {
	kind    byte
	payload []byte
}

// run sends the Open and then serves the session until it ends.
func (s *session) run(ctx context.Context) int {
	defer func() {
		// A panic anywhere in the session leaves the terminal as it found
		// it, then goes on.
		if p := recover(); p != nil {
			s.end()
			panic(p)
		}
	}()
	lost := cmpOr(s.c.lost, interactive.KeepaliveLost)
	if err := interactive.SendJSON(s.ws, interactive.KindOpen, s.open); err != nil {
		return s.finish(1, fmt.Sprintf(sessionLostConsoleMsg, s.origin))
	}
	frames := make(chan sessionFrame)
	readErr := make(chan error, 1)
	go func() {
		for {
			_ = s.ws.SetReadDeadline(time.Now().Add(lost))
			kind, payload, err := interactive.Receive(s.ws)
			if err != nil {
				readErr <- err
				return
			}
			if kind == interactive.KindAlive {
				continue
			}
			select {
			case frames <- sessionFrame{kind, payload}:
			case <-s.stop:
				return
			}
		}
	}()
	go s.keepalive()
	panics := make(chan any, 1)
	started := false
	for {
		select {
		case f := <-frames:
			switch f.kind {
			case interactive.KindStatus:
				var st interactive.Status
				if json.Unmarshal(f.payload, &st) != nil {
					continue
				}
				switch st.State {
				case interactive.StateWaiting:
					s.c.say(fmt.Sprintf(sessionWaitingMsg, s.host))
				case interactive.StateStarting:
					s.c.say(fmt.Sprintf(sessionStartingMsg, s.host))
				case interactive.StateApproval:
					// The keepalives go on while it waits: the console
					// drops a CLI that falls silent.
					s.c.say(fmt.Sprintf(sessionApprovalMsg, s.host, st.URL, st.Code))
				case interactive.StateOwnerApproval:
					s.c.say(fmt.Sprintf(sessionOwnerApprovalMsg, s.host, st.URL, st.Code))
				case interactive.StateSuperseded:
					// Only within a running session, and only with both
					// builds named. The terminal is raw, so the line
					// carries its own carriage returns.
					if !started || st.Build == "" || st.Live == "" {
						continue
					}
					line := fmt.Sprintf(sessionSupersededMsg, s.host, st.Live, st.Build)
					if st.Live == st.Build {
						line = fmt.Sprintf(sessionRestartedMsg, s.host)
					}
					fmt.Fprint(s.c.errw, "\r\n"+line+"\r\n")
				case interactive.StateStarted:
					if started {
						continue
					}
					s.c.say(fmt.Sprintf(sessionConnectedMsg, s.host))
					restore, err := s.c.term.MakeRaw()
					if err != nil {
						return s.finish(2, sessionNeedsTerminalMsg)
					}
					s.restore, started = restore, true
					s.bridge(panics)
				}
			case interactive.KindData:
				// Output that cannot be written is a lost terminal: the
				// session ends, exit 1.
				if n, err := s.c.out.Write(f.payload); err != nil || n != len(f.payload) {
					return s.finish(1, "")
				}
			case interactive.KindEnd:
				var e interactive.End
				if json.Unmarshal(f.payload, &e) != nil || e.Reason == "" {
					return s.finish(1, fmt.Sprintf(sessionLostConsoleMsg, s.origin))
				}
				return s.finish(sessionExit(s.host, s.app, e))
			}
		case <-readErr:
			return s.finish(1, fmt.Sprintf(sessionLostConsoleMsg, s.origin))
		case sig := <-s.c.signals:
			if !started {
				return s.finish(130, fmt.Sprintf(sessionCancelledMsg, s.host))
			}
			return s.finish(signalExit(sig), fmt.Sprintf(sessionSignalMsg, s.host, signalName(sig)))
		case p := <-panics:
			panic(p)
		case <-ctx.Done():
			return s.finish(1, fmt.Sprintf(sessionLostConsoleMsg, s.origin))
		}
	}
}

// bridge starts, once the command has started, the stdin copier (KindData,
// sessionReadBytes a read) and the window's resizes (KindResize): first the
// size now, if it is not the Open's. A panic in the copier goes to panics.
func (s *session) bridge(panics chan<- any) {
	s.copier = make(chan struct{})
	go func() {
		defer close(s.copier)
		defer func() {
			if p := recover(); p != nil {
				panics <- p
			}
		}()
		buf := make([]byte, sessionReadBytes)
		for {
			n, err := s.c.in.Read(buf)
			if n > 0 && interactive.Send(s.ws, interactive.KindData, buf[:n]) != nil {
				return
			}
			if err != nil {
				return
			}
			select {
			case <-s.stop:
				return
			default:
			}
		}
	}()
	ch, stop := s.c.term.Resizes()
	s.resizes = stop
	sent := [2]int{s.open.Cols, s.open.Rows}
	send := func() {
		cols, rows, err := s.c.term.Size()
		if err != nil || cols == 0 || rows == 0 {
			return
		}
		size := [2]int{int(min(cols, interactive.MaxCols)), int(min(rows, interactive.MaxRows))}
		if size == sent {
			return
		}
		if interactive.Send(s.ws, interactive.KindResize, interactive.ResizePayload(uint16(size[0]), uint16(size[1]))) == nil {
			sent = size
		}
	}
	go func() {
		send()
		for {
			select {
			case <-s.stop:
				return
			case <-ch:
				send()
			}
		}
	}()
}

// keepalive sends KindAlive every alive until the session is over.
func (s *session) keepalive() {
	t := time.NewTicker(cmpOr(s.c.alive, interactive.KeepaliveEvery))
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			if interactive.Send(s.ws, interactive.KindAlive, nil) != nil {
				return
			}
		}
	}
}

// end is every way out's first step: the stdin reader told to stop, the
// terminal restored, then the session's goroutines stopped, its connection
// closed, the stdin copier waited for and the input closed. A send stuck on a console that stopped reading is cut off by
// the write deadline, so neither the close nor the wait hangs on it.
func (s *session) end() {
	// The reader is told first: restoring the terminal can take back input
	// it was about to read, and a Stop that comes after could find it in a
	// read waiting for the next line.
	s.c.in.Stop()
	s.restoreTerminal()
	s.stopOnce.Do(func() {
		close(s.stop)
		if s.resizes != nil {
			s.resizes()
		}
		_ = s.ws.SetWriteDeadline(time.Now().Add(time.Second))
		_ = s.ws.Close()
		if s.copier != nil {
			<-s.copier
		}
		_ = s.c.in.Close()
	})
}

// restoreTerminal restores raw mode, trying twice. Only a restore that
// succeeded counts: after a failure the terminal stays unrestored, so a
// later end (the panic path's) tries again, and one diagnostic line says
// so.
func (s *session) restoreTerminal() {
	if s.restore == nil || s.restored {
		return
	}
	err := s.restore()
	if err != nil {
		err = s.restore()
	}
	if err == nil {
		s.restored = true
		return
	}
	if !s.warned {
		s.warned = true
		s.c.say(fmt.Sprintf(restoreFailedMsg, err))
	}
}

// finish ends the session, then prints line, if any, and returns code.
func (s *session) finish(code int, line string) int {
	s.end()
	if line != "" {
		s.c.say(line)
	}
	return code
}

// signalName is a signal as a shell names it: SIGTERM, SIGHUP, SIGINT.
func signalName(sig os.Signal) string {
	switch sig {
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGHUP:
		return "SIGHUP"
	case os.Interrupt:
		return "SIGINT"
	}
	return sig.String()
}

// signalExit is the shell's code for a process a signal ended.
func signalExit(sig os.Signal) int {
	if n, ok := sig.(syscall.Signal); ok {
		return 128 + int(n)
	}
	return 1
}

func cmpOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// sessionExit is the exit code and the line (none for a command that
// exited) for a session's End (RFS-6-C61): the command's status; 124 for
// idle or the limit; 125 for an interruption or a lost box; 130 for a
// session cancelled before it started; 3 for a box's refusal or no box at
// all; 2 for the console's refusal, whose sentence is the Detail (the
// passkey gate's approval-* refusals among them).
func sessionExit(host, app string, e interactive.End) (int, string) {
	switch e.Reason {
	case interactive.EndExited:
		return e.Exit, ""
	case interactive.EndIdle:
		return 124, fmt.Sprintf(sessionIdleMsg, host)
	case interactive.EndLimit:
		// The app's own limit comes with its words in Detail (§7.6); the
		// 6 hour limit, and an older console, with none.
		if e.Detail != "" {
			return 124, fmt.Sprintf(sessionAppLimitMsg, host, e.Detail)
		}
		return 124, fmt.Sprintf(sessionLimitMsg, host)
	case interactive.EndLost:
		return 125, fmt.Sprintf(sessionLostBoxMsg, host)
	case interactive.EndReplaced:
		return 125, fmt.Sprintf(sessionInterruptedMsg, host, sessionReplacedWords)
	case interactive.EndCancelled:
		return 130, fmt.Sprintf(sessionCancelledMsg, host)
	case interactive.EndExpired:
		return 3, fmt.Sprintf(sessionExpiredMsg, host)
	case interactive.EndRefused:
		return sessionRefusal(host, app, e)
	}
	// A hangup, an interruption with its reason or C72, and any end this
	// CLI does not know, with its code (C73).
	var why string
	switch {
	case e.Reason == interactive.EndHangup:
		why = sessionHangupWords
	case e.Reason == interactive.EndInterrupted && e.Detail != "":
		why = e.Detail
	case e.Reason == interactive.EndInterrupted:
		why = sessionNoReasonWords
	default:
		why = fmt.Sprintf(sessionUnknownWords, e.Reason)
	}
	return 125, fmt.Sprintf(sessionInterruptedMsg, host, why)
}

// sessionRefusal is sessionExit for a refusal. A box's refusal carries a
// code and no sentence, except a wake's, whose Detail is its reason; the
// console's carries its sentence in Detail.
func sessionRefusal(host, app string, e interactive.End) (int, string) {
	switch {
	case e.Refused == runs.RefusedWake:
		return 3, strings.TrimRight(fmt.Sprintf(sessionWakeMsg, host, e.Detail), " ")
	case e.Detail != "":
		return 2, e.Detail
	}
	switch e.Refused {
	case runs.RefusedFlat:
		return 3, fmt.Sprintf(sessionFlatMsg, host)
	case runs.RefusedClaim:
		return 3, fmt.Sprintf(sessionClaimMsg, host)
	case interactive.RefusedOff:
		return 3, fmt.Sprintf(sessionOffMsg, app, app)
	case runs.RefusedIncarnation:
		return 3, fmt.Sprintf(sessionIncarnationMsg, host)
	case runs.RefusedImport:
		return 3, fmt.Sprintf(sessionImportMsg, host)
	case interactive.RefusedBusy:
		return 3, fmt.Sprintf(sessionBusyMsg, host)
	}
	return 3, fmt.Sprintf(sessionRefusedMsg, e.Refused)
}

// openSession is carlos run -it's and carlos console's session on the
// signed-in console: this terminal, its signals, the door's URL.
func openSession(sess *apiSession, acct apiAcct, app, host string, open interactive.Open) int {
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	c := sessionClient{dial: interactive.Dial, term: newTerminal(os.Stdin, os.Stdout),
		in: newInput(os.Stdin), out: newOutput(os.Stdout), errw: newOutput(os.Stderr), signals: sig}
	door := sess.c.base + apiPath(acct, app, "/instances/"+url.PathEscape(host)+"/interactive")
	return runSession(context.Background(), c, door, sess.c.base, sess.c.token, host, app, open)
}

// consoleOpts is carlos console parsed.
type consoleOpts struct {
	app, instance, console string
	acctRaw, acctIDRaw     *string
}

// parseConsoleArgs parses carlos console, which takes no command: anything
// after the flags, or a "--", is RFS-6-C11.
func parseConsoleArgs(args []string, stderr io.Writer) (consoleOpts, error) {
	fs := flag.NewFlagSet("console", flag.ContinueOnError)
	fs.SetOutput(stderr)
	app := appFlag(fs, consoleAppFlagUsage)
	instance := fs.String("instance", "", consoleInstanceFlagUsage)
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	console := consoleOption(fs, "console to act through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, consoleUsage+"\n")
	if err := fs.Parse(args); err != nil {
		return consoleOpts{}, err
	}
	if fs.NArg() > 0 || slices.Contains(args, "--") {
		return consoleOpts{}, errors.New(consoleNoCommandMsg)
	}
	o := consoleOpts{app: strings.TrimSpace(*app), instance: strings.TrimSpace(*instance), console: *console,
		acctRaw: acctRaw, acctIDRaw: acctIDRaw}
	if o.instance == "" {
		return o, errRunUsage
	}
	return o, nil
}

// runConsole is carlos console: carlos run -it of the console process the
// app's manifest declares.
func runConsole(args []string) {
	o, err := parseConsoleArgs(args, os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		if !errors.Is(err, errRunUsage) {
			fmt.Fprintln(os.Stderr, err.Error())
		}
		fmt.Fprintln(os.Stderr, consoleUsage)
		os.Exit(2)
	}
	sess, err := resolveMode(o.console)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal(consoleDirectModeMsg)
	}
	printUsing(os.Stderr, sess)
	acct := resolvedAccount(sess, o.acctRaw, o.acctIDRaw)
	app := resolvedApp(sess, acct, o.app, consoleUsage)
	os.Exit(openSession(sess, acct, app, o.instance, consoleOpen()))
}
