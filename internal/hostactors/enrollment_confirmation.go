package hostactors

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/release"
	"time"
)

type Region struct {
	Namespaces []string `json:"namespaces"`
	Pools      []string `json:"pools"`
	Account    string   `json:"account"`
	AWSRegion  string   `json:"aws_region"`
	GroupName  string   `json:"group_name"`
	GroupARN   string   `json:"group_arn"`
	// Role is the role every box automatic enrollment admits from the
	// group takes (roles.go): "" (default) or legacy.
	Role string `json:"role,omitempty"`
}
type TerminatedEnrollment struct {
	PassID     string    `json:"pass_id"`
	Box        string    `json:"box"`
	Enrollment string    `json:"enrollment"`
	InstanceID string    `json:"instance_id"`
	State      string    `json:"state"`
	ObservedAt time.Time `json:"observed_at"`
	RequestID  string    `json:"request_id"`
}
type MembershipConfirmation struct {
	PassID         string `json:"pass_id"`
	AttemptID      string `json:"attempt_id"`
	ConfirmationID string `json:"confirmation_id"`
	EvidenceSHA256 string `json:"evidence_sha256"`

	TargetPlacement        string    `json:"target_placement"`
	AWSRegion              string    `json:"aws_region"`
	GroupName              string    `json:"group_name"`
	GroupARN               string    `json:"group_arn"`
	InstanceID             string    `json:"instance_id"`
	Account                string    `json:"account"`
	AvailabilityZoneRegion string    `json:"availability_zone_region"`
	LifecycleState         string    `json:"lifecycle_state"`
	InstanceState          string    `json:"instance_state"`
	ObservedAt             time.Time `json:"observed_at"`
	RequestIDs             []string  `json:"request_ids"`
	Confirmer              struct {
		Box        string `json:"box"`
		Enrollment string `json:"enrollment"`
		Region     string `json:"region"`
	} `json:"confirmer"`
	TerminatedEnrollments []TerminatedEnrollment `json:"terminated_enrollments"`
}

// Confirmers write this create-only evidence with read-only ASG/EC2 results.
// This consumer gives H16/H17 their admission boundary; spec 4 owns producing it.
func (d Directory) EnrollAutomatic(ctx context.Context, sg release.Signer, o Observed, v boxid.Verifier, in EnrollmentRequest, raw []byte, instance string, now time.Time) (Observed, error) {
	if err := validateScope(o.Roster, Scope{Namespace: in.Namespace, Regions: []string{in.Region}, Pools: []string{in.Pool}}); err != nil {
		return Observed{}, err
	}
	region, ok := o.Roster.Regions[in.Region]
	if !ok || region.Account != v.Account || region.AWSRegion != in.AWSRegion || region.GroupARN == "" || region.GroupName == "" || !segment(instance) || !segment(in.Reference) || in.ExistingReference {
		return Observed{}, ErrRoster
	}
	attempt, ok := o.Roster.EnrollmentAttempts[in.Reference]
	if !ok || attempt.Consumed || !token.MatchString(in.AttemptID) || !token.MatchString(in.ConfirmationID) || in.AttemptID == in.ConfirmationID || attempt.AttemptID != in.AttemptID || attempt.ConfirmationID != in.ConfirmationID || attempt.InstanceID != instance || attempt.EvidenceSHA256 != hostfloor.Digest(raw) || attempt.Region != in.Region || attempt.Account != region.Account || attempt.AWSRegion != region.AWSRegion || attempt.GroupARN != region.GroupARN || attempt.GroupName != region.GroupName {
		return Observed{}, ErrRoster
	}
	body, _, err := d.Store.Get(ctx, ConfirmationKey(in.Reference, in.AttemptID, in.ConfirmationID))
	if err != nil {
		return Observed{}, err
	}
	var c MembershipConfirmation
	if json.Unmarshal(body, &c) != nil || !segment(c.PassID) || c.AttemptID != attempt.AttemptID || c.ConfirmationID != attempt.ConfirmationID || c.EvidenceSHA256 != attempt.EvidenceSHA256 || c.TargetPlacement != in.Region || c.AWSRegion != region.AWSRegion || c.Account != region.Account || c.GroupARN != region.GroupARN || c.GroupName != region.GroupName || c.InstanceID != instance || c.AvailabilityZoneRegion != region.AWSRegion || (c.LifecycleState != "Pending" && c.LifecycleState != "InService") || (c.InstanceState != "pending" && c.InstanceState != "running") || !freshConfirmation(c.ObservedAt, now) || len(c.RequestIDs) < 2 {
		return Observed{}, ErrRoster
	}
	for _, id := range c.RequestIDs {
		if id == "" {
			return Observed{}, ErrRoster
		}
	}
	confirmer, ok := o.Roster.Boxes[c.Confirmer.Box]
	if !ok || confirmer.State != "active" || confirmer.Enrollment != c.Confirmer.Enrollment || confirmer.Region != c.Confirmer.Region {
		return Observed{}, ErrRoster
	}
	fenced, err := d.TerminationFence(ctx, o, c.Confirmer.Box, now)
	if err != nil || fenced {
		return Observed{}, ErrRoster
	}
	if confirmer.Region != in.Region {
		seen := map[string]bool{}
		for _, read := range c.TerminatedEnrollments {
			b, ok := o.Roster.Boxes[read.Box]
			if !ok || read.PassID != c.PassID || seen[read.Box] || b.Region != in.Region || b.Enrollment != read.Enrollment || b.Cloud.InstanceID != read.InstanceID || read.State != "terminated" || read.RequestID == "" || !freshConfirmation(read.ObservedAt, now) || read.ObservedAt.Before(c.ObservedAt.Add(-time.Minute)) || read.ObservedAt.After(c.ObservedAt) {
				return Observed{}, ErrRoster
			}
			seen[read.Box] = true
		}
		for ref, b := range o.Roster.Boxes {
			if b.Region == in.Region && (b.State == "active" || b.State == "quarantined") && !seen[ref] {
				return Observed{}, ErrRoster
			}
		}
	}
	// Pin the verified IMDS identity to the instance that membership proved.
	in.TofuInstanceID = instance
	in.ExistingReference = true
	return d.enroll(ctx, sg, o, v, in, raw, true)
}
func freshConfirmation(at, now time.Time) bool {
	return !at.IsZero() && now.Sub(at) <= time.Minute && !at.After(now.Add(5*time.Second))
}

type EnrollmentAttempt struct {
	AttemptID      string `json:"attempt_id"`
	ConfirmationID string `json:"confirmation_id"`
	InstanceID     string `json:"instance_id"`
	EvidenceSHA256 string `json:"evidence_sha256"`
	Region         string `json:"region"`
	Account        string `json:"account"`
	AWSRegion      string `json:"aws_region"`
	GroupName      string `json:"group_name"`
	GroupARN       string `json:"group_arn"`
	Consumed       bool   `json:"consumed"`
}

func ConfirmationKey(ref, attempt, confirmation string) string {
	return "control/box-enrollment/" + ref + "/" + attempt + "/" + confirmation + ".json"
}

// BeginEnrollmentAttempt supersedes evidence by CAS in the signed authority.
// A retry after expiry obtains new IDs; old immutable confirmations remain.
func (d Directory) BeginEnrollmentAttempt(ctx context.Context, sg release.Signer, o Observed, in EnrollmentRequest, evidence []byte, instance string) (Observed, EnrollmentAttempt, error) {
	region, ok := o.Roster.Regions[in.Region]
	if !ok || !segment(in.Reference) || !segment(instance) || region.Account == "" || region.AWSRegion == "" || region.GroupName == "" || region.GroupARN == "" {
		return Observed{}, EnrollmentAttempt{}, ErrRoster
	}
	if _, exists := o.Roster.Boxes[in.Reference]; exists {
		return Observed{}, EnrollmentAttempt{}, ErrRoster
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Observed{}, EnrollmentAttempt{}, err
	}
	a := EnrollmentAttempt{AttemptID: hex.EncodeToString(nonce[:16]), ConfirmationID: hex.EncodeToString(nonce[16:]), InstanceID: instance, EvidenceSHA256: hostfloor.Digest(evidence), Region: in.Region, Account: region.Account, AWSRegion: region.AWSRegion, GroupName: region.GroupName, GroupARN: region.GroupARN}
	if a.AttemptID == a.ConfirmationID {
		return Observed{}, EnrollmentAttempt{}, ErrRoster
	}
	next := Clone(o.Roster)
	if next.EnrollmentAttempts == nil {
		next.EnrollmentAttempts = map[string]EnrollmentAttempt{}
	}
	next.EnrollmentAttempts[in.Reference] = a
	updated, err := d.Replace(ctx, sg, o, next)
	return updated, a, err
}
