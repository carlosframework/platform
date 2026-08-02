// The migration seam. App identity became account-scoped (bucket keys gained
// an account-sqid segment), but the DATA moves days after the CODE lands —
// there is deliberately no flag day. So every read path tries the qualified
// key first and falls back to the legacy unqualified one; every write path
// uses the qualified key only.
//
// This whole file is temporary by design: it is deleted once both deployments
// are migrated and verified (spec §5's gate — every channel pointer resolves
// qualified with the fallback disabled, and one adopt pass is a no-op).
// Deleting the LEGACY OBJECTS is an operator step behind that gate; nothing
// in the code ever removes one.
package release

import (
	"context"
	"errors"
	"os"
	"regexp"
)

// OpsAccount is the built-in operator account's sqid — registry id 1 under
// the frozen encoder. It is the default account for CLI-added apps, and what
// a caller that genuinely has no account in hand passes.
const OpsAccount = "bab"

// LegacySource names the account-less key space, so an operator can point at
// it. Before accounts existed every app lived at apps/<app>/…, and those keys
// carry no sqid — which left `accounts migrate` with no way to spell "move
// THIS into ops": the verb refuses a bare move into ops (ops is also its
// default source, and guessing the direction is not its job), and -from only
// took a sqid the legacy space does not have. Ops apps were stranded on legacy
// keys, and the read-fallback could never be retired.
//
// Usable as a sentinel because the frozen encoder's alphabet omits i, l and o,
// so Sqid() can never emit "legacy" for any id. TestLegacySourceIsNotASqid
// pins that, because the day the alphabet changes is the day this silently
// becomes a real account's name.
const LegacySource = "legacy"

// acctRe pins an account sqid to what the frozen encoder emits: lowercase
// letters only, at least three of them (the encoder's offset guarantees it).
// It exists so a caller can't smuggle a path segment — or an empty string —
// into a bucket key.
var acctRe = regexp.MustCompile(`^[a-z]{3,16}$`)

// ValidAccount reports whether a is usable as the account segment of a bucket
// key.
func ValidAccount(a string) bool { return acctRe.MatchString(a) }

// GetWithFallback reads key, and on NOT-FOUND reads legacy instead. It
// reports which one answered, so callers can log the migration's progress and
// so a writer knows whether it holds an etag for the key it is about to write
// (it does not: a legacy read's etag belongs to a different object, and the
// qualified Put must be create-only).
//
// A store error that is not "not found" is returned as-is and never retried
// against legacy. Masking a broken bucket as a fallback miss would make it
// look like an unmigrated app — and the migration would then happily "verify"
// an app it never actually read.
func GetWithFallback(ctx context.Context, s Store, key, legacy string) (body []byte, etag string, usedLegacy bool, err error) {
	body, etag, err = s.Get(ctx, key)
	if err == nil {
		return body, etag, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, "", false, err
	}
	body, etag, err = s.Get(ctx, legacy)
	if err != nil {
		// Both absent: report the miss against the key the caller asked for,
		// still os.ErrNotExist-wrapped so errors.Is keeps working.
		return nil, "", false, err
	}
	return body, etag, true, nil
}

// ListWithFallback lists prefix, and falls back to the legacy prefix when the
// qualified one holds nothing. It returns the prefix that answered so callers
// can trim key names correctly.
//
// "Empty" is the miss condition here rather than an error, because listing a
// prefix with no objects under it is not an error in either store — which
// also means a genuinely empty qualified prefix reads as unmigrated. That is
// the honest reading during the window: an app with nothing under its
// qualified prefix has not moved yet.
func ListWithFallback(ctx context.Context, s Store, prefix, legacy string) (keys []string, prefixUsed string, usedLegacy bool, err error) {
	keys, err = s.List(ctx, prefix)
	if err != nil {
		return nil, "", false, err
	}
	if len(keys) > 0 {
		return keys, prefix, false, nil
	}
	keys, err = s.List(ctx, legacy)
	if err != nil {
		return nil, "", false, err
	}
	return keys, legacy, true, nil
}
