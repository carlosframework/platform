package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/version"
)

// The hostname history at carlos accounts migrate (nearest-region
// never-reuse spec §2 and §4, plan Task 10; Paul's ruling on #404). The verb
// copies an app's objects under another account, and it never creates a
// data-kind record (an instance that is not static or service, or any
// sidecar), in any mode: a copy is a create the console's admission never
// sees, and a re-run after the destination was deleted would bring a
// deleted hostname back over its old data. No legacy app with data is left
// to move. An identical destination is already copied, a different one is
// the verb's own refusal; static sites, services and every other object
// copy as before. A carlos below the history's floor refuses before
// writing anything.

// msgMigrateHoldsData is S6: a data-kind record the verb will not create.
func msgMigrateHoldsData(name string) string {
	return name + ": not migrated. carlos accounts migrate doesn't move an instance that holds data."
}

// msgMigrateFloorNoRelease is B11: a floor that names a commit and no
// release, which no build but that commit's own can show it is above.
func msgMigrateFloorNoRelease(floor string) string {
	return "the hostname history's floor, " + floor + ", names a commit and not a release, so this carlos can't tell whether it is at or above it. " +
		"give the floor a release with console hosts-used raise-floor, then run this again."
}

// checkMigrationFloor reads the history's floor and refuses a build below
// it (B10). A build is at or above it when both are release tags and this
// one is not older, or when it is the floor's own commit; anything else (a
// dev build, a bare commit) cannot show it is, and refuses. A binary has no
// git history, so against a floor that names only a commit every other
// build refuses, and is told to give the floor a release (B11; design
// 2026-11-05-hosts-floor-names-a-release) rather than to update.
func checkMigrationFloor(ctx context.Context, store release.Store, build, commit string) error {
	floor, _, err := provision.ReadHostsFloor(ctx, store)
	if err != nil {
		return fmt.Errorf("accounts migrate: read the hostname history's floor: %w", err)
	}
	if floor == nil || buildMeetsFloor(*floor, build, commit) {
		return nil
	}
	if !releaseBuild(floor.Version) {
		return errors.New(msgMigrateFloorNoRelease(floor.Version))
	}
	return errors.New("this carlos is older than the hostname history's floor, " + floor.Version + ". update carlos, then run it again.")
}

func buildMeetsFloor(floor provision.HostsFloor, build, commit string) bool {
	if floor.Commit != "" && commit == floor.Commit {
		return true
	}
	return releaseBuild(build) && releaseBuild(floor.Version) && !newerVersion(floor.Version, build)
}

// checkMigrationFloorNow is checkMigrationFloor for this build.
func checkMigrationFloorNow(ctx context.Context, store release.Store) error {
	return checkMigrationFloor(ctx, store, version.Build, version.Revision())
}

// migrationRecordHost is a record key's hostname and whether the record is a
// data kind: an instance record unless its body decodes to static or
// service, and every sidecar (its host is in the body). ok is false for a
// sidecar body with no readable host.
func migrationRecordHost(key string, body []byte) (host string, data, ok bool) {
	segs := strings.Split(key, "/")
	var b struct {
		Kind string `json:"kind"`
		Host string `json:"host"`
	}
	derr := json.Unmarshal(body, &b)
	if segs[3] == "sidecars" {
		if derr != nil || !provision.ValidHostShape(b.Host) {
			return "", true, false
		}
		return b.Host, true, true
	}
	host = strings.TrimSuffix(segs[4], ".json")
	if derr == nil && (b.Kind == "static" || b.Kind == "service") {
		return host, false, true
	}
	return host, true, true
}

// errAlreadyCopied is a data-kind record whose identical copy is already at
// its destination: nothing is written.
var errAlreadyCopied = errors.New("already copied")

// beforeRecord is the check before an object is copied to key. Objects that
// are not records, and exempt kinds, pass. A data-kind record is never
// written: an absent destination is S6, an identical one is
// errAlreadyCopied, and a different one is the verb's own refusal, which
// also writes nothing.
func beforeRecord(ctx context.Context, store release.Store, key string, body []byte) error {
	if !provision.IsRecordKey(key) {
		return nil
	}
	host, data, ok := migrationRecordHost(key, body)
	if !data {
		return nil
	}
	cur, _, err := store.Get(ctx, key)
	switch {
	case errors.Is(err, os.ErrNotExist):
		name := host
		if !ok {
			name = key
		}
		return errors.New(msgMigrateHoldsData(name))
	case err != nil:
		return err
	case string(cur) == string(body):
		return errAlreadyCopied
	}
	return fmt.Errorf("accounts migrate: %s already exists with different content — refusing to\n"+
		"overwrite it. Nothing has been deleted; work out which of the two is the real one before going further.", key)
}

// refuseDataRecords is beforeRecord over the whole plan, before the verb
// writes anything (a dry run included): a plan with a data-kind record it
// would have to create refuses outright, rather than stopping half way.
func refuseDataRecords(ctx context.Context, store release.Store, plan []copyOp) error {
	for _, c := range plan {
		if c.pointer || !provision.IsRecordKey(c.to) {
			continue
		}
		body, _, err := store.Get(ctx, c.from)
		if err != nil {
			return fmt.Errorf("accounts migrate: read %s: %w", c.from, err)
		}
		if err := beforeRecord(ctx, store, c.to, body); err != nil && !errors.Is(err, errAlreadyCopied) {
			return err
		}
	}
	return nil
}

// copyMigrationRecord is the verb's step for one non-pointer object: the
// check (beforeRecord), then the create-only copy. copied is false for an object
// already at its destination with the same bytes.
func copyMigrationRecord(ctx context.Context, store release.Store, key string, body []byte) (copied bool, err error) {
	if err := beforeRecord(ctx, store, key, body); errors.Is(err, errAlreadyCopied) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if _, err := putMigrationObject(ctx, store, key, body); err != nil {
		cur, _, gerr := store.Get(ctx, key)
		if gerr != nil {
			return false, fmt.Errorf("accounts migrate: write %s: %w", key, err)
		}
		if string(cur) != string(body) {
			return false, fmt.Errorf("accounts migrate: %s already exists with different content — refusing to\n"+
				"overwrite an immutable release object. Nothing has been deleted; work out which\n"+
				"of the two is the real one before going further.", key)
		}
		return false, nil
	}
	return true, nil
}
