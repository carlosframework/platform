package ops

import (
	"testing"

	"github.com/carlosframework/platform/internal/dbreads"
	"github.com/carlosframework/platform/internal/plaincopy"
)

// plaincopy.Identity cannot be dbreads.Identity (an import cycle through
// dbverify), so the drill converts. This conversion compiles only while the
// two have the same fields in the same order.
var _ = dbreads.Identity(plaincopy.Identity{})

func TestPlainCopyIdentityConverts(t *testing.T) {
	got := dbreads.Identity(plaincopy.Identity{Account: "bab", App: "shop", Host: "a.example.com", Region: "ie", Incarnation: "inc1"})
	want := dbreads.Identity{Account: "bab", App: "shop", Host: "a.example.com", Region: "ie", Incarnation: "inc1"}
	if got != want {
		t.Errorf("converted to %+v, want %+v", got, want)
	}
}
