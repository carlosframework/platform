package plaincopy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// Verdict is an operator's finding that one data bucket keeps daily copies
// as the spec's §4.4 asks: the object at VerdictKey, which only an operator
// may write.
//
// Nothing here says who wrote one: the check before a box is switched on
// does (the plan's Task 14, the verdict gate).
type Verdict struct {
	V int `json:"v"`
	// Bucket is the data bucket verified, in the AWS region Region.
	Bucket string `json:"bucket"`
	Region string `json:"region"`
	// Checks names what was checked.
	Checks []string `json:"checks"`
	// OffsiteEvidence is the operator's word that no offsite copy takes
	// plain/.
	OffsiteEvidence string `json:"offsite_evidence"`
	// ProbeKey is the box probe's result that the verdict rests on.
	ProbeKey string `json:"probe_key"`
	// Verifier is the ARN that verified it.
	Verifier   string    `json:"verifier"`
	VerifiedAt time.Time `json:"verified_at"`
	// ExpiresAt is when the verdict stops counting.
	ExpiresAt time.Time `json:"expires_at"`
}

const (
	// VerdictVersion is the only Verdict.V there is.
	VerdictVersion = 1
	// VerdictMax bounds a verdict's body.
	VerdictMax = 64 << 10
	// verdictTimeout bounds a run's one read of it.
	verdictTimeout = 30 * time.Second
	// verdictHolds is how long a run may go on by its one read: the
	// drill's default budget, which its --budget flag can lengthen.
	verdictHolds = 45 * time.Minute
)

// ErrVerdict is a body that is not a whole verdict for the bucket asked
// about.
var ErrVerdict = errors.New("plaincopy: not a verdict on this bucket")

// VerdictKey is the bucket's verdict in the deployment bucket.
func VerdictKey(bucket string) string { return "control/plain-verdicts/" + bucket + ".json" }

// parseVerdict is the verdict body holds, or an error wrapping ErrVerdict:
// over VerdictMax, not one JSON value, another version, any field missing
// or blank, or another bucket's. Whether it has expired is the caller's to
// ask.
func parseVerdict(body []byte, bucket string) (Verdict, error) {
	if len(body) > VerdictMax {
		return Verdict{}, fmt.Errorf("%w: over %d bytes", ErrVerdict, VerdictMax)
	}
	var v Verdict
	if err := json.Unmarshal(body, &v); err != nil {
		return Verdict{}, fmt.Errorf("%w: %v", ErrVerdict, err)
	}
	if v.V != VerdictVersion {
		return Verdict{}, fmt.Errorf("%w: version %d", ErrVerdict, v.V)
	}
	blank := func(s string) bool { return strings.TrimSpace(s) == "" }
	if slices.ContainsFunc([]string{v.Bucket, v.Region, v.OffsiteEvidence, v.ProbeKey, v.Verifier}, blank) ||
		len(v.Checks) == 0 || slices.ContainsFunc(v.Checks, blank) || v.VerifiedAt.IsZero() || v.ExpiresAt.IsZero() {
		return Verdict{}, fmt.Errorf("%w: a field is missing or blank", ErrVerdict)
	}
	if v.Bucket != bucket {
		return Verdict{}, fmt.Errorf("%w: it names %q", ErrVerdict, v.Bucket)
	}
	return v, nil
}

// OpenFunc opens the deployment bucket's object at key for reading, and
// gives its ETag: release.OpenObject on the run's store. An object that is
// not there is an error wrapping os.ErrNotExist.
type OpenFunc func(ctx context.Context, key string) (io.ReadCloser, string, error)

// RunVerdict is the verdict on one data bucket for one run of the restore
// drill. It asks the deployment bucket once, when the first host needs the
// answer, and keeps that answer, a failure included, for the run. Nothing
// outlives the run, so a verdict taken back counts from the next one, and
// from verdictHolds after the read in a run that lasts longer. It is not for
// concurrent use; the drill copies one host at a time.
type RunVerdict struct {
	open   OpenFunc
	bucket string

	asked   bool
	readAt  time.Time
	verdict Verdict
	err     error
}

// NewRunVerdict is a run's verdict on bucket, not yet asked for.
func NewRunVerdict(open OpenFunc, bucket string) *RunVerdict {
	return &RunVerdict{open: open, bucket: bucket}
}

// Allows is OK when the bucket has a whole verdict naming exactly it and
// clock, asked after the read, is before its ExpiresAt and no more than
// verdictHolds past the read. Anything else is BucketUnverified, and the
// error says why when the verdict could not be had.
func (r *RunVerdict) Allows(ctx context.Context, clock func() time.Time) (Reason, error) {
	if !r.asked {
		r.asked, r.readAt = true, clock()
		r.verdict, r.err = readVerdict(ctx, r.open, r.bucket)
	}
	now := clock()
	if r.err != nil || !now.Before(r.verdict.ExpiresAt) || now.Sub(r.readAt) > verdictHolds {
		return BucketUnverified, r.err
	}
	return OK, nil
}

// readVerdict is one GET, which reads no further than one byte past what
// parseVerdict accepts.
func readVerdict(ctx context.Context, open OpenFunc, bucket string) (Verdict, error) {
	ctx, cancel := context.WithTimeout(ctx, verdictTimeout)
	defer cancel()
	rc, _, err := open(ctx, VerdictKey(bucket))
	if err != nil {
		return Verdict{}, fmt.Errorf("plaincopy: reading the verdict on %s: %w", bucket, err)
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, VerdictMax+1))
	if err != nil {
		return Verdict{}, fmt.Errorf("plaincopy: reading the verdict on %s: %w", bucket, err)
	}
	return parseVerdict(body, bucket)
}
