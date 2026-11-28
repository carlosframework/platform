package release

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"time"
)

// SystemPointer is the platform's own channel pointer: what a ChannelPointer
// is for an app, for the thing that does the adopting. It lives under
// control/, not apps/, because the substrate is not an app (the
// console-as-an-app spec's dividing line), and it is ROOT-KEY-ONLY: a scoped
// grant's rungs name app channels, and a key that can roll the platform is a
// bigger key than any app promoter should hold. Spec §3.
type SystemPointer struct {
	ActivationID   string          `json:"activation_id,omitempty"`
	CancellationID string          `json:"cancellation_id,omitempty"`
	Schema         int             `json:"schema"`
	Component      string          `json:"component"`
	Channel        string          `json:"channel"`
	Current        SystemRelease   `json:"current"`
	History        []SystemRelease `json:"history,omitempty"`
	Spread         string          `json:"spread"`
	PromotedAt     time.Time       `json:"promoted_at"` // of THIS write; the box's replay guard reads only this
	Audit          []Promotion     `json:"audit,omitempty"`
	// AllowBelowRootfsFloor records that THIS write moved the channel below
	// RootfsLifecycleFloor on the operator's override (`carlos system
	// update` or `rollback` --allow-below-rootfs-floor). The console judges
	// the floor before it reserves or writes (console/rootfsfloor.go); the
	// flag is signed so a held activation's override can be compared with a
	// retry's. Boxes do not read it. Every later write starts without it.
	AllowBelowRootfsFloor bool `json:"allow_below_rootfs_floor,omitempty"`
	// AllowBelowRegionalFloor records that THIS write moved the channel
	// below RegionalDomainsFloor while a regional claim existed, on the
	// operator's override (`carlos system update` or `rollback`
	// --allow-below-regional-floor, #447 W7), the same way: judged by the
	// console (console/regionalfloor.go), signed so a held activation's
	// override can be compared with a retry's, never read by boxes, and
	// absent from every later write.
	AllowBelowRegionalFloor bool `json:"allow_below_regional_floor,omitempty"`
	// AllowBelowFleetForwardFloor records that THIS write moved the channel
	// below FleetForwardFloor, or published its first release below it,
	// while a fleet existed, on the operator's override (`carlos system
	// update` or `rollback` --allow-below-fleet-forward-floor; fleet public
	// routes spec §9), the same way again: judged by the console
	// (console/fleetfloor.go), signed so a held activation's override can be
	// compared with a retry's, never read by boxes, and absent from every
	// later write. omitempty keeps a pointer without it byte-identical to
	// one written before the field existed.
	AllowBelowFleetForwardFloor bool `json:"allow_below_fleet_forward_floor,omitempty"`
	// Holds are the per-box update holds (#1442, B1; systemhold.go): a box
	// that finds itself here with Until in the future does not ask root to
	// apply. A holds-only rewrite (SetSystemHolds) is a new head with its
	// own later PromotedAt, as every write is, and keeps every other field;
	// MovedAt says it is not a new promotion. Promote and rollback carry
	// the unexpired holds forward. Agents before SystemHoldsFloor ignore
	// the field. omitempty keeps a pointer with no holds byte-identical to
	// one written before the field existed.
	Holds []SystemHold `json:"holds,omitempty"`
	// MovedAt is set by a holds-only rewrite (and kept by a cancellation
	// fence over one, systemFence) and nowhere else: the PromotedAt of the
	// promote or rollback the pointer still carries (Moved). PromotedAt stays the stamp of THIS write, which the replay
	// floor reads; everything that asks "is this the same promote" (the
	// agent's pending and its deadline, the install request and root's
	// result, a publication's retry) reads Moved instead, so a hold write
	// never reads as a release. Promote and rollback leave it unset, and
	// omitzero keeps such a pointer byte-identical to one written before
	// the field existed (RC-merge P1). A box below SystemMovedAtFloor does
	// not read it, which is why hold edits wait for every box to reach
	// that floor.
	MovedAt time.Time `json:"moved_at,omitzero"`

	// identity is the sha256 of the exact signed wrapper this pointer was
	// verified from, set by parseSystemPointer and nowhere else:
	// SystemPointerIdentity. A pointer built in memory has none.
	identity string
}

// SystemRelease is everything a box needs to install one version. It travels
// whole into History so a rollback re-installs what was there, not a version
// string with someone else's artifacts.
type SystemRelease struct {
	ConsoleArtifacts map[string]SystemArtifact `json:"console_artifacts,omitempty"`
	ReleaseTag       string                    `json:"release_tag,omitempty"`
	SeedsProtocol    int                       `json:"seeds_protocol,omitempty"`
	MovesProtocol    int                       `json:"moves_protocol,omitempty"`
	Version          string                    `json:"version"`
	Artifacts        map[string]SystemArtifact `json:"artifacts"` // keyed by "<goos>-<goarch>"
	Source           string                    `json:"source,omitempty"`
	ReleasedAt       time.Time                 `json:"released_at"` // audit only; never compared
}

// SystemArtifact is one mirrored binary. Its sha in the signed pointer IS
// the artifact's signature: boxes need no .sig object.
type SystemArtifact struct {
	Key    string `json:"key"`
	SHA256 string `json:"sha256"`
}

// SystemComponentRouter is the one component today: the substrate binary
// (edge + activator + adoption, one process). A split adds a name here.
const SystemComponentRouter = "router"

// ErrNoSystemHistory is RollbackSystem's answer when the pointer has never
// moved: there is nothing older to go back to.
var ErrNoSystemHistory = errors.New("system pointer: nothing to roll back to")

// ErrBadSystemPointer marks every way an object on the wire can fail to be
// this component and channel's signed pointer: a torn wrapper, a grant, a
// signature that does not verify, a payload that does not validate. Callers
// that must tell "this is not authority" from "the bucket is unreachable" —
// the box's self-update refuses on the first and defers on the second — test
// with errors.Is instead of reading the message.
var ErrBadSystemPointer = errors.New("system pointer does not verify")

const (
	systemSpreadMax     = 24 * time.Hour
	systemSpreadDefault = 5 * time.Minute
)

var (
	systemComponentRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	systemPlatformRe  = regexp.MustCompile(`^[a-z0-9]+-[a-z0-9]+$`)
	systemSHA256Re    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// SystemPointerKey is control/system/<component>/<channel>.json.
func SystemPointerKey(component, channel string) string {
	return "control/system/" + component + "/" + channel + ".json"
}

// SystemArtifactKey is bootstrap/router/<version>/carlos-<platform>: under
// bootstrap/ because the store door already means "the platform's own
// binary" by that name, per-version because canary and stable boxes must be
// able to run different binaries at once.
func SystemArtifactKey(version, platform string) string {
	return "bootstrap/router/" + version + "/carlos-" + platform
}

// Moved is the stamp of the promote or rollback p carries: MovedAt on a
// holds-only rewrite, PromotedAt on the write that made the move. Two
// pointers with the same Current and the same Moved are one promote.
func (p *SystemPointer) Moved() time.Time {
	if !p.MovedAt.IsZero() {
		return p.MovedAt
	}
	return p.PromotedAt
}

// SpreadDuration is Spread parsed, or the default when it is unparseable —
// validation refuses the unparseable case on the way in, so this only
// defaults for a hand-edited or pre-field pointer.
func (p *SystemPointer) SpreadDuration() time.Duration {
	d, err := time.ParseDuration(p.Spread)
	if err != nil || d < 0 || d > systemSpreadMax {
		return systemSpreadDefault
	}
	return d
}

func validateSystemRelease(r SystemRelease) error {
	if !ValidVersion(r.Version) || r.Version == "dev" {
		return fmt.Errorf("version %q is not a valid platform version", r.Version)
	}
	for platform, artifact := range r.ConsoleArtifacts {
		if !systemPlatformRe.MatchString(platform) || artifact.Key != "bootstrap/console/"+r.Version+"/carlos-"+platform || !systemSHA256Re.MatchString(artifact.SHA256) {
			return ErrBadSystemPointer
		}
	}
	if len(r.Artifacts) == 0 {
		return fmt.Errorf("version %s names no artifacts", r.Version)
	}
	for plat, a := range r.Artifacts {
		if !systemPlatformRe.MatchString(plat) {
			return fmt.Errorf("platform %q is not <goos>-<goarch>", plat)
		}
		if a.Key != SystemArtifactKey(r.Version, plat) {
			return fmt.Errorf("artifact key %q is not %s", a.Key, SystemArtifactKey(r.Version, plat))
		}
		if !systemSHA256Re.MatchString(a.SHA256) {
			return fmt.Errorf("artifact %s: sha256 %q is not 64 hex characters", a.Key, a.SHA256)
		}
	}
	return nil
}

func validateSystemPointer(p *SystemPointer, wantComponent, wantChannel string) error {
	if p.Schema != 1 {
		return fmt.Errorf("system pointer schema %d unsupported", p.Schema)
	}
	if p.Component != wantComponent || p.Channel != wantChannel {
		return fmt.Errorf("system pointer is for %s/%s, not %s/%s", p.Component, p.Channel, wantComponent, wantChannel)
	}
	if !systemComponentRe.MatchString(p.Component) || !ValidChannel(p.Channel) {
		return fmt.Errorf("system pointer %s/%s: bad component or channel", p.Component, p.Channel)
	}
	if p.CancellationID != "" && p.Current.Version == "" {
		return nil
	}
	if err := validateSystemRelease(p.Current); err != nil {
		return fmt.Errorf("system pointer %s/%s: %w", p.Component, p.Channel, err)
	}
	if d, err := time.ParseDuration(p.Spread); err != nil || d < 0 || d > systemSpreadMax {
		return fmt.Errorf("system pointer %s/%s: spread %q must be a duration between 0 and %s", p.Component, p.Channel, p.Spread, systemSpreadMax)
	}
	if p.PromotedAt.IsZero() {
		return fmt.Errorf("system pointer %s/%s: promoted_at unset", p.Component, p.Channel)
	}
	if !p.MovedAt.IsZero() && !p.MovedAt.Before(p.PromotedAt) {
		return fmt.Errorf("system pointer %s/%s: moved_at %s is not before promoted_at %s", p.Component, p.Channel,
			p.MovedAt.Format(time.RFC3339), p.PromotedAt.Format(time.RFC3339))
	}
	if len(p.History) > historyMax {
		return fmt.Errorf("system pointer %s/%s: history longer than %d", p.Component, p.Channel, historyMax)
	}
	for _, h := range p.History {
		if err := validateSystemRelease(h); err != nil {
			return fmt.Errorf("system pointer %s/%s: history: %w", p.Component, p.Channel, err)
		}
	}
	if len(p.Audit) > auditMax {
		return fmt.Errorf("system pointer %s/%s: audit longer than %d", p.Component, p.Channel, auditMax)
	}
	return nil
}

// signSystemPointer mirrors signPointer with two differences: the signer
// must be the root key, and the wrapper never carries a grant.
func signSystemPointer(sg Signer, p *SystemPointer) ([]byte, error) {
	if err := sg.usable(); err != nil {
		return nil, err
	}
	if sg.scope != nil {
		return nil, errors.New("system pointer: signed by a scoped key — the platform takes the root key only")
	}
	p.Schema = 1
	p.PromotedAt = time.Now().UTC().Truncate(systemStampGrain)
	if err := validateSystemHolds(p.Holds); err != nil {
		return nil, err
	}
	if err := validateSystemPointer(p, p.Component, p.Channel); err != nil {
		return nil, err
	}
	payload, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	return signRootPayload(sg, payload)
}

// verifySystemPointer is the single parse site for system pointers, and so
// the one place ErrBadSystemPointer is attached: every refusal below reaches
// the caller wrapped, whatever its own wording.
func verifySystemPointer(pub ed25519.PublicKey, wrapper []byte, wantComponent, wantChannel string) (*SystemPointer, error) {
	p, err := parseSystemPointer(pub, wrapper, wantComponent, wantChannel)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadSystemPointer, err)
	}
	return p, nil
}

// parseSystemPointer does the work. A grant on the wire is refused before
// the signature is looked at (the production flag's rule, production.go).
func parseSystemPointer(pub ed25519.PublicKey, wrapper []byte, wantComponent, wantChannel string) (*SystemPointer, error) {
	var sw signedWrapper
	if err := json.Unmarshal(wrapper, &sw); err != nil {
		return nil, fmt.Errorf("system pointer %s/%s: %w", wantComponent, wantChannel, err)
	}
	if sw.Grant != nil {
		return nil, fmt.Errorf("system pointer %s/%s: signed by a scoped key — the platform takes the root key only", wantComponent, wantChannel)
	}
	sig, err := base64.StdEncoding.DecodeString(sw.Sig)
	if err != nil {
		return nil, fmt.Errorf("system pointer %s/%s: bad signature encoding", wantComponent, wantChannel)
	}
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, []byte(sw.Payload), sig) {
		return nil, fmt.Errorf("system pointer %s/%s: signature does not verify", wantComponent, wantChannel)
	}
	payload, err := base64.StdEncoding.DecodeString(sw.Payload)
	if err != nil {
		return nil, fmt.Errorf("system pointer %s/%s: bad payload encoding", wantComponent, wantChannel)
	}
	var p SystemPointer
	if err := json.Unmarshal(payload, &p); err != nil {
		return nil, fmt.Errorf("system pointer %s/%s: %w", wantComponent, wantChannel, err)
	}
	if err := validateSystemPointer(&p, wantComponent, wantChannel); err != nil {
		return nil, err
	}
	p.identity = signedIdentity(wrapper)
	return &p, nil
}

// GetSystemPointer reads and verifies one channel's pointer. A missing key
// is os.ErrNotExist, which is the normal state of every deployment before
// its first `carlos system update`.
func GetSystemPointer(ctx context.Context, s Store, pub ed25519.PublicKey, component, channel string) (*SystemPointer, string, error) {
	body, etag, err := s.Get(ctx, SystemPointerKey(component, channel))
	if err != nil {
		return nil, "", err
	}
	p, err := verifySystemPointer(pub, body, component, channel)
	if err != nil {
		return nil, "", err
	}
	if p.CancellationID != "" && p.Current.Version == "" {
		return nil, etag, os.ErrNotExist
	}
	return p, etag, nil
}

// SystemPromoteOptions: who did it, and how long boxes spread their starts.
type SystemPromoteOptions struct {
	Actor  string
	Spread time.Duration // 0 = hotfix, every box at once; unset in the CLI means the default
	// AllowBelowRootfsFloor is the operator's rootfs floor override; it is
	// part of an activation request's identity and is signed onto the
	// pointer (SystemPointer.AllowBelowRootfsFloor).
	AllowBelowRootfsFloor bool
	// AllowBelowRegionalFloor is the operator's regional floor override,
	// carried the same way (SystemPointer.AllowBelowRegionalFloor).
	AllowBelowRegionalFloor bool
	// AllowBelowFleetForwardFloor is the operator's fleet forward floor
	// override, carried the same way
	// (SystemPointer.AllowBelowFleetForwardFloor).
	AllowBelowFleetForwardFloor bool
	// Holds are holds the operator sets with this promote (`carlos system
	// update --hold`): signed in the same pointer write, so a box named
	// here never starts this update. Each replaces any hold already on its
	// box; the other unexpired holds are kept. A rollback ignores them.
	Holds []SystemHold
}

// PromoteSystem writes the pointer for one channel, CAS-guarded. The
// outgoing release goes whole into History unless it is the same version
// (a re-promote of the running version is a no-op for boxes and must not
// push that version into its own history). expectedETag, when given, is
// the ETag of the pointer snapshot the caller judged, as in
// PrepareSystemPromotion.
func PromoteSystem(ctx context.Context, s Store, sg Signer, component, channel string, rel SystemRelease, o SystemPromoteOptions, expectedETag ...string) (*SystemPointer, error) {
	prepared, err := PrepareSystemPromotion(ctx, s, sg, component, channel, rel, o, "", expectedETag...)
	if err != nil {
		return nil, err
	}
	return PublishSystemPublication(ctx, s, sg.verifyPub(), prepared)
}

// PrepareSystemPromotion signs the pointer that moves channel to rel over
// the one it reads now. expectedETag, when given, binds the preparation to
// the pointer snapshot the caller judged (the console's rootfs floor check;
// "" means no pointer): a pointer that moved since is ErrCASConflict, never
// a publication over a state nobody checked (whole-branch review P1-3).
func PrepareSystemPromotion(ctx context.Context, s Store, sg Signer, component, channel string, rel SystemRelease, o SystemPromoteOptions, id string, expectedETag ...string) (SystemPublication, error) {
	// A reserved preparation (id set: a deployment with activation
	// reservations) carries no holds at all, given or inherited: holds are
	// not coordinated with reservations (#1442 round 3, ruling 3).
	if id != "" && len(o.Holds) > 0 {
		return SystemPublication{}, ErrSystemHoldsWithReservations
	}
	key := SystemPointerKey(component, channel)
	var old *SystemPointer
	body, etag, err := s.Get(ctx, key)
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		body, etag = nil, ""
	default:
		return SystemPublication{}, err
	}
	if len(expectedETag) > 1 || (len(expectedETag) == 1 && etag != expectedETag[0]) {
		return SystemPublication{}, ErrCASConflict
	}
	if body != nil {
		if old, err = verifySystemPointer(sg.verifyPub(), body, component, channel); err != nil {
			return SystemPublication{}, err
		}
		// Strictly after the pointer it replaces, a cancellation included
		// (waitPastSystemStamp): a box's replay floor admits only a newer stamp.
		if err := waitPastSystemStamp(ctx, channel, old.PromotedAt); err != nil {
			return SystemPublication{}, fmt.Errorf("system promote: %w", err)
		}
	}
	if old != nil && old.CancellationID != "" && old.Current.Version == "" {
		old = nil
	}
	next := &SystemPointer{ActivationID: id, Component: component, Channel: channel, Current: rel, Spread: o.Spread.String(),
		AllowBelowRootfsFloor: o.AllowBelowRootfsFloor, AllowBelowRegionalFloor: o.AllowBelowRegionalFloor,
		AllowBelowFleetForwardFloor: o.AllowBelowFleetForwardFloor}
	if rel.ReleasedAt.IsZero() {
		next.Current.ReleasedAt = time.Now().UTC().Truncate(time.Second)
	}
	from := ""
	if old != nil {
		next.History, next.Audit = old.History, old.Audit
		// Holds are the operator's, not the move's: a promote keeps the
		// unexpired ones (systemhold.go), so "hold, then update" works.
		next.Holds = old.Holds // judged for expiry just before signing, below
		from = old.Current.Version
		if old.Current.Version != rel.Version {
			next.History = prependCapped(old.Current, old.History, historyMax)
		}
	}
	next.Audit = prependCapped(Promotion{Version: rel.Version, From: from, To: channel, Actor: o.Actor, At: time.Now().UTC()}, next.Audit, auditMax)
	next.Holds = mergeSystemHolds(next.Holds, o.Holds)
	if err := settleSystemHolds(next, o.Holds, id); err != nil {
		return SystemPublication{}, err
	}
	wrapper, err := signSystemPointer(sg, next)
	if err != nil {
		return SystemPublication{}, err
	}
	return SystemPublication{Component: component, Channel: channel, ID: id, ExpectedETag: etag, Before: body, After: wrapper}, nil
}

// RollbackSystem POPS History[0] rather than swapping with it: History[0]
// becomes Current and is removed from History, and the release that was
// Current is not pushed back on. So a second rollback goes one release
// further back, not forward again to where it started — the verb means "go
// back another one", and repeating it walks the history down.
//
// It writes a NEW pointer — new PromotedAt — so every box's replay guard
// sees a promote, not a replay. o carries the actor and the rootfs floor
// override, which is signed onto the pointer as on every other path
// (whole-branch review P2-4).
func RollbackSystem(ctx context.Context, s Store, sg Signer, component, channel string, o SystemPromoteOptions, expectedETag ...string) (*SystemPointer, error) {
	prepared, err := PrepareSystemRollback(ctx, s, sg, component, channel, o, "", expectedETag...)
	if err != nil {
		return nil, err
	}
	return PublishSystemPublication(ctx, s, sg.verifyPub(), prepared)
}

// PrepareSystemRollback takes the actor and the rootfs, regional and fleet
// forward floor overrides from o; the rollback keeps the old pointer's spread.
func PrepareSystemRollback(ctx context.Context, s Store, sg Signer, component, channel string, o SystemPromoteOptions, id string, expectedETag ...string) (SystemPublication, error) {
	key := SystemPointerKey(component, channel)
	body, etag, err := s.Get(ctx, key)
	if err != nil {
		return SystemPublication{}, err
	}
	if len(expectedETag) > 1 || (len(expectedETag) == 1 && etag != expectedETag[0]) {
		return SystemPublication{}, ErrCASConflict
	}
	old, err := verifySystemPointer(sg.verifyPub(), body, component, channel)
	if err != nil {
		return SystemPublication{}, err
	}
	if len(old.History) == 0 {
		return SystemPublication{}, ErrNoSystemHistory
	}
	if err := waitPastSystemStamp(ctx, channel, old.PromotedAt); err != nil {
		return SystemPublication{}, fmt.Errorf("system rollback: %w", err)
	}
	next := &SystemPointer{ActivationID: id,
		Component: component, Channel: channel,
		Current: old.History[0], History: old.History[1:], Spread: old.Spread,
		Audit:                       prependCapped(Promotion{Version: old.History[0].Version, From: old.Current.Version, To: channel, Actor: o.Actor, At: time.Now().UTC()}, old.Audit, auditMax),
		AllowBelowRootfsFloor:       o.AllowBelowRootfsFloor,
		AllowBelowRegionalFloor:     o.AllowBelowRegionalFloor,
		AllowBelowFleetForwardFloor: o.AllowBelowFleetForwardFloor,
		// A rollback keeps the unexpired holds too, as a promote does.
		Holds: old.Holds,
	}
	if err := settleSystemHolds(next, nil, id); err != nil {
		return SystemPublication{}, err
	}
	wrapper, err := signSystemPointer(sg, next)
	if err != nil {
		return SystemPublication{}, err
	}
	return SystemPublication{Component: component, Channel: channel, ID: id, ExpectedETag: etag, Before: body, After: wrapper}, nil
}

// SystemPointerIdentity names one signed system pointer by its exact signed
// representation, as PointerIdentity does a channel pointer: the sha256 of
// the wrapper bytes it was verified from, every signed field included, the
// cancellation mark among them. A cancellation fence is its own pointer,
// with its own later stamp (CancelSystemPublication). A pointer built in
// memory is named by its content, marked unsigned (unsignedIdentity).
func SystemPointerIdentity(p *SystemPointer) string {
	if p.identity != "" {
		return p.identity
	}
	return unsignedIdentity(p)
}
