package provision

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"

	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// ImageKey is one of an app's image signing keys as an instance record
// carries it (edge image resize spec §5): the key id in the clear, and the
// key value sealed to the deployment's secrets key, bound to the app's
// (account, app). Only a box holding the route opens it, through its route
// row (registry.Route.ImageKeys).
type ImageKey struct {
	Kid    string `json:"kid"`
	Sealed string `json:"sealed"`
}

// maxImageKeys is the current key and one previous one (spec §5): a rotation
// keeps the old key valid until the next rotation retires it.
const maxImageKeys = 2

// boundEnvelopePrefixes are the sealed-envelope versions that authenticate
// the (account, app) they were sealed for (internal/appconfig: "CSB2" and
// the post-quantum "CSB3"). An unbound v1 envelope opens for any app, so a
// key copied from one app's record to another's would verify there: it is
// refused. The prefix is read here because internal/appconfig imports this
// package; the console runs appconfig.CheckEnvelope's full structural check
// before any key state is written.
var boundEnvelopePrefixes = [][]byte{[]byte("CSB2"), []byte("CSB3")}

// ValidImageKeys is the one gate for a record's image keys: at most two,
// each with a valid kid (imageurl.ValidKid), no kid twice, and each sealed
// value a base64 bound envelope. nil and empty are valid and hold no key.
func ValidImageKeys(keys []ImageKey) error {
	if len(keys) > maxImageKeys {
		return fmt.Errorf("provision: %d image keys, at most %d", len(keys), maxImageKeys)
	}
	seen := make(map[string]bool, len(keys))
	for i, k := range keys {
		if !imageurl.ValidKid(k.Kid) {
			return fmt.Errorf("provision: image key %d: kid is not 8 lowercase base32 characters", i)
		}
		if seen[k.Kid] {
			return fmt.Errorf("provision: image key %d: kid %s is listed twice", i, k.Kid)
		}
		seen[k.Kid] = true
		raw, err := base64.StdEncoding.DecodeString(k.Sealed)
		if err != nil {
			return fmt.Errorf("provision: image key %s: sealed value is not base64", k.Kid)
		}
		bound := false
		for _, p := range boundEnvelopePrefixes {
			if bytes.HasPrefix(raw, p) {
				bound = true
			}
		}
		if !bound {
			return fmt.Errorf("provision: image key %s: sealed value is not a bound envelope", k.Kid)
		}
	}
	return nil
}

// EncodeImageKeys is the canonical text of a key list, the form the route
// row's image_keys column holds: compact JSON in the list's order (current
// first), "" for none, so a row with no keys reads as it did before the
// column existed.
func EncodeImageKeys(keys []ImageKey) string {
	if len(keys) == 0 {
		return ""
	}
	b, err := json.Marshal(keys)
	if err != nil {
		// A []ImageKey of two strings always marshals.
		panic(err)
	}
	return string(b)
}

// DecodeImageKeys reads a route row's image_keys column: "" is no key; any
// other text must be a key list ValidImageKeys accepts.
func DecodeImageKeys(s string) ([]ImageKey, error) {
	if s == "" {
		return nil, nil
	}
	var keys []ImageKey
	dec := json.NewDecoder(bytes.NewReader([]byte(s)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&keys); err != nil {
		return nil, fmt.Errorf("provision: image keys do not decode: %w", err)
	}
	// The end of the text, not dec.More: More is false at a stray ] or }.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("provision: image keys carry trailing data")
	}
	if err := ValidImageKeys(keys); err != nil {
		return nil, err
	}
	return keys, nil
}

// SetRecordImageKeys replaces an existing instance record's image keys
// (current first; nil or empty clears them). The narrow read-CAS-put of
// SetRecordAssetGen, through updateRecord: every other field is carried as
// read. The same keys again write nothing (errRecordUnchanged); changed
// says whether a write landed. Not-found is
// returned verbatim (os.ErrNotExist-wrapped). The console's
// applyImageKeysLocked is its only production caller: it is what gives a
// record keys, always from the key state read under the same app lock.
func SetRecordImageKeys(ctx context.Context, s release.Store, acct, app, host string, keys []ImageKey) (changed bool, err error) {
	if err := ValidImageKeys(keys); err != nil {
		return false, err
	}
	want := EncodeImageKeys(keys)
	_, err = updateRecord(ctx, s, acct, app, host, func(rec *Record) error {
		if EncodeImageKeys(rec.ImageKeys) == want {
			changed = false
			return errRecordUnchanged
		}
		changed = true
		if len(keys) == 0 {
			rec.ImageKeys = nil
		} else {
			rec.ImageKeys = append([]ImageKey(nil), keys...)
		}
		return nil
	})
	if err != nil {
		changed = false
	}
	return changed, err
}

// routeImageKeys is the route row's image_keys value for a record: its keys
// in EncodeImageKeys' text, or "" when it has none or they fail
// ValidImageKeys. A record with bad keys converges to none, so signed URLs
// fail closed (403) on that instance rather than being checked against a
// key the platform did not mint.
func routeImageKeys(rec Record) string {
	if err := ValidImageKeys(rec.ImageKeys); err != nil {
		log.Printf("provision: %s: image keys on the record ignored: %v", rec.Host, err)
		return ""
	}
	return EncodeImageKeys(rec.ImageKeys)
}

// convergeImageKeys is convergeOwned's image-key step: the row's image_keys
// follow the record, both ways, down to none, through SetImageKeys.
func convergeImageKeys(reg *registry.Registry, rec Record, existing registry.Route, dryRun bool) error {
	want := routeImageKeys(rec)
	if existing.ImageKeys == want {
		return nil
	}
	if dryRun {
		log.Printf("provision: dry-run: would converge %s image keys (%d entries)", rec.Host, len(rec.ImageKeys))
		return nil
	}
	if err := reg.SetImageKeys(rec.Host, want); err != nil {
		log.Printf("provision: converge image keys on %s: %v", rec.Host, err)
		return fmt.Errorf("converge image keys on %s: %w", rec.Host, err)
	}
	log.Printf("provision: converged %s image keys (%d entries)", rec.Host, len(rec.ImageKeys))
	return nil
}
