package release

import "testing"

// NotReleaseBuild flags a build that is set but cannot be placed against a
// release floor (#1060). "" and "unknown" are not flagged: nothing was
// reported, which is a different message.
func TestNotReleaseBuild(t *testing.T) {
	for _, tc := range []struct {
		build string
		want  bool
	}{
		{"v0.35.4", false},
		{"0.35.4", false},
		{"v1.0.0", false},
		{"", false},
		{"unknown", false},
		{"ac9ee36", true},
		{"dev", true},
		{"v0.35.4-3-gabc1234", true},
		{"v0.35.4-dirty", true},
		{"v0.35", true},
		{"v00.35.4", true},
	} {
		if got := NotReleaseBuild(tc.build); got != tc.want {
			t.Errorf("NotReleaseBuild(%q) = %v, want %v", tc.build, got, tc.want)
		}
	}
}
