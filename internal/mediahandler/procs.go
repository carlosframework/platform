package mediahandler

import (
	"errors"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// stderrTailBytes is how much of a child's stderr runChild keeps for
// the task's log: the last 64 KiB.
const stderrTailBytes = 64 << 10

// reapBudget bounds runChild's cleanup: from the SIGKILL to the last
// descendant reaped. Past it the run is engine_failed.
const reapBudget = 5 * time.Second

// childEnv is every child's whole environment: a fixed PATH and locale,
// and HOME and TMPDIR in the scratch's tmp, so nothing a child writes
// on its own lands outside the scratch. Nothing of the handler's own
// environment is passed on (the codec has already removed the payload
// from it, but credentials or a proxy set by a runner must not reach
// ffmpeg either). Config.extraEnv is for tests only.
func childEnv(cfg Config) []string {
	tmp := filepath.Join(cfg.Scratch, "tmp")
	env := []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=" + tmp, "TMPDIR=" + tmp}
	return append(env, cfg.extraEnv...)
}

// tail keeps the last n bytes written to it. It is safe to read while
// a drain goroutine still writes (runChild's early returns).
type tail struct {
	mu  sync.Mutex
	n   int
	buf []byte
}

func newTail(n int) *tail { return &tail{n: n} }

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(p) >= t.n {
		t.buf = append(t.buf[:0], p[len(p)-t.n:]...)
		return len(p), nil
	}
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*t.n {
		// Trim now and then, not on every write.
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-t.n:]...)
	}
	return len(p), nil
}

// Bytes answers a copy of the last n bytes.
func (t *tail) Bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.buf
	if len(b) > t.n {
		b = b[len(b)-t.n:]
	}
	return append([]byte(nil), b...)
}

// childSignalled is a child's death by a signal. It is unreadable to
// every caller that does not ask (errors.As finds jobError{unreadable}
// through Unwrap); the encodes ask, to tell the OOM killer's SIGKILL
// apart (encode).
type childSignalled struct{ sig syscall.Signal }

func (e childSignalled) Error() string { return media.CodeUnreadable }

func (e childSignalled) Unwrap() error { return jobError{media.CodeUnreadable} }

// killedBySIGKILL reports whether err is a child's death by SIGKILL.
func killedBySIGKILL(err error) bool {
	var cs childSignalled
	return errors.As(err, &cs) && cs.sig == syscall.SIGKILL
}
