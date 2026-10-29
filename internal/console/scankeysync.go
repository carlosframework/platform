package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

func scanSecretHash(v appconfig.Var) string {
	if v.Kind != "secret" || v.Envelope == "" {
		return ""
	}
	// SealedTo says which key sealed the value, not what was delivered: left
	// out, a Var without it hashes as it did before the field existed.
	v.SealedTo = ""
	raw, _ := json.Marshal(v)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func (s *Server) callbackKeyCurrent(ctx context.Context, acct, app string, rec *objstore.Record) (bool, error) {
	if rec == nil || rec.Declared == nil || rec.Scanning == nil || rec.Scanning.Enabled == nil ||
		rec.Scanning.WebhookKeyID != s.cfg.CallbackSigner.CurrentKeyID() || rec.Scanning.WebhookConfigHash == "" {
		return false, nil
	}
	manifest, err := appconfig.Get(ctx, s.cfg.Releases, acct, app)
	if err != nil {
		return false, err
	}
	return scanSecretHash(manifest.Vars[rec.Declared.EnvPrefix+"_SCAN_CALLBACK_SECRET"]) == rec.Scanning.WebhookConfigHash, nil
}

// deliverCallbackRevision seals app's callback secret for generation gen
// with sealer, the app's own (sealKeyFor), and delivers it.
func (s *Server) deliverCallbackRevision(ctx context.Context, sealer appconfig.Sealer, acct, app string, rec *objstore.Record, gen int) (string, error) {
	if s.cfg.CallbackSigner == nil || rec.Declared == nil {
		return "", ErrNoCallbackKey
	}
	v, err := sealer.Seal(appconfig.Binding{Account: acct, App: app}, s.cfg.CallbackSigner.DerivedKey(acct, app, gen))
	if err != nil {
		return "", err
	}
	_, err = appconfig.Apply(ctx, s.cfg.Releases, acct, app, map[string]appconfig.Var{
		rec.Declared.EnvPrefix + "_SCAN_CALLBACK_SECRET": v,
	}, nil)
	return scanSecretHash(v), err
}

// errCallbackSealKey is convergeCallbackKey's failure to choose the app's
// seal key (sealKeyFor), before it wrote anything: a keyless fleet, no
// deployment key, a registry read. The rotation pass skips such an app and
// tries it again on its next run.
type errCallbackSealKey struct{ err error }

func (e errCallbackSealKey) Error() string { return "choose the seal key: " + e.err.Error() }
func (e errCallbackSealKey) Unwrap() error { return e.err }

// The completion record names the exact sealed value. A concurrent console
// can overwrite config after a successful rotation, even when the master ID
// is unchanged; the next pass must detect and repair that incomplete state.
//
// The secret is sealed to the app's own key (sealKeyFor, read from acct's
// sqid alone, so a hand-built &Account{Sqid: ...} is enough). It is chosen
// only once a delivery is due, so an app whose key is current costs no
// registry read. The caller holds the account lock (spec §5.2.1).
func (s *Server) convergeCallbackKey(ctx context.Context, acct *Account, app string) (changed bool, result *objstore.Record, err error) {
	var sealer appconfig.Sealer
	chosen := false
	for attempt := 0; attempt < 4; attempt++ {
		tomb, err := release.ReadAppTombstone(ctx, s.cfg.Releases, acct.Sqid, app)
		if err != nil {
			return changed, nil, err
		}
		if tomb != nil {
			return changed, nil, objstore.ErrQueueNotPermitted
		}
		rec, _, err := objstore.Get(ctx, s.cfg.Releases, acct.Sqid, app)
		if err != nil {
			return changed, nil, err
		}
		if rec == nil || rec.Declared == nil || rec.Provisioned == nil || rec.Scanning == nil || rec.Scanning.Enabled == nil {
			return changed, rec, objstore.ErrQueueNotPermitted
		}
		if current, err := s.callbackKeyCurrent(ctx, acct.Sqid, app, rec); err != nil || current {
			return changed, rec, err
		}
		if !chosen {
			if sealer, err = s.sealKeyFor(ctx, acct.Sqid, app); err != nil {
				return changed, rec, errCallbackSealKey{err}
			}
			chosen = true
		}
		gen, prefix := rec.Scanning.WebhookGen, rec.Declared.EnvPrefix
		hash, err := s.deliverCallbackRevision(ctx, sealer, acct.Sqid, app, rec, gen)
		if errors.Is(err, release.ErrCASConflict) {
			continue
		}
		if err != nil {
			return changed, rec, err
		}
		changed = true
		_, err = s.writeScanRecord(ctx, acct, app, func(fresh *objstore.Record) error {
			if fresh.Declared == nil || fresh.Scanning == nil || fresh.Scanning.Enabled == nil {
				return objstore.ErrQueueNotPermitted
			}
			if fresh.Scanning.WebhookGen != gen || fresh.Declared.EnvPrefix != prefix {
				return release.ErrCASConflict
			}
			fresh.Scanning.WebhookKeyID = s.cfg.CallbackSigner.CurrentKeyID()
			fresh.Scanning.WebhookConfigHash = hash
			return nil
		})
		if errors.Is(err, objstore.ErrQueueNotPermitted) {
			if _, cleanupErr := appconfig.Apply(ctx, s.cfg.Releases, acct.Sqid, app, nil, []string{prefix + "_SCAN_CALLBACK_SECRET"}); cleanupErr != nil {
				return changed, rec, cleanupErr
			}
			continue
		}
		if err != nil && !errors.Is(err, release.ErrCASConflict) {
			return changed, rec, err
		}
	}
	return changed, nil, release.ErrCASConflict
}
