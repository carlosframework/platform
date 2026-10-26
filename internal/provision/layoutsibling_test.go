package provision

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// registry.LayoutSibling carries a copy of InstanceID, because registry
// cannot import this package. This pins the copy to the original: for a
// short host and a host long enough to be hashed, the flat and nested
// sockets are each other's sibling (#338).
func TestLayoutSiblingIsProvisionsLayout(t *testing.T) {
	for _, host := range []string{"shop.abc.example.com", strings.Repeat("a", MaxInstanceID+1) + ".example.com", strings.Repeat("b", MaxInstanceID), "app"} {
		flat, nested := DefaultSocket(host), NestedSocket(host)
		if got := registry.LayoutSibling(host, flat); got != nested {
			t.Errorf("%s: sibling of flat = %q, want %q", host, got, nested)
		}
		if got := registry.LayoutSibling(host, nested); got != flat {
			t.Errorf("%s: sibling of nested = %q, want %q", host, got, flat)
		}
	}
}
