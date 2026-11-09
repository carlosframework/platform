package awsmanaged

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/carlosframework/platform/internal/rootaws"
)

const fixtureBucketARN = "arn:aws:s3:::carlos-fleet-0123456789abcdef01234567"

func loadFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "fleet-data-policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// arnMatches is S3 ARN wildcard matching: * spans any characters, '/'
// included.
func arnMatches(pattern, arn string) bool {
	re := "^" + strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*") + "$"
	return regexp.MustCompile(re).MatchString(arn)
}

// grants reports whether doc has an Allow for action on resource whose
// conditions ctx satisfies, and no Deny that applies. It is a structural
// reading of this document's own shape, not an IAM simulation.
func grants(doc policyDoc, action, resource string, ctx map[string]string) bool {
	matchAny := func(set stringSet, v string) bool {
		for _, p := range set {
			if arnMatches(p, v) {
				return true
			}
		}
		return false
	}
	condOK := func(c map[string]map[string]stringSet) bool {
		for op, keys := range c {
			for k, vals := range keys {
				got, ok := ctx[k]
				if !ok {
					return false
				}
				hit := false
				for _, v := range vals {
					if op == "StringEquals" && v == got || op == "StringLike" && arnMatches(v, got) {
						hit = true
					}
				}
				if !hit {
					return false
				}
			}
		}
		return true
	}
	allowed := false
	for _, st := range doc.Statement {
		if !matchAny(st.Action, action) {
			continue
		}
		applies := matchAny(st.Resource, resource) || len(st.NotResource) > 0 && !matchAny(st.NotResource, resource)
		if !applies || !condOK(st.Condition) {
			continue
		}
		if st.Effect == "Deny" {
			return false
		}
		allowed = true
	}
	return allowed
}

func TestAWSFleetDataPolicyIsolation(t *testing.T) {
	got, err := fleetDataPolicy(fixtureBucketARN)
	if err != nil {
		t.Fatal(err)
	}
	if want := loadFixture(t); got != want {
		t.Fatalf("policy differs from testdata/fleet-data-policy.json:\n got %s\nwant %s", got, want)
	}
	doc, err := canonicalPolicy(got)
	if err != nil {
		t.Fatal(err)
	}
	bucket, objects := fixtureBucketARN, fixtureBucketARN+"/"
	bucketActions := map[string]bool{"s3:GetBucketLocation": true, "s3:ListBucket": true, "s3:ListBucketVersions": true, "s3:ListBucketMultipartUploads": true}
	objectActions := map[string]bool{"s3:GetObject": true, "s3:PutObject": true, "s3:DeleteObject": true, "s3:GetObjectVersion": true,
		"s3:AbortMultipartUpload": true, "s3:ListMultipartUploadParts": true}
	denies := 0
	for _, st := range doc.Statement {
		if st.Effect == "Deny" {
			denies++
			if !reflectEqual(st.Action, stringSet{"s3:*"}) || !reflectEqual(st.NotResource, stringSet{bucket, bucket + "/*"}) || len(st.Resource) != 0 || st.Condition != nil {
				t.Errorf("cross-bucket deny is %+v", st)
			}
			continue
		}
		if st.Effect != "Allow" || len(st.NotResource) != 0 {
			t.Errorf("statement %s: %+v", st.Sid, st)
		}
		for _, a := range st.Action {
			if strings.Contains(a, "*") || !bucketActions[a] && !objectActions[a] {
				t.Errorf("statement %s allows %s", st.Sid, a)
			}
			for _, r := range st.Resource {
				switch {
				case bucketActions[a] && r != bucket:
					t.Errorf("bucket action %s on %s", a, r)
				case objectActions[a] && (!strings.HasPrefix(r, objects) || r == objects+"*"):
					t.Errorf("object action %s on %s", a, r)
				}
			}
		}
	}
	if denies != 1 {
		t.Fatalf("%d deny statements", denies)
	}
	byAction := func(a string) []policyStatement {
		var out []policyStatement
		for _, st := range doc.Statement {
			for _, x := range st.Action {
				if x == a && st.Effect == "Allow" {
					out = append(out, st)
				}
			}
		}
		return out
	}
	if l := byAction("s3:ListBucket"); len(l) != 1 || l[0].Condition != nil {
		t.Errorf("ListBucket must be unconditioned on the exact bucket: %+v", l)
	}
	if l := byAction("s3:ListBucketVersions"); len(l) != 1 || len(l[0].Condition) != 1 ||
		!reflectEqual(l[0].Condition["StringLike"]["s3:prefix"], stringSet{"_carlos/probes/*", "instances/*", "move-snapshots/*", "moves/*", "system/fleet-secrets-key.json"}) {
		t.Errorf("ListBucketVersions prefix condition %+v", l)
	}
	// S3 has no s3:prefix key for this action, so any grant would be
	// bucket-wide; nothing lists uploads, so there is none.
	if l := byAction("s3:ListBucketMultipartUploads"); len(l) != 0 {
		t.Errorf("multipart upload listing granted: %+v", l)
	}
	key := objects + fleetSecretsKeyObject
	puts := 0
	for _, st := range byAction("s3:PutObject") {
		for _, r := range st.Resource {
			if arnMatches(r, key) {
				puts++
				if !reflectEqual(st.Condition["StringEquals"]["s3:if-none-match"], stringSet{"*"}) || len(st.Condition) != 1 {
					t.Errorf("unconditional key write in %s", st.Sid)
				}
			}
		}
	}
	if puts != 1 {
		t.Errorf("%d PutObject grants reach the key", puts)
	}
	ifNoneMatch := map[string]string{"s3:if-none-match": "*"}
	for _, c := range []struct {
		action, resource string
		ctx              map[string]string
		want             bool
	}{
		// Lease, replica and files under instances/<host>/.
		{"s3:GetObject", objects + "instances/h1/lock.json", nil, true},
		{"s3:PutObject", objects + "instances/h1/lock.json", nil, true},
		{"s3:DeleteObject", objects + "instances/h1/lock.json", nil, true},
		{"s3:PutObject", objects + "instances/h1/files/0/a", nil, true},
		// Restore and move staging read exact versions.
		{"s3:GetObjectVersion", objects + "instances/h1/db.ltx", nil, true},
		{"s3:GetObjectVersion", objects + "move-snapshots/m1/x", nil, true},
		{"s3:PutObject", objects + "moves/m1/x", nil, true},
		{"s3:AbortMultipartUpload", objects + "instances/h1/big", nil, true},
		{"s3:ListBucket", bucket, nil, true},
		{"s3:ListBucketVersions", bucket, map[string]string{"s3:prefix": "instances/h1/"}, true},
		{"s3:ListBucketVersions", bucket, map[string]string{"s3:prefix": ""}, false},
		{"s3:ListBucketMultipartUploads", bucket, nil, false},
		{"s3:ListBucketMultipartUploads", bucket, map[string]string{"s3:prefix": "instances/h1/"}, false},
		{"s3:ListMultipartUploadParts", objects + "instances/h1/big", nil, true},
		{"s3:GetObject", objects + "_carlos/probes/p1", nil, true},
		{"s3:DeleteObject", objects + "_carlos/probes/p1", nil, true},
		// The secrets key: read, first write only, never delete.
		{"s3:GetObject", key, nil, true},
		{"s3:PutObject", key, nil, false},
		{"s3:PutObject", key, ifNoneMatch, true},
		{"s3:DeleteObject", key, nil, false},
		{"s3:GetObjectVersion", key, nil, false},
		// Nothing outside the reserved prefixes, and no destruction of versions.
		{"s3:PutObject", objects + "other/x", nil, false},
		{"s3:DeleteObjectVersion", objects + "instances/h1/lock.json", nil, false},
		{"s3:PutObjectTagging", objects + "instances/h1/lock.json", nil, false},
		{"s3:PutBucketPolicy", bucket, nil, false},
		{"s3:PutBucketVersioning", bucket, nil, false},
		{"s3:DeleteBucket", bucket, nil, false},
		{"iam:CreateAccessKey", "*", nil, false},
		{"ec2:RunInstances", "*", nil, false},
		// CopyObject: source GetObject and destination PutObject are each
		// this bucket only; a sibling fleet or deployment bucket gets neither.
		{"s3:GetObject", "arn:aws:s3:::carlos-fleet-ffffffffffffffffffffffff/instances/h1/lock.json", nil, false},
		{"s3:GetObjectVersion", "arn:aws:s3:::carlos-fleet-ffffffffffffffffffffffff/instances/h1/lock.json", nil, false},
		{"s3:PutObject", "arn:aws:s3:::carlos-production-123456789012/instances/h1/lock.json", nil, false},
		{"s3:ListBucket", "arn:aws:s3:::carlos-production-123456789012", nil, false},
	} {
		if got := grants(doc, c.action, c.resource, c.ctx); got != c.want {
			t.Errorf("%s on %s (%v) = %v, want %v", c.action, c.resource, c.ctx, got, c.want)
		}
	}
	// The cross-bucket deny is what refuses a foreign bucket even when
	// something else allows it.
	wide := doc
	wide.Statement = append(append([]policyStatement(nil), doc.Statement...), policyStatement{Sid: "Elsewhere", Effect: "Allow", Action: stringSet{"s3:GetObject"}, Resource: stringSet{"arn:aws:s3:::*"}})
	if grants(wide, "s3:GetObject", "arn:aws:s3:::carlos-production-123456789012/x", nil) {
		t.Error("another Allow reaches a foreign bucket")
	}
	t.Run("size and shape", func(t *testing.T) {
		longest := "arn:aws:s3:::" + strings.Repeat("a", 24) + strings.Repeat("0", 24)
		p, err := fleetDataPolicy(longest)
		if err != nil || len(p) > maxInlinePolicy {
			t.Fatalf("longest bucket: %d %v", len(p), err)
		}
		for _, bad := range []string{"", "arn:aws:s3:::*", "arn:aws:s3:::" + strings.Repeat("a", 24) + "/*", "arn:aws:s3:::Bad", "arn:aws:iam::123456789012:user/x"} {
			if _, err := fleetDataPolicy(bad); err == nil {
				t.Errorf("accepted %q", bad)
			}
		}
		if !samePolicy(got, loadFixture(t)) || samePolicy(got, strings.Replace(got, `"s3:GetBucketLocation",`, "", 1)) {
			t.Error("structural comparison")
		}
		// IAM may hand back single values as strings and lists in any order.
		reordered := strings.Replace(got, `"Action":["s3:GetBucketLocation","s3:ListBucket"]`, `"Action":["s3:ListBucket","s3:GetBucketLocation"]`, 1)
		reordered = strings.Replace(reordered, `"Action":["s3:ListBucketVersions"]`, `"Action":"s3:ListBucketVersions"`, 1)
		if !samePolicy(reordered, got) {
			t.Error("equivalent spelling compared unequal")
		}
	})
}

func reflectEqual(a, b stringSet) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func s3XMLError(status int, code string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/xml"}},
		Body: io.NopCloser(strings.NewReader(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>` + code + `</Code><Message>` + secretText + `</Message><RequestId>r</RequestId></Error>`))}
}

// TestAWSFleetMissingKey uses minted fleet credentials, as a box would, for
// a GET of a key that does not exist. The mock answers as S3 does: 404 when
// the caller may ListBucket on the bucket, 403 when it may not. It reads the
// installed inline policy for that, so it pins the unconditioned ListBucket
// grant; it is not proof that live IAM enforces it.
func TestAWSFleetMissingKey(t *testing.T) {
	for k, v := range map[string]string{"AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "", "AWS_EC2_METADATA_DISABLED": "false"} {
		t.Setenv(k, v)
	}
	s, user := preparedStorage(t)
	cred := rotate(t, s, "")
	bucket, _ := testNames(t, testFleet)
	ctx := context.Background()
	var gets int
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != bucket+".s3."+testRegion+".amazonaws.com" {
			t.Errorf("request to %s", r.URL)
			return nil, errors.New("blocked")
		}
		if !strings.Contains(r.Header.Get("Authorization"), "Credential="+cred.ID+"/") {
			t.Errorf("not signed with the fleet key: %q", r.Header.Get("Authorization"))
		}
		gets++
		s.iam.mu.Lock()
		raw := s.iam.users[user].inline[fleetPolicyName]
		s.iam.mu.Unlock()
		doc, err := canonicalPolicy(raw)
		if err != nil {
			t.Fatal(err)
		}
		mayList := false
		for _, st := range doc.Statement {
			if st.Effect == "Allow" && st.Condition == nil && reflectEqual(st.Resource, stringSet{"arn:aws:s3:::" + bucket}) {
				for _, a := range st.Action {
					mayList = mayList || a == "s3:ListBucket"
				}
			}
		}
		if mayList {
			return s3XMLError(404, "NoSuchKey"), nil
		}
		return s3XMLError(403, "AccessDenied"), nil
	})
	cfg, err := rootaws.LoadStaticConfig(ctx, cred.ID, string(cred.Secret), awsconfig.WithRegion(testRegion), awsconfig.WithHTTPClient(transport))
	if err != nil {
		t.Fatal(err)
	}
	c := awss3.NewFromConfig(cfg)
	_, err = c.GetObject(ctx, &awss3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String("instances/h1/lock.json")})
	var missing *s3types.NoSuchKey
	if !errors.As(err, &missing) {
		t.Fatalf("missing key answered %v", err)
	}
	// The same request under a prefix-conditioned ListBucket is a 403.
	s.iam.mu.Lock()
	s.iam.users[user].inline[fleetPolicyName] = strings.Replace(s.iam.users[user].inline[fleetPolicyName],
		`"Resource":["arn:aws:s3:::`+bucket+`"]},`, `"Resource":["arn:aws:s3:::`+bucket+`"],"Condition":{"StringLike":{"s3:prefix":["instances/*"]}}},`, 1)
	s.iam.mu.Unlock()
	_, err = c.GetObject(ctx, &awss3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String("instances/h1/lock.json")})
	if errors.As(err, &missing) || gets != 2 {
		t.Fatalf("conditioned ListBucket still answered 404 (%d gets)", gets)
	}
}

func TestAWSFleetStorageConfig(t *testing.T) {
	fi := newFakeIAM(t)
	clients := map[string]s3API{}
	for _, r := range testStorageConfig().Regions {
		clients[r] = &fakeS3{w: newFakeS3World(t), region: r}
	}
	for name, mutate := range map[string]func(*StorageConfig){
		"no deployment":         func(c *StorageConfig) { c.Deployment = "" },
		"bad account":           func(c *StorageConfig) { c.AccountID = "1234" },
		"bad IAM region":        func(c *StorageConfig) { c.IAMRegion = "" },
		"no regions":            func(c *StorageConfig) { c.Regions = nil },
		"empty prefix":          func(c *StorageConfig) { c.BucketPrefix = "" },
		"long prefix":           func(c *StorageConfig) { c.BucketPrefix = strings.Repeat("a", 25) },
		"dotted prefix":         func(c *StorageConfig) { c.BucketPrefix = "carlos.fleet-" },
		"reserved prefix":       func(c *StorageConfig) { c.BucketPrefix = "xn--fleet" },
		"root path":             func(c *StorageConfig) { c.UserPath = "/" },
		"unterminated path":     func(c *StorageConfig) { c.UserPath = "/carlos-managed-fleet" },
		"app-store path":        func(c *StorageConfig) { c.UserPath = "/carlos-store/" },
		"inside app-store path": func(c *StorageConfig) { c.UserPath = "/carlos-store/fleets/" },
		"empty boundary":        func(c *StorageConfig) { c.BoundaryARN = "" },
		"foreign boundary":      func(c *StorageConfig) { c.BoundaryARN = "arn:aws:iam::" + foreignAcct + ":policy/b" },
		"AWS-managed boundary":  func(c *StorageConfig) { c.BoundaryARN = "arn:aws:iam::aws:policy/AdministratorAccess" },
		"missing region client": func(c *StorageConfig) { c.Regions = append(c.Regions, "ap-south-1") },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := testStorageConfig()
			mutate(&cfg)
			if _, err := newStorage(cfg, clients, fi); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	if _, err := newStorage(testStorageConfig(), clients, nil); err == nil {
		t.Fatal("accepted no IAM client")
	}
	if _, err := NewStorage(context.Background(), StorageConfig{Deployment: testDeployment, AccountID: testAccount}); err == nil {
		t.Fatal("loaded an invalid configuration")
	}
}

// TestAWSFleetTransport is the serialization witness: real SDK clients
// loaded through rootaws, every byte through a mock transport, metadata off
// in process. It checks the us-east-1 create follows a NoSuchBucket read,
// is sent once and carries Tags and no location,
// ExpectedBucketOwner reaches the wire, and CreateAccessKey is sent once.
func TestAWSFleetTransport(t *testing.T) {
	none := filepath.Join(t.TempDir(), "none")
	for k, v := range map[string]string{"AWS_EC2_METADATA_DISABLED": "false", "AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "", "AWS_ACCESS_KEY_ID": "", "AWS_SECRET_ACCESS_KEY": "",
		"AWS_SESSION_TOKEN": "", "AWS_CONFIG_FILE": none, "AWS_SHARED_CREDENTIALS_FILE": none, "AWS_REGION": otherRegion, "AWS_DEFAULT_REGION": otherRegion} {
		t.Setenv(k, v)
	}
	bucket, user := testNames(t, testFleet)
	policy, err := fleetDataPolicy("arn:aws:s3:::" + bucket)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	counts := map[string]int{}
	var createBody string
	created := false
	ok := func(body string) *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/xml"}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	iamOK := func(action, result string) *http.Response {
		return ok(`<` + action + `Response xmlns="https://iam.amazonaws.com/doc/2010-05-08/"><` + action + `Result>` + result + `</` + action + `Result><ResponseMetadata><RequestId>r</RequestId></ResponseMetadata></` + action + `Response>`)
	}
	userXML := `<User><UserName>` + user + `</UserName><Path>` + testUserPath + `</Path><Arn>arn:aws:iam::` + testAccount + `:user` + testUserPath + user + `</Arn>` +
		`<UserId>AIDAEXAMPLE</UserId><CreateDate>2026-11-08T12:00:00Z</CreateDate><PermissionsBoundary><PermissionsBoundaryType>PermissionsBoundaryPolicy</PermissionsBoundaryType>` +
		`<PermissionsBoundaryArn>` + testBoundary + `</PermissionsBoundaryArn></PermissionsBoundary></User>`
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDTEST/") {
			t.Errorf("signed with %q", r.Header.Get("Authorization"))
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Host == bucket+".s3.us-east-1.amazonaws.com":
			q := r.URL.Query()
			op := r.Method + " " + r.URL.RawQuery
			if r.Method != http.MethodPut || r.URL.RawQuery != "" {
				if r.Header.Get("X-Amz-Expected-Bucket-Owner") != testAccount {
					t.Errorf("%s without the expected owner", op)
				}
			}
			counts[op]++
			switch {
			case r.Method == http.MethodPut && r.URL.RawQuery == "":
				createBody = string(body)
				created = true
				return ok(""), nil
			case q.Has("location") && !created:
				return s3XMLError(404, "NoSuchBucket"), nil
			case q.Has("location"):
				return ok(`<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></LocationConstraint>`), nil
			case q.Has("tagging"):
				return ok(`<Tagging><TagSet><Tag><Key>carlos:deployment</Key><Value>` + testDeployment + `</Value></Tag><Tag><Key>carlos:fleet</Key><Value>` + testFleet + `</Value></Tag></TagSet></Tagging>`), nil
			case q.Has("versioning"):
				return ok(`<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`), nil
			case q.Has("encryption"):
				return ok(`<ServerSideEncryptionConfiguration><Rule><ApplyServerSideEncryptionByDefault><SSEAlgorithm>AES256</SSEAlgorithm></ApplyServerSideEncryptionByDefault></Rule></ServerSideEncryptionConfiguration>`), nil
			case q.Has("publicAccessBlock"):
				return ok(`<PublicAccessBlockConfiguration><BlockPublicAcls>true</BlockPublicAcls><IgnorePublicAcls>true</IgnorePublicAcls><BlockPublicPolicy>true</BlockPublicPolicy><RestrictPublicBuckets>true</RestrictPublicBuckets></PublicAccessBlockConfiguration>`), nil
			case q.Has("lifecycle"):
				return ok(`<LifecycleConfiguration><Rule><ID>` + lifecycleRuleID + `</ID><Filter></Filter><Status>Enabled</Status><NoncurrentVersionExpiration><NoncurrentDays>7</NoncurrentDays></NoncurrentVersionExpiration>` +
					`<AbortIncompleteMultipartUpload><DaysAfterInitiation>7</DaysAfterInitiation></AbortIncompleteMultipartUpload></Rule></LifecycleConfiguration>`), nil
			}
		case r.URL.Host == "iam.amazonaws.com":
			form, err := url.ParseQuery(string(body))
			if err != nil {
				t.Fatal(err)
			}
			action := form.Get("Action")
			counts[action]++
			switch action {
			case "CreateUser":
				return iamOK(action, userXML), nil
			case "GetUser":
				return iamOK(action, userXML), nil
			case "ListAttachedUserPolicies":
				return iamOK(action, `<AttachedPolicies/><IsTruncated>false</IsTruncated>`), nil
			case "ListGroupsForUser":
				return iamOK(action, `<Groups/><IsTruncated>false</IsTruncated>`), nil
			case "ListUserPolicies":
				return iamOK(action, `<PolicyNames><member>`+fleetPolicyName+`</member></PolicyNames><IsTruncated>false</IsTruncated>`), nil
			case "GetUserPolicy":
				return iamOK(action, `<UserName>`+user+`</UserName><PolicyName>`+fleetPolicyName+`</PolicyName><PolicyDocument>`+url.PathEscape(policy)+`</PolicyDocument>`), nil
			case "ListAccessKeys":
				return iamOK(action, `<AccessKeyMetadata/><IsTruncated>false</IsTruncated>`), nil
			case "CreateAccessKey":
				return &http.Response{StatusCode: 503, Header: http.Header{"Content-Type": []string{"text/xml"}}, Body: io.NopCloser(strings.NewReader(
					`<ErrorResponse><Error><Type>Receiver</Type><Code>ServiceFailure</Code><Message>` + secretText + `</Message></Error><RequestId>r</RequestId></ErrorResponse>`))}, nil
			}
		}
		t.Errorf("unexpected %s %s", r.Method, r.URL)
		return nil, errors.New("blocked")
	})
	cfg := testStorageConfig()
	cfg.Regions = []string{"us-east-1"}
	s, err := NewStorageWith(context.Background(), cfg, transport)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.EnsureFleetStorage(context.Background(), testFleet, "us-east-1")
	if err != nil || got.Bucket != bucket {
		t.Fatalf("%+v %v", got, err)
	}
	if counts["PUT "] != 1 || counts["GET location="] != 2 {
		t.Errorf("create sent %d times after %d location reads; want one create between two reads", counts["PUT "], counts["GET location="])
	}
	if strings.Contains(createBody, "LocationConstraint") || !strings.Contains(createBody, "<Key>carlos:deployment</Key><Value>"+testDeployment+"</Value>") ||
		!strings.Contains(createBody, "<Key>carlos:fleet</Key><Value>"+testFleet+"</Value>") {
		t.Errorf("us-east-1 create body %s", createBody)
	}
	_, err = s.RotateFleetCredentials(context.Background(), testFleet, "", nil)
	ambiguous(t, err)
	if counts["CreateAccessKey"] != 1 {
		t.Fatalf("CreateAccessKey sent %d times", counts["CreateAccessKey"])
	}
	for op, n := range counts {
		if strings.HasPrefix(op, "PUT ") && op != "PUT " {
			t.Errorf("rewrote a setting already in place: %s x%d", op, n)
		}
	}
}
