package imagehelper

import (
	"strings"
	"testing"
)

func TestPin(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("ab", 32)
	p, ok := pinned("1.0.0", map[string]string{"linux-arm64": sha}, "linux-arm64")
	if !ok {
		t.Fatal("a published helper is not pinned")
	}
	for got, want := range map[string]string{
		p.Engine():    "carlos-image-1.0.0",
		p.URL():       "https://github.com/carlosframework/releases/releases/download/image-helper-v1.0.0/carlos-image-linux-arm64",
		p.ObjectKey(): "bootstrap/router/image-helper-" + sha + "/carlos-image-linux-arm64",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	for name, sums := range map[string]map[string]string{
		"another platform": {"linux-amd64": sha},
		"a short sum":      {"linux-arm64": sha[2:]},
		"capitals":         {"linux-arm64": strings.ToUpper(sha)},
	} {
		if _, ok := pinned("1.0.0", sums, "linux-arm64"); ok {
			t.Errorf("%s is pinned", name)
		}
	}
	for _, v := range []string{"1.0/0", strings.Repeat("1", 60)} {
		if _, ok := pinned(v, map[string]string{"linux-arm64": sha}, "linux-arm64"); ok {
			t.Errorf("version %q is pinned, but is no engine name", v)
		}
	}
	if _, ok := pinned("1.0.0", map[string]string{"darwin-arm64": sha}, "darwin-arm64"); ok || ObjectKey("darwin-arm64", sha) != "" {
		t.Error("a platform with no helper is pinned")
	}
}

func TestAnEmptyPinIsNotPublished(t *testing.T) {
	t.Parallel()
	if _, ok := pinned("", map[string]string{"linux-arm64": strings.Repeat("ab", 32)}, "linux-arm64"); ok {
		t.Error("an empty version is pinned")
	}
	// What this build holds must be all or nothing.
	if (version == "") != (len(All()) == 0) || (version != "" && len(All()) != 2) {
		t.Errorf("version %q pins %d files", version, len(All()))
	}
}
