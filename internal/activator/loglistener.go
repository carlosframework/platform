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
// unit's StandardOutput=file: connects to this AF_UNIX socket once, at
// exec, and every line is teed to the agent's own stdout (journald) and to
// the app log sink, exactly as teeStd does for an exec child. One
// connection per listener is accepted; a second is closed unread. The
// accepted flag never resets by design: a listener belongs to one
// invocation, and a re-exec of the unit gets a fresh listener from
// prepare. EOF ends log collection and nothing else: it is never a sign
// the process is gone (codex R1-4).
type logListener struct {
	ln       net.Listener
	emit     func(string)
	accepted atomic.Bool
	closed   atomic.Bool
	// conn is the one accepted connection, kept so Close can shut it and
	// unblock the tee; wg covers the accept loop and the tee.
	mu   sync.Mutex
	conn net.Conn
	wg   sync.WaitGroup
}

func listenLogs(path string, emit func(string)) (*logListener, error) {
	ln, err := edge.SecureUnixListen(path)
	if err != nil {
		return nil, err
	}
	l := &logListener{ln: ln, emit: emit}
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
		if l.accepted.Swap(true) {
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
		l.conn = c
		l.wg.Add(1)
		l.mu.Unlock()
		go l.tee(c)
	}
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

// Close stops accepting, shuts the accepted connection so a blocked tee
// returns, and waits for both goroutines. Nothing spawned by the listener
// outlives Close: the process it belonged to is gone or being replaced,
// and a late line must not reach the sink under the old invocation.
func (l *logListener) Close() error {
	if l.closed.Swap(true) {
		return nil
	}
	err := l.ln.Close()
	l.mu.Lock()
	if l.conn != nil {
		l.conn.Close()
	}
	l.mu.Unlock()
	l.wg.Wait()
	return err
}
