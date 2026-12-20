// Package imagehelper is carlos's side of the image helper, the optional
// program in image-helper/ that resizes images (edge image resize spec §8):
// the pin a box fetches and trusts it by. Its tests run the program itself.
package imagehelper

import "github.com/carlosframework/platform/internal/imagewire"

// The helper this build of carlos runs: its version and each file's sha256.
// The version is empty until a helper is published, and then no box resizes.
// The three change together, in the commit that publishes a helper.
const (
	version          = "1.0.0"
	sha256LinuxAMD64 = "c5b21ba0f8ab72505b0739bc7753548a2225635f87fc21d54632c2e89dbb83fc"
	sha256LinuxARM64 = "dc472eddebd49836198683dc802981b8d978d77528d1c8be8c49f12fd27db49f"
)

// Pin is the published helper for one platform.
type Pin struct {
	Version  string
	Platform string // linux-amd64 or linux-arm64
	SHA256   string
}

// For is the pinned helper for platform, and false when there is none: no
// helper is published, or the platform has no helper.
func For(platform string) (Pin, bool) {
	return pinned(version, map[string]string{"linux-amd64": sha256LinuxAMD64, "linux-arm64": sha256LinuxARM64}, platform)
}

// All is the pinned helper for every platform, none when none is published.
func All() []Pin {
	var pins []Pin
	for _, platform := range []string{"linux-amd64", "linux-arm64"} {
		if p, ok := For(platform); ok {
			pins = append(pins, p)
		}
	}
	return pins
}

// pinned is For over given values, so tests can pin what is not published.
func pinned(version string, sums map[string]string, platform string) (Pin, bool) {
	p := Pin{Version: version, Platform: platform, SHA256: sums[platform]}
	if version == "" || !imagewire.ValidEngine(p.Engine()) || AssetName(platform) == "" || !isSHA256(p.SHA256) {
		return Pin{}, false
	}
	return p, true
}

// AssetName is the helper's file name in a release, for platform, and ""
// for a platform with no helper.
func AssetName(platform string) string {
	if platform != "linux-amd64" && platform != "linux-arm64" {
		return ""
	}
	return "carlos-image-" + platform
}

// Engine is the name the helper gives itself, which the edge stores
// pictures under.
func (p Pin) Engine() string { return "carlos-image-" + p.Version }

// URL is where the helper is published.
func (p Pin) URL() string {
	return "https://github.com/carlosframework/releases/releases/download/image-helper-v" + p.Version + "/" + AssetName(p.Platform)
}

// ObjectKey is where a deployment's bucket keeps the helper, by its sha256,
// so a box fetches exactly the file it trusts.
func (p Pin) ObjectKey() string { return ObjectKey(p.Platform, p.SHA256) }

// ObjectKey is the bucket key of the helper file for platform with sha256
// sha, and "" when either is not one.
func ObjectKey(platform, sha string) string {
	if AssetName(platform) == "" || !isSHA256(sha) {
		return ""
	}
	return "bootstrap/router/image-helper-" + sha + "/" + AssetName(platform)
}

func isSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
