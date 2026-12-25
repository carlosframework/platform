package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// writeDenyOf finds the unconditional PutObject deny (plans 4b), not the
// conditional anti-forgery one.
func writeDenyOf(t *testing.T, doc string) *policyStatement {
	t.Helper()
	var parsed policyDocument
	if err := json.Unmarshal([]byte(doc), &parsed); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, doc)
	}
	for i, st := range parsed.Statement {
		if st.Effect == "Deny" && len(st.Action) == 1 && st.Action[0] == "s3:PutObject" && st.Condition == nil {
			return &parsed.Statement[i]
		}
	}
	return nil
}

func TestStorePolicyDeniesWritesOnly(t *testing.T) {
	doc := storePolicyJSON("arn:aws:s3:::b", &DenyTag{Key: TagVerdict, Value: string(VerdictInfected)}, DenyWrites)
	if d := writeDenyOf(t, doc); d == nil || d.Resource != "arn:aws:s3:::b/*" {
		t.Fatalf("no unconditional PutObject deny on the bucket's objects:\n%s", doc)
	}
	for _, want := range []string{"s3:ListBucket", "s3:GetObject", "s3:DeleteObject", "s3:GetObjectTagging",
		"s3:PutObjectTagging", "s3:RequestObjectTagKeys", "s3:ExistingObjectTag"} {
		if !strings.Contains(doc, want) {
			t.Errorf("policy lost %s:\n%s", want, doc)
		}
	}
	var parsed policyDocument
	json.Unmarshal([]byte(doc), &parsed)
	if len(parsed.Statement) != 8 {
		t.Fatalf("want the seven statements of a scanning store plus the write deny, got %d:\n%s", len(parsed.Statement), doc)
	}
}

func TestStorePolicyUnchangedWithoutDeny(t *testing.T) {
	for _, deny := range []*DenyTag{nil, {Key: TagVerdict, Value: string(VerdictInfected)}} {
		doc := storePolicyJSON("arn:aws:s3:::b", deny, DenyNone)
		if writeDenyOf(t, doc) != nil {
			t.Fatalf("write deny without being asked:\n%s", doc)
		}
	}
}

func TestGrantWritesTheWriteDeny(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	p := NewMemProvisioner("eu-west-1")
	rotateFixture(t, s, pub, p)
	user := UserName("bab", "titogo")
	if _, err := SetWritesDenied(ctx, s, "bab", "titogo", "", &WritesDenied{Reason: "plan storage", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if _, err := Grant(ctx, s, p, testDeployment(), storeTestSealer(pub, "bab", "titogo"), "bab", "titogo", "op@example.com", GrantSourceOperator, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if writeDenyOf(t, p.PolicyFor(user)) == nil {
		t.Fatalf("re-granting a store with WritesDenied wrote no write deny:\n%s", p.PolicyFor(user))
	}
	if _, err := SetWritesDenied(ctx, s, "bab", "titogo", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Grant(ctx, s, p, testDeployment(), storeTestSealer(pub, "bab", "titogo"), "bab", "titogo", "op@example.com", GrantSourceOperator, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if writeDenyOf(t, p.PolicyFor(user)) != nil {
		t.Fatalf("cleared WritesDenied left the write deny:\n%s", p.PolicyFor(user))
	}
}

func TestSetWritesDeniedRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	p := NewMemProvisioner("eu-west-1")
	rotateFixture(t, s, pub, p)
	at := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	rec, err := SetWritesDenied(ctx, s, "bab", "titogo", "", &WritesDenied{Reason: "r", At: at})
	if err != nil || rec.WritesDenied == nil {
		t.Fatalf("set = %+v, %v", rec, err)
	}
	got, _, _ := Get(ctx, s, "bab", "titogo")
	if got.WritesDenied == nil || got.WritesDenied.Reason != "r" || !got.WritesDenied.At.Equal(at) || got.Provisioned == nil {
		t.Fatalf("stored = %+v", got)
	}
	if _, err := SetWritesDenied(ctx, s, "bab", "titogo", "", nil); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := Get(ctx, s, "bab", "titogo"); got.WritesDenied != nil {
		t.Fatal("nil did not clear")
	}
	if _, err := SetWritesDenied(ctx, s, "bab", "nostore", "", nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing record = %v, want os.ErrNotExist", err)
	}
}
