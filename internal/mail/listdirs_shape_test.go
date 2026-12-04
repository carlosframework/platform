package mail

import (
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

type doorShapedStore struct{ release.Store }

func (doorShapedStore) AccountScopedListDirs() bool { return true }

// ClaimMailStore keeps the fleet door's ListDirs shape, as it keeps the
// bucket's (#1682).
func TestClaimMailStoreKeepsTheDoorsListDirsShape(t *testing.T) {
	if !release.HasAccountListDirs(ClaimMailStore{data: doorShapedStore{release.NewDirStore(t.TempDir())}}) {
		t.Error("over the door it lost the shape")
	}
	if release.HasAccountListDirs(ClaimMailStore{data: release.NewDirStore(t.TempDir())}) {
		t.Error("over a plain store it claims the door's shape")
	}
}
