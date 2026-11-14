package console

import (
	"fmt"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The startup warning's decision (#1060, SR-6-C05): a console whose build is
// set but is not a release version says so once at start, since every
// floor stays off for it. A release build, or one never set, says nothing.
func TestNotReleaseBuildWarning(t *testing.T) {
	for _, tc := range []struct {
		build string
		warn  bool
	}{
		{release.FleetRecordLabelFloor, false},
		{"v0.35.4", false},
		{"unknown", false},
		{"ac9ee36", true},
		{"v0.35.4-3-gabc1234", true},
	} {
		s := &Server{consoleBuild: tc.build}
		msg, ok := s.NotReleaseBuildWarning()
		if ok != tc.warn {
			t.Errorf("%q: warn = %v, want %v", tc.build, ok, tc.warn)
			continue
		}
		want := ""
		if tc.warn {
			want = fmt.Sprintf("console: build %s is not a release version. features that need a minimum release stay off. run a release build", tc.build)
		}
		if msg != want {
			t.Errorf("%q: message %q, want %q", tc.build, msg, want)
		}
	}
}
