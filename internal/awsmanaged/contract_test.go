package awsmanaged_test

// AWS contract tests: the adapters' real paths, through the real SDK clients
// and their deserializers, fed the bytes AWS itself sends. Every response
// is a file under testdata/aws. Most were captured from a dev account with
// read-only calls; the rest (*.doc.http) follow the AWS API reference for
// calls that cannot be made read-only. testdata/aws/README.md says which is
// which and what was scrubbed.
//
// The rest of this package's tests answer with SDK structs or XML written
// for the test, so they share the test author's idea of the wire. That is
// how #1579 shipped: IAM spells a permissions boundary's type "Policy",
// the SDK's constant spells it "PermissionsBoundaryPolicy", and every fake
// used the constant. These tests use what AWS sent.
//
// The replay matches on the operation alone (EC2 or IAM Action, S3 method
// and subresource), not on request parameters: it proves how answers are
// parsed and classified, not what the adapter asks for.

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/awsmanaged"
	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
)

// The dev account's names as captured (account ID scrubbed). The fleet's
// bucket and user are named from SHA-256("dev/drill-2b"), so the adapter
// derives exactly the bucket name AWS answered with. The user was captured
// under ctCapturedUser; the replay answers with ctUser, the name the adapter
// derives.
const (
	ctRegion   = "eu-west-1"
	ctAccount  = "123456789012"
	ctFleet    = "drill-2b"
	ctBucket   = "carlos-mf-6bd5cf2f48494217622b7154"
	ctUser     = "6bd5cf2f48494217622b7154"
	ctBoundary = "arn:aws:iam::" + ctAccount + ":policy/carlos-dev-host-store-boundary"
	ctImage    = "ami-020434b3e0470d552"
	ctInstance = "i-0a1b2c3d4e5f60718"
	ctSubnet   = "subnet-0a1b2c3d4e5f6071b"
	ctGroup    = "sg-0a1b2c3d4e5f6071c"

	ctCapturedUser = "managed-fleet-" + ctUser
)

func ctStorageConfig() awsmanaged.StorageConfig {
	return awsmanaged.StorageConfig{Deployment: "dev", AccountID: ctAccount, IAMRegion: ctRegion, BucketPrefix: "carlos-mf-",
		UserPath: "/carlos-managed-fleet/", BoundaryARN: ctBoundary, Regions: []string{ctRegion}}
}

func ctComputeConfig() awsmanaged.ComputeConfig {
	return awsmanaged.ComputeConfig{Deployment: "dev", AccountID: ctAccount, Regions: []string{ctRegion}}
}

func ctIdentity() compute.Identity {
	return compute.Identity{Deployment: "dev", Fleet: ctFleet, Label: "box-1", Operation: "0123456789abcdef0123456789abcdef"}
}

// fixture is one recorded answer, optionally edited for a case the
// recording does not cover (the edit is named at each use).
type fixture struct {
	file string
	edit func(string) string
}

func fx(file string) fixture { return fixture{file: file} }

func (f fixture) with(edit func(string) string) fixture { f.edit = edit; return f }

// replayAWS answers each operation from its script in order, repeating the
// last answer, and fails the test on any operation it has no script for.
type replayAWS struct {
	t      *testing.T
	mu     sync.Mutex
	script map[string][]fixture
	served map[string]int
	calls  []string
}

func newReplay(t *testing.T, script map[string][]fixture) *replayAWS {
	t.Helper()
	itEnv(t)
	return &replayAWS{t: t, script: script, served: map[string]int{}}
}

var s3Subresources = []string{"location", "tagging", "versioning", "encryption", "publicAccessBlock", "lifecycle"}

var s3Ops = map[string]string{
	"GET location": "GetBucketLocation", "GET tagging": "GetBucketTagging",
	"GET versioning": "GetBucketVersioning", "PUT versioning": "PutBucketVersioning",
	"GET encryption": "GetBucketEncryption", "PUT encryption": "PutBucketEncryption",
	"GET publicAccessBlock": "GetPublicAccessBlock", "PUT publicAccessBlock": "PutPublicAccessBlock",
	"GET lifecycle": "GetBucketLifecycleConfiguration", "PUT lifecycle": "PutBucketLifecycleConfiguration",
	"PUT ": "CreateBucket",
}

func (r *replayAWS) operation(req *http.Request) (string, error) {
	switch host := req.URL.Host; {
	case host == "ec2."+ctRegion+".amazonaws.com", host == "iam.amazonaws.com":
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return "", err
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return "", err
		}
		return strings.SplitN(host, ".", 2)[0] + ":" + form.Get("Action"), nil
	case host == ctBucket+".s3."+ctRegion+".amazonaws.com":
		sub := ""
		for _, s := range s3Subresources {
			if req.URL.Query().Has(s) {
				sub = s
			}
		}
		if op := s3Ops[req.Method+" "+sub]; op != "" {
			return "s3:" + op, nil
		}
	}
	return "", errors.New("unexpected request " + req.Method + " " + req.URL.String())
}

func (r *replayAWS) Do(req *http.Request) (*http.Response, error) {
	op, err := r.operation(req)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.t.Error(err)
		return nil, err
	}
	r.calls = append(r.calls, op)
	answers := r.script[op]
	if len(answers) == 0 {
		r.t.Errorf("no fixture scripted for %s", op)
		return nil, errors.New("unscripted " + op)
	}
	f := answers[min(r.served[op], len(answers)-1)]
	r.served[op]++
	raw, err := os.ReadFile(filepath.Join("testdata", "aws", f.file))
	if err != nil {
		r.t.Error(err)
		return nil, err
	}
	// The one place the captured user name, and so its ARN, is rewritten.
	recorded := strings.ReplaceAll(string(raw), ctCapturedUser, ctUser)
	text := recorded
	if f.edit != nil {
		if text = f.edit(text); text == recorded {
			r.t.Errorf("edit of %s changed nothing", f.file)
		}
	}
	return http.ReadResponse(bufio.NewReader(strings.NewReader(text)), req)
}

func (r *replayAWS) count(op string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if c == op {
			n++
		}
	}
	return n
}

// writes lists every call that changes AWS state, in order.
func (r *replayAWS) writes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.calls {
		op := c[strings.Index(c, ":")+1:]
		if !strings.HasPrefix(op, "Get") && !strings.HasPrefix(op, "List") && !strings.HasPrefix(op, "Describe") {
			out = append(out, op)
		}
	}
	return out
}

func ctStorage(t *testing.T, r *replayAWS) *awsmanaged.Storage {
	t.Helper()
	s, err := awsmanaged.NewStorageWith(context.Background(), ctStorageConfig(), r)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func ctCompute(t *testing.T, r *replayAWS) *awsmanaged.Compute {
	t.Helper()
	c, err := awsmanaged.NewComputeWith(context.Background(), ctComputeConfig(), r)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// preparedBucket is the dev fleet bucket exactly as S3 described it.
func preparedBucket() map[string][]fixture {
	return map[string][]fixture{
		"s3:GetBucketLocation":               {fx("s3/GetBucketLocation.http")},
		"s3:GetBucketTagging":                {fx("s3/GetBucketTagging.http")},
		"s3:GetBucketVersioning":             {fx("s3/GetBucketVersioning.http")},
		"s3:GetBucketEncryption":             {fx("s3/GetBucketEncryption.http")},
		"s3:GetPublicAccessBlock":            {fx("s3/GetPublicAccessBlock.http")},
		"s3:GetBucketLifecycleConfiguration": {fx("s3/GetBucketLifecycleConfiguration.http")},
	}
}

// drillUser is the dev fleet user as IAM described it after the drill: no
// managed policy, no group, no inline policy yet, no key. A later listing
// shows the fleet-data policy the adapter put.
func drillUser() map[string][]fixture {
	return map[string][]fixture{
		"iam:CreateUser":               {fx("iam/CreateUser-EntityAlreadyExists.doc.http")},
		"iam:GetUser":                  {fx("iam/GetUser.http")},
		"iam:ListAttachedUserPolicies": {fx("iam/ListAttachedUserPolicies-empty.http")},
		"iam:ListGroupsForUser":        {fx("iam/ListGroupsForUser-empty.http")},
		"iam:ListUserPolicies":         {fx("iam/ListUserPolicies-empty.http"), fx("iam/ListUserPolicies-one.http")},
		"iam:PutUserPolicy":            {fx("iam/PutUserPolicy.doc.http")},
		"iam:GetUserPolicy":            {fx("iam/GetUserPolicy.http")},
		"iam:ListAccessKeys":           {fx("iam/ListAccessKeys-empty.http")},
	}
}

func merge(parts ...map[string][]fixture) map[string][]fixture {
	out := map[string][]fixture{}
	for _, p := range parts {
		for k, v := range p {
			out[k] = v
		}
	}
	return out
}

// replace swaps exactly one occurrence of old in a fixture.
func replace(t *testing.T, old, new string) func(string) string {
	return func(s string) string {
		if strings.Count(s, old) != 1 {
			t.Errorf("fixture does not contain %q exactly once", old)
		}
		return strings.Replace(s, old, new, 1)
	}
}

// TestContractFleetUserBoundaryAsIAMSendsIt is #1579: the drill's GetUser
// passes read drift on every attempt because IAM answered the boundary
// type as "Policy". Preparation must accept the user IAM made.
func TestContractFleetUserBoundaryAsIAMSendsIt(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "aws", "iam", "GetUser.http"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "<PermissionsBoundaryType>Policy</PermissionsBoundaryType>") {
		t.Fatal("the captured GetUser no longer carries IAM's own spelling of the boundary type")
	}
	r := newReplay(t, merge(preparedBucket(), drillUser()))
	got, err := ctStorage(t, r).EnsureFleetStorage(context.Background(), ctFleet, ctRegion)
	if err != nil {
		t.Fatalf("EnsureFleetStorage: %v", err)
	}
	if got != (fleetstore.FleetStorage{Bucket: ctBucket, Region: ctRegion}) {
		t.Fatalf("storage %+v", got)
	}
	if w := r.writes(); !slices.Equal(w, []string{"CreateUser", "PutUserPolicy"}) {
		t.Fatalf("writes %v", w)
	}
}

func TestContractFleetUserVerdicts(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		getUser    fixture
		policyList fixture
		policy     fixture
		want       error // nil: verified
	}{
		"as captured": {getUser: fx("iam/GetUser.http")},
		"the SDK constant's spelling": {getUser: fx("iam/GetUser.http").with(
			replace(t, ">Policy</PermissionsBoundaryType>", ">PermissionsBoundaryPolicy</PermissionsBoundaryType>"))},
		"another boundary type": {getUser: fx("iam/GetUser.http").with(
			replace(t, ">Policy</PermissionsBoundaryType>", ">Group</PermissionsBoundaryType>")), want: awsmanaged.ErrDrift},
		"another boundary": {getUser: fx("iam/GetUser.http").with(
			replace(t, "policy/carlos-dev-host-store-boundary<", "policy/other-boundary<")), want: awsmanaged.ErrDrift},
		"no boundary": {getUser: fx("iam/GetUser.http").with(func(s string) string {
			return regexp.MustCompile(`(?s)\s*<PermissionsBoundary>.*</PermissionsBoundary>`).ReplaceAllString(s, "")
		}), want: awsmanaged.ErrDrift},
		"another path": {getUser: fx("iam/GetUser.http").with(
			replace(t, "<Path>/carlos-managed-fleet/</Path>", "<Path>/carlos-store/</Path>")), want: awsmanaged.ErrDrift},
		"user absent":       {getUser: fx("iam/GetUser-NoSuchEntity.http"), want: awsmanaged.ErrAmbiguous},
		"policy not served": {getUser: fx("iam/GetUser.http"), policy: fx("iam/GetUserPolicy-NoSuchEntity.http"), want: awsmanaged.ErrAmbiguous},
		"another policy name": {getUser: fx("iam/GetUser.http"), policyList: fx("iam/ListUserPolicies-one.http").with(
			replace(t, "<member>carlos-fleet-data</member>", "<member>carlos-store</member>")), want: awsmanaged.ErrDrift},
		"another document": {getUser: fx("iam/GetUser.http"), policy: fx("iam/GetUserPolicy.http").with(
			replace(t, "%22Sid%22%3A%22KeyRead%22", "%22Sid%22%3A%22KeyRead2%22")), want: awsmanaged.ErrDrift},
	} {
		t.Run(name, func(t *testing.T) {
			script := drillUser()
			script["iam:GetUser"] = []fixture{tc.getUser}
			script["iam:ListUserPolicies"] = []fixture{fx("iam/ListUserPolicies-one.http")}
			if tc.policyList.file != "" {
				script["iam:ListUserPolicies"] = []fixture{tc.policyList}
			}
			if tc.policy.file != "" {
				script["iam:GetUserPolicy"] = []fixture{tc.policy}
			}
			r := newReplay(t, script)
			got, err := ctStorage(t, r).FleetCredentials(ctx, ctFleet)
			switch {
			case tc.want == nil && (err != nil || got.ID != "" || got.Secret != nil):
				t.Fatalf("FleetCredentials %+v %v", got, err)
			case tc.want != nil && !errors.Is(err, tc.want):
				t.Fatalf("err %v, want %v", err, tc.want)
			}
			if len(r.writes()) != 0 {
				t.Fatalf("writes %v", r.writes())
			}
		})
	}
}

// TestContractFreshFleetStorage prepares a fleet from nothing: every
// absence answer and every write answer the adapter acts on.
func TestContractFreshFleetStorage(t *testing.T) {
	script := merge(preparedBucket(), drillUser(), map[string][]fixture{
		"s3:GetBucketLocation":               {fx("s3/GetBucketLocation-NoSuchBucket.http"), fx("s3/GetBucketLocation.http")},
		"s3:CreateBucket":                    {fx("s3/CreateBucket.doc.http")},
		"s3:GetBucketVersioning":             {fx("s3/GetBucketVersioning-never-set.http"), fx("s3/GetBucketVersioning.http")},
		"s3:PutBucketVersioning":             {fx("s3/PutBucketVersioning.doc.http")},
		"s3:GetBucketEncryption":             {fx("s3/GetBucketEncryption-ServerSideEncryptionConfigurationNotFoundError.doc.http"), fx("s3/GetBucketEncryption.http")},
		"s3:PutBucketEncryption":             {fx("s3/PutBucketEncryption.doc.http")},
		"s3:GetPublicAccessBlock":            {fx("s3/GetPublicAccessBlock-NoSuchPublicAccessBlockConfiguration.doc.http"), fx("s3/GetPublicAccessBlock.http")},
		"s3:PutPublicAccessBlock":            {fx("s3/PutPublicAccessBlock.doc.http")},
		"s3:GetBucketLifecycleConfiguration": {fx("s3/GetBucketLifecycleConfiguration-NoSuchLifecycleConfiguration.http"), fx("s3/GetBucketLifecycleConfiguration.http")},
		"s3:PutBucketLifecycleConfiguration": {fx("s3/PutBucketLifecycleConfiguration.doc.http")},
		"iam:CreateUser":                     {fx("iam/CreateUser.doc.http")},
	})
	r := newReplay(t, script)
	got, err := ctStorage(t, r).EnsureFleetStorage(context.Background(), ctFleet, ctRegion)
	if err != nil || got != (fleetstore.FleetStorage{Bucket: ctBucket, Region: ctRegion}) {
		t.Fatalf("EnsureFleetStorage %+v %v", got, err)
	}
	want := []string{"CreateBucket", "PutBucketVersioning", "PutBucketEncryption", "PutPublicAccessBlock", "PutBucketLifecycleConfiguration", "CreateUser", "PutUserPolicy"}
	if w := r.writes(); !slices.Equal(w, want) {
		t.Fatalf("writes %v, want %v", w, want)
	}
}

// TestContractFleetUserExtraAuthority: a managed policy or a group on the
// fleet user is drift, found before any policy write or key change. These
// are the checks that would pass a user if a non-empty list were misread.
func TestContractFleetUserExtraAuthority(t *testing.T) {
	ctx := context.Background()
	for name, extra := range map[string]map[string][]fixture{
		"managed policy": {"iam:ListAttachedUserPolicies": {fx("iam/ListAttachedUserPolicies-one.http")}},
		"group":          {"iam:ListGroupsForUser": {fx("iam/ListGroupsForUser-one.doc.http")}},
	} {
		script := func() map[string][]fixture {
			s := merge(preparedBucket(), drillUser(), map[string][]fixture{
				"iam:ListUserPolicies":  {fx("iam/ListUserPolicies-one.http")},
				"iam:ListAccessKeys":    {fx("iam/ListAccessKeys-one.http")},
				"iam:CreateAccessKey":   {fx("iam/CreateAccessKey.doc.http")},
				"iam:PutUserPolicy":     {fx("iam/PutUserPolicy.doc.http")},
				"iam:GetUserPolicy":     {fx("iam/GetUserPolicy.http")},
				"iam:CreateUser":        {fx("iam/CreateUser-EntityAlreadyExists.doc.http")},
				"iam:ListGroupsForUser": {fx("iam/ListGroupsForUser-empty.http")},
			})
			return merge(s, extra)
		}
		t.Run(name+"/credentials", func(t *testing.T) {
			r := newReplay(t, script())
			_, err := ctStorage(t, r).FleetCredentials(ctx, ctFleet)
			if !errors.Is(err, awsmanaged.ErrDrift) || len(r.writes()) != 0 {
				t.Fatalf("err %v writes %v", err, r.writes())
			}
		})
		t.Run(name+"/rotate", func(t *testing.T) {
			r := newReplay(t, script())
			_, err := ctStorage(t, r).RotateFleetCredentials(ctx, ctFleet, "", nil)
			if !errors.Is(err, awsmanaged.ErrDrift) || len(r.writes()) != 0 {
				t.Fatalf("err %v writes %v", err, r.writes())
			}
		})
		t.Run(name+"/prepare", func(t *testing.T) {
			s := script()
			s["iam:ListUserPolicies"] = []fixture{fx("iam/ListUserPolicies-empty.http")}
			r := newReplay(t, s)
			_, err := ctStorage(t, r).EnsureFleetStorage(ctx, ctFleet, ctRegion)
			if w := r.writes(); !errors.Is(err, awsmanaged.ErrDrift) || !slices.Equal(w, []string{"CreateUser"}) {
				t.Fatalf("err %v writes %v", err, w)
			}
		})
	}
}

func TestContractBucketVerdicts(t *testing.T) {
	for name, tc := range map[string]struct {
		script map[string][]fixture
		want   error
		writes []string
	}{
		"another account's bucket": {script: map[string][]fixture{"s3:GetBucketLocation": {fx("s3/GetBucketLocation-AccessDenied.http")}},
			want: awsmanaged.ErrDrift},
		"untagged bucket": {script: map[string][]fixture{"s3:GetBucketTagging": {fx("s3/GetBucketTagging-NoSuchTagSet.http")}},
			want: awsmanaged.ErrDrift},
		"another fleet's tags": {script: map[string][]fixture{"s3:GetBucketTagging": {fx("s3/GetBucketTagging.http").with(
			replace(t, "<Value>drill-2b</Value>", "<Value>other</Value>"))}}, want: awsmanaged.ErrDrift},
		"another region": {script: map[string][]fixture{"s3:GetBucketLocation": {fx("s3/GetBucketLocation.http").with(
			replace(t, ">eu-west-1</LocationConstraint>", ">eu-west-2</LocationConstraint>"))}}, want: awsmanaged.ErrDrift},
		"a lifecycle rule someone else wrote": {script: map[string][]fixture{
			"s3:GetBucketLifecycleConfiguration": {fx("s3/GetBucketLifecycleConfiguration-other-rule.http")}}, want: awsmanaged.ErrDrift},
		"name taken by another account": {script: map[string][]fixture{
			"s3:GetBucketLocation": {fx("s3/GetBucketLocation-NoSuchBucket.http")},
			"s3:CreateBucket":      {fx("s3/CreateBucket-BucketAlreadyExists.doc.http")}}, want: awsmanaged.ErrDrift, writes: []string{"CreateBucket"}},
		"our own earlier create": {script: map[string][]fixture{
			"s3:GetBucketLocation": {fx("s3/GetBucketLocation-NoSuchBucket.http"), fx("s3/GetBucketLocation.http")},
			"s3:CreateBucket":      {fx("s3/CreateBucket-BucketAlreadyOwnedByYou.doc.http")}}, writes: []string{"CreateBucket", "CreateUser", "PutUserPolicy"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newReplay(t, merge(preparedBucket(), drillUser(), tc.script))
			_, err := ctStorage(t, r).EnsureFleetStorage(context.Background(), ctFleet, ctRegion)
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err %v, want %v", err, tc.want)
			}
			if w := r.writes(); !slices.Equal(w, tc.writes) {
				t.Fatalf("writes %v, want %v", w, tc.writes)
			}
		})
	}
}

func TestContractFleetKeys(t *testing.T) {
	ctx := context.Background()
	user := func(keys ...fixture) map[string][]fixture {
		s := drillUser()
		s["iam:ListUserPolicies"] = []fixture{fx("iam/ListUserPolicies-one.http")}
		s["iam:ListAccessKeys"] = keys
		s["iam:CreateAccessKey"] = []fixture{fx("iam/CreateAccessKey.doc.http")}
		return s
	}
	t.Run("current key", func(t *testing.T) {
		r := newReplay(t, user(fx("iam/ListAccessKeys-one.http")))
		got, err := ctStorage(t, r).FleetCredentials(ctx, ctFleet)
		if err != nil || got.ID != "AKIAIOSFODNN7EXAMPLE" || got.Secret != nil {
			t.Fatalf("FleetCredentials %q %v", got.ID, err)
		}
	})
	t.Run("rotate mints the first key", func(t *testing.T) {
		r := newReplay(t, user(fx("iam/ListAccessKeys-empty.http")))
		got, err := ctStorage(t, r).RotateFleetCredentials(ctx, ctFleet, "", nil)
		if err != nil || got.ID != "AKIAI44QH8DHBEXAMPLE" || len(got.Secret) == 0 {
			t.Fatalf("RotateFleetCredentials %q %v", got.ID, err)
		}
		if w := r.writes(); !slices.Equal(w, []string{"CreateAccessKey"}) {
			t.Fatalf("writes %v", w)
		}
	})
	t.Run("rotate keeps a key nobody recorded", func(t *testing.T) {
		r := newReplay(t, user(fx("iam/ListAccessKeys-one.http")))
		_, err := ctStorage(t, r).RotateFleetCredentials(ctx, ctFleet, "", nil)
		if !errors.Is(err, fleetstore.ErrUnknownKeyLive) || len(r.writes()) != 0 {
			t.Fatalf("err %v writes %v", err, r.writes())
		}
	})
	t.Run("keep key present and active", func(t *testing.T) {
		r := newReplay(t, user(fx("iam/ListAccessKeys-one.http")))
		got, err := ctStorage(t, r).RotateFleetCredentials(ctx, ctFleet, "AKIAIOSFODNN7EXAMPLE", []string{"AKIAIOSFODNN7EXAMPLE"})
		if err != nil || got.ID != "AKIAI44QH8DHBEXAMPLE" {
			t.Fatalf("RotateFleetCredentials %q %v", got.ID, err)
		}
		if w := r.writes(); !slices.Equal(w, []string{"CreateAccessKey"}) {
			t.Fatalf("writes %v", w)
		}
	})
	t.Run("keep key inactive", func(t *testing.T) {
		r := newReplay(t, user(fx("iam/ListAccessKeys-one.http").with(replace(t, "<Status>Active</Status>", "<Status>Inactive</Status>"))))
		_, err := ctStorage(t, r).RotateFleetCredentials(ctx, ctFleet, "AKIAIOSFODNN7EXAMPLE", nil)
		if !errors.Is(err, fleetstore.ErrKeepKeyInactive) || len(r.writes()) != 0 {
			t.Fatalf("err %v writes %v", err, r.writes())
		}
	})
}

// managedTags puts this deployment's four identity tags on the captured
// instance in place of the drill tags it carries (the drill's Postgres box
// is not a managed instance).
func managedTags(t *testing.T, id compute.Identity) func(string) string {
	return func(s string) string {
		re := regexp.MustCompile(`(?s)<tagSet>.*?</tagSet>`)
		if len(re.FindAllString(s, -1)) != 1 {
			t.Error("captured instance does not carry exactly one tag set")
		}
		var tags strings.Builder
		for _, kv := range [][2]string{{"carlos:deployment", id.Deployment}, {"carlos:fleet", id.Fleet}, {"carlos:label", id.Label}, {"carlos:operation", id.Operation}} {
			tags.WriteString("<item><key>" + kv[0] + "</key><value>" + kv[1] + "</value></item>")
		}
		return re.ReplaceAllLiteralString(s, "<tagSet>"+tags.String()+"</tagSet>")
	}
}

func ctSpec() compute.LaunchSpec {
	return compute.LaunchSpec{Identity: ctIdentity(), Region: ctRegion, InstanceType: "t4g.small", Image: ctImage, Subnet: ctSubnet,
		SecurityGroups: []string{ctGroup}, RootGB: 8, ClientToken: "carlos-0123456789abcdef0123456789abcdef-1", UserData: "#cloud-config\n"}
}

func TestContractLaunch(t *testing.T) {
	ctx := context.Background()
	launched := map[string][]fixture{"ec2:DescribeImages": {fx("ec2/DescribeImages.http")}, "ec2:RunInstances": {fx("ec2/RunInstances.doc.http")}}
	t.Run("launch", func(t *testing.T) {
		r := newReplay(t, launched)
		got, err := ctCompute(t, r).Launch(ctx, ctSpec())
		want := compute.Instance{CloudID: ctInstance, Region: ctRegion, State: compute.StatePending, Identity: ctIdentity(),
			LaunchedAt: time.Date(2026, 11, 30, 20, 51, 21, 0, time.UTC)}
		if err != nil || got != want {
			t.Fatalf("Launch %+v %v", got, err)
		}
	})
	for name, tc := range map[string]struct {
		spec   func(*compute.LaunchSpec)
		script map[string][]fixture
		want   error
	}{
		// The captured image's root volume is 8 GiB.
		"disk smaller than the image": {spec: func(s *compute.LaunchSpec) { s.RootGB = 7 }, want: compute.ErrLaunchRejected},
		"malformed image ID": {script: map[string][]fixture{"ec2:DescribeImages": {fx("ec2/DescribeImages-InvalidAMIID.Malformed.http")}},
			want: compute.ErrLaunchRejected},
		"amd64 image": {script: map[string][]fixture{"ec2:DescribeImages": {fx("ec2/DescribeImages.http").with(
			replace(t, "<architecture>arm64</architecture>", "<architecture>x86_64</architecture>"))}}, want: compute.ErrLaunchRejected},
		"subnet not found": {script: map[string][]fixture{"ec2:RunInstances": {fx("ec2/RunInstances-InvalidSubnetID.NotFound.http")}},
			want: compute.ErrLaunchRejected},
		// An answer the adapter does not classify proves nothing.
		"unclassified error": {script: map[string][]fixture{"ec2:RunInstances": {fx("ec2/RunInstances-DryRunOperation.http")}},
			want: awsmanaged.ErrAmbiguous},
	} {
		t.Run(name, func(t *testing.T) {
			spec := ctSpec()
			if tc.spec != nil {
				tc.spec(&spec)
			}
			r := newReplay(t, merge(launched, tc.script))
			_, err := ctCompute(t, r).Launch(ctx, spec)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err %v, want %v", err, tc.want)
			}
		})
	}
}

func TestContractInstances(t *testing.T) {
	ctx := context.Background()
	managed := fx("ec2/DescribeInstances.http").with(managedTags(t, ctIdentity()))
	t.Run("lookup", func(t *testing.T) {
		r := newReplay(t, map[string][]fixture{"ec2:DescribeInstances": {fx("ec2/DescribeInstances.http")}})
		got, err := ctCompute(t, r).Lookup(ctx, ctRegion, ctInstance)
		want := compute.Instance{CloudID: ctInstance, Region: ctRegion, State: compute.StateRunning, LaunchedAt: time.Date(2026, 11, 30, 20, 51, 21, 0, time.UTC)}
		if err != nil || got != want {
			t.Fatalf("Lookup %+v %v", got, err)
		}
	})
	t.Run("lookup of an instance that does not exist", func(t *testing.T) {
		r := newReplay(t, map[string][]fixture{"ec2:DescribeInstances": {fx("ec2/DescribeInstances-InvalidInstanceID.NotFound.http")}})
		if _, err := ctCompute(t, r).Lookup(ctx, ctRegion, "i-0f1e2d3c4b5a69788"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("lookup EC2 calls malformed", func(t *testing.T) {
		// EC2 called i-0000000000000000f malformed though the adapter's
		// pattern admits it; that is not absence.
		r := newReplay(t, map[string][]fixture{"ec2:DescribeInstances": {fx("ec2/DescribeInstances-InvalidInstanceID.Malformed.http")}})
		if _, err := ctCompute(t, r).Lookup(ctx, ctRegion, "i-0000000000000000f"); !errors.Is(err, awsmanaged.ErrAmbiguous) || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("find nothing", func(t *testing.T) {
		r := newReplay(t, map[string][]fixture{"ec2:DescribeInstances": {fx("ec2/DescribeInstances-empty.http")}})
		if got, err := ctCompute(t, r).Find(ctx, ctRegion, ctIdentity()); err != nil || len(got) != 0 {
			t.Fatalf("Find %+v %v", got, err)
		}
	})
	t.Run("find and list", func(t *testing.T) {
		r := newReplay(t, map[string][]fixture{"ec2:DescribeInstances": {managed}})
		c := ctCompute(t, r)
		found, err := c.Find(ctx, ctRegion, ctIdentity())
		if err != nil || len(found) != 1 || found[0].CloudID != ctInstance || found[0].Identity != ctIdentity() {
			t.Fatalf("Find %+v %v", found, err)
		}
		listed, err := c.ListDeployment(ctx, ctRegion, "dev")
		if err != nil || !slices.Equal(listed, found) {
			t.Fatalf("ListDeployment %+v %v", listed, err)
		}
	})
	t.Run("terminate", func(t *testing.T) {
		r := newReplay(t, map[string][]fixture{"ec2:DescribeInstances": {managed}, "ec2:TerminateInstances": {fx("ec2/TerminateInstances.doc.http")}})
		if err := ctCompute(t, r).Terminate(ctx, ctRegion, ctInstance, ctIdentity()); err != nil || r.count("ec2:TerminateInstances") != 1 {
			t.Fatalf("Terminate %v %v", err, r.calls)
		}
	})
	t.Run("terminate refuses an instance that is not ours", func(t *testing.T) {
		r := newReplay(t, map[string][]fixture{"ec2:DescribeInstances": {fx("ec2/DescribeInstances.http")}})
		if err := ctCompute(t, r).Terminate(ctx, ctRegion, ctInstance, ctIdentity()); !errors.Is(err, compute.ErrIdentityMismatch) || len(r.writes()) != 0 {
			t.Fatalf("Terminate %v %v", err, r.calls)
		}
	})
}

func TestContractConsoleOutput(t *testing.T) {
	ctx := context.Background()
	managed := fx("ec2/DescribeInstances.http").with(managedTags(t, ctIdentity()))
	t.Run("breadcrumbs", func(t *testing.T) {
		r := newReplay(t, map[string][]fixture{"ec2:DescribeInstances": {managed}, "ec2:GetConsoleOutput": {fx("ec2/GetConsoleOutput.http")}})
		got, err := ctCompute(t, r).ConsoleOutput(ctx, ctRegion, ctInstance)
		if err != nil || got != "seed_verified\nenrol_pending\njoining" {
			t.Fatalf("ConsoleOutput %q %v", got, err)
		}
	})
	// The captured answer for the drill box (content not kept) was 87,548
	// base64 characters decoding to 65,661 bytes in 690 CRLF lines: more
	// than 64 KiB. A synthetic body of exactly that shape must be read.
	t.Run("an answer as long as the captured one", func(t *testing.T) {
		const decoded, lines = 65661, 690
		tail := "CARLOS_BOOT:joining\r\n"
		filler := decoded - len(tail)
		var b strings.Builder
		for i := range lines - 1 {
			size := filler / (lines - 1)
			if i == 0 {
				size += filler % (lines - 1)
			}
			b.WriteString(strings.Repeat("x", size-2) + "\r\n")
		}
		body := b.String() + tail
		if len(body) != decoded || strings.Count(body, "\r\n") != lines {
			t.Fatalf("synthetic console is %d bytes in %d lines", len(body), strings.Count(body, "\r\n"))
		}
		encoded := base64.StdEncoding.EncodeToString([]byte(body))
		if len(encoded) != 87548 {
			t.Fatalf("synthetic console encodes to %d characters", len(encoded))
		}
		console := fx("ec2/GetConsoleOutput.http").with(func(s string) string {
			return regexp.MustCompile(`<output>[^<]*</output>`).ReplaceAllLiteralString(s, "<output>"+encoded+"</output>")
		})
		r := newReplay(t, map[string][]fixture{"ec2:DescribeInstances": {managed}, "ec2:GetConsoleOutput": {console}})
		got, err := ctCompute(t, r).ConsoleOutput(ctx, ctRegion, ctInstance)
		if err != nil || got != "joining" {
			t.Fatalf("ConsoleOutput %q %v", got, err)
		}
	})
}
