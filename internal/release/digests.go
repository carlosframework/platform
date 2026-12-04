package release

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// ManifestDigest is the sha256 of a manifest's canonical bytes: exactly what
// the store holds at ManifestKey, never a re-marshal (#253, spec §4.6). The
// manifest carries every artifact's sha256, so this one digest binds the
// bytes a box will stage.
func ManifestDigest(raw []byte) string { return etagOf(raw) }

// ErrManifestDigest is a manifest whose bytes do not hash to the digest a
// signed pointer (or, from plan 2, a promotion record) recorded for it: a
// version name reused with other bytes, or a swapped object.
var ErrManifestDigest = errors.New("release: manifest does not hash to the digest its signer recorded")

// CheckManifestDigest reads version's canonical manifest and, when want is
// set, refuses it unless its bytes hash to want. The manifest and bytes it
// returns are the ones it checked: a caller must stage from these and never
// re-read the manifest, or a swap between the check and the read would slip
// through. want "" is today's read, unchecked.
func CheckManifestDigest(ctx context.Context, s Store, acct, app, version, want string) (*Manifest, []byte, error) {
	m, raw, err := GetManifestRaw(ctx, s, acct, app, version)
	if err != nil {
		return nil, nil, err
	}
	if want != "" {
		if got := ManifestDigest(raw); got != want {
			return nil, nil, fmt.Errorf("%w: %s/%s hashes to %s, the pointer signed %s",
				ErrManifestDigest, app, version, digestShort(got), digestShort(want))
		}
	}
	return m, raw, nil
}

// validDigest is the one shape a digest may take: 64 lowercase hex.
func validDigest(d string) bool {
	if len(d) != 2*sha256.Size {
		return false
	}
	for _, c := range d {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// digestShort is a digest as a person reads it in a log line.
func digestShort(d string) string {
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

// DigestOf is the signed digest of version as this pointer names it: the
// head's when version is the head, else the History entry's. "" when the
// pointer signs none for it, or does not name it.
func (p *ChannelPointer) DigestOf(version string) string {
	if p == nil {
		return ""
	}
	if version == p.Version {
		return p.Digest
	}
	for i, v := range p.History {
		if v == version && i < len(p.HistoryDigests) {
			return p.HistoryDigests[i]
		}
	}
	return ""
}

// CarriesDigests is the test the ratchet and CARLOS_REQUIRE_POINTER_DIGEST
// apply: a pointer "with digests" signs one for its head.
func (p *ChannelPointer) CarriesDigests() bool { return p != nil && p.Digest != "" }

// ChannelHasDigests reports whether any entry carries a digest: the rollback
// rule's test (spec §4.6, "once its channel has any digest").
func (p *ChannelPointer) ChannelHasDigests() bool {
	if p == nil {
		return false
	}
	if p.CarriesDigests() {
		return true
	}
	for _, d := range p.HistoryDigests {
		if d != "" {
			return true
		}
	}
	return false
}

// alignedHistoryDigests is p.HistoryDigests at History's length: an absent
// list is all "". The copy is the writer's to change.
func alignedHistoryDigests(p *ChannelPointer) []string {
	out := make([]string, len(p.History))
	copy(out, p.HistoryDigests)
	return out
}

// inheritedDigests is the history half of the provenance rule for a write
// that moves the head to version: each entry's digest copied verbatim from
// the verified predecessor, aligned with the History the write builds, and
// never computed (spec §4.6). Its length always equals that History's.
func inheritedDigests(old *ChannelPointer, version string) []string {
	hd := alignedHistoryDigests(old)
	if old.Version != "" && old.Version != version {
		hd = prependCapped(old.Digest, hd, historyMax)
	}
	return hd
}

// ResignNeededError is a move onto a history entry that carries no digest, on
// a channel that carries some (spec §4.6): a rollback, or a promote of a build
// already in the channel's history.
type ResignNeededError struct{ App, Channel, Version string }

func (e *ResignNeededError) Error() string {
	return fmt.Sprintf(TextRollbackResign, e.App, e.Channel, e.Version, e.App, e.Channel)
}

// ChannelDigestState is one channel's line in the straggler report (spec
// §4.6 "Watch for stragglers"). Err set means the channel's pointer could not
// be read or verified: its digest state is unknown, and every other field is
// zero. A report with such a line is incomplete, so it never says the fleet
// is ready for CARLOS_REQUIRE_POINTER_DIGEST (Astra r1 #4).
type ChannelDigestState struct {
	Channel        string    `json:"channel"`
	Version        string    `json:"version"`
	PromotedAt     time.Time `json:"promoted_at"`
	HeadDigest     bool      `json:"head_digest"`
	HistoryMissing int       `json:"history_missing"`
	Straggler      bool      `json:"straggler"`
	Err            string    `json:"error,omitempty"`
	// Unbound is a pointer signed before the account binding: it names no
	// account, and every box that acts on a pointer refuses it
	// (ErrPointerUnbound, hunt H3-M8), or it was signed under a key grant
	// that names no account (ErrGrantUnbound, hunt H3-M2). The line is still
	// filled in from the pointer, so the channel can be repaired by name.
	Unbound bool `json:"unbound,omitempty"`
	// Grant and GrantMintedAt name the key grant an Unbound head was signed
	// under when that grant names no account, and are empty otherwise.
	Grant         string    `json:"grant,omitempty"`
	GrantMintedAt time.Time `json:"grant_minted_at,omitzero"`
	// NoRecord is a head that signs no digest and has no promotion record
	// with one: a fresh or replaced box refuses to stage it, since nothing
	// binds its bytes (stagePointerHead, hunt H3-M1). RecordErr is a record
	// that could not be read, so whether it binds is unknown.
	NoRecord  bool   `json:"no_record,omitempty"`
	RecordErr string `json:"record_error,omitempty"`
}

// NeedsRepair reports whether a fresh or replaced box would refuse this
// channel's head: an account-less pointer, or a digestless head with no
// promotion record to bind it. The rollout of the account binding waits on
// no channel needing one.
func (st ChannelDigestState) NeedsRepair() bool { return st.Unbound || st.NoRecord }

// DigestStateOf is a verified pointer's line. A straggler is a pointer
// without digests signed after the marker went on: an old writer is still in
// use.
func DigestStateOf(p *ChannelPointer, marker *DigestMarker) ChannelDigestState {
	st := ChannelDigestState{Channel: p.Channel, Version: p.Version, PromotedAt: p.PromotedAt, HeadDigest: p.CarriesDigests()}
	hd := alignedHistoryDigests(p)
	for _, d := range hd {
		if d == "" {
			st.HistoryMissing++
		}
	}
	// The marker is stamped to the second and a pointer to the millisecond
	// (pointerStampGrain), so the pointer's stamp is compared at the
	// marker's resolution: a pointer signed in the second the marker went on
	// is not after it, as when both were whole seconds.
	st.Straggler = marker != nil && !st.HeadDigest && p.PromotedAt.Truncate(time.Second).After(marker.At)
	return st
}

// BucketAccounts is every account directory under apps/ in the deployment
// bucket, and BucketApps every app directory under one account: the
// inventory the repair listing walks (Astra round 2, finding 2), whatever a
// console's database knows. A box reads a head by its bucket key, so an app
// shipped straight to the bucket, with no console row, or one the console
// has trashed or forgotten, holds heads a fresh box refuses like any other.
// A name that is not a valid account or app is skipped: no box builds a key
// from one. A listing that fails is an error, never a shorter inventory.
func BucketAccounts(ctx context.Context, s Store) ([]string, error) {
	return bucketDirNames(ctx, s, "apps/", ValidAccount)
}

// BucketApps: see BucketAccounts.
func BucketApps(ctx context.Context, s Store, acct string) ([]string, error) {
	return bucketDirNames(ctx, s, "apps/"+acct+"/", ValidApp)
}

func bucketDirNames(ctx context.Context, s Store, prefix string, valid func(string) bool) ([]string, error) {
	dirs, err := s.ListDirs(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range dirs {
		name := strings.TrimSuffix(strings.TrimPrefix(d, prefix), "/")
		if valid(name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// DigestReport is every channel of one app, plus the account's marker. A
// pointer that cannot be read or does not verify is never skipped: it comes
// back as a line with Err set, its state unknown. It reports, with or
// without the marker, the heads a fresh or replaced box would refuse
// (NeedsRepair): an account-less pointer, and a digestless head with no
// promotion record. The rollout of the account binding (hunt H3-M8) waits
// on none being left. A record a box refuses, behind any head or none, is
// RecordReport's line, not this one's (hunt H3-M2, fix round 2).
func DigestReport(ctx context.Context, s Store, pub ed25519.PublicKey, acct, app string) ([]ChannelDigestState, *DigestMarker, error) {
	marker, err := ReadDigestMarker(ctx, s, pub, acct)
	if err != nil {
		return nil, nil, err
	}
	prefix := ChannelsPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, nil, err
	}
	var out []ChannelDigestState
	for _, k := range keys {
		name, ok := strings.CutSuffix(strings.TrimPrefix(k, prefix), ".json")
		if !ok || name == "" {
			continue
		}
		// Read as the write verbs read a head (verifyPredecessor): an
		// account-less pointer is a line to repair, not an unreadable one.
		raw, _, err := GetQualified(ctx, s, ChannelKey(acct, app, name))
		var p *ChannelPointer
		if err == nil {
			p, err = verifyPredecessor(pub, raw, acct, app, name)
		}
		if err != nil {
			out = append(out, ChannelDigestState{Channel: name, Err: fmt.Sprintf("%s: %v", ChannelKey(acct, app, name), err)})
			continue
		}
		st := DigestStateOf(p, marker)
		// A head signed under a grant that names no account (hunt H3-M2)
		// is refused like one that names none, and repaired the same way.
		st.Unbound = p.Account == "" || p.unboundGrant != nil
		if g := p.unboundGrant; g != nil {
			st.Grant, st.GrantMintedAt = g.Name, g.MintedAt
		}
		if !st.HeadDigest {
			// The record recordBinding would bind the head to: none, or
			// one without a digest, is a repair; one that cannot be read
			// is unknown (never read as "no record").
			rec, recErr := ReadPromotionRecord(ctx, s, pub, acct, app, p.Version)
			switch {
			case recErr == nil && rec.ManifestDigest != "":
			case recErr == nil || errors.Is(recErr, ErrNoPromotionRecord):
				st.NoRecord = true
			case errors.Is(recErr, ErrRecordUnread):
				st.RecordErr = fmt.Sprintf("%s: promotion record for %s: %v", ChannelKey(acct, app, name), p.Version, recErr)
			default:
				// Read and refused: signed under a grant that names no
				// account (hunt H3-M2) or for any other reason. It binds
				// nothing on a box, and RecordReport lists it, as it lists
				// every such record whatever the heads say, so it is one
				// line, with its own remedy.
			}
		}
		out = append(out, st)
	}
	return out, marker, nil
}

// RecordState is a promotion record a box refuses, and why, since each
// reason has its own remedy:
//
//   - signed under a key grant that names no account: Grant and
//     GrantMintedAt name it;
//   - read and refused for any other reason (another account's grant, a bad
//     signature, outside its grant's window, an invalid payload): Err;
//   - not read at all, a store error (ErrRecordUnread): Err and Unread. Its
//     state is unknown, so the report is incomplete until it is run again.
//
// NoBuild marks a refused or unbound record whose build's manifest is gone:
// `carlos releases authorize` cannot replace it, since there is nothing to
// authorize.
type RecordState struct {
	Version       string    `json:"version"`
	Grant         string    `json:"grant,omitempty"`
	GrantMintedAt time.Time `json:"grant_minted_at,omitzero"`
	Err           string    `json:"error,omitempty"`
	Unread        bool      `json:"unread,omitempty"`
	NoBuild       bool      `json:"no_build,omitempty"`
}

// RecordReport is every promotion record of one app that a box refuses or
// that could not be read, whichever versions the channel heads name (hunt
// H3-M2, fix round 2, Astra P1): one signed under a key grant that names no
// account, one refused for any other reason, and one a store error kept
// from being read. Proof binding, rootfs launch, the held stage, console
// copies and fleet create read a record for any version, head or not, so a
// head that verifies says nothing about the records behind it. Promoting a
// head's version again writes no record, so a refused line is repaired by
// `carlos releases authorize`, unless its build is gone (NoBuild); an Unread
// line needs the report run again. It reads every record once, and the
// manifest of each refused one, at an operator's request: a one-time sweep,
// never a box's poll. A listing that fails is an error, never a shorter
// inventory. A record that vanished between the listing and its read is
// skipped, as nothing refuses an absent record that the heads' own lines
// (NoRecord) do not report.
func RecordReport(ctx context.Context, s Store, pub ed25519.PublicKey, acct, app string) ([]RecordState, error) {
	prefix := PromotedPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	slices.Sort(keys)
	var out []RecordState
	for _, k := range keys {
		version := strings.TrimPrefix(k, prefix)
		// No reader builds a record key from a name that is not a version
		// (PromotionRecordKey's callers validate it first).
		if !ValidVersion(version) || version == "dev" {
			continue
		}
		_, err := ReadPromotionRecord(ctx, s, pub, acct, app, version)
		var ug *GrantUnboundError
		var st RecordState
		switch {
		case err == nil, errors.Is(err, ErrNoPromotionRecord):
			continue
		case errors.Is(err, ErrRecordUnread):
			out = append(out, RecordState{Version: version, Err: fmt.Sprintf("%s: %v", k, err), Unread: true})
			continue
		case errors.As(err, &ug):
			st = RecordState{Version: version, Grant: ug.Name, GrantMintedAt: ug.MintedAt}
		default:
			st = RecordState{Version: version, Err: fmt.Sprintf("%s: %v", k, err)}
		}
		// Authorizing replaces the record from the build's manifest, so a
		// record whose build is gone needs another remedy; a manifest that
		// could not be read leaves that unknown.
		switch _, _, merr := s.Get(ctx, ManifestKey(acct, app, version)); {
		case errors.Is(merr, os.ErrNotExist):
			st.NoBuild = true
		case merr != nil:
			st.Unread, st.Err = true, fmt.Sprintf("%s: %v", ManifestKey(acct, app, version), merr)
		}
		out = append(out, st)
	}
	return out, nil
}
