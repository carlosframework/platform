// Package managedboot holds what a console-launched managed box boots from:
// the inputs frozen at launch, the cloud-init renderer and the boot
// breadcrumbs. It is provider-neutral and imports nothing from the console,
// so the root binary can read the same types the console writes.
package managedboot

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// FormatV1 selects cloudinit_v1.sh.tmpl. A later template is a new format;
// a box frozen at v1 keeps rendering v1 for every retry of its launch.
const FormatV1 = 1

// MaxUserDataBytes bounds the rendered script, well under the provider's
// 16,384-byte limit.
const MaxUserDataBytes = 12288

// SeedArtifactPlatform is the only platform a managed box runs.
const SeedArtifactPlatform = "linux-arm64"

const (
	// BootDir is root-owned 0700 on the box's root disk.
	BootDir = "/var/lib/carlos-managed-boot"
	// BootInputPath is the full LaunchInput, root 0600.
	BootInputPath = BootDir + "/boot-input.json"
	// SeedRequestPath is the seed door request body (the token only),
	// root 0600, deleted once the seed is verified.
	SeedRequestPath = BootDir + "/seed-request.json"
)

// Frozen is everything about a box's boot that the console fixes at the
// reserved-to-launching commit and never changes afterwards.
type Frozen struct {
	Format        int    `json:"format"`
	ConsoleOrigin string `json:"console_origin"`
	TunnelHost    string `json:"tunnel_host"`
	ReleasePubkey string `json:"release_pubkey"`
	SeedVersion   string `json:"seed_version"`
	SeedKey       string `json:"seed_key"`
	SeedSHA256    string `json:"seed_sha256"`
}

// LaunchInput is Frozen plus the per-box values. Token is the one-time
// enrolment token and is never stored by the console.
type LaunchInput struct {
	Frozen  Frozen    `json:"frozen"`
	Fleet   string    `json:"fleet"`
	Label   string    `json:"label"`
	Op      string    `json:"op"`
	Token   string    `json:"token"`
	Expires time.Time `json:"expires"`
}

var (
	nameRE     = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	opRE       = regexp.MustCompile(`^[0-9a-f]{32}$`)
	hex64RE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	labelRE    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	versionRE  = regexp.MustCompile(`^[0-9A-Za-z._-]{1,64}$`)
	seedKeyRE  = regexp.MustCompile(`^bootstrap/router/[0-9A-Za-z._-]+/carlos-linux-arm64$`)
	errInvalid = errors.New("managedboot: invalid boot input")
)

func invalid(field string) error { return errors.New("managedboot: invalid " + field) }

// validHostname is lowercase DNS labels joined by dots, at most 253 bytes.
func validHostname(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if !labelRE.MatchString(label) {
			return false
		}
	}
	return true
}

// validOrigin is https://<hostname>[:port] with nothing else: no path,
// query, fragment, userinfo or trailing slash.
func validOrigin(o string) bool {
	rest, ok := strings.CutPrefix(o, "https://")
	if !ok {
		return false
	}
	host, port, hasPort := strings.Cut(rest, ":")
	if hasPort {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return false
		}
	}
	return validHostname(host)
}

// IsZero reports whether f was never frozen.
func (f Frozen) IsZero() bool { return f == Frozen{} }

// Validate checks every field against its allowlist.
func (f Frozen) Validate() error {
	switch {
	case f.Format != FormatV1:
		return invalid("format")
	case !validOrigin(f.ConsoleOrigin):
		return invalid("console origin")
	case !validHostname(f.TunnelHost):
		return invalid("tunnel host")
	case !validPubkey(f.ReleasePubkey):
		return invalid("release public key")
	case !versionRE.MatchString(f.SeedVersion) || f.SeedVersion == "." || f.SeedVersion == "..":
		return invalid("seed version")
	case !seedKeyRE.MatchString(f.SeedKey) || f.SeedKey != "bootstrap/router/"+f.SeedVersion+"/carlos-"+SeedArtifactPlatform:
		return invalid("seed key")
	case !hex64RE.MatchString(f.SeedSHA256):
		return invalid("seed digest")
	}
	return nil
}

func validPubkey(s string) bool {
	b, err := base64.StdEncoding.DecodeString(s)
	return err == nil && len(b) == 32 && base64.StdEncoding.EncodeToString(b) == s
}

// Validate checks the frozen inputs and every per-box field.
func (in LaunchInput) Validate() error {
	if err := in.Frozen.Validate(); err != nil {
		return err
	}
	switch {
	case !nameRE.MatchString(in.Fleet):
		return invalid("fleet")
	case !nameRE.MatchString(in.Label):
		return invalid("label")
	case !opRE.MatchString(in.Op):
		return invalid("operation")
	case !hex64RE.MatchString(in.Token):
		return invalid("token")
	case in.Expires.IsZero() || in.Expires.Location() != time.UTC:
		return invalid("expiry")
	}
	return nil
}

// encodeLaunchInput is the one encoding of a LaunchInput: the bytes the
// rendered script writes to BootInputPath, without the heredoc's newline.
func encodeLaunchInput(in LaunchInput) ([]byte, error) {
	return json.Marshal(in)
}

// DecodeLaunchInput reads BootInputPath. It is strict: unknown fields,
// trailing values and invalid fields are refused, and the bytes must be the
// canonical encoding the console rendered (one trailing newline allowed),
// so a case-folded or duplicated key cannot change what root reads.
func DecodeLaunchInput(b []byte) (LaunchInput, error) {
	var in LaunchInput
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return LaunchInput{}, errInvalid
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return LaunchInput{}, errInvalid
	}
	if err := in.Validate(); err != nil {
		return LaunchInput{}, err
	}
	canonical, err := encodeLaunchInput(in)
	if err != nil || !bytes.Equal(canonical, bytes.TrimSuffix(b, []byte("\n"))) {
		return LaunchInput{}, errInvalid
	}
	return in, nil
}
