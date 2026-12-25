package objstore

import (
	"encoding/json"
	"path"
	"strings"
	"testing"
	"time"
)

// A small IAM evaluator, enough to judge the documents this package writes
// against the requests a write credential could make (spec §11). It knows
// Allow and Deny, Action and NotAction, Resource and NotResource with IAM's
// * and ? wildcards, and the condition operators these documents use:
// StringEquals, ForAnyValue:StringEquals, Null and DateLessThan. A request
// is allowed when no layer denies it and every identity layer allows it, or
// when a resource policy naming the session allows it (AWS: a resource
// policy naming a federated session can grant beyond the session policy).

type iamRequest struct {
	action   string
	resource string
	// keys is the request context: condition key to values. A key absent
	// from the map is absent from the request.
	keys map[string][]string
}

type iamStatement struct {
	Effect      string                    `json:"Effect"`
	Action      any                       `json:"Action"`
	NotAction   any                       `json:"NotAction"`
	Resource    any                       `json:"Resource"`
	NotResource any                       `json:"NotResource"`
	Condition   map[string]map[string]any `json:"Condition"`
}

type iamDoc struct {
	Statement []iamStatement `json:"Statement"`
}

func parseIAM(t *testing.T, doc string) iamDoc {
	t.Helper()
	var d iamDoc
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatalf("parse policy: %v\n%s", err, doc)
	}
	return d
}

func iamList(v any) []string {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return []string{x}
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = e.(string)
		}
		return out
	case []string:
		return x
	}
	panic("iam: unexpected value")
}

// iamMatch is IAM's wildcard match: * any run, ? one character. Action
// names are case-insensitive.
func iamMatch(pattern, s string, fold bool) bool {
	if fold {
		pattern, s = strings.ToLower(pattern), strings.ToLower(s)
	}
	ok, err := path.Match(strings.ReplaceAll(pattern, "/", "\x00"), strings.ReplaceAll(s, "/", "\x00"))
	return err == nil && ok
}

func anyMatch(patterns []string, s string, fold bool) bool {
	for _, p := range patterns {
		if iamMatch(p, s, fold) {
			return true
		}
	}
	return false
}

func (st iamStatement) applies(t *testing.T, r iamRequest) bool {
	if st.Action != nil && !anyMatch(iamList(st.Action), r.action, true) {
		return false
	}
	if st.NotAction != nil && anyMatch(iamList(st.NotAction), r.action, true) {
		return false
	}
	if st.Resource != nil && !anyMatch(iamList(st.Resource), r.resource, false) {
		return false
	}
	if st.NotResource != nil && anyMatch(iamList(st.NotResource), r.resource, false) {
		return false
	}
	for op, kv := range st.Condition {
		for key, want := range kv {
			got, present := r.keys[key]
			wants := iamList(want)
			switch op {
			case "StringEquals":
				if !present || !anyMatch(wants, got[0], false) {
					return false
				}
			case "ForAnyValue:StringEquals":
				hit := false
				for _, g := range got {
					for _, w := range wants {
						hit = hit || g == w
					}
				}
				if !hit {
					return false
				}
			case "Null":
				if (wants[0] == "true") == present {
					return false
				}
			case "DateLessThan":
				if !present {
					return false
				}
				g, err1 := time.Parse(time.RFC3339, got[0])
				w, err2 := time.Parse(time.RFC3339, wants[0])
				if err1 != nil || err2 != nil {
					t.Fatalf("DateLessThan on %q, %q", got[0], wants[0])
				}
				if !g.Before(w) {
					return false
				}
			default:
				t.Fatalf("evaluator does not know condition operator %s", op)
			}
		}
	}
	return true
}

func (d iamDoc) decide(t *testing.T, r iamRequest) (allow, deny bool) {
	for _, st := range d.Statement {
		if !st.applies(t, r) {
			continue
		}
		switch st.Effect {
		case "Allow":
			allow = true
		case "Deny":
			deny = true
		}
	}
	return
}

// evalIAM: identity layers must all allow; any layer's Deny wins; a
// resource policy may allow on its own.
func evalIAM(t *testing.T, r iamRequest, identity []iamDoc, resource *iamDoc) bool {
	all := true
	for _, d := range identity {
		allow, deny := d.decide(t, r)
		if deny {
			return false
		}
		all = all && allow
	}
	if resource != nil {
		allow, deny := resource.decide(t, r)
		if deny {
			return false
		}
		if allow {
			return true
		}
	}
	return all
}

// testStoreBoundary is region-host's store user boundary with
// store_write_credentials on, transcribed for this test. The tofu test
// (store_write_credentials.tftest.hcl) pins the module's own rendering.
func testStoreBoundary() string {
	return `{"Version":"2012-10-17","Statement":[
	{"Effect":"Allow","Action":["s3:ListBucket","s3:GetBucketLocation"],"Resource":"arn:aws:s3:::carlos-store-*"},
	{"Effect":"Allow","Action":["s3:GetObject","s3:PutObject","s3:DeleteObject","s3:AbortMultipartUpload","s3:ListMultipartUploadParts"],"Resource":"arn:aws:s3:::carlos-store-*/*"},
	{"Effect":"Allow","Action":["sts:GetFederationToken"],"Resource":"arn:aws:sts::123456789012:federated-user/carlos-write-*"}]}`
}

const (
	evalBucket = "carlos-store-bab-titogo"
	evalPrefix = "recordings/"
)

var evalScope = WriteScope{Bucket: evalBucket, Prefix: evalPrefix}

// sessionLayers is what a write credential's request is judged against on
// AWS: the boundary, the writer's policy, AWS's rendering of the scope.
func sessionLayers(t *testing.T, mode DenyMode, wc *WriteCredentials) []iamDoc {
	return layersWith(t, mode, wc, awsWriteSessionPolicy(evalScope))
}

func layersWith(t *testing.T, mode DenyMode, wc *WriteCredentials, session string) []iamDoc {
	return []iamDoc{
		parseIAM(t, testStoreBoundary()),
		parseIAM(t, writerPolicyJSON("arn:aws:s3:::"+evalBucket, mode, wc)),
		parseIAM(t, session),
	}
}

func obj(bucket, key string) string { return "arn:aws:s3:::" + bucket + "/" + key }

func TestWriteCredentialScopeEvaluation(t *testing.T) {
	issued := map[string][]string{"aws:TokenIssueTime": {"2026-11-25T10:00:00Z"}}
	withKeys := func(extra map[string][]string) map[string][]string {
		m := map[string][]string{"aws:TokenIssueTime": issued["aws:TokenIssueTime"]}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	allowed := []iamRequest{
		{"s3:PutObject", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:PutObject", obj(evalBucket, "recordings/2026/a.mp4"), issued},
		{"s3:AbortMultipartUpload", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:ListMultipartUploadParts", obj(evalBucket, "recordings/a.mp4"), issued},
	}
	denied := []iamRequest{
		// read, list, delete
		{"s3:GetObject", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:GetObject", obj(evalBucket, "private/secret.txt"), issued},
		{"s3:GetObjectVersion", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:ListBucket", "arn:aws:s3:::" + evalBucket, issued},
		{"s3:ListBucketMultipartUploads", "arn:aws:s3:::" + evalBucket, issued},
		{"s3:DeleteObject", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:DeleteObjectVersion", obj(evalBucket, "recordings/a.mp4"), issued},
		// tags and ACLs
		{"s3:PutObjectTagging", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:GetObjectTagging", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:PutObjectAcl", obj(evalBucket, "recordings/a.mp4"), issued},
		{"s3:PutObject", obj(evalBucket, "recordings/a.mp4"), withKeys(map[string][]string{"s3:RequestObjectTagKeys": {"colour"}})},
		{"s3:PutObject", obj(evalBucket, "recordings/a.mp4"), withKeys(map[string][]string{"s3:RequestObjectTagKeys": {TagVerdict}})},
		{"s3:PutObjectRetention", obj(evalBucket, "recordings/a.mp4"), issued},
		// bucket calls
		{"s3:PutBucketPolicy", "arn:aws:s3:::" + evalBucket, issued},
		{"s3:PutBucketCORS", "arn:aws:s3:::" + evalBucket, issued},
		{"s3:DeleteBucket", "arn:aws:s3:::" + evalBucket, issued},
		{"s3:GetBucketLocation", "arn:aws:s3:::" + evalBucket, issued},
		// outside the prefix
		{"s3:PutObject", obj(evalBucket, "other/a.mp4"), issued},
		{"s3:PutObject", obj(evalBucket, "recordings-private/a.mp4"), issued},
		{"s3:PutObject", obj(evalBucket, "recordings"), issued},
		{"s3:PutObject", obj(evalBucket, "derived/a/b.mp4"), issued},
		{"s3:AbortMultipartUpload", obj(evalBucket, "other/a.mp4"), issued},
		// another store, the deployment's buckets
		{"s3:PutObject", obj("carlos-store-bab-other", "recordings/a.mp4"), issued},
		{"s3:PutObject", obj("carlos-store-zzz-titogo", "recordings/a.mp4"), issued},
		{"s3:PutObject", obj("carlos-dev-640012953448", "recordings/a.mp4"), issued},
		{"s3:PutObject", obj("carlos-data-ie-640012953448", "recordings/a.mp4"), issued},
		// no STS or IAM from the session
		{"sts:GetFederationToken", "arn:aws:sts::123456789012:federated-user/carlos-write-x", issued},
		{"iam:CreateAccessKey", "arn:aws:iam::123456789012:user/carlos-store/carlos-w-bab-titogo", issued},
	}
	layers := sessionLayers(t, DenyNone, &WriteCredentials{})
	for _, r := range allowed {
		if !evalIAM(t, r, layers, nil) {
			t.Errorf("write credential refused %s on %s", r.action, r.resource)
		}
	}
	for _, r := range denied {
		if evalIAM(t, r, layers, nil) {
			t.Errorf("write credential allowed %s on %s (%v)", r.action, r.resource, r.keys)
		}
	}

	// A resource policy naming the session and granting everything cannot
	// widen it: the session policy's explicit Denies win (astra 1.6). That
	// includes the object actions phase 1's action families left open
	// (Astra code round 3) and the three it left to absence: AWS's
	// rendering denies everything but the writes by NotAction.
	// TestAWSWriteScopeAgainstEverySDKAction does the same for every
	// action the pinned SDK names.
	rp := parseIAM(t, `{"Statement":[{"Effect":"Allow","Action":"s3:*","Resource":["arn:aws:s3:::`+evalBucket+`","arn:aws:s3:::`+evalBucket+`/*"]}]}`)
	for _, r := range append(denied,
		iamRequest{"s3:ObjectOwnerOverrideToBucketOwner", obj(evalBucket, "recordings/a.mp4"), issued},
		iamRequest{"s3:InitiateReplication", obj(evalBucket, "recordings/a.mp4"), issued},
		iamRequest{"s3:PutObjectAnnotation", obj(evalBucket, "recordings/a.mp4"), issued},
		iamRequest{"s3:ListObjectAnnotations", obj(evalBucket, "recordings/a.mp4"), issued},
		iamRequest{"s3:UpdateObjectEncryption", obj(evalBucket, "recordings/a.mp4"), issued},
	) {
		if evalIAM(t, r, layers, &rp) {
			t.Errorf("a resource policy widened the write credential to %s on %s", r.action, r.resource)
		}
		if evalIAM(t, r, layers, nil) {
			t.Errorf("write credential allowed %s on %s", r.action, r.resource)
		}
	}

	// Past the storage grace, the writer refuses uploads too.
	for _, r := range allowed {
		if r.action == "s3:PutObject" && evalIAM(t, r, sessionLayers(t, DenyWrites, &WriteCredentials{}), nil) {
			t.Errorf("write credential uploaded %s past the storage grace", r.resource)
		}
	}

	// Revoked: a session issued before the instant is refused everything,
	// one issued after it keeps its scope.
	rb := time.Date(2026, 11, 25, 11, 0, 0, 0, time.UTC)
	revoked := sessionLayers(t, DenyNone, &WriteCredentials{RevokedBefore: &rb})
	put := iamRequest{"s3:PutObject", obj(evalBucket, "recordings/a.mp4"), issued}
	if evalIAM(t, put, revoked, nil) {
		t.Error("a session issued before the revocation still uploads")
	}
	put.keys = map[string][]string{"aws:TokenIssueTime": {"2026-11-25T11:00:01Z"}}
	if !evalIAM(t, put, revoked, nil) {
		t.Error("a session issued after the revocation was refused")
	}
}

// Who may call GetFederationToken with long-term keys: the writer, for
// session names under carlos-write-; never the app's own key (the store
// user), which is what keeps every session in the console's hands.
func TestOnlyTheWriterMintsSessions(t *testing.T) {
	boundary := parseIAM(t, testStoreBoundary())
	writer := parseIAM(t, writerPolicyJSON("arn:aws:s3:::"+evalBucket, DenyNone, &WriteCredentials{}))
	store := parseIAM(t, storePolicyJSON("arn:aws:s3:::"+evalBucket, &DenyTag{Key: TagVerdict, Value: "infected"}, DenyWrites))
	ours := iamRequest{action: "sts:GetFederationToken", resource: "arn:aws:sts::123456789012:federated-user/carlos-write-0123456789abcdef"}
	other := iamRequest{action: "sts:GetFederationToken", resource: "arn:aws:sts::123456789012:federated-user/someone"}
	if !evalIAM(t, ours, []iamDoc{boundary, writer}, nil) {
		t.Error("the writer cannot mint a carlos-write- session")
	}
	if evalIAM(t, other, []iamDoc{boundary, writer}, nil) {
		t.Error("the writer can mint a session under another name")
	}
	if evalIAM(t, ours, []iamDoc{boundary, store}, nil) {
		t.Error("the app's own key can mint a federation session")
	}
	// The writer's long-term key, were it ever to leak, still reads nothing.
	if evalIAM(t, iamRequest{action: "s3:GetObject", resource: obj(evalBucket, "recordings/a.mp4")}, []iamDoc{boundary, writer}, nil) {
		t.Error("the writer itself can read the store")
	}
}
