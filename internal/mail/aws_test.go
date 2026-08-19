package mail

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	sesv2types "github.com/aws/aws-sdk-go-v2/service/sesv2/types"
)

// "Already exists" is a SUCCESS. Every walk re-runs after a half-failure,
// and a second EnsureIdentity that errors would make a crashed run
// unrepairable except by hand.
func TestAlreadyExistsIsRecognised(t *testing.T) {
	if !isAlreadyExists(&sesv2types.AlreadyExistsException{}) {
		t.Fatal("SES AlreadyExistsException not recognised")
	}
	if !isAlreadyExists(&iamtypes.EntityAlreadyExistsException{}) {
		t.Fatal("IAM EntityAlreadyExistsException not recognised")
	}
	if isAlreadyExists(errors.New("some other failure")) {
		t.Fatal("an unrelated error was treated as already-exists")
	}
}

// "Already gone" is a SUCCESS, for the same reason in the other direction:
// teardown must be re-runnable.
func TestNotFoundIsRecognised(t *testing.T) {
	if !isNotFound(&sesv2types.NotFoundException{}) {
		t.Fatal("SES NotFoundException not recognised")
	}
	if !isNotFound(&iamtypes.NoSuchEntityException{}) {
		t.Fatal("IAM NoSuchEntityException not recognised")
	}
	if isNotFound(errors.New("some other failure")) {
		t.Fatal("an unrelated error was treated as not-found")
	}
}

// BehaviorOnMxFailure must be REJECT_MESSAGE, not USE_DEFAULT_VALUE.
//
// USE_DEFAULT_VALUE silently falls back to amazonses.com when the custom
// MAIL FROM MX is missing — which means a misconfigured tenant keeps
// sending, from an unaligned envelope domain, failing DMARC, and nothing
// surfaces the fault. Rejecting is what turns a DNS mistake into an error
// somebody sees.
func TestMailFromFailureRejectsRatherThanFallsBack(t *testing.T) {
	if mailFromBehaviour != sesv2types.BehaviorOnMxFailureRejectMessage {
		t.Fatalf("BehaviorOnMxFailure = %v, want REJECT_MESSAGE", mailFromBehaviour)
	}
}

// stubSES is a minimal sesAPI double: only the methods a given test cares
// about are wired via the function fields; everything else answers with a
// zero value and a nil error, which is fine because no test below relies on
// those paths.
type stubSES struct {
	createTenant                       func(*sesv2.CreateTenantInput) (*sesv2.CreateTenantOutput, error)
	createEmailIdentity                func(*sesv2.CreateEmailIdentityInput) (*sesv2.CreateEmailIdentityOutput, error)
	getEmailIdentity                   func(*sesv2.GetEmailIdentityInput) (*sesv2.GetEmailIdentityOutput, error)
	putEmailIdentityMailFromAttributes func(*sesv2.PutEmailIdentityMailFromAttributesInput) (*sesv2.PutEmailIdentityMailFromAttributesOutput, error)
}

func (s *stubSES) CreateTenant(_ context.Context, in *sesv2.CreateTenantInput, _ ...func(*sesv2.Options)) (*sesv2.CreateTenantOutput, error) {
	if s.createTenant != nil {
		return s.createTenant(in)
	}
	return &sesv2.CreateTenantOutput{}, nil
}

func (s *stubSES) CreateEmailIdentity(_ context.Context, in *sesv2.CreateEmailIdentityInput, _ ...func(*sesv2.Options)) (*sesv2.CreateEmailIdentityOutput, error) {
	if s.createEmailIdentity != nil {
		return s.createEmailIdentity(in)
	}
	return &sesv2.CreateEmailIdentityOutput{}, nil
}

func (s *stubSES) GetEmailIdentity(_ context.Context, in *sesv2.GetEmailIdentityInput, _ ...func(*sesv2.Options)) (*sesv2.GetEmailIdentityOutput, error) {
	if s.getEmailIdentity != nil {
		return s.getEmailIdentity(in)
	}
	return &sesv2.GetEmailIdentityOutput{}, nil
}

func (s *stubSES) PutEmailIdentityMailFromAttributes(_ context.Context, in *sesv2.PutEmailIdentityMailFromAttributesInput, _ ...func(*sesv2.Options)) (*sesv2.PutEmailIdentityMailFromAttributesOutput, error) {
	if s.putEmailIdentityMailFromAttributes != nil {
		return s.putEmailIdentityMailFromAttributes(in)
	}
	return &sesv2.PutEmailIdentityMailFromAttributesOutput{}, nil
}

func (s *stubSES) DeleteEmailIdentity(_ context.Context, in *sesv2.DeleteEmailIdentityInput, _ ...func(*sesv2.Options)) (*sesv2.DeleteEmailIdentityOutput, error) {
	return &sesv2.DeleteEmailIdentityOutput{}, nil
}

func (s *stubSES) CreateConfigurationSet(_ context.Context, in *sesv2.CreateConfigurationSetInput, _ ...func(*sesv2.Options)) (*sesv2.CreateConfigurationSetOutput, error) {
	return &sesv2.CreateConfigurationSetOutput{}, nil
}

func (s *stubSES) CreateConfigurationSetEventDestination(_ context.Context, in *sesv2.CreateConfigurationSetEventDestinationInput, _ ...func(*sesv2.Options)) (*sesv2.CreateConfigurationSetEventDestinationOutput, error) {
	return &sesv2.CreateConfigurationSetEventDestinationOutput{}, nil
}

var _ sesAPI = (*stubSES)(nil)

// TestEnsureIdentityAlreadyExistsReadsBackTokensAndComposesTheARN pins the
// F3-critical path: the ruling's own words are that getting this wrong means
// every IAM policy names a resource that does not exist, and this was
// otherwise untested until Task 12. It exercises the already-exists branch
// (CreateEmailIdentity fails, GetEmailIdentity is read back for the DKIM
// tokens already published in DNS), checks the exact composed ARN, and —
// the assertion that actually matters, because it pins aws.go and policy.go
// together — checks that ARN is ACCEPTED by SendPolicyJSON.
func TestEnsureIdentityAlreadyExistsReadsBackTokensAndComposesTheARN(t *testing.T) {
	wantTokens := []string{"tok1", "tok2", "tok3"}
	stub := &stubSES{
		createEmailIdentity: func(*sesv2.CreateEmailIdentityInput) (*sesv2.CreateEmailIdentityOutput, error) {
			return nil, &sesv2types.AlreadyExistsException{Message: aws.String("identity already exists")}
		},
		getEmailIdentity: func(*sesv2.GetEmailIdentityInput) (*sesv2.GetEmailIdentityOutput, error) {
			return &sesv2.GetEmailIdentityOutput{
				DkimAttributes: &sesv2types.DkimAttributes{Tokens: wantTokens},
			}, nil
		},
	}
	p := &awsProvisioner{ses: stub, account: "123456789012", region: "eu-west-1"}

	got, err := p.EnsureIdentity(context.Background(), "eu-west-1", "example.com", "mail.example.com")
	if err != nil {
		t.Fatalf("EnsureIdentity: %v", err)
	}
	if !reflect.DeepEqual(got.DKIMTokens, wantTokens) {
		t.Fatalf("DKIMTokens = %v, want the ones read back from GetEmailIdentity %v", got.DKIMTokens, wantTokens)
	}

	const wantARN = "arn:aws:ses:eu-west-1:123456789012:identity/example.com"
	if got.ARN != wantARN {
		t.Fatalf("ARN = %q, want %q", got.ARN, wantARN)
	}

	// The assertion that actually matters: the composed ARN must satisfy
	// SendPolicyJSON's shape validator, since EnsureIdentity's return value
	// flows straight into EnsureUser -> SendPolicyJSON in production. A
	// composed ARN that validator rejects would make every send fail with
	// no way to notice until Task 12.
	if _, err := SendPolicyJSON([]string{got.ARN}, []string{"example.com"}); err != nil {
		t.Fatalf("composed ARN %q was rejected by SendPolicyJSON: %v", got.ARN, err)
	}
}

// TestEnsureIdentityRefusesNoTokens is the other half of the same path: an
// identity that reads back with no DKIM tokens (BYODKIM, an email-address
// identity, or a nil DkimAttributes) must not be reported as success — the
// walk would publish no CNAMEs and the domain could never converge, with
// nothing surfacing why.
func TestEnsureIdentityRefusesNoTokens(t *testing.T) {
	stub := &stubSES{
		createEmailIdentity: func(*sesv2.CreateEmailIdentityInput) (*sesv2.CreateEmailIdentityOutput, error) {
			return &sesv2.CreateEmailIdentityOutput{}, nil
		},
	}
	p := &awsProvisioner{ses: stub, account: "123456789012", region: "eu-west-1"}

	if _, err := p.EnsureIdentity(context.Background(), "eu-west-1", "example.com", "mail.example.com"); err == nil {
		t.Fatal("EnsureIdentity with zero DKIM tokens returned success, want an error")
	}
}

// TestEnsureIdentityRefusesAMismatchedRegion pins the region guard: an
// awsProvisioner is bound to one client at construction, and a caller naming
// a different region must be refused loudly rather than silently routed
// through the wrong client.
func TestEnsureIdentityRefusesAMismatchedRegion(t *testing.T) {
	p := &awsProvisioner{ses: &stubSES{}, account: "123456789012", region: "eu-west-1"}
	if _, err := p.EnsureIdentity(context.Background(), "us-east-1", "example.com", "mail.example.com"); err == nil {
		t.Fatal("EnsureIdentity accepted a region other than the one the provisioner is bound to")
	}
}

// TestEnsureTenantCallsCreateTenantAndAcceptsAlreadyExists exercises
// EnsureTenant, which added CreateTenant to sesAPI and was otherwise never
// stubbed anywhere.
func TestEnsureTenantCallsCreateTenantAndAcceptsAlreadyExists(t *testing.T) {
	var gotName string
	stub := &stubSES{
		createTenant: func(in *sesv2.CreateTenantInput) (*sesv2.CreateTenantOutput, error) {
			gotName = aws.ToString(in.TenantName)
			return nil, &sesv2types.AlreadyExistsException{Message: aws.String("tenant already exists")}
		},
	}
	p := &awsProvisioner{ses: stub, account: "123456789012", region: "eu-west-1"}

	if err := p.EnsureTenant(context.Background(), "acct-42"); err != nil {
		t.Fatalf("EnsureTenant: %v", err)
	}
	if gotName != "acct-42" {
		t.Fatalf("CreateTenant called with TenantName %q, want %q", gotName, "acct-42")
	}
}
