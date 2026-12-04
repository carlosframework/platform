package release

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// TemporaryAppPrefix is the reserved namespace every temporary app lives in
// (temporary static sites spec, ruling 7). Nothing permanent may be CREATED
// under it; an app made permanent with `carlos apps keep` keeps its name.
// The reservation is what makes "brand new" provable: no permanent app, row
// or route can hold a tmp- name, so a temporary app's expiry can only drop
// routes a temporary app created (spec §3).
const TemporaryAppPrefix = "tmp-"

// IsTemporaryName reports whether app is in the reserved namespace. It says
// nothing about whether the app IS temporary: a kept app keeps its tmp- name,
// and only the console's row knows.
func IsTemporaryName(app string) bool { return strings.HasPrefix(app, TemporaryAppPrefix) }

// TemporaryCooloff is how long a trashed temporary app stays restorable
// before the console purges it (spec ruling 2). The box's own 30-day
// TrashCooloff still applies to every app as the backstop.
const TemporaryCooloff = 72 * time.Hour

// ErrTrashClockMismatch is PurgeAppIfTrashedAt's refusal: the app is in the
// Trash, but not the trash the purge decision was made about.
var ErrTrashClockMismatch = errors.New("release: the trash marker is not the one the purge was decided for")

// PurgeAppIfTrashedAt is PurgeApp with one more precondition: the current
// marker's DeletedAt, truncated to whole seconds, equals wantDeletedAt (the
// console row's purge_for). A restore followed by a keep and a fresh trash
// writes a marker with a new clock, so a decision taken about the old trash
// can no longer fire (spec §5, astra 4).
//
// The check runs on the SAME tombstone read PurgeApp's own preconditions use
// (purgeReady), so there is no second read and no window between two. Every
// other guard (production flag, object-store estate) applies unchanged.
func PurgeAppIfTrashedAt(ctx context.Context, s Store, pub ed25519.PublicKey, acct, app string, wantDeletedAt, now time.Time) error {
	return purgeApp(ctx, s, pub, acct, app, func(t *AppTombstone) error {
		if t.DeletedAt.Unix() != wantDeletedAt.Unix() {
			return fmt.Errorf("release: %s/%s was trashed at %s, not %s: %w", acct, app,
				t.DeletedAt.UTC().Format(time.RFC3339), wantDeletedAt.UTC().Format(time.RFC3339), ErrTrashClockMismatch)
		}
		return nil
	}, nil)
}

// TrashedApp is one app ExpiredTrashApps found.
type TrashedApp struct {
	Account, App string
	DeletedAt    time.Time
}

// ExpiredTrashApps lists every app whose valid trash marker is older than
// TrashCooloff at now: the store-driven half of the trash sweep, which the
// console's expiry pass owns on a claims-off deployment now that boxes purge
// nothing (self-serve moves plan 1, Task 4). It reads the apps/ listing and
// each marker; a marker that will not validate is logged and skipped, never
// acted on. The list is a hint: the purge re-reads the marker under the app
// lock before it acts.
func ExpiredTrashApps(ctx context.Context, s Store, now time.Time) ([]TrashedApp, error) {
	keys, err := s.List(ctx, "apps/")
	if err != nil {
		return nil, err
	}
	var out []TrashedApp
	for _, key := range keys {
		parts := strings.Split(key, "/")
		if len(parts) != 4 || parts[0] != "apps" || key != AppTombstoneKey(parts[1], parts[2]) {
			continue
		}
		tomb, err := ReadAppTombstone(ctx, s, parts[1], parts[2])
		if a, ok := expiredFromMarker(parts[1], parts[2], tomb, err, now); ok {
			out = append(out, a)
		}
	}
	return out, nil
}

// ExpiredTrashAppsByDirs is ExpiredTrashApps by directory: ListDirs("apps/"),
// then ListDirs("apps/<a>/") for each account, and each app's marker, with
// the same validation, logging and TrashCooloff filter. The console runs it
// over its record view's snapshot store, where every one of those reads is
// answered from the snapshot with no request (s3-polling-5 spec §3.4).
//
// The record view helpers warn that the snapshot's ListDirs names only apps
// with record-family state, so it must never reach an app enumerator
// (console/recordview.go). This enumerator is the exception that warning
// allows: it looks only for apps with a trash marker, the marker is part of
// the record family the view reads for every app, and an app holding one is
// never dropped from it, so every app with a marker is in the snapshot. A
// stale snapshot can still nominate an app whose marker is gone or miss a
// new one; the purge re-reads the marker live under the app lock, which
// decides, and a missed marker waits for the next refresh.
func ExpiredTrashAppsByDirs(ctx context.Context, s Store, now time.Time) ([]TrashedApp, error) {
	accts, err := s.ListDirs(ctx, "apps/")
	if err != nil {
		return nil, err
	}
	var out []TrashedApp
	for _, ad := range accts {
		acct, ok := dirChild("apps/", ad)
		if !ok {
			continue
		}
		apps, err := s.ListDirs(ctx, ad)
		if err != nil {
			return nil, err
		}
		for _, d := range apps {
			app, ok := dirChild(ad, d)
			if !ok {
				continue
			}
			tomb, err := ReadAppTombstone(ctx, s, acct, app)
			if a, ok := expiredFromMarker(acct, app, tomb, err, now); ok {
				out = append(out, a)
			}
		}
	}
	return out, nil
}

// dirChild is the one directory name ListDirs(parent) answered as dir.
func dirChild(parent, dir string) (string, bool) {
	name, ok := strings.CutPrefix(dir, parent)
	if !ok {
		return "", false
	}
	name, ok = strings.CutSuffix(name, "/")
	return name, ok && name != "" && !strings.Contains(name, "/")
}

// expiredFromMarker is both enumerators' filter for one app's marker read
// (ReadAppTombstone's result): an app is nominated when its marker reads
// valid and is past TrashCooloff at now. A marker that will not validate is
// logged and skipped, never acted on; an absent one is skipped.
func expiredFromMarker(acct, app string, tomb *AppTombstone, err error, now time.Time) (TrashedApp, bool) {
	if err != nil {
		log.Printf("release: the trash sweep skips %s: %v", AppTombstoneKey(acct, app), err)
		return TrashedApp{}, false
	}
	if tomb == nil || now.Sub(tomb.DeletedAt) < TrashCooloff {
		return TrashedApp{}, false
	}
	return TrashedApp{Account: acct, App: app, DeletedAt: tomb.DeletedAt}, true
}
