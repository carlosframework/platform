package edge

import (
	"context"
	"errors"
	"io"
	"net"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/imagewire"
)

// imageWorker is one image helper worker as the edge sees it: the only
// holder of its connection, and the only judge of whether it is gone.
//
// The invariant (edge image resize plan 1, spec gap 12): a job's slot is
// freed only when no worker of that job can still be running. gone answers
// it, from two facts each recorded in one place:
//
//   - mayRun: a connection was tried (start). What the dial returned does not
//     matter. An error can come after the connection was made, and a
//     connection starts a worker.
//   - sawEnd: the connection was seen to end in time (Read). The worker's
//     process holds it open until it exits (imagewire), so the end is the
//     exit. An end seen after the exit deadline is not one: the worker
//     outlived its grace, however late the edge looked.
//
// Everything else is "not known", which drains admission until systemd
// reports no worker left. TestOneJudgeOfAWorkersExit keeps the two facts, the
// connection and the answer here.
//
// The zero value is a job that has started nothing.
type imageWorker struct {
	workerConn net.Conn
	mayRun     bool
	sawEnd     bool
	exitBy     time.Time
}

// start connects to h, which starts the worker. The worker may be running
// from the moment of the call, even if it fails or panics.
func (w *imageWorker) start(ctx context.Context, h imageHelper) error {
	w.mayRun = true
	conn, err := h.startWorker(ctx)
	if err != nil {
		return err
	}
	w.workerConn = conn
	return nil
}

// gone reports whether no worker of this job can still be running.
func (w *imageWorker) gone() bool { return !w.mayRun || w.sawEnd }

// Read reads from the worker, and is the one place its end is seen. A reset
// is an end too: of a worker that left input unread.
func (w *imageWorker) Read(p []byte) (int, error) {
	n, err := w.workerConn.Read(p)
	if errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) {
		if w.exitBy.IsZero() || !time.Now().After(w.exitBy) {
			w.sawEnd = true
		}
	}
	return n, err
}

// Write sends to the worker. A failed write says nothing about its exit.
func (w *imageWorker) Write(p []byte) (int, error) { return w.workerConn.Write(p) }

func (w *imageWorker) setDeadline(t time.Time) error     { return w.workerConn.SetDeadline(t) }
func (w *imageWorker) setReadDeadline(t time.Time) error { return w.workerConn.SetReadDeadline(t) }

// exitDeadline is when the worker's exit stops being waited for: the grace
// and a second from the first time anything waits for it. Later waits share
// it, so a worker never gets a second grace.
func (w *imageWorker) exitDeadline() time.Time {
	if w.exitBy.IsZero() {
		w.exitBy = time.Now().Add(imagewire.WorkerExitGrace + time.Second)
	}
	return w.exitBy
}

// stop tells the worker to give up: it ends its input.
func (w *imageWorker) stop() {
	if c, ok := w.workerConn.(interface{ CloseWrite() error }); ok {
		_ = c.CloseWrite() // already gone is as good
	}
}

// awaitExit reads, discarding, until the worker's connection ends or the
// exit deadline passes. gone has the answer.
func (w *imageWorker) awaitExit() {
	if w.workerConn == nil || w.sawEnd {
		return
	}
	if err := w.setReadDeadline(w.exitDeadline()); err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, struct{ io.Reader }{w}) // Read records the end
}

// close closes the edge's side, once the job is settled.
func (w *imageWorker) close() {
	if w.workerConn != nil {
		_ = w.workerConn.Close()
	}
}
