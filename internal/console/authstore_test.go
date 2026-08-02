package console

import (
	"strings"
	"testing"
	"time"
)

func TestCLIAuthApproveThenPollIssuesOneToken(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()

	userCode, deviceCode, err := s.NewCLIAuth("paul@laptop", "192.0.2.7", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(userCode) != userCodeLen+1 || !strings.Contains(userCode, "-") {
		t.Fatalf("user code %q: want the grouped XXXX-XXXX shape", userCode)
	}
	if strings.ContainsAny(userCode, "01ILO") {
		t.Fatalf("user code %q contains an ambiguous character", userCode)
	}
	if deviceCode == userCode || len(deviceCode) < 40 {
		t.Fatalf("device code %q must be its own high-entropy secret", deviceCode)
	}

	req, err := s.CLIAuthByUserCode(userCode, now)
	if err != nil {
		t.Fatal(err)
	}
	if req.Label != "paul@laptop" || req.RemoteAddr != "192.0.2.7" {
		t.Fatalf("request = %+v, want the label and address the CLI arrived with", req)
	}

	// Before approval the CLI is told to keep waiting and gets nothing.
	if status, tok, _, err := s.PollCLIAuth(deviceCode, now); err != nil || status != CLIAuthPending || tok != "" {
		t.Fatalf("poll before approval = %q %q %v, want pending and no token", status, tok, err)
	}

	if err := s.ApproveCLIAuth(userCode, "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	status, raw, who, err := s.PollCLIAuth(deviceCode, now)
	if err != nil {
		t.Fatal(err)
	}
	if status != CLIAuthApproved || raw == "" {
		t.Fatalf("poll after approval = %q %q, want a token", status, raw)
	}
	if who != "paul@keymail.dev" {
		t.Fatalf("poll returned address %q, want the approver's", who)
	}
	// Issuing is not using: a token nobody has spent yet must SAY so on the
	// tokens page, or "last used" is worthless as a way to spot a stolen one.
	toks, err := s.CLITokens("paul@keymail.dev")
	if err != nil || len(toks) != 1 {
		t.Fatalf("CLITokens = %v %v, want one", toks, err)
	}
	if !toks[0].LastUsed.IsZero() {
		t.Fatalf("a freshly issued token reports last used %v", toks[0].LastUsed)
	}

	// The token is bound to the address that approved it.
	addr, ok := s.CLITokenAddress(raw, now)
	if !ok || addr != "paul@keymail.dev" {
		t.Fatalf("CLITokenAddress = %q %v, want paul@keymail.dev", addr, ok)
	}

	// The request is single-use: a replayed device code issues nothing.
	if status, tok, _, _ := s.PollCLIAuth(deviceCode, now); status != CLIAuthUnknown || tok != "" {
		t.Fatalf("replayed poll = %q %q, want unknown and no token", status, tok)
	}
	if _, err := s.CLIAuthByUserCode(userCode, now); err == nil {
		t.Fatal("the user code still resolves after the token was collected")
	}
}

func TestCLIAuthDenyIsFinal(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	userCode, deviceCode, err := s.NewCLIAuth("paul@laptop", "192.0.2.7", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DenyCLIAuth(userCode, now); err != nil {
		t.Fatal(err)
	}
	if status, tok, _, _ := s.PollCLIAuth(deviceCode, now); status != CLIAuthDenied || tok != "" {
		t.Fatalf("poll after deny = %q %q, want denied", status, tok)
	}
	// Approving a denied request must not resurrect it.
	if err := s.ApproveCLIAuth(userCode, "paul@keymail.dev", now); err == nil {
		t.Fatal("a denied request was approvable")
	}
}

func TestCLIAuthExpires(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	userCode, deviceCode, err := s.NewCLIAuth("paul@laptop", "192.0.2.7", now)
	if err != nil {
		t.Fatal(err)
	}
	later := now.Add(CLIAuthTTL + time.Second)
	if _, err := s.CLIAuthByUserCode(userCode, later); err == nil {
		t.Fatal("an expired user code still resolves for approval")
	}
	if err := s.ApproveCLIAuth(userCode, "paul@keymail.dev", later); err == nil {
		t.Fatal("an expired request was approvable")
	}
	if status, tok, _, _ := s.PollCLIAuth(deviceCode, later); status != CLIAuthExpired || tok != "" {
		t.Fatalf("poll after expiry = %q %q, want expired", status, tok)
	}
}

// An approval that is never collected must not mint a token that outlives the
// ten-minute window: the human approved a CLI that was already gone.
func TestCLIAuthApprovedButUncollectedExpires(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	userCode, deviceCode, err := s.NewCLIAuth("paul@laptop", "192.0.2.7", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveCLIAuth(userCode, "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if status, tok, _, _ := s.PollCLIAuth(deviceCode, now.Add(CLIAuthTTL+time.Second)); status != CLIAuthExpired || tok != "" {
		t.Fatalf("late collection = %q %q, want expired with no token", status, tok)
	}
}

func TestCLITokenLifecycle(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	mint := func(label string) string {
		t.Helper()
		userCode, deviceCode, err := s.NewCLIAuth(label, "192.0.2.7", now)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ApproveCLIAuth(userCode, "paul@keymail.dev", now); err != nil {
			t.Fatal(err)
		}
		_, raw, _, err := s.PollCLIAuth(deviceCode, now)
		if err != nil || raw == "" {
			t.Fatalf("mint %s: %v", label, err)
		}
		return raw
	}
	laptop := mint("paul@laptop")
	desktop := mint("paul@desktop")

	toks, err := s.CLITokens("paul@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if len(toks) != 2 {
		t.Fatalf("CLITokens = %d entries, want 2", len(toks))
	}
	for _, tok := range toks {
		if tok.ID == "" || tok.Address != "paul@keymail.dev" {
			t.Fatalf("token row %+v is missing an id or address", tok)
		}
		if strings.Contains(laptop, tok.ID) || strings.Contains(desktop, tok.ID) {
			t.Fatal("the listing id contains the bearer secret")
		}
	}
	// Somebody else's listing is empty, and they cannot revoke what is not theirs.
	if other, err := s.CLITokens("bob@keymail.dev"); err != nil || len(other) != 0 {
		t.Fatalf("CLITokens(bob) = %v %v, want empty", other, err)
	}
	if err := s.RevokeCLIToken("bob@keymail.dev", toks[0].ID); err == nil {
		t.Fatal("bob revoked paul's token")
	}
	if _, ok := s.CLITokenAddress(laptop, now); !ok {
		t.Fatal("the laptop token stopped working after a refused revocation")
	}

	// Revoking by id (the console page) and by value (carlos auth logout).
	var laptopID string
	for _, tok := range toks {
		if tok.Label == "paul@laptop" {
			laptopID = tok.ID
		}
	}
	if err := s.RevokeCLIToken("paul@keymail.dev", laptopID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.CLITokenAddress(laptop, now); ok {
		t.Fatal("a revoked token still authenticates")
	}
	if err := s.RevokeCLITokenValue(desktop); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.CLITokenAddress(desktop, now); ok {
		t.Fatal("a token revoked by value still authenticates")
	}

	// Expiry is enforced on use, not just on listing.
	fresh := mint("paul@ci")
	if _, ok := s.CLITokenAddress(fresh, now.Add(CLITokenTTL+time.Second)); ok {
		t.Fatal("an expired token still authenticates")
	}
	if _, ok := s.CLITokenAddress("not-a-token", now); ok {
		t.Fatal("a made-up token authenticates")
	}
	if _, ok := s.CLITokenAddress("", now); ok {
		t.Fatal("an empty token authenticates")
	}
}
