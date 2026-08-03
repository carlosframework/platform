package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"github.com/carlosframework/platform/internal/release"
)

func ReadManifest(ctx context.Context, st release.Store, sqid, app string) (Manifest, error) {
	b, _, err := st.Get(ctx, ManifestKey(sqid, app))
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// WriteManifest is read-etag-then-Put with one retry on a lost race —
// the manifest is small owner-intent state where last-writer-wins is
// correct (the putOverwrite pattern, internal/status/fleet.go).
func WriteManifest(ctx context.Context, st release.Store, sqid, app string, m Manifest) error {
	m.Schema = Schema
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	key := ManifestKey(sqid, app)
	for attempt := 0; ; attempt++ {
		_, etag, err := st.Get(ctx, key)
		ifMatch := etag
		if errors.Is(err, os.ErrNotExist) {
			ifMatch = ""
		} else if err != nil {
			return err
		}
		_, err = st.Put(ctx, key, body, ifMatch)
		if err == nil {
			return nil
		}
		if !errors.Is(err, release.ErrCASConflict) || attempt >= 1 {
			return err
		}
	}
}
