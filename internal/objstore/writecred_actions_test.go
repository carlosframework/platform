package objstore

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// sdkS3Actions is every S3 action the pinned AWS SDK knows (go.mod's
// github.com/aws/aws-sdk-go-v2/service/s3), from two sources, so neither a
// hand-picked list nor the gap between an operation's name and its IAM
// action can hide one:
//
//   - s3:<Operation> for every operation method of the SDK's S3 client;
//   - every s3:<Name> the SDK's operation docs name (api_op_*.go), which
//     is where an IAM action whose name is not an operation's appears
//     (s3:ListBucket for ListObjectsV2, s3:GetObjectVersion,
//     s3:BypassGovernanceRetention, and so on).
//
// Some operation names are not IAM actions (CreateMultipartUpload and
// UploadPart are authorised as s3:PutObject, HeadObject as s3:GetObject).
// They are judged as names like any other: the property is that every name
// but the three writes is denied, so an extra name can only make the test
// stricter.
func sdkS3Actions(t *testing.T) []string {
	t.Helper()
	set := map[string]bool{}
	ctxType := reflect.TypeOf((*context.Context)(nil)).Elem()
	client := reflect.TypeOf(&awss3.Client{})
	ops := 0
	for i := 0; i < client.NumMethod(); i++ {
		m := client.Method(i)
		// func(*Client, context.Context, *XInput, ...func(*Options)) (*XOutput, error)
		if m.Type.NumIn() == 4 && m.Type.In(1) == ctxType && m.Type.IsVariadic() && m.Type.NumOut() == 2 {
			set["s3:"+m.Name] = true
			ops++
		}
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}} {{.Version}}", "github.com/aws/aws-sdk-go-v2/service/s3").Output()
	if err != nil {
		t.Fatalf("locate the pinned S3 SDK: %v", err)
	}
	dir, version, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	files, err := filepath.Glob(filepath.Join(dir, "api_op_*.go"))
	if err != nil || len(files) < 50 {
		t.Fatalf("the S3 SDK at %s has %d operation files: %v", dir, len(files), err)
	}
	named := regexp.MustCompile(`\bs3:[A-Z][A-Za-z0-9]*\b`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range named.FindAll(b, -1) {
			set[string(a)] = true
		}
	}
	var all []string
	for a := range set {
		all = append(all, a)
	}
	sort.Strings(all)
	// The SDK is the one go.mod pins; these are what round 3 found, and
	// must be in any list worth the name.
	for _, must := range []string{"s3:PutObject", "s3:GetObject", "s3:ListBucket", "s3:PutObjectAnnotation", "s3:ListObjectAnnotations", "s3:UpdateObjectEncryption"} {
		if !set[must] {
			t.Fatalf("the S3 SDK %s does not name %s; the action list is not the SDK's", version, must)
		}
	}
	if ops < 100 {
		t.Fatalf("the S3 SDK %s client has %d operations; reflection is not seeing them", version, ops)
	}
	t.Logf("S3 SDK %s: %d operations, %d action names", version, ops, len(all))
	return all
}

// AWS's rendering against every S3 action the pinned SDK knows, and a few
// it does not yet: under a resource policy that grants the session
// everything directly (the case a named Deny does not survive, Astra code
// round 3), and under the identity layers alone, the only things a write
// credential can do are the three writes on objects under its prefix,
// with no tags. NotAction is what makes the future names fail closed.
func TestAWSWriteScopeAgainstEverySDKAction(t *testing.T) {
	layers := sessionLayers(t, DenyNone, &WriteCredentials{})
	direct := parseIAM(t, `{"Statement":[{"Effect":"Allow","Action":"*","Resource":"*"}]}`)
	issued := map[string][]string{"aws:TokenIssueTime": {"2026-11-25T10:00:00Z"}}
	tagged := map[string][]string{"aws:TokenIssueTime": {"2026-11-25T10:00:00Z"}, "s3:RequestObjectTagKeys": {"colour"}}
	writes := map[string]bool{}
	for _, a := range writeActions {
		writes[strings.ToLower(a)] = true
	}
	inPrefix := []string{obj(evalBucket, "recordings/a.mp4"), obj(evalBucket, "recordings/2026/11/a.mp4")}
	outside := []string{
		obj(evalBucket, "private/a.mp4"), obj(evalBucket, "recordings-private/a.mp4"), obj(evalBucket, "recordings"),
		"arn:aws:s3:::" + evalBucket, obj("carlos-store-bab-other", "recordings/a.mp4"), "arn:aws:s3:::*", "*",
	}
	actions := append(sdkS3Actions(t),
		// Not in this SDK: an action S3 adds later must be denied too.
		"s3:PutObjectFutureThing", "s3:GetObjectFutureThing", "s3:ListObjectFutureThings", "s3:FutureAction",
		// Action names are case-insensitive.
		"S3:GETOBJECT", "s3:putobjectannotation",
	)
	checked := 0
	for _, a := range actions {
		for _, rp := range []*iamDoc{&direct, nil} {
			for _, res := range inPrefix {
				want := writes[strings.ToLower(a)]
				if got := evalIAM(t, iamRequest{a, res, issued}, layers, rp); got != want {
					t.Errorf("%s on %s (direct grant %v): allowed %v, want %v", a, res, rp != nil, got, want)
				}
				if a == "s3:PutObject" && evalIAM(t, iamRequest{a, res, tagged}, layers, rp) {
					t.Errorf("a tagged upload on %s was allowed (direct grant %v)", res, rp != nil)
				}
				checked++
			}
			for _, res := range outside {
				if evalIAM(t, iamRequest{a, res, issued}, layers, rp) {
					t.Errorf("%s on %s (direct grant %v) was allowed", a, res, rp != nil)
				}
				checked++
			}
		}
	}
	t.Logf("%d requests judged", checked)
}

// The evaluator's NotAction is IAM's: a statement with NotAction applies to
// every action that matches none of its patterns, case-insensitively and
// with wildcards, including actions of other services and names no list has
// seen; and it never applies to a listed one. The test above rests on it.
func TestEvaluatorNotActionSemantics(t *testing.T) {
	deny := parseIAM(t, `{"Statement":[{"Effect":"Deny","NotAction":["s3:PutObject","s3:Abort*"],"Resource":"*"}]}`)
	for action, applies := range map[string]bool{
		"s3:PutObject":             false,
		"S3:PUTOBJECT":             false,
		"s3:AbortMultipartUpload":  false,
		"s3:abortanything":         false,
		"s3:PutObjectAcl":          true,
		"s3:PutObjectAnnotation":   true,
		"s3:GetObject":             true,
		"s3:SomeActionNotYetNamed": true,
		"iam:CreateAccessKey":      true,
		"sts:GetFederationToken":   true,
		"kms:Decrypt":              true,
	} {
		_, denied := deny.decide(t, iamRequest{action, obj(evalBucket, "recordings/a.mp4"), nil})
		if denied != applies {
			t.Errorf("Deny NotAction [s3:PutObject s3:Abort*] on %s: applies %v, want %v", action, denied, applies)
		}
	}
	// NotAction with a resource applies only on that resource.
	scoped := parseIAM(t, `{"Statement":[{"Effect":"Deny","NotAction":"s3:PutObject","Resource":"arn:aws:s3:::b/*"}]}`)
	if _, d := scoped.decide(t, iamRequest{"s3:GetObject", "arn:aws:s3:::other/k", nil}); d {
		t.Error("a NotAction statement applied outside its Resource")
	}
	if _, d := scoped.decide(t, iamRequest{"s3:GetObject", "arn:aws:s3:::b/k", nil}); !d {
		t.Error("a NotAction statement did not apply inside its Resource")
	}
	// An Allow with NotAction grants everything it does not list.
	allow := parseIAM(t, `{"Statement":[{"Effect":"Allow","NotAction":"s3:DeleteObject","Resource":"*"}]}`)
	if a, _ := allow.decide(t, iamRequest{"s3:GetObject", "x", nil}); !a {
		t.Error("Allow NotAction did not grant an unlisted action")
	}
	if a, _ := allow.decide(t, iamRequest{"s3:DeleteObject", "x", nil}); a {
		t.Error("Allow NotAction granted a listed action")
	}
}

// MinIO's rendering, judged by the same evaluator under the identity layers
// it is meant for: the writes under the prefix, and none of the requests
// TestWriteCredentialScopeEvaluation refuses on AWS that MinIO has an action
// for. Under a direct grant it would leave AWS-only actions open, which is
// why AWS never gets it (minioObjectDenies); the MinIO contract runs it on
// a real MinIO, which has no such actions.
func TestMinioWriteScopeEvaluation(t *testing.T) {
	layers := layersWith(t, DenyNone, &WriteCredentials{}, minioWriteSessionPolicy(evalScope))
	issued := map[string][]string{"aws:TokenIssueTime": {"2026-11-25T10:00:00Z"}}
	for _, a := range writeActions {
		if !evalIAM(t, iamRequest{a, obj(evalBucket, "recordings/a.mp4"), issued}, layers, nil) {
			t.Errorf("MinIO rendering refused %s under the prefix", a)
		}
	}
	for _, r := range []iamRequest{
		{"s3:GetObject", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:ListBucket", "arn:aws:s3:::" + evalBucket, issued},
		{"s3:DeleteObject", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:PutObjectTagging", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:PutObjectRetention", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:PutObject", obj(evalBucket, "other/a.mp4"), issued},
		{"s3:PutObject", obj("carlos-store-bab-other", "recordings/a.mp4"), issued},
		{"s3:PutObject", obj(evalBucket, "recordings/a.mp4"), map[string][]string{"s3:RequestObjectTagKeys": {"colour"}}},
	} {
		if evalIAM(t, r, layers, nil) {
			t.Errorf("MinIO rendering allowed %s on %s (%v)", r.action, r.resource, r.keys)
		}
	}
}
