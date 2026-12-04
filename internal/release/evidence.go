package release

import (
	"context"
	"errors"
	"os"
	"strings"
)

// evidencePageSize is one ListObjectsV2 page.
const evidencePageSize = 1000

// IsTrashMarkerKey reports whether key is some app's trash marker,
// apps/<sqid>/<app>/deleted.json exactly.
func IsTrashMarkerKey(key string) bool {
	parts := strings.SplitN(key, "/", 4)
	return len(parts) == 4 && parts[0] == "apps" && key == AppTombstoneKey(parts[1], parts[2])
}

// ListEvidence is the empty-bucket tripwire (temporary static sites spec §2)
// as a probe: does prefix hold at least one key that is not a trash marker?
// Markers do not count: they are the one thing the expiry pass writes into a
// bucket that holds nothing else, so a wrong, empty bucket would otherwise
// vouch for itself with the pass's own markers.
//
// With a bounded listing it reads up to 1,000 keys a request and stops at
// the first key that is not a marker, so a bucket with live apps costs one
// request. A short page is not the end: one ListObjectsV2 may return fewer
// than MaxKeys while more remain, and ListPage carries no truncation flag, so
// only a page with no keys ends the walk. A bucket of nothing but markers is
// walked to the end, plus that one empty request, and still reads "no
// evidence" (S3 polling part 5 spec §3.1). Without a bounded listing it lists
// the prefix whole. A listing error returns listed and evidence false, with
// the store's error.
func ListEvidence(ctx context.Context, s Store, prefix string) (listed, evidence bool, err error) {
	pl, ok := s.(PageLister)
	if !ok {
		keys, err := s.List(ctx, prefix)
		if err != nil {
			return false, false, err
		}
		for _, k := range keys {
			if !IsTrashMarkerKey(k) {
				return true, true, nil
			}
		}
		return true, false, nil
	}
	after := ""
	for {
		keys, err := pl.ListPage(ctx, prefix, after, evidencePageSize)
		if err != nil {
			return false, false, err
		}
		if len(keys) == 0 {
			return true, false, nil
		}
		for _, k := range keys {
			if !IsTrashMarkerKey(k) {
				return true, true, nil
			}
		}
		after = keys[len(keys)-1]
	}
}

// AppTombstoneExists reports whether acct/app's trash marker exists, with
// one GET whose body is not parsed: a malformed marker counts as present,
// exactly as a listing sees it. Callers that act on the marker's contents
// read it with ReadAppTombstone instead.
func AppTombstoneExists(ctx context.Context, s Store, acct, app string) (bool, error) {
	_, _, err := s.Get(ctx, AppTombstoneKey(acct, app))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}
