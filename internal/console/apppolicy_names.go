package console

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
)

// appNameLocks is, per app name, the app's policy lock and a count of the
// times the name stopped naming the app it named (#328, #329; final review
// finding 2). One set per database, shared by every view of the Store.
//
// The policy door, the re-sign pass and a create that clears an earlier
// app's policy hold the name's lock (Server.policyLock). Every path that
// frees a name or moves an app onto one holds it too: PurgeAppRow, MoveApp,
// and the rename door around RenameAppIn and UndoRenameAppIn. Each of them
// counts the change (appNameFreed) before it unlocks. So a policy write that
// read the app's incarnation at its start (AppIncarnationContext) and reads
// the same one again under the lock knows no purge, move or rename freed the
// name in between, and none can until it unlocks.
//
// The count lives in memory: a restart ends every request that read one.
// Claim-mode purges (PurgeClaimAppRow) are fenced by the incarnation's
// app_id and the claim mutation instead, and take no lock here.
type appNameLocks struct {
	mu    sync.Mutex
	names map[appNameKey]*appNameLock
	// waiting is a TEST SEAM (nil in production), set under mu:
	// lockAppNames calls it with each name right before it waits for that
	// name's lock.
	waiting func(accountID int64, app string)
}

type appNameKey struct {
	accountID int64
	app       string
}

type appNameLock struct {
	mu    sync.Mutex
	freed atomic.Uint64
}

func (s *Store) appName(accountID int64, app string) *appNameLock {
	s.names.mu.Lock()
	defer s.names.mu.Unlock()
	if s.names.names == nil {
		s.names.names = map[appNameKey]*appNameLock{}
	}
	k := appNameKey{accountID, app}
	l := s.names.names[k]
	if l == nil {
		l = &appNameLock{}
		s.names.names[k] = l
	}
	return l
}

// AppPolicyLock is the app's policy lock (see appNameLocks).
func (s *Store) AppPolicyLock(accountID int64, app string) *sync.Mutex {
	return &s.appName(accountID, app).mu
}

// setAppNameWaiting installs the TEST SEAM on appNameLocks.waiting.
func (s *Store) setAppNameWaiting(f func(accountID int64, app string)) {
	s.names.mu.Lock()
	defer s.names.mu.Unlock()
	s.names.waiting = f
}

// lockAppNames takes the policy locks of every name, in one order (account,
// then name) so two callers never wait on each other, and returns the
// unlock. A name listed twice is locked once.
func (s *Store) lockAppNames(names ...appNameKey) (unlock func()) {
	names = slices.Clone(names)
	slices.SortFunc(names, func(a, b appNameKey) int {
		return cmp.Or(cmp.Compare(a.accountID, b.accountID), cmp.Compare(a.app, b.app))
	})
	names = slices.Compact(names)
	s.names.mu.Lock()
	waiting := s.names.waiting
	s.names.mu.Unlock()
	locked := make([]*sync.Mutex, 0, len(names))
	for _, n := range names {
		if waiting != nil {
			waiting(n.accountID, n.app)
		}
		mu := s.AppPolicyLock(n.accountID, n.app)
		mu.Lock()
		locked = append(locked, mu)
	}
	return func() {
		for i := len(locked) - 1; i >= 0; i-- {
			locked[i].Unlock()
		}
	}
}

// appNameFreed counts that the name stopped naming its app. The caller holds
// the name's lock and has committed the change.
func (s *Store) appNameFreed(accountID int64, app string) {
	s.appName(accountID, app).freed.Add(1)
}

// AppIncarnation identifies one live app under its name: the row's
// created_at and the name's freed count read before it. Two reads are equal
// only if no purge, move or rename freed the name between them.
type AppIncarnation struct {
	createdAt int64
	freed     uint64
}

// AppIncarnationContext is the live app under the name now; ok is false when
// the account holds no live app of that name (none, or only a trashed one).
// The freed count is read first, so a change between the two reads makes the
// answer differ from any later one.
func (s *Store) AppIncarnationContext(ctx context.Context, accountID int64, app string) (inc AppIncarnation, ok bool, err error) {
	inc.freed = s.appName(accountID, app).freed.Load()
	err = s.db.QueryRowContext(ctx, `SELECT created_at FROM apps WHERE account_id = ? AND app = ? AND deleted_at = 0`,
		accountID, app).Scan(&inc.createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AppIncarnation{}, false, nil
	}
	if err != nil {
		return AppIncarnation{}, false, err
	}
	return inc, true, nil
}

// HasAppPolicyRevisionContext reports whether the table holds a revision row
// for the name: some app of that name has had a policy recorded here.
func (s *Store) HasAppPolicyRevisionContext(ctx context.Context, accountID int64, app string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_policy_revisions WHERE account_id = ? AND app = ?`,
		accountID, app).Scan(&n)
	return n > 0, err
}
