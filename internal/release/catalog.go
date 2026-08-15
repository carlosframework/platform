// The root-signed instance-type catalog: the price list private instance
// provisioning reads to quote and rent a dedicated box. Unlike
// production.go's per-app flag, this object is DEPLOYMENT-level — one
// catalog for the whole bucket, not one per app — so its key sits beside
// economics/ rather than under an app prefix, and its payload names no
// account/app for a verifier to check. Everything else is production.go's
// discipline transliterated: the same signedWrapper envelope, the same
// root-ONLY rule (a wrapper carrying a key grant is refused before its
// signature is even checked, because a scoped key that could set prices
// could rent boxes at any price it likes), the same CAS write (first write
// create-only, ErrCASConflict surfaced, never overwritten blind) and the
// same same-second SetAt bump.
package release

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// CatalogRow is one buyable (provider, region, instance_type) triple: the
// exact shape provisioning reads to launch a box and bill it.
type CatalogRow struct {
	Provider     string  `json:"provider"` // "aws" only in v1
	Region       string  `json:"region"`   // cloud region, e.g. "eu-west-1"
	InstanceType string  `json:"instance_type"`
	Arch         string  `json:"arch"` // "arm64" only in v1
	HourlyUSD    float64 `json:"hourly_usd"`
	AMI          string  `json:"ami"` // pinned per row — never most_recent at provision time
	RootGB       int     `json:"root_gb"`
}

// Catalog is the signed payload: the whole price list at once, replaced
// wholesale on every write (no per-row CAS — an operator editing the
// catalog is editing the list, not one row in isolation).
type Catalog struct {
	Schema int          `json:"schema"` // 1
	Rows   []CatalogRow `json:"rows"`
	// Actor is who set it — a console operator's address. Recorded for the
	// same audit reasoning ProductionFlag.Actor exists.
	Actor string    `json:"actor,omitempty"`
	SetAt time.Time `json:"set_at"`
}

// CatalogKey is where the catalog lives: beside the other economics/
// objects (scenarios, bills), deliberately deployment-level rather than
// under an app prefix — there is exactly one catalog per deployment, not
// one per app.
const CatalogKey = "economics/catalog.json"

// SetCatalog writes the catalog, root key only, CAS over whatever is there
// (a concurrent write surfaces as ErrCASConflict — re-ask, never overwrite
// blind). Only c.Rows is read from the caller's Catalog — Schema, Actor and
// SetAt are stamped here, exactly as SetProduction stamps ProductionFlag's
// own fields; c itself must be non-nil (a nil c is the caller's bug, not a
// state this function tries to make sense of). Rows are validated BEFORE
// the store is ever touched — production.go's own order (ValidAccount/
// ValidApp ahead of any read: SetProduction's first two checks) — so a
// transient store failure never masks a validation error the caller could
// have been told about for free. SetAt is stamped after the read, bumped
// strictly past the existing object's own SetAt on a same-second rewrite —
// see ProductionFlag's SetProduction for why: two writes inside one
// wall-clock second would otherwise share a SetAt, and anything treating an
// equal SetAt as "nothing new" would silently swallow the second write.
func SetCatalog(ctx context.Context, s Store, priv ed25519.PrivateKey, c *Catalog, actor string) error {
	if len(priv) != ed25519.PrivateKeySize {
		return fmt.Errorf("set catalog: no usable release signing key")
	}
	if err := ValidateCatalogRows(c.Rows); err != nil {
		return fmt.Errorf("set catalog: %w", err)
	}
	raw, etag, err := s.Get(ctx, CatalogKey)
	if errors.Is(err, os.ErrNotExist) {
		etag = "" // first write: create-only
	} else if err != nil {
		return fmt.Errorf("set catalog: read %s: %w", CatalogKey, err)
	}
	setAt := time.Now().UTC().Truncate(time.Second)
	if err == nil {
		if existing, verr := verifyCatalog(priv.Public().(ed25519.PublicKey), raw); verr == nil && !existing.SetAt.Before(setAt) {
			setAt = existing.SetAt.Add(time.Second)
		}
	}
	rows := c.Rows
	if rows == nil {
		rows = []CatalogRow{}
	}
	cat := &Catalog{Schema: 1, Rows: rows, Actor: actor, SetAt: setAt}
	if err := validateCatalog(cat); err != nil {
		return fmt.Errorf("set catalog: %w", err)
	}
	payload, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return err
	}
	b64 := base64.StdEncoding.EncodeToString(payload)
	wrapper, err := json.MarshalIndent(signedWrapper{
		Payload: b64,
		Sig:     base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b64))),
	}, "", "  ")
	if err != nil {
		return err
	}
	_, err = s.Put(ctx, CatalogKey, wrapper, etag)
	return err
}

// ReadCatalog resolves the catalog. A MISSING object is (nil, nil) — no
// catalog configured yet, not a fault. Any OTHER failure (unreadable,
// unverifiable, malformed) is the error — a caller about to quote or
// provision against this list must never silently treat "cannot verify" as
// "empty catalog".
func ReadCatalog(ctx context.Context, s Store, pub ed25519.PublicKey) (*Catalog, error) {
	raw, _, err := s.Get(ctx, CatalogKey)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return verifyCatalog(pub, raw)
}

// verifyCatalog is verifyProductionFlag's discipline transliterated: refuse
// a grant outright, check the signature against the ROOT key alone, decode
// after, validate the payload.
func verifyCatalog(pub ed25519.PublicKey, wrapper []byte) (*Catalog, error) {
	var sw signedWrapper
	if err := json.Unmarshal(wrapper, &sw); err != nil {
		return nil, fmt.Errorf("catalog wrapper: %v", err)
	}
	if sw.Grant != nil {
		return nil, fmt.Errorf("catalog: signed by a scoped key — the catalog takes the root key, because a delegate that could set prices could rent boxes at any price it likes")
	}
	if len(pub) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("catalog: no usable release public key")
	}
	sig, err := base64.StdEncoding.DecodeString(sw.Sig)
	if err != nil {
		return nil, fmt.Errorf("catalog sig: %v", err)
	}
	if !ed25519.Verify(pub, []byte(sw.Payload), sig) {
		return nil, fmt.Errorf("catalog signature verification failed")
	}
	payload, err := base64.StdEncoding.DecodeString(sw.Payload)
	if err != nil {
		return nil, fmt.Errorf("catalog payload: %v", err)
	}
	var c Catalog
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, fmt.Errorf("catalog payload: %v", err)
	}
	if err := validateCatalog(&c); err != nil {
		return nil, err
	}
	return &c, nil
}

// validateCatalog checks the payload shape (Schema, SetAt) and every row —
// see ValidateCatalogRows for the row rules. Split out so a caller that
// only has ROWS to check (the console write door, before SetCatalog stamps
// Schema/SetAt) can classify a bad row as its own 4xx without also needing
// a fully-formed Catalog to satisfy the envelope checks below.
func validateCatalog(c *Catalog) error {
	if c.Schema != 1 {
		return fmt.Errorf("unsupported catalog schema %d", c.Schema)
	}
	if c.SetAt.IsZero() {
		return fmt.Errorf("catalog has no set_at")
	}
	return ValidateCatalogRows(c.Rows)
}

// ValidateCatalogRows checks every row: every field non-empty (RootGB and
// HourlyUSD non-zero — the numeric equivalent of "non-empty" for a field
// that must describe a real box), HourlyUSD strictly positive, and
// (provider, region, instance_type) unique across the list — two rows
// quoting the same buyable triple at different prices would make "the"
// price ambiguous. Exported so a write door can validate a caller-submitted
// row set and report a 4xx BEFORE calling SetCatalog, the same shape
// economics.Scenario.Validate() gives handleEconomicsScenarioSave.
func ValidateCatalogRows(rows []CatalogRow) error {
	type triple struct{ provider, region, instanceType string }
	seen := make(map[triple]bool, len(rows))
	for i, row := range rows {
		if row.Provider == "" || row.Region == "" || row.InstanceType == "" || row.Arch == "" || row.AMI == "" {
			return fmt.Errorf("catalog row %d: every field must be set", i)
		}
		if row.HourlyUSD <= 0 {
			return fmt.Errorf("catalog row %d (%s/%s/%s): hourly_usd must be > 0, got %v", i, row.Provider, row.Region, row.InstanceType, row.HourlyUSD)
		}
		if row.RootGB <= 0 {
			return fmt.Errorf("catalog row %d (%s/%s/%s): root_gb must be > 0, got %d", i, row.Provider, row.Region, row.InstanceType, row.RootGB)
		}
		key := triple{row.Provider, row.Region, row.InstanceType}
		if seen[key] {
			return fmt.Errorf("catalog row %d: duplicate (provider, region, instance_type) %s/%s/%s", i, row.Provider, row.Region, row.InstanceType)
		}
		seen[key] = true
	}
	return nil
}
