//go:build linux || darwin

package main

// The user's terminal on linux and macOS: termios through ioctl, with the
// request numbers in interactive_term_linux.go and interactive_term_darwin.go.

import (
	"io"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// unixTerm is stdin and stdout, by descriptor. Each *os.File's Fd is
// called once, here: Fd puts its file back in blocking mode, and stdin and
// stdout usually share one open file description, so a later call would
// undo fdInput's O_NONBLOCK in the middle of a session.
type unixTerm struct{ in, out int }

func newTerminal(in, out *os.File) terminal { return &unixTerm{in: int(in.Fd()), out: int(out.Fd())} }

// termSupported: sessions work here.
func termSupported() error { return nil }

func isTTY(fd int) bool {
	_, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	return err == nil
}

func (t *unixTerm) IsTerminal() bool { return isTTY(t.in) && isTTY(t.out) }

// MakeRaw is cfmakeraw on stdin: no echo, no line editing, no signals from
// keys, no flow control and no output processing, one byte at a time.
func (t *unixTerm) MakeRaw() (func() error, error) {
	fd := t.in
	old, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return nil, err
	}
	raw := *old
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &raw); err != nil {
		return nil, err
	}
	// The restore is done once it has succeeded; a failure leaves it to
	// be tried again.
	var mu sync.Mutex
	done := false
	return func() error {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return nil
		}
		if err := unix.IoctlSetTermios(fd, ioctlSetTermios, old); err != nil {
			return err
		}
		done = true
		return nil
	}, nil
}

func (t *unixTerm) Size() (uint16, uint16, error) {
	ws, err := unix.IoctlGetWinsize(t.out, unix.TIOCGWINSZ)
	if err != nil {
		return 0, 0, err
	}
	return ws.Col, ws.Row, nil
}

// Resizes is SIGWINCH, coalesced: a change not yet read is not queued twice.
func (t *unixTerm) Resizes() (<-chan struct{}, func()) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, unix.SIGWINCH)
	ch := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-sig:
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
	}()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			signal.Stop(sig)
			close(done)
		})
	}
}

// inputPoll is how long fdInput waits for the keyboard before it looks at
// its stop flag again: the most a session's cleanup waits for its reader.
const inputPoll = 100 * time.Millisecond

// fdInput reads a file descriptor (stdin) through select with a timeout,
// so Stop ends a Read in progress within inputPoll instead of leaving it
// blocked in read(2) for the next keystroke. The descriptor is put in
// O_NONBLOCK at the first Read and its flags put back by Close: readiness
// can vanish between select and read (a restore to canonical mode, a
// flush), and then read answers EAGAIN, which goes back to the stop-aware
// select, instead of waiting for the next line.
type fdInput struct {
	fd      int
	stopped atomic.Bool

	mu       sync.Mutex
	armed    bool // O_NONBLOCK set by this input
	oldFlags int
	// afterReady, a test seam, runs between a select that found the
	// descriptor ready and the read.
	afterReady func()
}

func newInput(f *os.File) sessionInput { return &fdInput{fd: int(f.Fd())} }

func (in *fdInput) Stop() { in.stopped.Store(true) }

// arm puts the descriptor in O_NONBLOCK, once, keeping its flags for Close.
func (in *fdInput) arm() error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.armed {
		return nil
	}
	flags, err := unix.FcntlInt(uintptr(in.fd), unix.F_GETFL, 0)
	if err != nil {
		return err
	}
	if _, err := unix.FcntlInt(uintptr(in.fd), unix.F_SETFL, flags|unix.O_NONBLOCK); err != nil {
		return err
	}
	in.armed, in.oldFlags = true, flags
	return nil
}

// Close puts the descriptor's flags back as the first Read found them. The
// session calls it once its reader has returned.
func (in *fdInput) Close() error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if !in.armed {
		return nil
	}
	in.armed = false
	_, err := unix.FcntlInt(uintptr(in.fd), unix.F_SETFL, in.oldFlags)
	return err
}

func (in *fdInput) Read(p []byte) (int, error) {
	if in.fd < 0 || in.fd >= unix.FD_SETSIZE {
		return 0, unix.EBADF
	}
	if err := in.arm(); err != nil {
		return 0, err
	}
	for {
		if in.stopped.Load() {
			return 0, errInputStopped
		}
		var r unix.FdSet
		r.Set(in.fd)
		tv := unix.NsecToTimeval(inputPoll.Nanoseconds())
		n, err := unix.Select(in.fd+1, &r, nil, nil, &tv)
		switch {
		case err == unix.EINTR:
			continue
		case err != nil:
			return 0, err
		case n == 0:
			continue
		}
		if in.afterReady != nil {
			in.afterReady()
		}
		if in.stopped.Load() {
			return 0, errInputStopped
		}
		n, err = unix.Read(in.fd, p)
		switch {
		case err == unix.EAGAIN || err == unix.EINTR:
			continue // back to the stop-aware select
		case err != nil:
			return 0, err
		case n == 0:
			return 0, io.EOF
		}
		return n, nil
	}
}

// fdOutput writes a descriptor (stdout, stderr) that may share its open
// file description with stdin, which fdInput puts in O_NONBLOCK for the
// session: a write the terminal cannot take yet (EAGAIN) waits until it can
// and goes on, instead of failing as a short write.
type fdOutput struct{ fd int }

func newOutput(f *os.File) io.Writer { return &fdOutput{fd: int(f.Fd())} }

func (o *fdOutput) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		n, err := unix.Write(o.fd, p[written:])
		if n > 0 {
			written += n
		}
		switch {
		case err == unix.EINTR:
		case err == unix.EAGAIN:
			if err := waitWritable(o.fd); err != nil {
				return written, err
			}
		case err != nil:
			return written, err
		}
	}
	return written, nil
}

// waitWritable blocks until fd can take a write.
func waitWritable(fd int) error {
	if fd < 0 || fd >= unix.FD_SETSIZE {
		return unix.EBADF
	}
	for {
		var w unix.FdSet
		w.Set(fd)
		_, err := unix.Select(fd+1, nil, &w, nil, nil)
		if err != unix.EINTR {
			return err
		}
	}
}
