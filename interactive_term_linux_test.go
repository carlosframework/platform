package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// openPTY is a pseudo-terminal pair from /dev/ptmx (posix_openpt).
func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no /dev/ptmx: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(m.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		m.Close()
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(m.Fd()), unix.TIOCGPTN)
	if err != nil {
		m.Close()
		t.Fatal(err)
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		m.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(); m.Close() })
	return m, s
}

// TestFdInputStopsOnAPTYWhoseInputVanishes (fix round 2): on a real PTY in
// raw mode, a keystroke makes stdin ready; between the select and the read
// the terminal goes back to canonical mode and its input is flushed (as a
// cleanup's restore and a Ctrl-C do). The read finds nothing: EAGAIN, not a
// wait for the next line, so when the reader is stopped while it is in
// there, Read returns errInputStopped within a second. Close puts the
// descriptor's flags back.
func TestFdInputStopsOnAPTYWhoseInputVanishes(t *testing.T) {
	master, slave := openPTY(t)
	// The descriptor, taken once: os.File.Fd would clear O_NONBLOCK again.
	fd := int(slave.Fd())
	term := newTerminal(slave, slave)
	restore, err := term.MakeRaw()
	if err != nil {
		t.Fatal(err)
	}
	before, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	in := newInput(slave).(*fdInput)
	if before&unix.O_NONBLOCK != 0 {
		t.Fatalf("the slave starts in O_NONBLOCK (%#x): the test cannot tell", before)
	}
	vanished := make(chan struct{})
	in.afterReady = func() {
		select {
		case <-vanished:
			return
		default:
		}
		if err := restore(); err != nil {
			t.Error(err)
		}
		if err := unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH); err != nil {
			t.Error(err)
		}
		close(vanished)
	}
	if _, err := master.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := in.Read(make([]byte, 16))
		done <- err
	}()
	<-vanished
	time.Sleep(50 * time.Millisecond) // the reader is past its stop check
	in.Stop()
	select {
	case err := <-done:
		if !errors.Is(err, errInputStopped) {
			t.Fatalf("Read = %v, want errInputStopped", err)
		}
	case <-time.After(time.Second):
		// Free the blocked read before failing, so the test ends.
		master.Write([]byte("\n"))
		t.Fatal("Read still blocked 1s after the restore, the flush and Stop")
	}
	if got, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0); err != nil || got&unix.O_NONBLOCK == 0 {
		t.Fatalf("flags while reading = %#x, %v; want O_NONBLOCK set", got, err)
	}
	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	if after, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0); err != nil || after != before {
		t.Fatalf("flags after Close = %#x, %v; want %#x as before", after, err, before)
	}
}

// TestFdOutputWaitsOnAFullTerminal (fix round 2): with the terminal's open
// file description in O_NONBLOCK (fdInput's, for the session), a write
// larger than the terminal's buffer is not cut short by EAGAIN: it waits
// for the reader and writes all of it.
func TestFdOutputWaitsOnAFullTerminal(t *testing.T) {
	master, slave := openPTY(t)
	fd := int(slave.Fd())
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := newOutput(slave)
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags|unix.O_NONBLOCK); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags) })
	const size = 1 << 20
	got := make(chan int, 1)
	go func() {
		time.Sleep(100 * time.Millisecond) // let the buffer fill first
		buf := make([]byte, 64<<10)
		total := 0
		for total < size {
			n, err := master.Read(buf)
			total += n
			if err != nil {
				break
			}
		}
		got <- total
	}()
	n, err := out.Write(bytes.Repeat([]byte("y"), size))
	if err != nil || n != size {
		t.Fatalf("Write = %d, %v; want all %d bytes", n, err, size)
	}
	if total := <-got; total < size {
		t.Fatalf("the terminal got %d bytes, want %d", total, size)
	}
}
