//go:build !linux

package activator

// A session's pty is Linux's alone (pty_linux.go): every other platform
// refuses a session with ErrNoTTY before anything is listened on or
// started, and none of these is ever reached with a terminal.

import "os"

// ttyCapable: this platform has no session pty.
const ttyCapable = false

func openPTY(cols, rows uint16) (master, slave *os.File, err error) { return nil, nil, ErrNoTTY }

type ttyHandoff struct{}

func listenTTY(path string, slave *os.File) (*ttyHandoff, error) { return nil, ErrNoTTY }

func (h *ttyHandoff) Handed() bool { return false }
func (h *ttyHandoff) Close() error { return nil }

type ptyTerminal struct{}

func openTTY(path string, cols, rows uint16) (*ptyTerminal, error) { return nil, ErrNoTTY }

func (t *ptyTerminal) Read([]byte) (int, error)    { return 0, ErrNoTTY }
func (t *ptyTerminal) Write([]byte) (int, error)   { return 0, ErrNoTTY }
func (t *ptyTerminal) Resize(uint16, uint16) error { return ErrNoTTY }
func (t *ptyTerminal) Hangup() error               { return nil }
func (t *ptyTerminal) handed() bool                { return false }
func (t *ptyTerminal) close() error                { return nil }
