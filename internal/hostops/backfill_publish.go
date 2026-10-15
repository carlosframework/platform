package hostops

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/hostactors"

	"github.com/carlosframework/platform/internal/release"
)

// Publish freezes exact report bytes into #232's already-fenced backfill.
// The collecting manifest is the global create/record-writer freeze. Its ETag
// is supplied by the #232 coordinator, which retains that freeze through done.
func (b *Backfill) Publish(ctx context.Context, signer release.Signer, collectingETag string) error {
	raw, tag, err := b.Store.Get(ctx, BackfillKey)
	if err != nil {
		return err
	}
	var p BackfillPlan
	if tag != collectingETag || tag == "" || release.VerifyRootEnvelope(b.Directory.PublicKey, raw, &p) != nil || p.V != 1 || p.Phase != "collecting" || p.ID == "" || p.CreatedAt.IsZero() || p.Hosts == nil {
		return ErrContract
	}
	a := ProductionAuthority{Store: b.Store, Directory: b.Directory}
	census, err := a.census(ctx, "", "", p.ID, p.DirectoryRevision, nil)
	if err != nil {
		return err
	}
	p.Reports = map[string]string{}
	for box, report := range census.Reports {
		if report.CapturedAt.Before(p.CreatedAt) {
			return ErrIdentity
		}
		key, err := reportKey(p.ID, box)
		if err != nil {
			return err
		}
		body, _, err := b.Store.Get(ctx, key)
		if err != nil {
			return err
		}
		var envelope CensusEnvelope
		if json.Unmarshal(body, &envelope) != nil || envelope.Report.Reservation != report.Reservation || !envelope.Report.Complete {
			return ErrIdentity
		}
		sum := sha256.Sum256(body)
		p.Reports[box] = hex.EncodeToString(sum[:])
	}
	// No activation over unfinished seed state (seeded-instances; merge
	// review S2): with claims on nothing can commit, abort or finish it.
	// Checked here, under the collecting freeze, on the census just read.
	if err := activationSeedRefusal(census); err != nil {
		return err
	}
	for _, r := range census.Records {
		if err := CheckHostQuarantine(ctx, b.Store, r.Holder.Host); err != nil {
			return err
		}
		selected, ok := p.Hosts[r.Holder.Host]
		if !ok || selected.Key != r.Holder.Key || selected.ETag != r.ETag || selected.Acquisition == "" || r.Holder.Acquisition != selected.Acquisition {
			return ErrIdentity
		}
	}
	if len(p.Hosts) != len(census.Records) {
		return ErrIdentity
	}
	p.Phase = "adopting"
	body, err := release.SignRootEnvelope(signer, p)
	if err != nil {
		return err
	}
	_, err = b.Store.Put(ctx, BackfillKey, body, tag)
	return err
}

// PublishCensusReport is called by the guarded box census collector. Each box
// owns its private signing key; the root-signed roster binds its public key to
// verified enrollment. The console has only that public key.
func PublishCensusReport(ctx context.Context, store release.Store, d hostactors.Directory, report CensusReport, private ed25519.PrivateKey) error {
	if len(private) != ed25519.PrivateKeySize {
		return ErrContract
	}
	roster, err := d.Read(ctx)
	if err != nil {
		return err
	}
	box, ok := roster.Roster.Boxes[report.Box]
	if !ok || report.Enrollment != box.Enrollment || report.DirectoryRevision != roster.Roster.Revision || !bytes.Equal(private.Public().(ed25519.PublicKey), box.CensusPublicKey) || report.BootID == "" || !report.Complete || report.Installations == nil || report.CapturedAt.IsZero() {
		return ErrIdentity
	}
	canonical, err := json.Marshal(report)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(CensusEnvelope{Report: report, Signature: ed25519.Sign(private, canonical)})
	if err != nil {
		return err
	}
	key, err := reportKey(report.Reservation, report.Box)
	if err != nil {
		return err
	}
	if _, err = store.Put(ctx, key, raw, ""); err == nil {
		return nil
	}
	if !errors.Is(err, release.ErrCASConflict) {
		return err
	}
	previous, _, err := store.Get(ctx, key)
	if err != nil {
		return err
	}
	if !bytes.Equal(previous, raw) {
		return ErrIdentity
	}
	return nil
}

// AuthorizeBackfillApp is the only legacy app-admission initialization proof.
// It accepts the same complete frozen census as host adoption, including apps
// with no host records. Empty results from a failed listing never qualify.
func (a ProductionAuthority) AuthorizeBackfillApp(ctx context.Context, account, app string) (string, error) {
	if a.Backfill == nil || !safeSegment(account) || !safeSegment(app) {
		return "", ErrContract
	}
	p, tag, err := a.Backfill.read(ctx)
	if err != nil {
		return "", err
	}
	census, err := a.census(ctx, account, app, p.ID, p.DirectoryRevision, p.Reports)
	if err != nil {
		return "", err
	}
	apps, err := Apps(ctx, a.Store)
	if err != nil {
		return "", err
	}
	found := false
	for _, candidate := range apps {
		if candidate.Account == account && candidate.Name == app {
			found = true
		}
	}
	if !found {
		return "", ErrIdentity
	}
	for _, r := range census.Records {
		planned, ok := p.Hosts[r.Holder.Host]
		if !ok || planned.Key != r.Holder.Key || planned.ETag != r.ETag || planned.Acquisition == "" || planned.Acquisition != r.Holder.Acquisition {
			return "", ErrIdentity
		}
		if err = CheckHostQuarantine(ctx, a.Store, r.Holder.Host); err != nil {
			return "", err
		}
	}
	_, fresh, err := a.Backfill.read(ctx)
	if err != nil {
		return "", err
	}
	if fresh != tag {
		return "", ErrPending
	}
	return p.ID, nil
}
