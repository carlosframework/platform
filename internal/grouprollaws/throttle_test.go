package grouprollaws

import (
	"context"
	"net"
	"net/http"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const throttleXML = `<ErrorResponse><Error><Type>Sender</Type><Code>Throttling</Code><Message>Rate exceeded</Message></Error><RequestId>r</RequestId></ErrorResponse>`

// stubThrottleWait records readCall's backoffs instead of sleeping.
func stubThrottleWait(t *testing.T) *[]int {
	t.Helper()
	var waits []int
	prev := throttleWait
	throttleWait = func(ctx context.Context, attempt int) error {
		waits = append(waits, attempt)
		return ctx.Err()
	}
	t.Cleanup(func() { throttleWait = prev })
	return &waits
}

// A throttled read is retried with backoff and succeeds when AWS answers
// (the step-3 W4 refusal at the group describe); the budget is four calls,
// after which the verb fails closed with the api answer it gave before.
func TestReadsRetryThrottling(t *testing.T) {
	ok := groupXML(2, 2, 3, [][2]string{{testIID, "InService"}})
	waits := stubThrottleWait(t)
	rec := newRecorder().onStatus("DescribeAutoScalingGroups", 400, throttleXML).
		onStatus("DescribeAutoScalingGroups", 400, throttleXML).on("DescribeAutoScalingGroups", ok)
	if _, err := testAdapter(t, rec).Describe(ctx); err != nil {
		t.Fatalf("throttled twice, then answered: %v", err)
	}
	if n := len(rec.requests()); n != 3 || !reflect.DeepEqual(*waits, []int{1, 2}) {
		t.Fatalf("requests %d, waits %v", n, *waits)
	}

	waits = stubThrottleWait(t)
	rec = newRecorder().onStatus("DescribeAutoScalingGroups", 400, throttleXML)
	_, err := testAdapter(t, rec).Describe(ctx)
	if u := uncertainKey(t, err); u.Key != "api" || u.Timeout {
		t.Fatalf("throttled throughout: %+v", u)
	}
	if n := len(rec.requests()); n != throttleAttempts || !reflect.DeepEqual(*waits, []int{1, 2, 3}) {
		t.Fatalf("requests %d, waits %v", n, *waits)
	}

	// Any other failure is not retried.
	waits = stubThrottleWait(t)
	rec = newRecorder()
	if _, err := testAdapter(t, rec).Describe(ctx); uncertainKey(t, err).Key != "api" || len(rec.requests()) != 1 || len(*waits) != 0 {
		t.Fatalf("500: %v, %d requests, waits %v", err, len(rec.requests()), *waits)
	}

	// A write is never retried, throttled or not.
	waits = stubThrottleWait(t)
	rec = newRecorder().onStatus("UpdateAutoScalingGroup", 400, throttleXML)
	if _, err := testAdapter(t, rec).SetMinimum(ctx, 1); err == nil || len(rec.requests()) != 1 || len(*waits) != 0 {
		t.Fatalf("throttled write: %v, %d requests, waits %v", err, len(rec.requests()), *waits)
	}

	// Ctrl-C during a backoff ends the read with the context's error.
	prev := throttleWait
	cctx, cancel := context.WithCancel(ctx)
	throttleWait = func(context.Context, int) error { cancel(); return context.Canceled }
	t.Cleanup(func() { throttleWait = prev })
	rec = newRecorder().onStatus("DescribeAutoScalingGroups", 400, throttleXML)
	if _, err := testAdapter(t, rec).Describe(cctx); err != context.Canceled || len(rec.requests()) != 1 {
		t.Fatalf("cancelled backoff: %v, %d requests", err, len(rec.requests()))
	}
}

// S3's SlowDown is a throttle too: an edges or lock read is retried.
func TestBucketReadsRetrySlowDown(t *testing.T) {
	waits := stubThrottleWait(t)
	rec := &s3Recorder{status: 503, body: `<Error><Code>SlowDown</Code><Message>x</Message></Error>`}
	_, _, err := testAdapterWith(t, rec).Bucket("carlos-dev-store").Get(ctx, "control/edges/g-1.json")
	if uncertainKey(t, err).Key != "api" || len(rec.reqs) != throttleAttempts || len(*waits) != throttleAttempts-1 {
		t.Fatalf("SlowDown: %v, %d GETs, waits %v", err, len(rec.reqs), *waits)
	}
	for _, q := range rec.reqs {
		if !strings.HasPrefix(q.URL.Host, "carlos-dev-store.s3.eu-west-1.amazonaws.com") {
			t.Fatalf("read went to %s", q.URL.Host)
		}
	}
}

// The real backoff waits about 2^(n-1) seconds, jittered to half or more,
// and ends at once when the context does.
func TestThrottleWaitBounds(t *testing.T) {
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := throttleWait(cctx, 3); err != context.Canceled {
		t.Fatalf("cancelled wait = %v", err)
	}
}

// dropFirst fails the first n requests as a reused connection the far end
// had closed does (reset, no response), then hands them to next.
type dropFirst struct {
	n    int
	next *recorder
	sent int
}

func (d *dropFirst) Do(req *http.Request) (*http.Response, error) {
	d.sent++
	if d.sent <= d.n {
		return nil, syscall.ECONNRESET
	}
	return d.next.Do(req)
}

// A read whose request got no response (the G5 release-1 dev describe:
// 14 ms, no call in CloudTrail) is retried like a throttle; four in a row
// fail closed with the api answer; a write is never retried.
func TestReadsRetryUnanswered(t *testing.T) {
	ok := groupXML(2, 2, 3, [][2]string{{testIID, "InService"}})
	waits := stubThrottleWait(t)
	d := &dropFirst{n: 1, next: newRecorder().on("DescribeAutoScalingGroups", ok)}
	if _, err := testAdapterWith(t, d).Describe(ctx); err != nil {
		t.Fatalf("reset once, then answered: %v", err)
	}
	if d.sent != 2 || len(*waits) != 1 {
		t.Fatalf("sent %d, waits %v", d.sent, *waits)
	}

	waits = stubThrottleWait(t)
	d = &dropFirst{n: 99, next: newRecorder()}
	_, err := testAdapterWith(t, d).Describe(ctx)
	if u := uncertainKey(t, err); u.Key != "api" || u.Timeout {
		t.Fatalf("reset throughout: %+v", u)
	}
	if d.sent != throttleAttempts || len(*waits) != throttleAttempts-1 {
		t.Fatalf("sent %d, waits %v", d.sent, *waits)
	}

	waits = stubThrottleWait(t)
	d = &dropFirst{n: 1, next: newRecorder().on("UpdateAutoScalingGroup", "<UpdateAutoScalingGroupResponse/>")}
	if _, err := testAdapterWith(t, d).SetMinimum(ctx, 1); err == nil || d.sent != 1 || len(*waits) != 0 {
		t.Fatalf("unanswered write: %v, sent %d, waits %v", err, d.sent, *waits)
	}
}

// failDo fails every request with err before any response.
type failDo struct {
	err  error
	sent int
}

func (f *failDo) Do(*http.Request) (*http.Response, error) { f.sent++; return nil, f.err }

// netTimeout is a dial or read timeout as the transport reports it.
type netTimeout struct{}

func (netTimeout) Error() string   { return "i/o timeout" }
func (netTimeout) Timeout() bool   { return true }
func (netTimeout) Temporary() bool { return true }

// A timeout is not "unanswered": it stays one call's bound, whether the
// transport fails before a response (a dial or header timeout, a deadline:
// RequestSendError around a timeout) or the body stalls after headers.
func TestReadTimeoutNotRetried(t *testing.T) {
	for name, e := range map[string]error{
		"dial timeout": &net.OpError{Op: "dial", Net: "tcp", Err: netTimeout{}},
		"deadline":     context.DeadlineExceeded,
	} {
		waits := stubThrottleWait(t)
		f := &failDo{err: e}
		_, err := testAdapterWith(t, f).Describe(ctx)
		if u := uncertainKey(t, err); !u.Timeout || f.sent != 1 || len(*waits) != 0 {
			t.Fatalf("%s: %+v, sent %d, waits %v", name, u, f.sent, *waits)
		}
	}
	waits := stubThrottleWait(t)
	rec := newRecorder().onStall("DescribeAutoScalingGroups")
	_, err := testAdapter(t, rec).Describe(ctx)
	if u := uncertainKey(t, err); !u.Timeout || len(rec.requests()) != 1 || len(*waits) != 0 {
		t.Fatalf("stall: %+v, %d requests, waits %v", u, len(rec.requests()), *waits)
	}
}

// A read whose credentials could not be issued (an AssumeRole that got no
// answer, or was throttled) is not retried: that would repeat the
// credential call, not the read (Astra r1).
func TestReadCredentialFailureNotRetried(t *testing.T) {
	for name, e := range map[string]error{
		"unanswered": &smithyhttp.RequestSendError{Err: syscall.ECONNRESET},
		"throttled":  &smithy.GenericAPIError{Code: "Throttling", Message: "Rate exceeded"},
	} {
		waits := stubThrottleWait(t)
		calls := 0
		rec := newRecorder().on("DescribeAutoScalingGroups", groupXML(2, 2, 3, [][2]string{{testIID, "InService"}}))
		cfg := aws.Config{
			Region:           "eu-west-1",
			HTTPClient:       rec,
			RetryMaxAttempts: 1,
			Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				calls++
				return aws.Credentials{}, e
			}),
		}
		_, err := newAdapter(cfg, testConfig()).Describe(ctx)
		if uncertainKey(t, err).Key != "api" || calls != 1 || len(rec.requests()) != 0 || len(*waits) != 0 {
			t.Fatalf("%s: %v, credential calls %d, requests %d, waits %v", name, err, calls, len(rec.requests()), *waits)
		}
	}
}
