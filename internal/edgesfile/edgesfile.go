// Package edgesfile READS the control/edges/<box>.json wire shape — the
// per-box publication of what a box homes (multi-region ingress spec, Part
// 3) — for consumers that need the deployment-wide picture rather than one
// box's own view.
//
// The WRITER's shape lives in internal/host (edgesFile/edgeHost): the box
// agent owns what it publishes, and this package deliberately does not try
// to own it too. internal/host cannot host this reader — the console does
// not import internal/host, and internal/host imports internal/edge and
// never the reverse — so the reader lives one level down where the console,
// internal/domains and the box agent can all reach it.
//
// The two shapes are joined by a test, not by a shared type: keeping them
// separate lets the writer add a field and roll before every reader
// understands it, which is the whole point of an additive wire.
//
// Two readers deliberately keep their own narrow decoders and are NOT
// migrated: internal/edge/homemap.go (the serving hot path, with its own
// polling and staleness machinery) and internal/steering (which reads no
// role values — since #162 it does read the per-host replica mark, but its
// decode stays its own for the same isolation reason). Both are named here
// so the consumer list stays complete rather than merely short. The home
// map does share the home election with the console's status door
// (homeelect.go): the rule and the dial address, not the decoder.
package edgesfile

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Prefix is the flat prefix every box's file lives under.
const Prefix = "control/edges/"

// RoleHome is the role a box publishes for a host it actually serves. An
// entry with any other role is either a cert-only role (see Host.Wildcard)
// or a role a newer build publishes; readers must ignore what they do not
// recognise rather than route on it or fail the parse.
const RoleHome = "home"

// Key is the bucket key for box's file.
func Key(box string) string { return Prefix + box + ".json" }

// BoxFromKey is Key's inverse: the box whose file lives at key, the <box>
// of control/edges/<box>.json. ok is false for a key outside the prefix
// and for every other shape under it (a nested key, one without the .json
// suffix, an empty box), none of which this deployment's edges loop
// writes.
//
// It is also the check every reader makes of a body: its box field must be
// the box its key names. The one writer (internal/host's
// edgesFileWriteClaims) takes both from the same box, so a body that
// disagrees is not that box's publication, and nothing in it is acted on.
// This narrows hunt H3-M4 and does not close it: a bucket writer can write
// any box's key with a matching box field, since the key is not an
// authenticated identity (see internal/edge's parseEdgesFile).
func BoxFromKey(key string) (box string, ok bool) {
	name, ok := strings.CutPrefix(key, Prefix)
	if !ok || strings.Contains(name, "/") {
		return "", false
	}
	box, ok = strings.CutSuffix(name, ".json")
	if !ok || box == "" {
		return "", false
	}
	return box, true
}

// Host is one per-host entry, decoded. Every mark is additive, and each
// defaults to false on a file written before that mark existed — but they
// fail in OPPOSITE directions, which is deliberate and load-bearing:
//
//   - Platform absent reads as "not platform", so a pre-mark publisher's rows
//     derive no wildcard parent (#300 fails CLOSED).
//   - Alias absent reads as "not an alias", so a pre-mark publisher's rows
//     keep full route authority and cannot be outranked by a claimed alias
//     (#287 fails OPEN, which is why its readers must roll first).
//
// The writer always emits "platform" and omits the other two when false;
// this reader does not care which, because absent and false decode alike.
// What the reader must never do is re-serialize a Host and call it a
// publication — that is the writer's job, and round-tripping through this
// struct would drop any field a newer box publishes.
type Host struct {
	Role     string `json:"role"`
	Platform bool   `json:"platform"`
	Alias    bool   `json:"alias"`
	// Wildcard marks a delegated customer wildcard parent (wildcard_domains,
	// #305): the key is "*.<parent>". With Role RoleHome the box also serves
	// the catch-all; with any other role it is the cert half alone.
	Wildcard bool `json:"wildcard"`
	// Assets is the host's asset-cache block (edge asset cache design §4.1),
	// in the shape internal/host's edgeAssets writes, pinned by
	// testdata/assets-host.golden.json. Additive: nil on a file without it,
	// which includes every file an unarmed box writes.
	Assets *HostAssets `json:"assets,omitempty"`
	// DNSPointing is the home box's own DNS verdict for a custom name (one
	// outside the apps domain): true once its DNS sweep has stamped the name
	// "pointing", false until then. A pointer because absent is not false:
	// read it through Pointing, never directly (#724).
	DNSPointing *bool `json:"dns_pointing,omitempty"`
}

// Pointing reports whether the publishing box has seen the name's DNS point
// at this deployment. See DNSPointing.
func (h Host) Pointing() bool { return DNSPointing(h.DNSPointing) }

// DNSPointing reads a host entry's dns_pointing mark, and is the one place
// the compatibility rule lives: an ABSENT mark reads as pointing.
//
// A publisher that predates the mark publishes an alias only once it is
// pointing, and publishes a route whatever its DNS, which the issuer's cert
// warm then looked up for itself. Reading absent as true keeps both exactly
// as they were through a mixed-version roll. A current publisher also leaves
// the mark off every name that has no DNS verdict to wait for (anything
// under the apps domain, every "*." row), for the same reading. Only an
// explicit false withholds a name from the warm set (#724): the record may
// not exist yet, and a cached lookup of it would plant "no such name" in the
// issuer's resolver for the zone's negative TTL.
func DNSPointing(mark *bool) bool { return mark == nil || *mark }

// HostAssets is the decoded assets block: the path prefixes the host's
// serving builds declare, the instance's asset generation, the host's
// authority time in Unix seconds, and the primary route hostname the block
// was decided for (the host itself, or an alias's target; empty from a
// publisher that predates it). A reader serves nothing for a host whose At
// is over an hour old (design §4.2).
type HostAssets struct {
	Paths   []string `json:"paths"`
	Gen     string   `json:"gen"`
	At      int64    `json:"at"`
	Primary string   `json:"primary,omitempty"`
}

// File is one box's published file.
type File struct {
	AdmissionFields
	V          int             `json:"v"`
	Box        string          `json:"box"`
	EIP        string          `json:"eip"`
	Region     string          `json:"region,omitempty"`
	Generation string          `json:"generation,omitempty"`
	Hosts      map[string]Host `json:"hosts"`
	// Addrs is every non-loopback address the box holds, each a bare
	// address or a prefix (#328). nil is absent or null: a writer that
	// predates the field, or a box whose read failed. Empty is a box with
	// nothing to publish. ReadAddrs is its reader.
	Addrs []string `json:"addrs"`
}

// Parse decodes one box's body. Pure — no store I/O. V < 1 (no version field
// at all) is refused as not a file this reader understands; a HIGHER version
// is accepted, because the schema grows additively and a newer box's file
// still carries box/eip/hosts verbatim.
func Parse(body []byte) (File, error) {
	var f File
	if err := json.Unmarshal(body, &f); err != nil {
		return File{}, fmt.Errorf("edgesfile: parse: %w", err)
	}
	if f.V < 1 {
		return File{}, fmt.Errorf("edgesfile: unversioned edges file")
	}
	return f, nil
}
