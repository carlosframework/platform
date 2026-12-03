package hostops

import (
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

type doorShapedStore struct{ release.Store }

func (doorShapedStore) AccountScopedListDirs() bool { return true }

// The record-write wrappers keep the fleet door's ListDirs shape, as they keep
// the bucket's: a wrapped door that lost it would be listed whole again, logs
// and all (#1682).
func TestWrappersKeepTheDoorsListDirsShape(t *testing.T) {
	door := doorShapedStore{release.NewDirStore(t.TempDir())}
	plain := release.NewDirStore(t.TempDir())
	for name, c := range map[string]struct{ door, plain release.Store }{
		"mutationBoundary":       {&mutationBoundary{raw: door}, &mutationBoundary{raw: plain}},
		"conditionalRecordStore": {conditionalRecordStore{raw: door}, conditionalRecordStore{raw: plain}},
	} {
		if !release.HasAccountListDirs(c.door) {
			t.Errorf("%s over the door lost its shape", name)
		}
		if release.HasAccountListDirs(c.plain) {
			t.Errorf("%s over a plain store claims the door's shape", name)
		}
	}
}
