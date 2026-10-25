package console

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/release"
)

// The offline move door's admission and backfill checks (MV-O20, MV-O29),
// read here and not through hostops since claims cleanup R1: host claims
// are off everywhere and hostops is going, but a deployment that ever wrote
// one of these objects must still be refused. Each key is hostops' own
// (TestOfflineAbsenceKeysAreTheClaimKeys). The claim object itself is still
// read through hostclaim (offlineClaimEvidence).

// offlineBackfillKey is the host-claim backfill plan (hostops.BackfillKey).
const offlineBackfillKey = "control/hosts-backfill.json"

// offlineAdmissionKey is an app's claim admission (hostops.AdmissionKey);
// false for an account or app that is not well formed.
func offlineAdmissionKey(account, app string) (string, bool) {
	if !controlname.ValidAccount(account) || !controlname.ValidApp(app) {
		return "", false
	}
	return "apps/" + account + "/" + app + "/admission.json", true
}

// offlineBackfillPlan and offlineBackfillHost are hostops.BackfillPlan and
// hostops.BackfillHost field for field: the plan is a signed root envelope
// whose payload must re-encode byte for byte, so the shapes cannot differ
// (TestOfflineBackfillPlanReadsTheClaimPlan).
type offlineBackfillHost struct {
	Key         string `json:"key"`
	ETag        string `json:"etag"`
	Acquisition string `json:"acq"`
	Region      string `json:"region"`
	Box         string `json:"box"`
}
type offlineBackfillPlan struct {
	V                 int                            `json:"v"`
	ID                string                         `json:"id"`
	Phase             string                         `json:"phase"`
	DirectoryRevision uint64                         `json:"directory_revision"`
	CreatedAt         time.Time                      `json:"created_at"`
	Reports           map[string]string              `json:"reports"`
	Hosts             map[string]offlineBackfillHost `json:"hosts"`
}

// errOfflineBackfillBegun is a backfill plan that has begun, or that does
// not verify under the release key (hostops.ErrPending, hostops.ErrIdentity).
var errOfflineBackfillBegun = errors.New("console: the host-claim backfill has begun")

// offlineBackfillFreeze is hostops.CheckCreateFreeze: nil with no plan or a
// verified plan at done, errOfflineBackfillBegun for any other plan, and the
// read's own error when the plan cannot be read.
func offlineBackfillFreeze(ctx context.Context, s release.Store, pub ed25519.PublicKey) error {
	raw, _, err := s.Get(ctx, offlineBackfillKey)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var plan offlineBackfillPlan
	if release.VerifyRootEnvelope(pub, raw, &plan) != nil || plan.V != 1 || plan.ID == "" || plan.Phase != "done" {
		return errOfflineBackfillBegun
	}
	return nil
}
