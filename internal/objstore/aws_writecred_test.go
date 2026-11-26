package objstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
)

type stubSTS struct {
	calls []*sts.GetFederationTokenInput
	// answer is called per attempt; attempt counts from 0.
	answer func(attempt int, in *sts.GetFederationTokenInput) (*sts.GetFederationTokenOutput, error)
}

func (s *stubSTS) GetFederationToken(_ context.Context, in *sts.GetFederationTokenInput, _ ...func(*sts.Options)) (*sts.GetFederationTokenOutput, error) {
	s.calls = append(s.calls, in)
	return s.answer(len(s.calls)-1, in)
}

func federationOK(expires time.Time) func(int, *sts.GetFederationTokenInput) (*sts.GetFederationTokenOutput, error) {
	return func(int, *sts.GetFederationTokenInput) (*sts.GetFederationTokenOutput, error) {
		return &sts.GetFederationTokenOutput{Credentials: &ststypes.Credentials{
			AccessKeyId: aws.String("ASIAWRITE"), SecretAccessKey: aws.String("sessionsecret"),
			SessionToken: aws.String("token"), Expiration: aws.Time(expires),
		}}, nil
	}
}

// mintStub is an IAM stub for one writer: it lists keys, records creates and
// deletes, and hands the single-use key to the STS factory.
type mintStub struct {
	keys      []string
	created   []string
	deleted   []string
	signedAs  []string
	sleeps    []time.Duration
	createErr error
}

func (m *mintStub) provisioner(t *testing.T, st *stubSTS) *awsProvisioner {
	stub := &stubIAM{t: t,
		listAccessKeys: func(*iam.ListAccessKeysInput) (*iam.ListAccessKeysOutput, error) {
			out := &iam.ListAccessKeysOutput{}
			for _, k := range m.keys {
				out.AccessKeyMetadata = append(out.AccessKeyMetadata, iamtypes.AccessKeyMetadata{AccessKeyId: aws.String(k)})
			}
			return out, nil
		},
		createAccessKey: func(in *iam.CreateAccessKeyInput) (*iam.CreateAccessKeyOutput, error) {
			if m.createErr != nil {
				return nil, m.createErr
			}
			m.created = append(m.created, aws.ToString(in.UserName))
			return &iam.CreateAccessKeyOutput{AccessKey: &iamtypes.AccessKey{
				AccessKeyId: aws.String("AKIASINGLEUSE"), SecretAccessKey: aws.String("singleusesecret"),
			}}, nil
		},
		deleteAccessKey: func(in *iam.DeleteAccessKeyInput) (*iam.DeleteAccessKeyOutput, error) {
			m.deleted = append(m.deleted, aws.ToString(in.AccessKeyId))
			return &iam.DeleteAccessKeyOutput{}, nil
		},
	}
	return &awsProvisioner{iam: stub, region: "eu-west-1",
		newSTS: func(id, secret string) stsAPI { m.signedAs = append(m.signedAs, id+":"+secret); return st },
		sleepFn: func(_ context.Context, d time.Duration) error {
			m.sleeps = append(m.sleeps, d)
			return nil
		},
	}
}

// testScope is a scope the core would build.
var testScope = WriteScope{Bucket: "carlos-store-bab-titogo", Prefix: "recordings/"}

func TestAWSMintSession(t *testing.T) {
	expires := time.Date(2026, 11, 25, 14, 0, 0, 0, time.UTC)
	st := &stubSTS{answer: federationOK(expires)}
	m := &mintStub{keys: []string{"AKIASTRAY"}}
	p := m.provisioner(t, st)
	scope := WriteScope{Bucket: "carlos-store-bab-titogo", Prefix: "recordings/"}
	sess, err := p.MintSession(context.Background(), "carlos-w-bab-titogo", scope, 4*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if sess.AccessKeyID != "ASIAWRITE" || sess.SecretAccessKey != "sessionsecret" || sess.SessionToken != "token" ||
		!sess.Expires.Equal(expires) || !sess.Issued.Equal(expires.Add(-4*time.Hour)) {
		t.Fatalf("session = %+v", sess)
	}
	// The stray key is reaped first, the single-use key is made, used to
	// sign the STS call and deleted.
	if strings.Join(m.deleted, ",") != "AKIASTRAY,AKIASINGLEUSE" || len(m.created) != 1 || m.created[0] != "carlos-w-bab-titogo" {
		t.Fatalf("deleted %v, created %v", m.deleted, m.created)
	}
	if len(m.signedAs) != 1 || m.signedAs[0] != "AKIASINGLEUSE:singleusesecret" {
		t.Fatalf("STS signed as %v", m.signedAs)
	}
	in := st.calls[0]
	// The scope reaches STS as AWS's rendering: the NotAction one.
	if aws.ToString(in.Policy) != awsWriteSessionPolicy(scope) || !strings.Contains(aws.ToString(in.Policy), `"NotAction"`) || aws.ToInt32(in.DurationSeconds) != 4*3600 ||
		!strings.HasPrefix(aws.ToString(in.Name), FederatedNamePrefix) || len(aws.ToString(in.Name)) > 32 {
		t.Fatalf("GetFederationToken input = %+v", in)
	}
}

// A new key and a just-written policy take seconds to reach STS: the mint
// retries those two answers, and still deletes its key.
func TestAWSMintSessionRetriesPropagation(t *testing.T) {
	expires := time.Now().Add(time.Hour)
	ok := federationOK(expires)
	st := &stubSTS{answer: func(attempt int, in *sts.GetFederationTokenInput) (*sts.GetFederationTokenOutput, error) {
		switch attempt {
		case 0:
			return nil, &smithyAPIErrorStub{code: "InvalidClientTokenId", msg: "not yet"}
		case 1:
			return nil, &smithyAPIErrorStub{code: "AccessDenied", msg: "not yet"}
		}
		return ok(attempt, in)
	}}
	m := &mintStub{}
	if _, err := m.provisioner(t, st).MintSession(context.Background(), "carlos-w-bab-titogo", testScope, time.Hour); err != nil {
		t.Fatal(err)
	}
	if len(st.calls) != 3 || len(m.sleeps) != 2 || m.sleeps[0] != federationBackoff[0] {
		t.Fatalf("%d calls, sleeps %v", len(st.calls), m.sleeps)
	}
	if strings.Join(m.deleted, ",") != "AKIASINGLEUSE" {
		t.Fatalf("deleted %v", m.deleted)
	}
}

// Any other STS answer fails at once, the single-use key is still deleted,
// and neither secret is in the error.
func TestAWSMintSessionFailureDeletesKeyAndKeepsSecrets(t *testing.T) {
	st := &stubSTS{answer: func(int, *sts.GetFederationTokenInput) (*sts.GetFederationTokenOutput, error) {
		return nil, &smithyAPIErrorStub{code: "MalformedPolicyDocument", msg: "bad"}
	}}
	m := &mintStub{}
	_, err := m.provisioner(t, st).MintSession(context.Background(), "carlos-w-bab-titogo", testScope, time.Hour)
	if err == nil || len(st.calls) != 1 || len(m.sleeps) != 0 {
		t.Fatalf("err %v after %d calls", err, len(st.calls))
	}
	if strings.Join(m.deleted, ",") != "AKIASINGLEUSE" {
		t.Fatalf("deleted %v", m.deleted)
	}
	if strings.Contains(err.Error(), "singleusesecret") {
		t.Fatalf("error carries the key's secret: %v", err)
	}
	// Retries end after the schedule, still deleting the key.
	m2 := &mintStub{}
	st2 := &stubSTS{answer: func(int, *sts.GetFederationTokenInput) (*sts.GetFederationTokenOutput, error) {
		return nil, &smithyAPIErrorStub{code: "AccessDenied", msg: "never"}
	}}
	if _, err := m2.provisioner(t, st2).MintSession(context.Background(), "carlos-w-bab-titogo", testScope, time.Hour); err == nil {
		t.Fatal("a mint STS never accepted succeeded")
	}
	if len(st2.calls) != len(federationBackoff)+1 || strings.Join(m2.deleted, ",") != "AKIASINGLEUSE" {
		t.Fatalf("%d calls, deleted %v", len(st2.calls), m2.deleted)
	}
}

func TestAWSMintSessionRefusals(t *testing.T) {
	st := &stubSTS{answer: federationOK(time.Now())}
	m := &mintStub{}
	p := m.provisioner(t, st)
	p.endpoint = "https://s3.example.com"
	if _, err := p.MintSession(context.Background(), "carlos-w-bab-titogo", testScope, time.Hour); !errors.Is(err, ErrWriteCredentialsUnsupported) {
		t.Fatalf("mint behind an S3-compatible endpoint: %v", err)
	}
	p.endpoint = ""
	if _, err := p.MintSession(context.Background(), "carlos-w-bab-titogo", testScope, 48*time.Hour); !errors.Is(err, ErrBadWriteTTL) {
		t.Fatalf("mint for 48h: %v", err)
	}
	// A scope the core would not build is refused before any key or call.
	for _, bad := range []WriteScope{{Bucket: "", Prefix: "recordings/"}, {Bucket: "carlos-store-bab-titogo", Prefix: ""},
		{Bucket: "carlos-store-bab-titogo", Prefix: "rec*/"}, {Bucket: "carlos-store-*", Prefix: "recordings/"}} {
		if _, err := p.MintSession(context.Background(), "carlos-w-bab-titogo", bad, time.Hour); err == nil {
			t.Fatalf("mint for scope %+v succeeded", bad)
		}
	}
	if len(m.created) != 0 || len(st.calls) != 0 {
		t.Fatal("a refused mint made a key or called STS")
	}
}

func TestAWSEnsureWriter(t *testing.T) {
	var created *iam.CreateUserInput
	var put *iam.PutUserPolicyInput
	exists := false
	stub := &stubIAM{t: t,
		createUser: func(in *iam.CreateUserInput) (*iam.CreateUserOutput, error) {
			created = in
			if exists {
				return nil, &iamtypes.EntityAlreadyExistsException{Message: aws.String("exists")}
			}
			return &iam.CreateUserOutput{User: &iamtypes.User{Arn: aws.String("arn")}}, nil
		},
		putUserPolicy: func(in *iam.PutUserPolicyInput) (*iam.PutUserPolicyOutput, error) {
			put = in
			return &iam.PutUserPolicyOutput{}, nil
		},
	}
	p := &awsProvisioner{iam: stub, boundary: "arn:aws:iam::123456789012:policy/carlos-store-boundary"}
	for _, e := range []bool{false, true} {
		exists = e
		if err := p.EnsureWriter(context.Background(), "carlos-w-bab-titogo", UserPath, "{\"policy\":1}"); err != nil {
			t.Fatalf("exists=%v: %v", e, err)
		}
		if aws.ToString(created.PermissionsBoundary) != p.boundary || aws.ToString(created.Path) != UserPath {
			t.Fatalf("writer created as %+v", created)
		}
		if aws.ToString(put.UserName) != "carlos-w-bab-titogo" || aws.ToString(put.PolicyName) != policyName || aws.ToString(put.PolicyDocument) != "{\"policy\":1}" {
			t.Fatalf("writer policy put as %+v", put)
		}
	}
}
