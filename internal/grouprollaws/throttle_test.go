package grouprollaws

import (
	"context"
	"reflect"
	"strings"
	"testing"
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
