package relay

import (
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// newMemStore is the release.Store every test in this package uses: a
// directory store under t.TempDir(), so CAS (Put with an etag) behaves
// exactly as it does against the deployment bucket.
func newMemStore(t *testing.T) release.Store {
	t.Helper()
	return release.NewDirStore(t.TempDir())
}
