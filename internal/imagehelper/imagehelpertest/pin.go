package imagehelpertest

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"runtime"
	"testing"
)

// Pinned is a published helper file as a build pins it: its platform
// (linux-amd64 or linux-arm64), its sha256 and the engine it must name
// (imagehelper.Pin.Engine). imagehelper's own tests use this package, so it
// takes the pins as values rather than importing them.
type Pinned struct{ Platform, SHA256, Engine string }

// devEnv lets a build of one's own stand in for a platform's published file:
// a change to the helper's source is tested before it is pinned.
const devEnv = "CARLOS_IMAGE_HELPER_DEV"

// PinnedMismatch is why a file for platform whose sha256 is sum, naming
// engine, is not what pins publish for it, or "" when it is. A platform no
// pin names takes any file; that is every platform until the first helper
// is published. Once one is, the file under test must be the published one,
// naming the pin's engine, unless dev says it is a build of one's own.
func PinnedMismatch(platform, sum, engine string, pins []Pinned, dev bool) string {
	for _, p := range pins {
		if p.Platform != platform {
			continue
		}
		switch {
		case p.SHA256 == sum && p.Engine != engine:
			return "the published " + platform + " helper " + sum + " names " + engine + ", and its pin " + p.Engine + ": no box would arm on it"
		case p.SHA256 != sum && !dev:
			return "the helper under test, " + sum + ", is not the published " + platform + " file " + p.SHA256 + "; set " + devEnv + "=1 to test a build of your own"
		}
		return ""
	}
	return ""
}

// CheckPinned fails t when the helper at path is not what pins publish for
// this platform (PinnedMismatch), and says so when it stands in for one.
func CheckPinned(t testing.TB, path, engine string, pins []Pinned) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(b)
	sum, platform, dev := hex.EncodeToString(h[:]), runtime.GOOS+"-"+runtime.GOARCH, os.Getenv(devEnv) == "1"
	if why := PinnedMismatch(platform, sum, engine, pins, dev); why != "" {
		t.Fatal(why)
	}
	for _, p := range pins {
		if p.Platform == platform && p.SHA256 != sum {
			t.Logf("%s=1: testing %s in place of the published %s helper %s", devEnv, sum, platform, p.SHA256)
		}
	}
}
