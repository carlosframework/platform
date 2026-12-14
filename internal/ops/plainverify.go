package ops

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/carlosframework/platform/internal/cliflag"
	"github.com/carlosframework/platform/internal/plaincopy"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootaws"
)

// `carlos ops plain-verify` (plain-backup spec 2026-12-12 §4.4, step 2): in
// an operator's shell, it reads a data bucket's lifecycle rules, versioning,
// Object Lock and policy, the deployment bucket's versioning and policy, and
// the data bucket's latest probe, and writes the verdict the restore drill
// uploads by. It writes once, after every check has passed; a check it
// cannot make is one that failed.
//
// Nothing here asks whether the caller looks like an operator. The bucket
// policy refuses the verdict to anyone else, and that 403 is the proof.

const (
	// plainVerdictLife is how long a verdict counts.
	plainVerdictLife = 35 * 24 * time.Hour
	// plainProbeAge is how old the probe a verdict rests on may be.
	plainProbeAge = 24 * time.Hour
	// plainCopiesPrefix is where copies go, plainDays how long a current
	// one lives there, and plainPrefix what the denies cover.
	plainCopiesPrefix = "plain/r7/"
	plainPrefix       = "plain/"
	plainDays         = 7
	// plainVerifyTimeout bounds the whole run.
	plainVerifyTimeout = 5 * time.Minute
)

// plainVerifyChecks names what VerifyBucket checks, as a verdict records it.
var plainVerifyChecks = []string{"expiry", "archive", "noncurrent", "versioning", "object-lock", "data-policy", "verdict-versioning", "verdict-policy", "probe", "offsite"}

// VerifyBucket is the verdict on bucket, or an error that says which check
// refused it. It writes nothing. cfg reaches both buckets and STS; deploy is
// the deployment bucket, which must be S3: its
// policy and versioning are two of the checks.
func VerifyBucket(ctx context.Context, cfg aws.Config, deploy *release.S3Store, bucket, offsite string, now time.Time) (plaincopy.Verdict, error) {
	no := func(err error) (plaincopy.Verdict, error) { return plaincopy.Verdict{}, err }
	if strings.TrimSpace(offsite) == "" {
		return no(errors.New("--offsite-excluded is empty. Say how you know offsite copies leave out plain/"))
	}
	region, err := plainBucketRegion(ctx, release.NewS3StoreFromConfig(cfg, bucket))
	if err != nil {
		return no(plainUnread("region", err))
	}
	dataCfg := cfg.Copy()
	dataCfg.Region = region
	data := release.NewS3StoreFromConfig(dataCfg, bucket)

	rules, err := plainLifecycle(ctx, data)
	if err != nil {
		return no(plainUnread("lifecycle rules", err))
	}
	if err := checkPlainLifecycle(rules); err != nil {
		return no(err)
	}
	versioning, err := data.Client.GetBucketVersioning(ctx, &awss3.GetBucketVersioningInput{Bucket: &bucket})
	if err != nil {
		return no(plainUnread("versioning", err))
	}
	if versioning.Status != s3types.BucketVersioningStatusEnabled {
		return no(errors.New("versioning is off"))
	}
	lock, err := data.Client.GetObjectLockConfiguration(ctx, &awss3.GetObjectLockConfigurationInput{Bucket: &bucket})
	if err != nil && s3Code(err) != "ObjectLockConfigurationNotFoundError" {
		return no(plainUnread("Object Lock settings", err))
	}
	if err == nil && lock.ObjectLockConfiguration != nil && lock.ObjectLockConfiguration.Rule != nil {
		return no(errors.New("the bucket has a default Object Lock retention, so copies couldn't be deleted on time"))
	}
	if err := checkDataPolicy(ctx, data); err != nil {
		return no(err)
	}
	if err := checkVerdictHome(ctx, deploy); err != nil {
		return no(err)
	}
	probe, err := latestPlainProbe(ctx, data, now)
	if err != nil {
		return no(err)
	}
	id, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return no(fmt.Errorf("couldn't find out which AWS identity this is: %w", err))
	}
	v := plaincopy.Verdict{V: plaincopy.VerdictVersion, Bucket: bucket, Region: region, Checks: slices.Clone(plainVerifyChecks),
		OffsiteEvidence: offsite, ProbeKey: probe, Verifier: aws.ToString(id.Arn),
		VerifiedAt: now.UTC(), ExpiresAt: now.UTC().Add(plainVerdictLife)}
	if err := plainVerdictReads(ctx, v, now); err != nil {
		return no(fmt.Errorf("boxes couldn't read this approval (%w). If the --offsite-excluded text is long, shorten it or use a link", err))
	}
	return v, nil
}

// plainUnread is the refusal for a check of the data bucket that could not
// be made, and plainDeployUnread for one of the deployment bucket.
func plainUnread(setting string, err error) error {
	return fmt.Errorf("couldn't read the bucket's %s: %w", setting, err)
}

func plainDeployUnread(setting string, err error) error {
	return fmt.Errorf("couldn't read the deployment bucket's %s: %w", setting, err)
}

// plainVerdictReads asks the drill's own reader whether v would allow a copy
// now, before v is written: a field left blank, or evidence past the
// reader's size limit, is refused here and not found out on a box.
func plainVerdictReads(ctx context.Context, v plaincopy.Verdict, now time.Time) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	open := func(context.Context, string) (io.ReadCloser, string, error) {
		return io.NopCloser(bytes.NewReader(body)), "", nil
	}
	got, err := plaincopy.NewRunVerdict(open, v.Bucket).Allows(ctx, func() time.Time { return now })
	if err == nil && got != plaincopy.OK {
		err = errors.New(string(got))
	}
	return err
}

// plainBucketRegion is the region of s's bucket, which may not be the
// client's. S3 names it in a header of a refusal too: a 301 for another
// region, a 403 for a caller who may not list the bucket. Every check that
// follows still has to be allowed its own read.
func plainBucketRegion(ctx context.Context, s *release.S3Store) (string, error) {
	out, err := s.Client.HeadBucket(ctx, &awss3.HeadBucketInput{Bucket: &s.Bucket})
	if err == nil {
		return cmp.Or(aws.ToString(out.BucketRegion), s.Client.Options().Region), nil
	}
	var re *smithyhttp.ResponseError
	if errors.As(err, &re) && re.Response != nil {
		if region := re.Response.Header.Get("X-Amz-Bucket-Region"); region != "" {
			return region, nil
		}
	}
	return "", err
}

func plainLifecycle(ctx context.Context, s *release.S3Store) ([]s3types.LifecycleRule, error) {
	out, err := s.Client.GetBucketLifecycleConfiguration(ctx, &awss3.GetBucketLifecycleConfigurationInput{Bucket: &s.Bucket})
	if s3Code(err) == "NoSuchLifecycleConfiguration" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return out.Rules, nil
}

// ruleScope is the key prefix a lifecycle rule is limited to, "" for the
// whole bucket, and whether it takes every object under it: a rule that also
// asks for a tag or a size does not.
func ruleScope(r s3types.LifecycleRule) (prefix string, whole bool) {
	//lint:ignore SA1019 S3 still returns a rule scoped by the old top-level Prefix
	old := aws.ToString(r.Prefix)
	if r.Filter == nil {
		return old, true
	}
	rest := *r.Filter
	rest.Prefix = nil
	whole = rest == s3types.LifecycleRuleFilter{}
	prefix = aws.ToString(r.Filter.Prefix)
	if r.Filter.And != nil {
		prefix = aws.ToString(r.Filter.And.Prefix)
	}
	if old != "" && old != prefix {
		return "", false // two scopes, which S3 takes from nobody: say neither
	}
	return prefix, whole
}

// checkPlainLifecycle is spec §4.4's lifecycle checks. A rule counts in
// the bucket's favour only when it takes every object it has to, and against
// it when it might take any: a tag or size filter, a broader prefix, a
// narrower one and an empty filter all overlap.
func checkPlainLifecycle(rules []s3types.LifecycleRule) error {
	expires := func(r s3types.LifecycleRule) (days int32, byDate, any bool) {
		if r.Expiration == nil {
			return 0, false, false
		}
		// A rule by date takes everything in its scope from that day on,
		// whatever its age: no days at all.
		byDate = r.Expiration.Date != nil
		return aws.ToInt32(r.Expiration.Days), byDate, byDate || r.Expiration.Days != nil
	}
	enabled := func(r s3types.LifecycleRule) bool { return r.Status == s3types.ExpirationStatusEnabled }

	found, rank, right := "no rule", 0, false
	for _, r := range rules {
		days, byDate, any := expires(r)
		if prefix, whole := ruleScope(r); !any || !whole || prefix != plainCopiesPrefix {
			continue
		}
		switch {
		case enabled(r) && !byDate && days == plainDays:
			right = true
		case enabled(r) && rank < 2:
			found, rank = inDays(days), 2
			if byDate {
				found = "a fixed date"
			}
		case !enabled(r) && rank < 1:
			found, rank = "the rule is off", 1
		}
	}
	if !right {
		return fmt.Errorf("copies under plain/r7/ must expire after exactly 7 days, and the bucket says %s", found)
	}
	for _, r := range rules {
		days, byDate, any := expires(r)
		prefix, _ := ruleScope(r)
		overlaps := strings.HasPrefix(plainCopiesPrefix, prefix) || strings.HasPrefix(prefix, plainCopiesPrefix)
		if !enabled(r) || !overlaps {
			continue
		}
		name := cmp.Or(aws.ToString(r.ID), "(no name)")
		if byDate {
			return fmt.Errorf("the rule %s also covers plain/r7/ and deletes on a fixed date", name)
		}
		if any && days < plainDays {
			return fmt.Errorf("the rule %s also covers plain/r7/ and deletes after %d days", name, days)
		}
		for _, t := range r.Transitions {
			if t.Date == nil && aws.ToInt32(t.Days) > plainDays {
				continue // the copy has expired by then; on the same day S3 archives it first
			}
			if t.StorageClass == s3types.TransitionStorageClassGlacier || t.StorageClass == s3types.TransitionStorageClassDeepArchive {
				return fmt.Errorf("the rule %s moves copies under plain/r7/ to %s, where they can't be read back straight away", name, t.StorageClass)
			}
		}
	}

	kept := int32(0) // the soonest a rule takes every old version under plain/
	for _, r := range rules {
		n := r.NoncurrentVersionExpiration
		prefix, whole := ruleScope(r)
		if !enabled(r) || n == nil || aws.ToInt32(n.NoncurrentDays) < 1 || aws.ToInt32(n.NewerNoncurrentVersions) != 0 ||
			!whole || !strings.HasPrefix(plainPrefix, prefix) {
			continue
		}
		if d := *n.NoncurrentDays; kept == 0 || d < kept {
			kept = d
		}
	}
	if kept == 0 || kept > plainDays {
		howLong := "good"
		if kept != 0 {
			howLong = inDays(kept)
		}
		return fmt.Errorf("old versions under plain/ must go within 7 days, and the bucket keeps them for %s", howLong)
	}
	return nil
}

func inDays(n int32) string {
	if n == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", n)
}

// policyStatement is one bucket policy statement with its spelling taken
// out: a single string and a list of one are the same, the order of a list
// does not count, and a principal of "*" and one of {"AWS": "*"} are both
// everyone. Nothing else is smoothed over.
type policyStatement struct {
	Effect                      string
	Principal, Action, Resource []string
	Condition                   map[string]map[string][]string
}

// parsePolicyStatement is raw as a policyStatement, or false when it has an
// element a policyStatement has no place for (NotPrincipal, NotAction,
// NotResource) or is not a statement at all.
func parsePolicyStatement(raw map[string]json.RawMessage) (policyStatement, bool) {
	s := policyStatement{Condition: map[string]map[string][]string{}}
	for element, v := range raw {
		ok := true
		switch element {
		case "Sid":
		case "Effect":
			ok = json.Unmarshal(v, &s.Effect) == nil
		case "Principal":
			var by map[string]json.RawMessage
			if json.Unmarshal(v, &by) == nil {
				v, ok = by["AWS"]
				ok = ok && len(by) == 1
			}
			if ok {
				s.Principal, ok = policyStrings(v)
			}
		case "Action":
			s.Action, ok = policyStrings(v)
		case "Resource":
			s.Resource, ok = policyStrings(v)
		case "Condition":
			var ops map[string]map[string]json.RawMessage
			ok = json.Unmarshal(v, &ops) == nil
			for op, keys := range ops {
				s.Condition[op] = map[string][]string{}
				for key, values := range keys {
					got, good := policyStrings(values)
					s.Condition[op][key], ok = got, ok && good
				}
			}
		default:
			ok = false
		}
		if !ok {
			return policyStatement{}, false
		}
	}
	return s, true
}

// policyStrings is a JSON string, boolean, or list of them, sorted.
func policyStrings(raw json.RawMessage) ([]string, bool) {
	var list []any
	if json.Unmarshal(raw, &list) != nil {
		var one any
		if json.Unmarshal(raw, &one) != nil {
			return nil, false
		}
		list = []any{one}
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		switch v := v.(type) {
		case string:
			out = append(out, v)
		case bool:
			out = append(out, fmt.Sprint(v))
		default:
			return nil, false
		}
	}
	slices.Sort(out)
	return out, true
}

// plainStatements are the two statements infra/modules/deployment-buckets
// puts on a data bucket (plain_copies.tftest.hcl holds it to them).
func plainStatements(bucket string) map[string]policyStatement {
	all := []string{"*"}
	copies := []string{"arn:aws:s3:::" + bucket + "/plain/*"}
	return map[string]policyStatement{
		"PlainCopiesAreCreateOnly": {Effect: "Deny", Principal: all, Action: []string{"s3:PutObject"}, Resource: copies,
			Condition: map[string]map[string][]string{
				"Null": {"s3:if-none-match": {"true"}},
				"Bool": {"s3:ObjectCreationOperation": {"true"}},
			}},
		"PlainCopiesAreNeverDeleted": {Effect: "Deny", Principal: all, Action: []string{"s3:DeleteObject", "s3:DeleteObjectVersion"}, Resource: copies,
			Condition: map[string]map[string][]string{}},
	}
}

// operatorsStatement is the deployment bucket's third statement, exempting
// roles.
func operatorsStatement(deployment string, roles []string) policyStatement {
	return policyStatement{Effect: "Deny", Principal: []string{"*"},
		Action:    []string{"s3:DeleteObject", "s3:DeleteObjectVersion", "s3:PutObject"},
		Resource:  []string{"arn:aws:s3:::" + deployment + "/control/plain-verdicts/*"},
		Condition: map[string]map[string][]string{"ArnNotLike": {"aws:PrincipalArn": roles}}}
}

// plainPolicyWrong is the refusal for a statement that is not the module's.
func plainPolicyWrong(sid string) error {
	return fmt.Errorf("the bucket policy's %s rule is missing or isn't the one we ship", sid)
}

// checkDataPolicy compares each of the data bucket's two statements whole.
// Any other statement beside them is left alone: one Deny is enough, and no
// Allow undoes it.
func checkDataPolicy(ctx context.Context, data *release.S3Store) error {
	statements, err := plainPolicyStatements(ctx, data)
	if err != nil {
		return plainUnread("policy", err)
	}
	want := plainStatements(data.Bucket)
	for _, sid := range []string{"PlainCopiesAreCreateOnly", "PlainCopiesAreNeverDeleted"} {
		if got, ok := theStatement(statements, sid); !ok || !reflect.DeepEqual(got, want[sid]) {
			return plainPolicyWrong(sid)
		}
	}
	return nil
}

// operatorARN is an IAM role of one account whose name is not open from its
// first letter. Which roles are operators is the deployment's to say
// (operator_role_arns, where a trailing wildcard is usual), but a list that
// lets in every role of an account lets in the boxes.
var operatorARN = regexp.MustCompile(`^arn:aws:iam::[0-9]{12}:role/[^*?]`)

// checkVerdictHome is the deployment bucket's side: it keeps versions, so
// the verdict gets the id the switch-on check compares (the plan's Task 14),
// and only operators write one. The operators are those the module's older
// rule on the moves floor names: it renders both from operator_role_arns, so
// a role let into the verdicts alone is not one of them.
func checkVerdictHome(ctx context.Context, deploy *release.S3Store) error {
	versioning, err := deploy.Client.GetBucketVersioning(ctx, &awss3.GetBucketVersioningInput{Bucket: &deploy.Bucket})
	if err != nil {
		return plainDeployUnread("versioning", err)
	}
	if versioning.Status != s3types.BucketVersioningStatusEnabled {
		return errors.New("the deployment bucket's versioning is off")
	}
	statements, err := plainPolicyStatements(ctx, deploy)
	if err != nil {
		return plainDeployUnread("policy", err)
	}
	const floorSid, sid = "OnlyOperatorsWriteMovesFloor", "OnlyOperatorsWritePlainVerdicts"
	floor, ok := theStatement(statements, floorSid)
	operators := floor.Condition["ArnNotLike"]["aws:PrincipalArn"]
	if !ok || len(operators) == 0 {
		return plainPolicyWrong(floorSid)
	}
	if slices.ContainsFunc(operators, func(role string) bool { return !operatorARN.MatchString(role) }) {
		return plainPolicyWrong(sid)
	}
	if got, ok := theStatement(statements, sid); !ok || !reflect.DeepEqual(got, operatorsStatement(deploy.Bucket, operators)) {
		return plainPolicyWrong(sid)
	}
	return nil
}

// theStatement is the one statement called sid, or false when there is none,
// more than one, or one that does not parse.
func theStatement(statements []map[string]json.RawMessage, sid string) (policyStatement, bool) {
	var found []map[string]json.RawMessage
	for _, s := range statements {
		var got string
		if json.Unmarshal(s["Sid"], &got) == nil && got == sid {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		return policyStatement{}, false
	}
	return parsePolicyStatement(found[0])
}

// plainPolicyStatements are the statements of s's bucket policy, none when
// it has no policy.
func plainPolicyStatements(ctx context.Context, s *release.S3Store) ([]map[string]json.RawMessage, error) {
	out, err := s.Client.GetBucketPolicy(ctx, &awss3.GetBucketPolicyInput{Bucket: &s.Bucket})
	if s3Code(err) == "NoSuchBucketPolicy" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc struct{ Statement json.RawMessage }
	if err := json.Unmarshal([]byte(aws.ToString(out.Policy)), &doc); err != nil {
		return nil, err
	}
	var list []map[string]json.RawMessage
	if json.Unmarshal(doc.Statement, &list) == nil {
		return list, nil
	}
	var one map[string]json.RawMessage
	if err := json.Unmarshal(doc.Statement, &one); err != nil {
		return nil, err
	}
	return []map[string]json.RawMessage{one}, nil
}

// latestPlainProbe is the key of the newest probe of s's bucket, which must
// have passed in the last 24 hours. Newest is by S3's clock, so a box whose
// own clock is slow cannot hide a failure behind an older pass. A newer
// result naming another bucket is passed over; one that cannot be read, or
// is not a result, refuses, since it may be the failure. S3's clock has
// whole seconds, so several may be newest together: then each is read, and
// all must have passed.
func latestPlainProbe(ctx context.Context, s *release.S3Store, now time.Time) (string, error) {
	none := errors.New("no probe from the last 24 hours. Run carlos ops plain-probe on a box that uses this bucket")
	all, err := s.ListMod(ctx, plainProbePrefix)
	if err != nil {
		return "", plainUnread("probe results", err)
	}
	slices.SortFunc(all, func(a, b release.KeyMod) int {
		return cmp.Or(b.Mod.Compare(a.Mod), cmp.Compare(b.Key, a.Key))
	})
	var latest release.KeyMod
	for _, k := range all {
		if now.Sub(k.Mod) >= plainProbeAge || (latest.Key != "" && !k.Mod.Equal(latest.Mod)) {
			break
		}
		res, err := readPlainProbe(ctx, s, k.Key)
		if err != nil {
			return "", plainUnread("latest probe", err)
		}
		if res.Bucket != s.Bucket {
			continue
		}
		if res.At.After(now) || now.Sub(res.At) >= plainProbeAge {
			return "", none
		}
		if !res.passed() {
			return "", fmt.Errorf("the latest probe failed (%s)", k.Key)
		}
		if latest.Key == "" {
			latest = k
		}
	}
	if latest.Key == "" {
		return "", none
	}
	return latest.Key, nil
}

// readPlainProbe is the whole probe result at key, which must be the key its
// own box and time give. It reads no further than one byte past
// plainProbeMax.
func readPlainProbe(ctx context.Context, s *release.S3Store, key string) (ProbeResult, error) {
	rc, _, err := s.Open(ctx, key)
	if err != nil {
		return ProbeResult{}, err
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, plainProbeMax+1))
	if err != nil {
		return ProbeResult{}, err
	}
	var r ProbeResult
	if len(body) > plainProbeMax || json.Unmarshal(body, &r) != nil ||
		r.Box == "" || r.Bucket == "" || r.At.IsZero() || len(r.Steps) == 0 || plainProbeKey(r.Box, r.At) != key {
		return ProbeResult{}, fmt.Errorf("%s isn't a probe result", key)
	}
	return r, nil
}

// The two ways writing a verdict fails that are not plain failures.
var (
	// errNotOperator is the deployment bucket's policy refusing the write.
	errNotOperator = errors.New("not an operator")
	// errNoVerdictVersion is a verdict written with no version id, which the
	// switch-on check (the plan's Task 14) has nothing to compare with.
	errNoVerdictVersion = errors.New("no version id")
)

// writePlainVerdict writes v at key, over any earlier verdict, with one
// request, and gives the version id of what it wrote.
func writePlainVerdict(ctx context.Context, deploy *release.S3Store, key string, v plaincopy.Verdict) (string, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	out, err := deploy.Client.PutObject(ctx, &awss3.PutObjectInput{Bucket: &deploy.Bucket, Key: &key,
		Body: bytes.NewReader(body), ContentLength: aws.Int64(int64(len(body)))}, noRetry)
	if s3AccessDenied(err) {
		return "", errNotOperator
	}
	if err != nil {
		return "", err
	}
	if version := aws.ToString(out.VersionId); version != "" && version != "null" {
		return version, nil
	}
	return "", errNoVerdictVersion
}

// plainVerifyRun is one run of the verb, so a test can run it whole.
type plainVerifyRun struct {
	Cfg aws.Config
	// Deployment is the deployment bucket, and Bucket the data bucket to
	// verify.
	Deployment, Bucket string
	// Offsite is the operator's evidence that offsite copies leave out
	// plain/.
	Offsite  string
	Now      func() time.Time
	Out, Err io.Writer
}

// run is the verb's body; it returns the exit code: 0 the verdict is
// written, 1 anything else.
func (r plainVerifyRun) run(ctx context.Context) int {
	ctx, cancel := context.WithTimeout(ctx, plainVerifyTimeout)
	defer cancel()
	// No change index: the verdict is the one write, and no box polls for
	// it.
	deploy := release.NewS3StoreFromConfig(r.Cfg, r.Deployment)
	v, err := VerifyBucket(ctx, r.Cfg, deploy, r.Bucket, r.Offsite, r.Now())
	if err != nil {
		fmt.Fprintf(r.Err, "plain-verify: %s isn't approved, and nothing was saved: %v\n", r.Bucket, err)
		return 1
	}
	key := plaincopy.VerdictKey(r.Bucket)
	version, err := writePlainVerdict(ctx, deploy, key, v)
	switch {
	case errors.Is(err, errNotOperator):
		fmt.Fprintf(r.Err, "plain-verify: couldn't save the approval: %s isn't an operator of this deployment. Use an operator's access and run this again.\n", v.Verifier)
		return 1
	case errors.Is(err, errNoVerdictVersion):
		fmt.Fprintf(r.Err, "plain-verify: the approval was saved at %s, but S3 gave it no version id, so the switch-on check will refuse it. Delete it and run this again.\n", key)
		return 1
	case err != nil:
		fmt.Fprintf(r.Err, "plain-verify: couldn't save the approval: %v\n", err)
		return 1
	}
	fmt.Fprintf(r.Out, "%s is approved for daily copies until %s.\nKeep these for the switch-on check:\n  key      %s\n  version  %s\n",
		r.Bucket, v.ExpiresAt.Format("2 Jan 2006"), key, version)
	return 0
}

// plainVerifyOpts are the verb's flags.
type plainVerifyOpts struct{ bucket, offsite string }

// parsePlainVerifyArgs reads the flags, writing usage and errors to w. It
// returns the exit code, or -1 to run. A stray word is usage: it is most
// likely the rest of evidence left unquoted. Missing evidence is not, as
// VerifyBucket refuses it by name.
func parsePlainVerifyArgs(w io.Writer, args []string) (plainVerifyOpts, int) {
	var o plainVerifyOpts
	fs := flag.NewFlagSet("ops plain-verify", flag.ContinueOnError)
	fs.SetOutput(w)
	fs.StringVar(&o.bucket, "bucket", "", "data bucket to approve")
	fs.StringVar(&o.offsite, "offsite-excluded", "", "how you know that offsite copies of this bucket leave out plain/ (required; saved with the approval)")
	fs.Usage = cliflag.Usage(fs, "")
	switch err := fs.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return o, 0
	case err != nil:
		return o, 2
	case o.bucket == "" || fs.NArg() > 0:
		fs.Usage()
		return o, 2
	}
	return o, -1
}

func runPlainVerify(args []string) {
	o, code := parsePlainVerifyArgs(os.Stderr, args)
	if code >= 0 {
		os.Exit(code)
	}
	deployment := strings.TrimSpace(os.Getenv("CARLOS_DEPLOYMENT_BUCKET"))
	if deployment == "" {
		fmt.Fprintln(os.Stderr, "plain-verify: CARLOS_DEPLOYMENT_BUCKET isn't set. Set it to the deployment's bucket and run this again.")
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := rootaws.LoadDefaultConfig(ctx)
	if err != nil {
		stop()
		fmt.Fprintf(os.Stderr, "plain-verify: %v\n", err)
		os.Exit(1)
	}
	r := plainVerifyRun{Cfg: cfg, Deployment: deployment, Bucket: o.bucket, Offsite: o.offsite, Now: time.Now, Out: os.Stdout, Err: os.Stderr}
	if code := r.run(ctx); code != 0 {
		stop()
		os.Exit(code)
	}
}
