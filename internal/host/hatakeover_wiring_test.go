package host

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/termfence"
)

// RunAgent builds one termination oracle and hands it to the backend
// before the Service starts (syntactic, like TestAgentWiresTheHAWake).
func TestAgentWiresTheTakeoverOracle(t *testing.T) {
	src, err := os.ReadFile("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	start := strings.Index(body, "Start:   svc.Start,")
	built := strings.Index(body, "confirmer := haOwnerConfirmer()")
	wired := strings.Index(body, "eb.OwnerTerminated = confirmer.Terminated")
	if start < 0 || built < 0 || wired < built || wired > start {
		t.Fatalf("the takeover oracle is not built and wired before the Service starts (built %d, wired %d, start %d)", built, wired, start)
	}
	if strings.Count(body, "haOwnerConfirmer()") != 1 {
		t.Fatal("more than one termination oracle is built")
	}
}

// The oracle's identity is the lease's, read at each call: an identity
// that arrives after the backend is built is the one it asks with, and
// before it arrives every answer is an error, with no EC2 client built.
func TestHAOwnerConfirmerReadsTheLateIdentity(t *testing.T) {
	t.Cleanup(lease.ProcessStateForTest())
	c := haOwnerConfirmer()
	built := 0
	c.API = func(context.Context, string) (termfence.EC2, error) { built++; return nil, os.ErrNotExist }
	lease.SetSelf(hafresh.Self{Ref: "a"})
	if got := c.Self(); got.Complete() {
		t.Fatalf("an incomplete lease identity read as %+v", got)
	}
	if yes, err := c.Terminated(context.Background(), "i-b"); yes || err == nil || built != 0 {
		t.Fatalf("before the identity: %v, %v, %d clients built", yes, err, built)
	}
	lease.SetSelf(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"})
	want := boxid.Cloud{Provider: "aws", Account: "111122223333", Region: "eu-west-1", InstanceID: "i-a"}
	if got := c.Self(); got != want {
		t.Fatalf("the oracle's identity is %+v, want %+v", got, want)
	}
	if got := haOwnerConfirmer(); got.API == nil {
		t.Fatal("no EC2 client builder")
	}
}

// The oracle's describe is one HTTP request, not the SDK's three: the
// confirmer's ten-second negative cache is the only retry. The client is the
// production-built one, aimed at a server that answers 503.
func TestHAOwnerConfirmerDescribeIsOneRequest(t *testing.T) {
	t.Cleanup(lease.ProcessStateForTest())
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `<Response><Errors><Error><Code>RequestLimitExceeded</Code><Message>slow down</Message></Error></Errors><RequestID>req-1</RequestID></Response>`)
	}))
	defer srv.Close()
	t.Setenv("AWS_ENDPOINT_URL_EC2", srv.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	lease.SetSelf(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"})

	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	c := haOwnerConfirmer()
	c.Now = func() time.Time { return now }
	c.Logf = func(string, ...any) {}

	if yes, err := c.Terminated(context.Background(), "i-b"); yes || err == nil {
		t.Fatalf("a throttled describe answered %v, %v", yes, err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("the first call made %d requests, want 1 (the SDK retried)", got)
	}
	now = now.Add(termfence.ConfirmNegativeTTL - time.Second)
	c.Terminated(context.Background(), "i-b")
	if got := requests.Load(); got != 1 {
		t.Fatalf("inside the negative cache: %d requests, want 1", got)
	}
	now = now.Add(2 * time.Second)
	c.Terminated(context.Background(), "i-b")
	if got := requests.Load(); got != 2 {
		t.Fatalf("after the negative cache: %d requests, want 2", got)
	}
}
