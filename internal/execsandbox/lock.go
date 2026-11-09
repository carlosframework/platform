package execsandbox

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
)

//go:embed runsc.lock.json
var runscLock []byte

type RunscLock struct {
	Release   string              `json:"release"`
	Platforms map[string]RunscPin `json:"platforms"`
}

type RunscPin struct {
	TarballURL    string      `json:"tarball_url"`
	TarballSHA512 string      `json:"tarball_sha512"`
	SHA256        string      `json:"sha256"`
	Files         []RunscFile `json:"files"`
}

type RunscFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

var runscMembers = [...]struct{ path, asset string }{
	{"gvisor-bin/gvisor-proc-umounter", "gvisor-proc-umounter"},
	{"gvisor-bin/gvisor-sentry-prewarmer", "gvisor-sentry-prewarmer"},
	{"gvisor-bin/gvisor_sentry", "gvisor-sentry"},
	{"gvisor-bin/runsc-fd-parking", "runsc-fd-parking"},
	{"runsc", "runsc"},
}

// SetID binds every executable to the canonical path-sorted manifest.
// An incomplete, unsorted or inconsistent pin has no usable identity.
func (p RunscPin) SetID() string {
	if len(p.Files) != len(runscMembers) || !lowerHex(p.SHA256, 64) {
		return ""
	}
	h := sha256.New()
	for i, f := range p.Files {
		if f.Path != runscMembers[i].path || !lowerHex(f.SHA256, 64) || f.Path == "runsc" && f.SHA256 != p.SHA256 {
			return ""
		}
		fmt.Fprintf(h, "%s  %s\n", f.SHA256, f.Path)
	}
	return hex.EncodeToString(h.Sum(nil))
}

var releaseName = regexp.MustCompile(`^release-[0-9]{8}\.[0-9]+$`)

func LoadRunscLock() (RunscLock, error) { return parseRunscLock(runscLock) }

func parseRunscLock(raw []byte) (RunscLock, error) {
	var lock RunscLock
	fail := func() (RunscLock, error) { return RunscLock{}, fmt.Errorf("%w: invalid embedded lock", ErrRunsc) }
	tokens := json.NewDecoder(bytes.NewReader(raw))
	if uniqueJSON(tokens, 0) != nil {
		return fail()
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&lock) != nil || d.Decode(new(any)) != io.EOF || !releaseName.MatchString(lock.Release) || len(lock.Platforms) != 2 {
		return fail()
	}
	for platform, arch := range map[string]string{"linux-arm64": "aarch64", "linux-amd64": "x86_64"} {
		pin, ok := lock.Platforms[platform]
		want := "https://storage.googleapis.com/gvisor/releases/release/" + strings.TrimPrefix(lock.Release, "release-") + "/" + arch + "/gvisor.tar.zstd"
		if !ok || pin.TarballURL != want || !lowerHex(pin.TarballSHA512, 128) || pin.SetID() == "" {
			return fail()
		}
	}
	return lock, nil
}

// Reject repeated keys and case aliases that encoding/json otherwise accepts.
func uniqueJSON(d *json.Decoder, depth int) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	if depth == 3 {
		if delim != '[' {
			return ErrRunsc
		}
		for d.More() {
			if err := uniqueJSON(d, depth+1); err != nil {
				return err
			}
		}
		_, err := d.Token()
		return err
	}
	if delim != '{' || depth > 4 {
		return ErrRunsc
	}
	allowed := []map[string]bool{
		{"release": true, "platforms": true},
		{"linux-arm64": true, "linux-amd64": true},
		{"tarball_url": true, "tarball_sha512": true, "sha256": true, "files": true},
		nil,
		{"path": true, "sha256": true},
	}[depth]
	seen := map[string]bool{}
	for d.More() {
		if delim == '{' {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] || !allowed[name] {
				return ErrRunsc
			}
			seen[name] = true
		}
		if err := uniqueJSON(d, depth+1); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

func lowerHex(value string, size int) bool {
	if len(value) != size {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func RunscFor(platform string) (RunscPin, error) {
	lock, err := LoadRunscLock()
	if err != nil {
		return RunscPin{}, err
	}
	pin, ok := lock.Platforms[platform]
	if !ok {
		return RunscPin{}, ErrUnsupported
	}
	return pin, nil
}

func RunscPath(pin RunscPin) string {
	dir := RunscDir(pin)
	if dir == "" {
		return ""
	}
	return dir + "/runsc"
}

func RunscDir(pin RunscPin) string {
	id := pin.SetID()
	if id == "" {
		return ""
	}
	return "/opt/carlos/runsc/" + id
}

func RunscObjectKey(platform string, pin RunscPin, member string) string {
	id := pin.SetID()
	asset := RunscMemberAssetName(platform, member)
	if asset == "" || id == "" {
		return ""
	}
	return "bootstrap/router/runsc-" + id + "/" + asset
}

func RunscMemberAssetName(platform, member string) string {
	if platform != "linux-arm64" && platform != "linux-amd64" {
		return ""
	}
	for _, f := range runscMembers {
		if member == f.path {
			return f.asset + "-" + platform
		}
	}
	return ""
}
