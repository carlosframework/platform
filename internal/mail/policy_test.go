package mail

import (
	"encoding/json"
	"testing"
)

type policyDoc struct {
	Version   string `json:"Version"`
	Statement []struct {
		Effect    string   `json:"Effect"`
		Action    []string `json:"Action"`
		Resource  []string `json:"Resource"`
		Condition map[string]map[string][]string
	} `json:"Statement"`
}

func parsePolicy(t *testing.T, s string) policyDoc {
	t.Helper()
	var d policyDoc
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		t.Fatalf("policy is not valid JSON: %v\n%s", err, s)
	}
	return d
}

// BOTH rails or neither. Resource alone authorises sending AS the identity,
// and a subdomain identity covers From addresses the app must not claim.
// The condition alone does not bind the identity used to sign. A change that
// drops either must fail a test, not a review (spec §4).
func TestPolicyCarriesBothIsolationRails(t *testing.T) {
	got, err := SendPolicyJSON(
		[]string{"arn:aws:ses:eu-west-1:1:identity/seapointish.bag.oncarlos.com"},
		[]string{"seapointish.bag.oncarlos.com"})
	if err != nil {
		t.Fatalf("SendPolicyJSON: %v", err)
	}
	d := parsePolicy(t, got)
	if len(d.Statement) != 1 {
		t.Fatalf("want exactly one statement, got %d", len(d.Statement))
	}
	st := d.Statement[0]
	if st.Effect != "Allow" {
		t.Fatalf("Effect = %q, want Allow", st.Effect)
	}
	if len(st.Action) != 1 || st.Action[0] != "ses:SendRawEmail" {
		t.Fatalf("Action = %v, want [ses:SendRawEmail] — the contract is SMTP-only", st.Action)
	}
	if len(st.Resource) != 1 || st.Resource[0] != "arn:aws:ses:eu-west-1:1:identity/seapointish.bag.oncarlos.com" {
		t.Fatalf("Resource = %v — rail one is missing or wrong", st.Resource)
	}
	from := st.Condition["StringLike"]["ses:FromAddress"]
	if len(from) != 1 || from[0] != "*@seapointish.bag.oncarlos.com" {
		t.Fatalf("ses:FromAddress = %v — rail two is missing or wrong", from)
	}
}

// Multi-region: one credential, one policy, an ARN per (domain, region).
func TestPolicyListsEveryVerifiedARN(t *testing.T) {
	got, err := SendPolicyJSON([]string{
		"arn:aws:ses:eu-west-1:1:identity/x.com",
		"arn:aws:ses:us-east-1:1:identity/x.com",
	}, []string{"x.com"})
	if err != nil {
		t.Fatalf("SendPolicyJSON: %v", err)
	}
	if n := len(parsePolicy(t, got).Statement[0].Resource); n != 2 {
		t.Fatalf("Resource count = %d, want 2 — a credential spans regions", n)
	}
}

// Steady state is multiple domains per app. Untested single-domain case would
// allow an implementation that rendered only froms[0] to pass the suite.
func TestPolicyWithMultipleDomainsAndARNs(t *testing.T) {
	got, err := SendPolicyJSON([]string{
		"arn:aws:ses:eu-west-1:1:identity/platform.com",
		"arn:aws:ses:us-east-1:1:identity/custom.app",
	}, []string{"platform.com", "custom.app"})
	if err != nil {
		t.Fatalf("SendPolicyJSON: %v", err)
	}
	d := parsePolicy(t, got)
	st := d.Statement[0]

	// Check resources
	if len(st.Resource) != 2 {
		t.Fatalf("Resource count = %d, want 2", len(st.Resource))
	}
	resourceSet := make(map[string]bool)
	for _, r := range st.Resource {
		resourceSet[r] = true
	}
	if !resourceSet["arn:aws:ses:eu-west-1:1:identity/platform.com"] {
		t.Fatalf("Resource missing arn:aws:ses:eu-west-1:1:identity/platform.com")
	}
	if !resourceSet["arn:aws:ses:us-east-1:1:identity/custom.app"] {
		t.Fatalf("Resource missing arn:aws:ses:us-east-1:1:identity/custom.app")
	}

	// Check from addresses
	froms := st.Condition["StringLike"]["ses:FromAddress"]
	if len(froms) != 2 {
		t.Fatalf("ses:FromAddress count = %d, want 2", len(froms))
	}
	fromSet := make(map[string]bool)
	for _, f := range froms {
		fromSet[f] = true
	}
	if !fromSet["*@platform.com"] {
		t.Fatalf("ses:FromAddress missing *@platform.com")
	}
	if !fromSet["*@custom.app"] {
		t.Fatalf("ses:FromAddress missing *@custom.app")
	}
}

// An empty grant must not render a policy that permits everything. Refusing
// is the only safe direction: a wildcard here would let one app send as any
// identity in the estate.
func TestPolicyRefusesAnEmptyGrant(t *testing.T) {
	if _, err := SendPolicyJSON(nil, nil); err == nil {
		t.Fatal("SendPolicyJSON with no ARNs and no domains returned a policy, want an error")
	}
	if _, err := SendPolicyJSON([]string{"arn:x"}, nil); err == nil {
		t.Fatal("SendPolicyJSON with no domains returned a policy, want an error")
	}
	if _, err := SendPolicyJSON(nil, []string{"x.com"}); err == nil {
		t.Fatal("SendPolicyJSON with no ARNs returned a policy, want an error")
	}
}

// A domain that reached this far unvalidated could inject a wildcard into
// the condition ("*" would match every address). Refuse rather than render.
func TestPolicyRefusesAnInvalidDomain(t *testing.T) {
	if _, err := SendPolicyJSON([]string{"arn:x"}, []string{"*"}); err == nil {
		t.Fatal("SendPolicyJSON accepted a wildcard domain")
	}
}

func TestUserNamesAreStableAndDistinct(t *testing.T) {
	if got, want := UserName("bag", "seapointish"), "carlos-mail-bag-seapointish"; got != want {
		t.Fatalf("UserName = %q, want %q", got, want)
	}
	// A standalone credential MUST NOT share the delivered user: IAM allows
	// two access keys per user and both slots are spent on the delivered key
	// plus the rotation overlap.
	if StandaloneUserName("bag", "seapointish", "laptop") == UserName("bag", "seapointish") {
		t.Fatal("standalone credential collided with the delivered user")
	}
	// App names allow hyphens, so ensure no collision with a different separator.
	if StandaloneUserName("bag", "see", "laptop") == UserName("bag", "see-s-laptop") {
		t.Fatal("standalone credential collided with a hyphenated app name")
	}
}
