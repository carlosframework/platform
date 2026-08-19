package mail

import (
	"errors"
	"testing"

	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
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
