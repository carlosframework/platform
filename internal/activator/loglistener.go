package activator

import (
	"bufio"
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
// connection per invocation is accepted; a second is closed unread. EOF
// ends log collection and nothing else: it is never a sign the process is
// gone (codex R1-4).
type logListener struct {
	ln       net.Listener
	emit     func(string)
	accepted atomic.Bool
	closed   atomic.Bool
	wg       sync.WaitGroup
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
		go l.tee(c)
	}
}

func (l *logListener) tee(c net.Conn) {
	defer c.Close()
	var sink io.Writer = os.Stdout
	if l.emit != nil {
		sink = io.MultiWriter(os.Stdout, applog.NewLineWriter(execLogLineMax, l.emit))
	}
	r := bufio.NewReaderSize(c, execLogLineMax)
	_, _ = io.Copy(sink, r)
}

// Exited always reports false: a log listener knows nothing about process
// state, and this method exists so a caller cannot mistake it for one.
func (l *logListener) Exited() bool { return false }

func (l *logListener) Close() error {
	if l.closed.Swap(true) {
		return nil
	}
	err := l.ln.Close()
	l.wg.Wait()
	return err
}
