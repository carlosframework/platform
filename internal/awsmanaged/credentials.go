package awsmanaged

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/carlosframework/platform/internal/fleetstore"
)

var accessKeyRE = regexp.MustCompile(`^[A-Z0-9]{16,128}$`)

// listAll reads every page of one IAM listing or fails as a whole: a
// partial inventory could hide the key or the policy that matters.
func listAll[T any](ctx context.Context, what string, page func(marker *string) ([]T, bool, *string, error)) ([]T, error) {
	var out []T
	var marker *string
	seen := map[string]bool{}
	for pages := 0; ; pages++ {
		if pages == maxListPages {
			return nil, uncertain(ctx, what+": too many pages")
		}
		items, truncated, next, err := page(marker)
		if err != nil {
			return nil, uncertain(ctx, what)
		}
		out = append(out, items...)
		if !truncated {
			return out, nil
		}
		m := aws.ToString(next)
		if m == "" || seen[m] {
			return nil, uncertain(ctx, what+": bad page marker")
		}
		seen[m] = true
		marker = aws.String(m)
	}
}

func (s *Storage) userARN(user string) string {
	return "arn:aws:iam::" + s.cfg.AccountID + ":user" + s.cfg.UserPath + user
}

// ensureFleetUser creates the fleet user under the exact path and boundary,
// or proves an existing one is exactly that user with no other authority,
// then installs the fleet-data policy if it is missing and reads it back.
// It never changes a boundary and never replaces a different policy.
func (s *Storage) ensureFleetUser(ctx context.Context, fleet string) error {
	bucket, user, err := fleetResourceNames(s.cfg, fleet)
	if err != nil {
		return err
	}
	want, err := fleetDataPolicy("arn:aws:s3:::" + bucket)
	if err != nil {
		return err
	}
	_, err = s.users.CreateUser(ctx, &iam.CreateUserInput{
		UserName: aws.String(user), Path: aws.String(s.cfg.UserPath), PermissionsBoundary: aws.String(s.cfg.BoundaryARN),
	})
	if err != nil && apiCode(err) != "EntityAlreadyExists" {
		return uncertain(ctx, "create fleet user")
	}
	has, err := s.inspectUser(ctx, user, want)
	if err != nil {
		return err
	}
	if !has {
		if _, err := s.users.PutUserPolicy(ctx, &iam.PutUserPolicyInput{
			UserName: aws.String(user), PolicyName: aws.String(fleetPolicyName), PolicyDocument: aws.String(want),
		}); err != nil {
			return uncertain(ctx, "put fleet data policy")
		}
	}
	_, err = s.verifyFleetUser(ctx, fleet)
	return err
}

// verifyFleetUser proves the fleet's IAM user is exactly the one this
// adapter makes: name, account, path and boundary, no managed policy, no
// group, and only the fleet-data inline policy with exactly the wanted
// document. It returns the user name, never a key.
func (s *Storage) verifyFleetUser(ctx context.Context, fleet string) (string, error) {
	bucket, user, err := fleetResourceNames(s.cfg, fleet)
	if err != nil {
		return "", err
	}
	want, err := fleetDataPolicy("arn:aws:s3:::" + bucket)
	if err != nil {
		return "", err
	}
	has, err := s.inspectUser(ctx, user, want)
	if err != nil {
		return "", err
	}
	if !has {
		return "", uncertain(ctx, "fleet data policy is not in place")
	}
	return user, nil
}

// inspectUser checks everything verifyFleetUser does except that the
// fleet-data policy may be absent; it reports whether it is present.
func (s *Storage) inspectUser(ctx context.Context, user, want string) (bool, error) {
	got, err := s.users.GetUser(ctx, &iam.GetUserInput{UserName: aws.String(user)})
	if err != nil || got == nil || got.User == nil {
		return false, uncertain(ctx, "get fleet user")
	}
	u := got.User
	b := u.PermissionsBoundary
	if aws.ToString(u.UserName) != user || aws.ToString(u.Path) != s.cfg.UserPath || aws.ToString(u.Arn) != s.userARN(user) ||
		b == nil || aws.ToString(b.PermissionsBoundaryArn) != s.cfg.BoundaryARN || !policyBoundary(b.PermissionsBoundaryType) {
		return false, drift("fleet user identity or boundary")
	}
	attached, err := listAll(ctx, "list attached policies", func(m *string) ([]iamtypes.AttachedPolicy, bool, *string, error) {
		out, err := s.users.ListAttachedUserPolicies(ctx, &iam.ListAttachedUserPoliciesInput{UserName: aws.String(user), Marker: m})
		if err != nil || out == nil {
			return nil, false, nil, errAmbiguous
		}
		return out.AttachedPolicies, out.IsTruncated, out.Marker, nil
	})
	if err != nil {
		return false, err
	}
	if len(attached) != 0 {
		return false, drift("fleet user has a managed policy")
	}
	groups, err := listAll(ctx, "list groups", func(m *string) ([]iamtypes.Group, bool, *string, error) {
		out, err := s.users.ListGroupsForUser(ctx, &iam.ListGroupsForUserInput{UserName: aws.String(user), Marker: m})
		if err != nil || out == nil {
			return nil, false, nil, errAmbiguous
		}
		return out.Groups, out.IsTruncated, out.Marker, nil
	})
	if err != nil {
		return false, err
	}
	if len(groups) != 0 {
		return false, drift("fleet user is in a group")
	}
	names, err := listAll(ctx, "list inline policies", func(m *string) ([]string, bool, *string, error) {
		out, err := s.users.ListUserPolicies(ctx, &iam.ListUserPoliciesInput{UserName: aws.String(user), Marker: m})
		if err != nil || out == nil {
			return nil, false, nil, errAmbiguous
		}
		return out.PolicyNames, out.IsTruncated, out.Marker, nil
	})
	if err != nil {
		return false, err
	}
	has := false
	for _, name := range names {
		if name != fleetPolicyName || has {
			return false, drift("fleet user has another inline policy")
		}
		has = true
	}
	if !has {
		return false, nil
	}
	doc, err := s.users.GetUserPolicy(ctx, &iam.GetUserPolicyInput{UserName: aws.String(user), PolicyName: aws.String(fleetPolicyName)})
	if err != nil || doc == nil {
		return false, uncertain(ctx, "get fleet data policy")
	}
	// IAM answers the document URL-encoded (RFC 3986).
	text, err := url.PathUnescape(aws.ToString(doc.PolicyDocument))
	if err != nil {
		return false, uncertain(ctx, "fleet data policy encoding")
	}
	if !samePolicy(text, want) {
		return false, drift("fleet data policy differs")
	}
	return true, nil
}

// iamPolicyBoundary is how IAM spells a policy boundary on the wire
// (testdata/aws/iam/GetUser.http, captured from IAM). The SDK's constant
// PermissionsBoundaryAttachmentTypePolicy spells it
// "PermissionsBoundaryPolicy", which IAM does not send: checking only the
// constant read every real fleet user as drift (#1579).
const iamPolicyBoundary iamtypes.PermissionsBoundaryAttachmentType = "Policy"

// policyBoundary reports whether t names a managed-policy boundary, the only
// kind IAM has, in either spelling.
func policyBoundary(t iamtypes.PermissionsBoundaryAttachmentType) bool {
	return t == iamPolicyBoundary || t == iamtypes.PermissionsBoundaryAttachmentTypePolicy
}

type accessKey struct {
	id      string
	active  bool
	created time.Time
}

// listKeys is the user's complete key inventory, or an error.
func (s *Storage) listKeys(ctx context.Context, user string) ([]accessKey, error) {
	meta, err := listAll(ctx, "list access keys", func(m *string) ([]iamtypes.AccessKeyMetadata, bool, *string, error) {
		out, err := s.users.ListAccessKeys(ctx, &iam.ListAccessKeysInput{UserName: aws.String(user), Marker: m})
		if err != nil || out == nil {
			return nil, false, nil, errAmbiguous
		}
		return out.AccessKeyMetadata, out.IsTruncated, out.Marker, nil
	})
	if err != nil {
		return nil, err
	}
	keys := make([]accessKey, 0, len(meta))
	seen := map[string]bool{}
	for _, k := range meta {
		id := aws.ToString(k.AccessKeyId)
		if !accessKeyRE.MatchString(id) || seen[id] || aws.ToString(k.UserName) != user {
			return nil, uncertain(ctx, "access key listing answer")
		}
		seen[id] = true
		switch k.Status {
		case iamtypes.StatusTypeActive, iamtypes.StatusTypeInactive, iamtypes.StatusTypeExpired:
		default:
			return nil, uncertain(ctx, "access key listing answer")
		}
		keys = append(keys, accessKey{id: id, active: k.Status == iamtypes.StatusTypeActive, created: aws.ToTime(k.CreateDate)})
	}
	return keys, nil
}

// FleetCredentials names the newest active key (by creation time, then ID)
// with no secret. It is advisory: rotation never takes keep from it, and
// nothing here can recover a secret already handed out.
func (s *Storage) FleetCredentials(ctx context.Context, fleet string) (fleetstore.Credentials, error) {
	if _, _, err := fleetResourceNames(s.cfg, fleet); err != nil {
		return fleetstore.Credentials{}, err
	}
	unlock, err := s.lockFleet(ctx, fleet)
	if err != nil {
		return fleetstore.Credentials{}, err
	}
	defer unlock()
	user, err := s.verifyFleetUser(ctx, fleet)
	if err != nil {
		return fleetstore.Credentials{}, err
	}
	keys, err := s.listKeys(ctx, user)
	if err != nil {
		return fleetstore.Credentials{}, err
	}
	var best *accessKey
	for i := range keys {
		k := &keys[i]
		if k.active && (best == nil || k.created.After(best.created) || k.created.Equal(best.created) && k.id > best.id) {
			best = k
		}
	}
	if best == nil {
		return fleetstore.Credentials{}, nil
	}
	return fleetstore.Credentials{ID: best.id}, nil
}

// RotateFleetCredentials keeps keep, reaps every other key and mints one.
// Under the fleet lock it verifies the user and reads the complete key
// inventory first. If any delivered key other than keep still exists, in
// any state, it returns fleetstore.ErrDeliveredKeyStillLive and changes
// nothing. A nonempty keep must exist (else fleetstore.ErrKeepKeyMissing)
// and be active (else fleetstore.ErrKeepKeyInactive); those two are judged
// before the delivered keys. Deletions are
// confirmed by a second complete listing before the one CreateAccessKey,
// which is sent exactly once: a lost answer leaves an undelivered key the
// next rotation reaps. The secret is returned only from that mint.
func (s *Storage) RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (fleetstore.Credentials, error) {
	if _, _, err := fleetResourceNames(s.cfg, fleet); err != nil {
		return fleetstore.Credentials{}, err
	}
	if keep != "" && !accessKeyRE.MatchString(keep) {
		return fleetstore.Credentials{}, fmt.Errorf("awsmanaged: key to keep is not an access key ID")
	}
	protected := map[string]bool{}
	for _, id := range delivered {
		if !accessKeyRE.MatchString(id) {
			return fleetstore.Credentials{}, fmt.Errorf("awsmanaged: delivered key is not an access key ID")
		}
		if id != keep {
			protected[id] = true
		}
	}
	unlock, err := s.lockFleet(ctx, fleet)
	if err != nil {
		return fleetstore.Credentials{}, err
	}
	defer unlock()
	user, err := s.verifyFleetUser(ctx, fleet)
	if err != nil {
		return fleetstore.Credentials{}, err
	}
	keys, err := s.listKeys(ctx, user)
	if err != nil {
		return fleetstore.Credentials{}, err
	}
	// The keep key is judged first (2b-2 Task 6, C2): when the key boxes use
	// now is absent or deactivated, deleting an older delivered key cannot
	// help, so that is the reason surfaced. Both refusals, like the
	// protected-key one after them, come before any reap or mint.
	if keep != "" {
		i := slices.IndexFunc(keys, func(k accessKey) bool { return k.id == keep })
		if i < 0 {
			// The listing is complete and succeeded: absence is proven.
			return fleetstore.Credentials{}, fmt.Errorf("awsmanaged: %w", fleetstore.ErrKeepKeyMissing)
		}
		if !keys[i].active {
			return fleetstore.Credentials{}, fmt.Errorf("awsmanaged: %w", fleetstore.ErrKeepKeyInactive)
		}
	}
	// Then the whole inventory is scanned for protected keys, so no later
	// refusal can hide the one the console turns into needs-operator.
	for _, k := range keys {
		if protected[k.id] {
			return fleetstore.Credentials{}, fmt.Errorf("awsmanaged: %w", fleetstore.ErrDeliveredKeyStillLive)
		}
	}
	for _, k := range keys {
		if k.id == keep {
			continue
		}
		if _, err := s.users.DeleteAccessKey(ctx, &iam.DeleteAccessKeyInput{UserName: aws.String(user), AccessKeyId: aws.String(k.id)}); err != nil && apiCode(err) != "NoSuchEntity" {
			return fleetstore.Credentials{}, uncertain(ctx, "delete undelivered key")
		}
	}
	left, err := s.listKeys(ctx, user)
	if err != nil {
		return fleetstore.Credentials{}, err
	}
	if len(left) > 1 || len(left) == 1 && (left[0].id != keep || !left[0].active) || len(left) == 0 && keep != "" {
		return fleetstore.Credentials{}, uncertain(ctx, "keys left after reaping")
	}
	out, err := s.users.CreateAccessKey(ctx, &iam.CreateAccessKeyInput{UserName: aws.String(user)}, func(o *iam.Options) { o.RetryMaxAttempts = 1 })
	if err != nil {
		return fleetstore.Credentials{}, uncertain(ctx, "create access key")
	}
	if out == nil || out.AccessKey == nil {
		return fleetstore.Credentials{}, uncertain(ctx, "create access key answer")
	}
	k := out.AccessKey
	id, secret := aws.ToString(k.AccessKeyId), aws.ToString(k.SecretAccessKey)
	if !accessKeyRE.MatchString(id) || id == keep || secret == "" || aws.ToString(k.UserName) != user || k.Status != iamtypes.StatusTypeActive {
		return fleetstore.Credentials{}, uncertain(ctx, "create access key answer")
	}
	return fleetstore.Credentials{ID: id, Secret: []byte(secret)}, nil
}
