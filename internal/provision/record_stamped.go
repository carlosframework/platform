package provision

import (
	"context"
	"fmt"
	"os"

	"github.com/carlosframework/platform/internal/release"
)

// GetRecordStamped is GetRecord with the record's stamp from the same read
// (release.GetStamped: the ETag, and on a versioned bucket the version id
// and last-modified time). A reader that brackets its work between two
// reads of a record compares the stamps: a write between them shows even
// when it left the bytes as they were, such as a legacy move there and
// back (member backups 2a, the restore drill's bracket). It refuses what
// GetRecord refuses: a body disagreeing with its path, a retired record.
func GetRecordStamped(ctx context.Context, s release.Store, acct, app, host string) (*Record, release.ObjectStamp, error) {
	raw, st, err := release.GetStamped(ctx, s, RecordKey(acct, app, host))
	if err != nil {
		return nil, release.ObjectStamp{}, err
	}
	rec, err := decodeRecordAt(raw, acct, app, host)
	if err != nil {
		return nil, release.ObjectStamp{}, err
	}
	if rec.Retired {
		return nil, release.ObjectStamp{}, fmt.Errorf("provision: record %s/%s/%s: retired: %w", acct, app, host, os.ErrNotExist)
	}
	return rec, st, nil
}

// GetSidecarRecordStamped is GetSidecarRecord with the record's stamp from
// the same read, as GetRecordStamped.
func GetSidecarRecordStamped(ctx context.Context, s release.Store, acct, app, name string) (*SidecarRecord, release.ObjectStamp, error) {
	raw, st, err := release.GetStamped(ctx, s, SidecarRecordKey(acct, app, name))
	if err != nil {
		return nil, release.ObjectStamp{}, err
	}
	rec, err := decodeSidecarAt(raw, acct, app, name)
	if err != nil {
		return nil, release.ObjectStamp{}, err
	}
	return rec, st, nil
}
