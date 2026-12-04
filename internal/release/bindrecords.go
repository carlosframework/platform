package release

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// The bulk bind (#1684, hunt H3-M2 option B). A console before v0.44.2
// signed every deploy-credential promote under a `deploy.<credential>` key
// grant that names no account, and wrote that promote's record under it.
// v0.44.2+ readers refuse such a record (ErrGrantUnbound). Binding one
// re-signs its own signed payload, byte for byte, with the root key: the
// channel, time, actor and digest stay as they were, so the record says
// what it said before and is now bound. It never writes an authorization.
// Which grants may be bound is the caller's to decide (the console checks
// the grant names one of the account's own deploy credentials); this file
// only checks everything else.

// Why a record is planned but not bound. "" on a line means bind it.
const (
	// SkipRefused is a record refused for a reason other than the account
	// binding: another account's grant, a grant that does not cover its
	// channel at its time, a bad signature, an invalid payload. Detail says
	// which. Binding never repairs it.
	SkipRefused = "refused"
	// SkipNoBuild is an unbound record whose build's manifest is gone.
	SkipNoBuild = "no-build"
	// SkipDigestMismatch is an unbound record whose version's manifest now
	// hashes to other bytes than the record binds.
	SkipDigestMismatch = "digest-mismatch"
	// SkipNonCanonical is an unbound record whose signed payload is not
	// exactly the bytes a record writer produces for its fields (extra or
	// repeated fields, another layout). The root signs the whole payload,
	// so it signs only a payload that can be nothing but this record
	// (Astra, Task 1 round 2, P1-1).
	SkipNonCanonical = "non-canonical"
	// SkipInvalidManifest is an unbound record whose version's manifest
	// hashes to the record's digest but is not a valid manifest for it.
	// Detail says why.
	SkipInvalidManifest = "invalid-manifest"
	// SkipUnread is a record or manifest the store did not return: its
	// state is unknown until the plan is run again. Detail says why.
	SkipUnread = "unread"
)

// RecordBindLine is one promotion record the bulk bind found that a
// v0.44.2+ reader refuses. Grant, GrantMintedAt, Channel, At and
// ManifestDigest are the signed record's, set on every line whose record
// verifies apart from its account binding. RecordDigest is the sha256 of
// the record object's bytes as this plan read them: BindRecord binds only
// those bytes, so whatever a caller decided from this line (whose grant
// it is) applies to exactly the record it signs (Astra, Task 1 round 1).
type RecordBindLine struct {
	Version        string    `json:"version"`
	RecordDigest   string    `json:"record_digest,omitempty"`
	Grant          string    `json:"grant,omitempty"`
	GrantMintedAt  time.Time `json:"grant_minted_at,omitzero"`
	GrantExpiresAt time.Time `json:"grant_expires_at,omitzero"`
	Channel        string    `json:"channel,omitempty"`
	At             time.Time `json:"at,omitzero"`
	ManifestDigest string    `json:"manifest_digest,omitempty"`
	Skip           string    `json:"skip,omitempty"`
	Detail         string    `json:"detail,omitempty"`
}

// MaxRecordBindLimit bounds one PlanRecordBinds page.
const MaxRecordBindLimit = 500

// PlanRecordBinds reads one page of an app's promotion records, in version
// order, starting after the version `after`, at most limit of them. It
// returns a line for each record a v0.44.2+ reader refuses, and the cursor
// for the next page ("" when this page reached the end). A record that
// verifies, is root-signed, or is absent gives no line. It writes nothing.
func PlanRecordBinds(ctx context.Context, s Store, pub ed25519.PublicKey, acct, app, after string, limit int) ([]RecordBindLine, string, error) {
	if limit < 1 || limit > MaxRecordBindLimit {
		return nil, "", fmt.Errorf("record bind page limit %d is outside 1-%d", limit, MaxRecordBindLimit)
	}
	if len(pub) != ed25519.PublicKeySize {
		return nil, "", fmt.Errorf("record bind: no usable release public key")
	}
	prefix := PromotedPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, "", err
	}
	versions := make([]string, 0, len(keys))
	for _, k := range keys {
		v := strings.TrimPrefix(k, prefix)
		// No reader builds a record key from a name that is not a version.
		if ValidVersion(v) && v != "dev" && v > after {
			versions = append(versions, v)
		}
	}
	slices.Sort(versions)
	var out []RecordBindLine
	for i, v := range versions {
		if i == limit {
			return out, versions[i-1], nil
		}
		if l := planRecordBind(ctx, s, pub, acct, app, v); l != nil {
			out = append(out, *l)
		}
	}
	return out, "", nil
}

func planRecordBind(ctx context.Context, s Store, pub ed25519.PublicKey, acct, app, version string) *RecordBindLine {
	key := PromotionRecordKey(acct, app, version)
	raw, _, err := s.Get(ctx, key)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return &RecordBindLine{Version: version, Skip: SkipUnread, Detail: fmt.Sprintf("%s: %v", key, err)}
	}
	if _, _, err := verifyRecord(pub, raw, acct, app, version, false); err == nil {
		return nil
	}
	rec, ug, err := verifyRecord(pub, raw, acct, app, version, true)
	if err != nil || ug == nil {
		detail := fmt.Sprintf("%s: %v", key, err)
		if err == nil {
			detail = key + ": refused, and not for its account binding"
		}
		return &RecordBindLine{Version: version, Skip: SkipRefused, Detail: detail}
	}
	if err := canonicalRecordPayload(raw, rec); err != nil {
		return &RecordBindLine{Version: version, RecordDigest: etagOf(raw), Grant: ug.Name, GrantMintedAt: ug.MintedAt,
			GrantExpiresAt: ug.ExpiresAt, Skip: SkipNonCanonical, Detail: fmt.Sprintf("%s: %v", key, err)}
	}
	l := &RecordBindLine{Version: version, RecordDigest: etagOf(raw), Grant: ug.Name, GrantMintedAt: ug.MintedAt, GrantExpiresAt: ug.ExpiresAt,
		Channel: rec.Channel, At: rec.At, ManifestDigest: rec.ManifestDigest}
	mkey := ManifestKey(acct, app, version)
	mraw, _, merr := GetQualified(ctx, s, mkey)
	switch {
	case errors.Is(merr, os.ErrNotExist):
		l.Skip = SkipNoBuild
	case merr != nil:
		l.Skip, l.Detail = SkipUnread, fmt.Sprintf("%s: %v", mkey, merr)
	case ManifestDigest(mraw) != rec.ManifestDigest:
		l.Skip = SkipDigestMismatch
	default:
		if _, err := parseManifest(mraw, acct, app, version); err != nil {
			l.Skip, l.Detail = SkipInvalidManifest, err.Error()
		}
	}
	return l
}

// ErrBindChanged is a record or build that is no longer what the plan
// showed: the record's bytes differ from the plan's RecordDigest, or its
// build's manifest is gone or hashes to other bytes. Nothing was written.
var ErrBindChanged = errors.New("release: the record or its build changed since the bind plan was made")

// BindRecord binds one record: version's promotion record, which must still
// be exactly the bytes a PlanRecordBinds line read (recordDigest, the
// line's RecordDigest) and must verify apart from its account binding, is
// re-signed with the root key, its payload unchanged. Root signer only.
// already is true when the record already verifies; nothing is written
// then. The build must still hash to the record's digest. The write is
// conditional on the record read, so a record replaced in between is never
// overwritten. BindRecord (claim_app_writes.go) runs it under one app
// mutation, as Authorize does.
func (sg Signer) claimRawBindRecord(ctx context.Context, s Store, acct, app, version, recordDigest string) (already bool, err error) {
	if sg.scope != nil || sg.grant != nil {
		return false, fmt.Errorf("%w: binding a promotion record", ErrAuthorizeRootOnly)
	}
	if err := sg.usable(); err != nil {
		return false, err
	}
	pub := sg.verifyPub()
	key := PromotionRecordKey(acct, app, version)
	raw, etag, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("%w: %s/%s has no promotion record", ErrBindChanged, app, version)
	}
	if err != nil {
		return false, fmt.Errorf("%w: %s/%s: %w", ErrRecordUnread, app, version, err)
	}
	if etag == "" {
		return false, fmt.Errorf("bind %s/%s: the store gave no etag for a conditional write", app, version)
	}
	if _, _, err := verifyRecord(pub, raw, acct, app, version, false); err == nil {
		return true, nil
	}
	if etagOf(raw) != recordDigest {
		return false, fmt.Errorf("%w: %s/%s", ErrBindChanged, app, version)
	}
	rec, ug, err := verifyRecord(pub, raw, acct, app, version, true)
	if err != nil {
		return false, err
	}
	if ug == nil {
		return false, fmt.Errorf("bind %s/%s: refused, and not for its account binding", app, version)
	}
	if err := canonicalRecordPayload(raw, rec); err != nil {
		return false, fmt.Errorf("bind %s/%s: %w", app, version, err)
	}
	if _, _, err := CheckManifestDigest(ctx, s, acct, app, version, rec.ManifestDigest); err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrManifestDigest) {
			return false, fmt.Errorf("%w: %s/%s: %w", ErrBindChanged, app, version, err)
		}
		return false, fmt.Errorf("bind %s/%s: the manifest: %w", app, version, err)
	}
	var sw signedWrapper
	if err := json.Unmarshal(raw, &sw); err != nil {
		return false, fmt.Errorf("promotion record wrapper: %v", err)
	}
	wire, err := json.MarshalIndent(signedWrapper{
		Payload: sw.Payload,
		Sig:     base64.StdEncoding.EncodeToString(ed25519.Sign(sg.key, []byte(sw.Payload))),
	}, "", "  ")
	if err != nil {
		return false, err
	}
	if _, err := s.Put(ctx, key, wire, etag); err != nil {
		return false, fmt.Errorf("bind %s/%s: %w", app, version, err)
	}
	return false, nil
}

// canonicalRecordPayload checks that a record's signed payload is exactly
// what every record writer since records began produces for its fields:
// json.MarshalIndent of the PromotionRecord with two-space indent, the time
// already whole seconds (WritePromotionRecord). Every signed document here
// shares one wrapper and the root signs a payload's bytes, so a payload
// with fields beyond the record's, or repeated ones, could carry a second
// document's meaning (a grant, a pointer) under the root signature the
// bind gives it. One that re-encodes to itself can only be this record.
func canonicalRecordPayload(raw []byte, rec *PromotionRecord) error {
	var sw signedWrapper
	if err := json.Unmarshal(raw, &sw); err != nil {
		return fmt.Errorf("promotion record wrapper: %v", err)
	}
	payload, err := base64.StdEncoding.DecodeString(sw.Payload)
	if err != nil {
		return fmt.Errorf("promotion record payload: %v", err)
	}
	want, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if string(payload) != string(want) || base64.StdEncoding.EncodeToString(payload) != sw.Payload {
		return errors.New("the signed payload is not the record's canonical encoding")
	}
	return nil
}
