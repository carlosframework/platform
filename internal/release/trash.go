package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// AppTombstone is the wire shape at apps/<sqid>/<app>/deleted.json — the
// trash marker. Its PRESENCE means the app is in the Trash: consumers drop
// its routes and hide it; the 30-day clock (DeletedAt + TrashCooloff) runs
// bucket-side. There is no box-side memory to ratchet: restore deletes the
// marker outright, so a marker that exists IS the current state.
//
// ADDITIVE by design: nothing written before this type changes shape, and a
// consumer that has never heard of deleted.json keeps serving the app until
// it is upgraded — visible and harmless, per the wire-additive rule.
type AppTombstone struct {
	Schema    int       `json:"schema"`
	Account   string    `json:"account"`
	App       string    `json:"app"`
	DeletedAt time.Time `json:"deleted_at"`
	Actor     string    `json:"actor"`
}

// TrashCooloff is how long a trashed app stays restorable before the
// auto-purge pass may destroy it. A constant, deliberately: a deployment
// that wants a different number edits it here.
const TrashCooloff = 30 * 24 * time.Hour

// AppTombstoneKey is where an app's trash marker lives in the bucket.
func AppTombstoneKey(acct, app string) string {
	return "apps/" + acct + "/" + app + "/deleted.json"
}

// TrashApp writes the trash marker, create-only. Trashing an app that is
// already in the trash is a no-op that does NOT move the cooloff clock or
// rewrite the actor — the first trash is the one on record.
func TrashApp(ctx context.Context, s Store, acct, app, actor string, now time.Time) error {
	body, err := json.Marshal(AppTombstone{
		Schema: 1, Account: acct, App: app, DeletedAt: now.UTC(), Actor: actor,
	})
	if err != nil {
		return err
	}
	if _, err := s.Put(ctx, AppTombstoneKey(acct, app), body, ""); err != nil {
		if errors.Is(err, ErrCASConflict) {
			return nil // already trashed; the existing marker stands
		}
		return fmt.Errorf("release: write trash marker for %s/%s: %w", acct, app, err)
	}
	return nil
}

// ReadAppTombstone reads and VALIDATES the marker. (nil, nil) when absent.
// Anything else short of a well-formed marker whose body agrees with its
// path and carries a real timestamp is an ERROR — a caller about to destroy
// or hide an app must never act on a marker it cannot fully believe.
func ReadAppTombstone(ctx context.Context, s Store, acct, app string) (*AppTombstone, error) {
	body, _, err := s.Get(ctx, AppTombstoneKey(acct, app))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("release: read trash marker for %s/%s: %w", acct, app, err)
	}
	var t AppTombstone
	if err := json.Unmarshal(body, &t); err != nil {
		return nil, fmt.Errorf("release: malformed trash marker for %s/%s: %w", acct, app, err)
	}
	if t.Account != acct || t.App != app {
		return nil, fmt.Errorf("release: trash marker at %s claims %s/%s — path and body disagree",
			AppTombstoneKey(acct, app), t.Account, t.App)
	}
	if t.DeletedAt.IsZero() {
		return nil, fmt.Errorf("release: trash marker for %s/%s has no deleted_at", acct, app)
	}
	return &t, nil
}

// RestoreApp deletes the marker. Store.Delete is idempotent by contract, so
// restoring an app that is not in the trash is a no-op, not an error.
func RestoreApp(ctx context.Context, s Store, acct, app string) error {
	return s.Delete(ctx, AppTombstoneKey(acct, app))
}
