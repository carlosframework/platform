package console

import (
	"context"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/mediajobs"
)

// Retirement at every store teardown (media conversion spec §5.3, I7).
// Every console path that destroys or replaces a store, purges an app or
// deletes an account retires that scope's media jobs first and refuses the
// teardown while any of their tasks can still write: a queued row fails
// retired, uncharged, at once; a running row's task is stopped, and the
// row settles (charged ECS's time) on a later Track. Its place and its
// reservation count until ECS confirms the stop.
// TestEveryStoreTeardownRetiresMedia holds every objstore teardown call to
// this.
//
// Neither function touches the store record: its conversion block is the
// teardown's to delete with the record (Task 3), and a store made again
// gets a fresh incarnation from its bucket's tag (spec §11 A3), so a
// retired row can never match it.

// mediaStoreRetire retires the media jobs of the store a teardown is about
// to remove, and answers the deck's refusal while any of them may still
// write; "" lets the teardown go ahead. The caller holds the store's walk
// lock (storeWalks.lock(acct, app, env)), so no submission or dispatch can
// land between this and the teardown, and no transaction is open: the
// engine stops are network calls.
//
// Only the app's own store (env "") carries media jobs: the door and
// dispatch use no other (mediaStoreCheck), so a config environment's store
// answers "" at once.
//
// On a host-claim console media_jobs is gated with Refuse and the door
// refuses before writing (spec §11 A1), so no row exists and Retire writes
// nothing. A row left from before the flag went on would make the gate
// refuse Retire's write: an error, and the teardown refused, never a
// teardown over a task that could still write.
func (s *Server) mediaStoreRetire(ctx context.Context, acct, app, env string) (refusal string, err error) {
	if env != "" {
		return "", nil
	}
	pending, err := s.mediaJobs().Retire(ctx, mediajobs.Scope{Account: acct, App: app}, s.now())
	if err != nil {
		return "", err
	}
	if pending > 0 {
		return mediaText("media.retire_pending", app), nil
	}
	return "", nil
}

// mediaAccountRetire is mediaStoreRetire for account deletion: every media
// job of the account, whatever its app (pre-flight F2), with the deck's
// account sentence (F23). It takes no lock: the account holds no apps by
// then (deletionRefused), so no store of it is left for a submission or a
// dispatch to use, and a dispatch that raced it holds a row whose task is
// not confirmed stopped, which pending counts.
func (s *Server) mediaAccountRetire(ctx context.Context, acct string) (refusal string, err error) {
	pending, err := s.mediaJobs().Retire(ctx, mediajobs.Scope{Account: acct}, s.now())
	if err != nil {
		return "", err
	}
	if pending > 0 {
		return mediaText("media.retire_pending_account"), nil
	}
	return "", nil
}

// mediaPurgeRetire is the retirement of a purge that tears no store down
// itself: the expiry pass's early purge, the trash sweep and the demo
// purges. They run only once release's guards find no store estate, but a
// store record that is absent (a teardown interrupted after its record
// went) still leaves the app's jobs to retire. It takes the app's own store
// walk lock for the retire alone, after the caller's app lock (the order
// handlePurgeApp takes them in), and answers the deck's refusal while a
// task is still stopping: the caller skips this pass and a later one
// retries. The door refuses a trashed app (apiAccountApp), so no job is
// admitted once the lock is released, and a queued row a submission left
// mid-flight fails store_changed at dispatch, its store record gone.
func (s *Server) mediaPurgeRetire(ctx context.Context, sqid, app string) (refusal string, err error) {
	defer s.storeWalks.lock(sqid, app, "")()
	return s.mediaStoreRetire(ctx, sqid, app, "")
}

// retireReapedMedia retires every media job of an account materialization
// has just reaped (its manifest tombstoned elsewhere), best effort: the
// account is gone already, so there is nothing to refuse, and the tasks
// still stopping are logged. jobs is the console's job table, whose engine
// stops the running tasks; nil (the offline member verb) is a table with no
// engine, which retires the rows and leaves the stops to the running
// console's Track, which stops every retired row's live task.
func retireReapedMedia(ctx context.Context, st *Store, jobs *mediajobs.Jobs, sqid string) {
	if jobs == nil {
		jobs = mediajobs.New(st.db, mediajobs.Deps{Logf: log.Printf})
	}
	pending, err := jobs.Retire(ctx, mediajobs.Scope{Account: sqid}, time.Now())
	switch {
	case err != nil:
		log.Printf("console: reaped account %s: retire its media jobs: %v", sqid, err)
	case pending > 0:
		log.Printf("console: reaped account %s: %d media tasks still stopping", sqid, pending)
	}
}
