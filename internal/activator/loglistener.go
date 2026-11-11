package activator

import (
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/edge"
)

// logListener is the agent's end of a unit's stdout (design §6.4): the
// unit's StandardOutput=file: connects to this AF_UNIX socket, and every
// line is teed to the agent's own stdout (journald) and to the app log
// sink, exactly as teeStd does for an exec child.
//
// systemd opens StandardOutput=file: afresh for EVERY command of the unit,
// so each ExecStartPre, ExecStart, ExecStop and ExecStopPost connects on
// its own. A unit whose ExecStart is its first command (every systemd
// family template) needs one connection: the first is the main process's,
// and any later one is closed unread. The accepted flag never resets by
// design: a listener belongs to one invocation, and a re-exec of the unit
// gets a fresh listener from prepare.
//
// The gVisor run unit is different: its ExecStartPre (runsc delete -force)
// connects first and exits, so the one-connection rule handed that
// connection the tee and closed runsc run's unread. The guest app's first
// write to stdout or stderr then failed with EPIPE and SIGPIPE killed it,
// a clean exit to systemd (SuccessExitStatus 141), so a Rastrillo app that
// logs "rastrillo: serving" right after it binds its socket died before it
// answered one request. listenLogsEach is that unit's listener: it tees
// every connection of the invocation, up to logEachMax.
//
// EOF ends a connection's log collection and nothing else: it is never a
// sign the process is gone (codex R1-4).
type logListener struct {
	ln   net.Listener
	emit func(string)
	each bool // tee every connection, up to logEachMax (listenLogsEach)
	// admitted counts the connections given a tee. Only the accept loop
	// touches it, and it grows only on admission, so it stops at the limit
	// and a refused connection can never wrap it back under (Astra census
	// review of gvisor-empty-execstart, P2).
	admitted int
	closed   atomic.Bool
	// conns are the accepted connections, kept so Close can shut them and
	// unblock their tees; wg covers the accept loop and the tees.
	mu    sync.Mutex
	conns []net.Conn
	wg    sync.WaitGroup
}

// logEachMax bounds the connections listenLogsEach tees for one invocation.
// The gVisor run unit makes at most five (ExecStartPre, ExecStart, ExecStop
// and two ExecStopPost); the rest of the bound is slack, not a budget.
const logEachMax = 8

// listenLogs is the listener for a unit whose ExecStart is its first
// command: it tees the first connection and closes any later one unread.
func listenLogs(path string, emit func(string)) (*logListener, error) {
	return listenLogsMode(path, emit, false)
}

// listenLogsEach is the listener for a unit with a command before its
// ExecStart (the gVisor run unit's ExecStartPre): it tees every connection
// of the invocation, so the main process's is never the one refused.
func listenLogsEach(path string, emit func(string)) (*logListener, error) {
	return listenLogsMode(path, emit, true)
}

func listenLogsMode(path string, emit func(string), each bool) (*logListener, error) {
	ln, err := edge.SecureUnixListen(path)
	if err != nil {
		return nil, err
	}
	l := &logListener{ln: ln, emit: emit, each: each}
	l.wg.Add(1)
	go l.accept()
	return l, nil
}

func (l *logListener) accept() {
	defer l.wg.Done()
	for {
		c, err := l.ln.Accept()
		if err != nil {
			return
		}
		if !l.admit() {
			c.Close()
			continue
		}
		l.mu.Lock()
		if l.closed.Load() {
			// Close ran between Accept and here; nothing may outlive it.
			l.mu.Unlock()
			c.Close()
			continue
		}
		l.conns = append(l.conns, c)
		l.wg.Add(1)
		l.mu.Unlock()
		go l.tee(c)
	}
}

// admit reports whether the next connection gets a tee: the first only for
// listenLogs, up to logEachMax for listenLogsEach. Once the limit is reached
// every later call refuses, however many connections arrive. Called only
// from the accept loop.
func (l *logListener) admit() bool {
	limit := 1
	if l.each {
		limit = logEachMax
	}
	if l.admitted >= limit {
		return false
	}
	l.admitted++
	return true
}

func (l *logListener) tee(c net.Conn) {
	defer l.wg.Done()
	defer c.Close()
	var sink io.Writer = os.Stdout
	if l.emit != nil {
		sink = io.MultiWriter(os.Stdout, applog.NewLineWriter(execLogLineMax, l.emit))
	}
	// applog.LineWriter owns line assembly and the length cap, so no
	// buffering layer is needed between the connection and the sink.
	_, _ = io.Copy(sink, c)
}

// Exited always reports false: a log listener knows nothing about process
// state, and this method exists so a caller cannot mistake it for one.
func (l *logListener) Exited() bool { return false }

// Close stops accepting, shuts the accepted connections so blocked tees
// return, and waits for every goroutine. Nothing spawned by the listener
// outlives Close: the process it belonged to is gone or being replaced,
// and a late line must not reach the sink under the old invocation.
func (l *logListener) Close() error {
	if l.closed.Swap(true) {
		return nil
	}
	err := l.ln.Close()
	l.mu.Lock()
	for _, c := range l.conns {
		c.Close()
	}
	l.mu.Unlock()
	l.wg.Wait()
	return err
}
