package host

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostbox"
)

// Golden vectors for the two claim-package values the claims-off agent
// uses (claims cleanup R1). The group reference was derived independently:
// "g-" + the first 20 hex digits of
// sha256("carlos-box-ref-v1|123456789012|i-0a61f580df1acfa65").
func TestGroupBoxReferenceGolden(t *testing.T) {
	impls := map[string]func(string, string) string{
		"groupReferenceOf": groupReferenceOf,
		// The claim activation's twin, until claims cleanup deletes hostactors.
		"hostactors.GroupBoxReference": hostactors.GroupBoxReference,
	}
	for name, f := range impls {
		if got := f("123456789012", "i-0a61f580df1acfa65"); got != "g-c48ba25b2d17574d23d9" {
			t.Errorf("%s = %q, want g-c48ba25b2d17574d23d9", name, got)
		}
	}
}

func TestClaimsShutdownLimitGolden(t *testing.T) {
	for name, d := range map[string]time.Duration{"claimsShutdownLimit": claimsShutdownLimit, "hostbox.RequestLimit": hostbox.RequestLimit} {
		if d != 120*time.Second {
			t.Errorf("%s = %v, want 2m0s", name, d)
		}
	}
}
