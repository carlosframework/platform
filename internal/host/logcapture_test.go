package host

import (
	"log"
	"strings"
	"sync"
	"testing"
)

// This package's one log capture. Every advisory here lands on the standard
// logger, and many of the tests that read it have a loop, a pass or an
// election goroutine still logging while they do; a goroutine an earlier
// test left behind can log into any test's capture. So the buffer is always
// locked: a plain bytes.Buffer or strings.Builder handed to log.SetOutput is
// a data race that `make race` reports.

// lockedBuffer is a strings.Builder behind a lock, for a log a test reads
// while something may still write to it.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedBuffer) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Len()
}

func (l *lockedBuffer) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

// Bytes is a copy of what has been logged so far.
func (l *lockedBuffer) Bytes() []byte { return []byte(l.String()) }

// count is how many times s was logged.
func (l *lockedBuffer) count(s string) int { return strings.Count(l.String(), s) }

// captureLogBuffer sends the standard logger to a locked buffer, with no
// timestamp prefix, until the test ends.
func captureLogBuffer(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	out, flags := log.Writer(), log.Flags()
	log.SetOutput(buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(out); log.SetFlags(flags) })
	return buf
}

// captureLog is captureLogBuffer for a test that only reads the whole log:
// it returns what has been logged so far.
func captureLog(t *testing.T) func() string {
	t.Helper()
	return captureLogBuffer(t).String
}
