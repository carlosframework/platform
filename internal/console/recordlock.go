package console

import (
	"context"
	"fmt"
)

// Record writes and the canary retire (#407). The canary retire re-lists the
// app's records just before it deletes the channel pointer, and refuses if
// anything changed since its follower check (recordStamps). It holds the
// app lock (s.lockApp) from that re-list through the delete. Every console
// write of an instance or sidecar record holds the same lock, so a create
// or a channel change lands either before the re-list, where the retire
// sees it and refuses, or after the pointer is gone, which is the same as
// creating an instance on a channel nobody has promoted (the create door
// allows that). The lifetime paths take the lock through withAppHost; the
// other writers through withRecordLock. The witness in
// record_write_lock_test.go checks every write in every console test.

// withRecordLock runs write, one record write of acct/app, holding that
// app's lock (s.lockApp). Each writer keeps its provision call in its own
// body, so the record-write census still sees it there.
func (s *Server) withRecordLock(acct, app string, write func() error) error {
	defer s.lockApp(acct, app)()
	if err := s.demoClaimAppMutationError(context.Background(), acct, app); err != nil {
		return err
	}
	return write()
}

// withRecordLockUntil is withRecordLock with the wait for the app lock
// bounded by ctx: the sign-in touch runs inside set's one deadline, so an
// app operation holding the lock cannot keep set waiting past it. A wait
// that ctx ends writes nothing and answers ctx's error.
func (s *Server) withRecordLockUntil(ctx context.Context, acct, app string, write func() error) error {
	key := acct + "/" + app
	lockEvent("app", key, lockWaiting)
	unlock, ok := s.appLocks.lockUntil(ctx, key)
	if !ok {
		return fmt.Errorf("waiting for the app lock: %w", ctx.Err()) // copy: NEW
	}
	lockEvent("app", key, lockHeld)
	defer func() {
		lockEvent("app", key, lockReleased)
		unlock()
	}()
	if err := s.demoClaimAppMutationError(ctx, acct, app); err != nil {
		return err
	}
	return write()
}
