// The fleet's layout intent (isolated-exec design §8.2): the append log that
// tells a box which storage layout, flat or nested, a route should converge
// to. It records a MODE, not a one-shot request, so a row that becomes
// eligible after the intent was recorded is migrated on the next pass, and a
// box that was away converges when it returns. An old box never reads the
// key; an old console never writes it.
//
// The shape mirrors restart-scope.json (see restartscope.go): a small
// envelope carrying a schema and a log of requests, oldest first, so two
// requests issued within one poll window cannot collapse into a single etag
// move and lose one of them.
package release

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const (
	LayoutModeNone   = ""
	LayoutModeFlat   = "flat"
	LayoutModeNested = "nested"
)

// LayoutScope narrows an intent to one box by label; an empty Box is the
// whole fleet.
type LayoutScope struct {
	Box string `json:"box,omitempty"`
}

// LayoutIntent is one recorded request in control/layout.json: which layout
// to converge to, and which box or boxes it addresses.
type LayoutIntent struct {
	ID          string      `json:"id"`
	RequestedAt string      `json:"requested_at"`
	Mode        string      `json:"mode"`
	Scope       LayoutScope `json:"scope"`
	// Force asks the pass to stop an awake host for its move at once
	// rather than defer it for the awake grace (layout.Pass.AwakeGrace).
	// Additive: a box that does not know the field defers as before.
	Force bool `json:"force,omitempty"`
}

// LayoutIntents is the object at control/layout.json: the append log of
// LayoutIntent requests, oldest first.
type LayoutIntents struct {
	Schema   int            `json:"schema"` // 1
	Requests []LayoutIntent `json:"requests"`
}

// LayoutIntentKey is the bucket key of the fleet's layout intent log.
func LayoutIntentKey() string { return "control/layout.json" }

// ValidLayoutMode reports whether m is a mode a box can converge to. The
// empty mode is a valid ABSENCE (LayoutModeNone), never a valid request.
func ValidLayoutMode(m string) bool { return m == LayoutModeFlat || m == LayoutModeNested }

// Applies reports whether the intent addresses the box named boxLabel: every
// box when Scope.Box is empty, or only the one box it names.
func (in *LayoutIntent) Applies(boxLabel string) bool {
	return in != nil && (in.Scope.Box == "" || in.Scope.Box == boxLabel)
}

func parseLayoutIntents(key string, raw []byte) (*LayoutIntents, error) {
	var g LayoutIntents
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, fmt.Errorf("layout intent at %s: %w", key, err)
	}
	if g.Schema > 1 {
		return nil, fmt.Errorf("layout intent at %s: schema %d is newer than this binary understands; upgrade carlos", key, g.Schema)
	}
	return &g, nil
}

// LoadLayoutIntent reads the log and returns the newest request whose scope
// applies to boxLabel. found=false means either the object is absent, which
// is every deployment's state until an operator records an intent, or it has
// requests but none of them address this box.
//
// A newer schema is an error rather than a best-effort parse: a box that
// cannot be sure what a request means must do nothing, so the request is
// picked up whenever the box is upgraded rather than dropped or guessed at.
func LoadLayoutIntent(ctx context.Context, s Store, boxLabel string) (*LayoutIntent, bool, error) {
	key := LayoutIntentKey()
	raw, _, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	g, err := parseLayoutIntents(key, raw)
	if err != nil {
		return nil, false, err
	}
	for i := len(g.Requests) - 1; i >= 0; i-- {
		if g.Requests[i].Applies(boxLabel) {
			in := g.Requests[i]
			return &in, true, nil
		}
	}
	return nil, false, nil
}

// LoadLayoutIntents reads the whole log, every scope. found=false means
// the object is absent. The console door's status read uses it to show the
// newest request whatever box it addresses; a box reads LoadLayoutIntent,
// which answers for its own label.
func LoadLayoutIntents(ctx context.Context, s Store) (*LayoutIntents, bool, error) {
	key := LayoutIntentKey()
	raw, _, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	g, err := parseLayoutIntents(key, raw)
	if err != nil {
		return nil, false, err
	}
	return g, true, nil
}

// AppendLayoutIntent records one request, oldest-first, after every request
// already in the log, and returns the stamped request it wrote. ID and
// RequestedAt are stamped here when the caller leaves them empty, so a
// caller that only cares about Mode and Scope never has to mint either
// itself, and returning the stamped value means the console door (plan 5)
// never has to read the object back just to learn the id it recorded.
//
// A CAS conflict is retried, the same shape and for the same reason as
// AppendRestartScope: another writer's request names a different mode or
// scope, so dropping ours would answer "requested" for a convergence that
// will never happen. The retry budget is small on purpose; this is a
// human-paced verb, and a contended object means something is wrong that
// another lap will not fix.
func AppendLayoutIntent(ctx context.Context, s Store, in LayoutIntent) (LayoutIntent, error) {
	if !ValidLayoutMode(in.Mode) {
		return LayoutIntent{}, fmt.Errorf("layout intent: mode %q is not flat or nested", in.Mode)
	}
	if in.ID == "" {
		id := make([]byte, 16)
		if _, err := io.ReadFull(rand.Reader, id); err != nil {
			return LayoutIntent{}, err
		}
		in.ID = hex.EncodeToString(id)
	}
	if in.RequestedAt == "" {
		in.RequestedAt = time.Now().UTC().Format(time.RFC3339)
	}
	key := LayoutIntentKey()
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		raw, etag, err := s.Get(ctx, key)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return LayoutIntent{}, err
		}
		g := &LayoutIntents{Schema: 1}
		if err == nil {
			if g, err = parseLayoutIntents(key, raw); err != nil {
				// Refusing beats overwriting: a log this binary cannot read is
				// one whose entries it would silently drop on the next write.
				return LayoutIntent{}, err
			}
		} else {
			etag = "" // create-only
		}
		g.Schema = 1
		g.Requests = append(g.Requests, in)
		body, merr := json.Marshal(g)
		if merr != nil {
			return LayoutIntent{}, merr
		}
		if _, err := s.Put(ctx, key, body, etag); err != nil {
			if errors.Is(err, ErrCASConflict) {
				lastErr = err
				continue
			}
			return LayoutIntent{}, err
		}
		return in, nil
	}
	return LayoutIntent{}, fmt.Errorf("layout intent: %s is being written by someone else; nothing was requested; try again: %w", key, lastErr)
}

// LayoutFloor is the first platform release on which a nested row WAKES:
// the one cut from a main that contains plan 4 (7b7d3026), whose edge unit
// drops RestrictSUIDSGID= so the agent's openat2 calls work. v0.20.0 to
// v0.24.2 carry the instance mount units, so a nested row's data is safe on
// them, but the agent cannot open a nested directory there and the row
// never wakes, which is an outage; so the floor is the release that works,
// not the release that merely keeps the files. No tag contains 7b7d3026 at
// the time of writing (latest v0.24.2), so this names the next: v0.25.0
// MUST be cut from a main that contains 7b7d3026.
//
// Both console system doors refuse a pointer move below this floor while
// any box could hold a nested row, and the layout door refuses `migrate`
// while any box in scope runs below it. The box-side guard
// (host/systemapply.go) judges the candidate's staged unit set, and, when
// the box holds nested rows, the candidate's own reported version against
// this floor. TestLayoutFloorIsTheFirstReleaseWhereNestedRowsWake pins it.
var LayoutFloor = SemVer{Major: 0, Minor: 25, Patch: 0}

// RootfsLifecycleFloor is the first platform release that runs rootfs
// instances' lifecycle (rootfs apps Plan 3, Group A: resident rows, the
// rootfs swap, carlos run). Plan 2's releases (v0.28.17 on) already ship
// the rootfs unit templates without it, so only the version tells the
// two apart. The latest tag at the time of writing is
// v0.28.25, and v0.28.x releases are still cut from a main without Group
// A, so this names a minor bump: the first release cut from a main that
// contains Group A MUST be v0.29.0, and no release without Group A may be
// numbered v0.29.0 or later.
//
// The floor is judged by the console (console/rootfsfloor.go, Paul's
// ruling, Task 15 round 4): a channel whose current pointer is at or above
// it is never moved below it, or to a release whose version does not
// parse, unless the operator passes RootfsFloorOverrideFlag; the check
// comes before any activation reservation. An apply an operator runs by
// hand on a box judges the box's installed release the same way
// (host/systemapply.go). TestRootfsLifecycleFloorIsPinned pins it.
var RootfsLifecycleFloor = SemVer{Major: 0, Minor: 29, Patch: 0}

// TeamEnvironmentFloor is the first platform release whose config render
// treats an OWNED environment as standalone (appconfig.loadMergedETags,
// team-scoped credentials §3): a box from before it folds the default
// bundle into every bound route, which is the hole the design closes, and
// cannot read a schema-2 bundle at all (so it renders nothing for one, the
// braces behind this belt). The latest tag at the time of writing is
// v0.28.30 and the rootfs floor already names v0.29.0 for a main that
// contains Group A, so this names the next minor: the first release cut
// from a main that contains the standalone render MUST be v0.30.0, and no
// release without it may be numbered v0.30.0 or later.
//
// The console judges it (console/teamfloor.go): an instance is created in,
// or rebound into, an owned environment only when every fresh box of the
// placement, and the box hosting the instance, runs at or above it.
// TestTeamEnvironmentFloorIsPinned pins it.
var TeamEnvironmentFloor = SemVer{Major: 0, Minor: 30, Patch: 0}

// EgressPrefixFloor is the first platform release whose boxes accept an
// egress allow entry that is a prefix (#1357). An older box reads such a
// policy as unverifiable and clears the app's whole allow and size override
// on that box (fail closed, but a regression of the app's other entries).
// So the console adds a prefix entry only while every fresh box of the
// deployment runs at or above it (console/egressfleet.go); single
// addresses, and revokes, are never gated. The latest tag at the time of
// writing is v0.42.1, so this names the next minor: if the release ships
// under another number, this moves with it (a floor set too high only
// refuses prefixes for longer). TestEgressPrefixFloorIsPinned pins it.
var EgressPrefixFloor = SemVer{Major: 0, Minor: 43, Patch: 0}

// EgressNamesFloor is the first platform release whose boxes resolve the
// DNS names an egress allow grants (#1732). An older box decodes a
// policy's egress_names away and opens only its addresses, so the console
// refuses a grant that adds a name while any fresh box of the deployment
// runs below it: a name is never accepted where it would be silently
// ignored. TestEgressNamesFloorIsPinned pins it.
var EgressNamesFloor = SemVer{Major: 0, Minor: 59, Patch: 0}

// RegionalDomainsFloor is the first platform release that reads a regional
// custom-domain claim (#447). A box below it skips the claim entirely: a
// regional claim is stamped schema 2, and every older reader refuses a
// schema above 1 (TestTodaysReaderRuleSkipsSchema2 pins that), so the box
// serves nothing for the name rather than an ordinary alias of its route.
// Hence the barrier: the placements PUT creates a regional claim only when
// every fresh box and every followed system channel is at or above the
// floor (console/apiplacements.go, regionalReadyRefusal), the placements
// GET counts a box toward a region's readiness only at or above it
// (boxAtRegionalFloor), and while a regional claim exists a channel is not
// moved below it without the override (console/regionalfloor.go).
// Single-mode claims ignore it. The latest tag at the
// time of writing is v0.30.3 and no v0.31.x exists, so this names the next
// minor: the first release cut from a main that contains regional domains
// MUST be v0.31.0, and no release without it may be numbered v0.31.0 or
// later. TestRegionalDomainsFloorIsPinned pins it.
var RegionalDomainsFloor = SemVer{Major: 0, Minor: 31, Patch: 0}

// FleetBoxLabelFloor is the first platform release whose fleet boxes honour
// an instance record's box label (managed fleets 1b, rule 8): a box below it
// ignores the label and mints every record of its fleet. So the console
// labels a fleet only while every box of the deployment, platform and
// fleet, and the console itself report a release at or above it
// (console/fleetbox.go). The latest tag at the time of writing is v0.31.1,
// so this names a minor bump with room: the first release cut from a main
// that contains the label rule MUST be v0.33.0 or later, and no release
// without it may be numbered v0.33.0 or later. A release that is missing
// or does not parse counts as below. TestFleetBoxLabelFloorIsPinned pins it.
const FleetBoxLabelFloor = "v0.33.0"

// FleetRecordLabelFloor is the first platform release whose fleet boxes
// carry the fleet record labels slice's box behaviour (#1008 option B, spec
// R1-R4): the stale unlabelled wake fence, the proven final checkpoint and
// stateless eligibility wherever a label is acted on. The owner's label door
// (console/instancelabel.go) ties a record to a box only while every active
// box of the record's fleet, and the console itself, report a release at or
// above it. It is above StatelessRuntimeFloor and FleetBoxLabelFloor, and it
// must be at least the release that carries R1-R3 (release A). Provisional
// (controller ruling, 2026-11-14): confirmed before the merge.
// TestFleetRecordLabelFloorIsPinned pins it.
const FleetRecordLabelFloor = "v0.35.4"

// RootfsFloorOverrideFlag is the override's flag name, on `carlos system
// update`, `carlos system rollback` and `carlos system apply`.
const RootfsFloorOverrideFlag = "allow-below-rootfs-floor"

// RootfsFloorOverrideUsage (RFS-3-C32) is the override flag's help text,
// shared by the three commands.
const RootfsFloorOverrideUsage = "allow a release below v0.29.0 where v0.29.0 or later runs now. boxes may have rootfs instances that release cannot run"

// RootfsFloorAllows reports whether a channel (or a box) running installed
// may move to candidate under the rootfs floor without the override:
// always when installed is below the floor or does not parse, and when it
// is at or above it only to a candidate whose version parses at or above
// it.
func RootfsFloorAllows(installed, candidate string) bool {
	in, ok := ParseReleaseVersion(installed)
	if !ok || in.Compare(RootfsLifecycleFloor) < 0 {
		return true
	}
	c, ok := ParseReleaseVersion(candidate)
	return ok && c.Compare(RootfsLifecycleFloor) >= 0
}

// RegionalFloorOverrideFlag is the regional floor override's flag name,
// on `carlos system update` and `carlos system rollback` (#447 W7). Boxes
// have no counterpart: the floor binds the console's promotion alone.
const RegionalFloorOverrideFlag = "allow-below-regional-floor"

// RegionalFloorOverrideUsage (RD-32) is the override flag's help text,
// shared by the two commands.
const RegionalFloorOverrideUsage = "allow a release below v0.31.0 while regional domains exist. servers running that release stop serving them"

// RegionalFloorAllows is RootfsFloorAllows against RegionalDomainsFloor:
// a channel running installed may move to candidate without the override
// when installed is below the floor or does not parse, and when it is at
// or above it only to a candidate whose version parses at or above it.
// The console asks it first and reads the claims only when it says no
// (console/regionalfloor.go): the floor binds only while a regional claim
// exists.
func RegionalFloorAllows(installed, candidate string) bool {
	in, ok := ParseReleaseVersion(installed)
	if !ok || in.Compare(RegionalDomainsFloor) < 0 {
		return true
	}
	c, ok := ParseReleaseVersion(candidate)
	return ok && c.Compare(RegionalDomainsFloor) >= 0
}

// FleetForwardFloor is the first release whose hub retires a forward row
// (fleet public routes spec §9). An older hub serves a forward row (its
// fleet arm keys on placement) and never retires it, so a hub rolled back
// below this floor would keep sending a deleted or reassigned host to the
// old fleet. While any fleet exists the console does not move a system
// channel below it, or publish a channel's first release below it, without
// the override (console/fleetfloor.go). Numbered at the cut: the latest
// tag at the time of writing is v0.31.1, so this names the next minor, and
// the first release cut from a main that carries forward rows MUST be
// v0.32.0 (re-pinned here if the cut differs). TestFleetForwardFloorIsPinned
// pins it.
var FleetForwardFloor = SemVer{Major: 0, Minor: 32, Patch: 0}

// FleetForwardFloorOverrideFlag is the fleet forward floor override's flag
// name, on `carlos system update` and `carlos system rollback`. Boxes have
// no counterpart: the floor binds the console's promotion alone.
const FleetForwardFloorOverrideFlag = "allow-below-fleet-forward-floor"

// FleetForwardFloorOverrideUsage (FPR-C05) is the override flag's help
// text, shared by the two commands. A const cannot format, so the floor is
// written into the text (the deck's row keeps its %s), as RD-32 writes
// v0.31.0 above; TestFleetForwardFloorIsPinned and the copy gate hold it
// to "v"+FleetForwardFloor.String().
const FleetForwardFloorOverrideUsage = "allow a release below v0.32.0 while customer fleets exist. a hub on that release keeps serving fleet apps it can no longer retire"

// FleetForwardFloorAllows is RegionalFloorAllows against FleetForwardFloor:
// a channel running installed may move to candidate without the override
// when installed is below the floor or does not parse, and when it is at
// or above it only to a candidate whose version parses at or above it.
// The console asks it first and lists the fleets only when it says no:
// the floor binds only while a fleet exists. A channel with no pointer at
// all is not installed anywhere; the console judges that case itself.
func FleetForwardFloorAllows(installed, candidate string) bool {
	in, ok := ParseReleaseVersion(installed)
	if !ok || in.Compare(FleetForwardFloor) < 0 {
		return true
	}
	c, ok := ParseReleaseVersion(candidate)
	return ok && c.Compare(FleetForwardFloor) >= 0
}

// ParseReleaseVersion parses a release tag with or without its leading v.
func ParseReleaseVersion(version string) (SemVer, bool) {
	return ParseSemVer(strings.TrimPrefix(version, "v"))
}

// NotReleaseBuild reports whether build is set but is not a release
// version, such as a commit hash stamped by a build from source (#1060).
// "" and "unknown" mean nothing was reported and are not flagged. It
// changes no floor: such a build stays below every floor, since a commit
// cannot be ordered against a release. Callers use it only to say why.
func NotReleaseBuild(build string) bool {
	if build == "" || build == "unknown" {
		return false
	}
	_, ok := ParseReleaseVersion(build)
	return !ok
}

// BelowFloor reports whether version parses and is below floor. A tag that
// does not parse is false: the caller decides what an unplaceable version
// means for its own rule.
func BelowFloor(version string, floor SemVer) bool {
	v, ok := ParseReleaseVersion(version)
	return ok && v.Compare(floor) < 0
}

// PreLayout reports whether a release tag predates the layout. A tag that
// does not parse as a version is treated as pre-layout: refusing is the
// safe answer for a release nobody can place against the floor, and the
// refusal names the tag so an operator can see why.
func PreLayout(version string) bool {
	v, ok := ParseReleaseVersion(version)
	if !ok {
		return true
	}
	return v.Compare(LayoutFloor) < 0
}

// RecordLayoutIntent is the console door's writer (plan 5): one request,
// stamped here, appended under CAS by AppendLayoutIntent. force asks the
// boxes in scope to stop an awake host for its move at once rather than
// wait out its awake grace (LayoutIntent.Force). actor is recorded by the
// console's own audit row, not in the object: the object is read by every
// box, and an operator's address has no business in a box's view.
func RecordLayoutIntent(ctx context.Context, s Store, mode, box string, force bool) (LayoutIntent, error) {
	return AppendLayoutIntent(ctx, s, LayoutIntent{Mode: mode, Scope: LayoutScope{Box: box}, Force: force})
}

// Reserved first releases for stateless runtime and fleet replicas.
const StatelessRuntimeFloor = "v0.34.0"
const StatelessReplicasFloor = "v0.35.0"

// FleetSizesFloor is the first release that knows the fleet sizes 4g to
// 192g (#892 S2, plan ruling P3). A box below it rejects a whole app
// policy that names one, so the console allows a fleet size only while it
// and every box that can host the app are at it.
const FleetSizesFloor = "v0.43.0"

// SigninGateFloor is the first release that carries the sign-in gate (#852):
// a box below it cannot enforce a gated record, so the console refuses to turn
// the gate on until it and every box that can serve the record are at it. It
// is one minor above the newest published release, v0.62.0; v0.57.0 to
// v0.62.0 were cut without this work. If another release is cut before it
// merges, re-pin this to the one that carries it.
// TestSigninGateFloorPinned pins it, and TestSigninGateFloorTagCarriesTheFloor
// fails once its tag exists without this constant.
const SigninGateFloor = "v0.63.0"

// ProcessSizesFloor is the first release that runs a sized worker in a
// slice of its own (#1743, spec 2026-12-06-process-formation-design.md
// §6.8). A box below it ignores the policy's process sizes and starts the
// worker in the copy's slice, so the console allows the first process size
// only while it and every box that can host the app are at it, and refuses
// a platform publication below it while any app has one. It is also the
// release the permanent console floor names (consolefloor.go).
//
// It is the release that first carries #1743. v0.52.0 to v0.55.0 were cut
// without it, so that is v0.56.0; if another release is cut before #1743
// merges, re-pin this to the one that carries it.
// TestProcessSizesFloorIsPinned pins it, and
// TestProcessSizesFloorTagCarriesTheFloor fails once its tag exists without
// the commit that added it.
const ProcessSizesFloor = "v0.56.0"
