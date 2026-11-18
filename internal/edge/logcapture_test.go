package edge

import (
	"bytes"
	"log"
	"sync"
	"testing"
)

// This package's one log capture. The edge logs from its servers, watchers
// and pollers, and a goroutine an earlier test left behind can log into any
// test's capture, so the buffer is always locked: a plain bytes.Buffer or
// strings.Builder handed to log.SetOutput is a data race that `make race`
// reports.

// lockedBuffer is a bytes.Buffer behind a lock, for a log (or a server's
// ErrorLog) a test reads while something may still write to it.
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

func (b *lockedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func (b *lockedBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

// captureLog sends the standard logger to a locked buffer until the test
// ends.
func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return buf
}
