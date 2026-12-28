package alerting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/sns"
)

// fakeSNS records every Publish and can be told to fail.
type fakeSNS struct {
	in  []*sns.PublishInput
	err error
}

func (f *fakeSNS) Publish(_ context.Context, in *sns.PublishInput, _ ...func(*sns.Options)) (*sns.PublishOutput, error) {
	f.in = append(f.in, in)
	if f.err != nil {
		return nil, f.err
	}
	return &sns.PublishOutput{}, nil
}

const testTopicARN = "arn:aws:sns:eu-west-1:271376211898:carlos-flagship-ie-alerts"

type posted struct {
	url  string
	body []byte
}

func poster(into *[]posted, err error) func(string, []byte) error {
	return func(url string, body []byte) error {
		*into = append(*into, posted{url, body})
		return err
	}
}

// captureLog sends the standard logger to a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return &buf
}

func TestPageDeliversOnBothSinks(t *testing.T) {
	var posts []posted
	pub := &fakeSNS{}
	s := &Sinks{WebhookURL: "http://example.test/hook", Post: poster(&posts, nil), TopicARN: testTopicARN, Pub: pub}
	if err := s.Page(context.Background(), LevelIncident, "carlos move stuck: shop.example", "the body.\nsecond line."); err != nil {
		t.Fatal(err)
	}
	if len(posts) != 1 || posts[0].url != "http://example.test/hook" {
		t.Fatalf("webhook posts: %+v", posts)
	}
	var got map[string]string
	if err := json.Unmarshal(posts[0].body, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"kind": "page", "level": "incident", "subject": "carlos move stuck: shop.example", "body": "the body.\nsecond line."}
	if len(got) != len(want) {
		t.Fatalf("webhook payload %s", posts[0].body)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("webhook payload %s: %s = %q, want %q", posts[0].body, k, got[k], v)
		}
	}
	if len(pub.in) != 1 {
		t.Fatalf("publishes = %d, want 1", len(pub.in))
	}
	in := pub.in[0]
	if *in.TopicArn != testTopicARN || *in.Subject != "carlos move stuck: shop.example" || *in.Message != "the body.\nsecond line." {
		t.Fatalf("publish: %q %q %q", *in.TopicArn, *in.Subject, *in.Message)
	}
	if a, ok := in.MessageAttributes["level"]; !ok || a.StringValue == nil || *a.StringValue != "incident" || *a.DataType != "String" {
		t.Fatalf("the level attribute: %+v", in.MessageAttributes)
	}
}

// SNS takes a subject of under 100 printable ASCII characters with no line
// break; a page's subject is made to fit rather than refused.
func TestPageSubjectFitsSNS(t *testing.T) {
	pub := &fakeSNS{}
	s := &Sinks{TopicARN: testTopicARN, Pub: pub}
	long := "carlos move stuck:\n" + strings.Repeat("x", 120) + "é"
	if err := s.Page(context.Background(), LevelWarning, long, "body"); err != nil {
		t.Fatal(err)
	}
	got := *pub.in[0].Subject
	if len(got) >= 100 || strings.ContainsAny(got, "\r\n") || !strings.HasPrefix(got, "carlos move stuck: x") {
		t.Fatalf("subject %q (%d)", got, len(got))
	}
	for _, r := range got {
		if r < 0x20 || r > 0x7e {
			t.Fatalf("subject %q has %q", got, r)
		}
	}
}

// A failing sink is counted and returned, and never stops the other one.
func TestPageFailureIsCountedAndReturned(t *testing.T) {
	var posts []posted
	pub := &fakeSNS{err: errors.New("AccessDenied")}
	var webhookFailed, snsFailed int
	s := &Sinks{WebhookURL: "http://example.test/hook", Post: poster(&posts, errors.New("boom")), TopicARN: testTopicARN, Pub: pub,
		WebhookFailed: func() { webhookFailed++ }, SNSFailed: func() { snsFailed++ }}
	err := s.Page(context.Background(), LevelIncident, "s", "b")
	if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("err = %v, want both failures", err)
	}
	if len(posts) != 1 || len(pub.in) != 1 || webhookFailed != 1 || snsFailed != 1 {
		t.Fatalf("posts %d publishes %d failures %d/%d", len(posts), len(pub.in), webhookFailed, snsFailed)
	}
}

// A bounded page one sink accepted and another refused says so
// (ErrPartlyDelivered), beside the failure, so a caller that bounds its
// pages can count it as delivered (#2053); one every sink refused does not.
func TestPageBoundedPartlyDeliveredSaysSo(t *testing.T) {
	var posts []posted
	s := &Sinks{WebhookURL: "http://example.test/hook", Post: poster(&posts, nil), TopicARN: testTopicARN, Pub: &fakeSNS{err: errors.New("AccessDenied")}}
	err := s.PageBounded(context.Background(), LevelIncident, "s", "b")
	if !errors.Is(err, ErrPartlyDelivered) || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("webhook ok, SNS refused: err = %v, want ErrPartlyDelivered and the SNS failure", err)
	}
	s = &Sinks{WebhookURL: "http://example.test/hook", Post: poster(&posts, errors.New("boom")), TopicARN: testTopicARN, Pub: &fakeSNS{}}
	if err := s.PageBounded(context.Background(), LevelIncident, "s", "b"); !errors.Is(err, ErrPartlyDelivered) {
		t.Fatalf("webhook refused, SNS ok: err = %v, want ErrPartlyDelivered", err)
	}
	s = &Sinks{WebhookURL: "http://example.test/hook", Post: poster(&posts, errors.New("boom")), TopicARN: testTopicARN, Pub: &fakeSNS{err: errors.New("AccessDenied")}}
	if err := s.PageBounded(context.Background(), LevelIncident, "s", "b"); err == nil || errors.Is(err, ErrPartlyDelivered) {
		t.Fatalf("both refused: err = %v, want a failure that is not ErrPartlyDelivered", err)
	}
}

// With no sink configured a page is not an error: it says so once in the
// journal and returns nil, as the alert delivery does.
func TestPageWithNoSinksLogsOnce(t *testing.T) {
	for _, c := range []struct {
		name  string
		sinks *Sinks
	}{{"nil", nil}, {"empty", &Sinks{}}, {"a webhook with no poster", &Sinks{WebhookURL: "http://example.test/hook"}}} {
		t.Run(c.name, func(t *testing.T) {
			buf := captureLog(t)
			Arm(c.sinks)
			t.Cleanup(func() { Arm(nil) })
			for range 3 {
				if err := Page(context.Background(), LevelIncident, "s", "b"); err != nil {
					t.Fatal(err)
				}
			}
			if n := strings.Count(buf.String(), "no sink configured"); n != 1 {
				t.Fatalf("logged %d times, want once:\n%s", n, buf)
			}
			// Arming again starts a fresh notice.
			Arm(c.sinks)
			if err := Page(context.Background(), LevelIncident, "s", "b"); err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(buf.String(), "no sink configured"); n != 2 {
				t.Fatalf("after re-arming: logged %d times, want twice:\n%s", n, buf)
			}
		})
	}
}

func TestPageUsesTheArmedSinks(t *testing.T) {
	var posts []posted
	Arm(&Sinks{WebhookURL: "http://example.test/hook", Post: poster(&posts, nil)})
	t.Cleanup(func() { Arm(nil) })
	if err := Page(context.Background(), LevelWarning, "subject", "body"); err != nil {
		t.Fatal(err)
	}
	if len(posts) != 1 || !strings.Contains(string(posts[0].body), `"subject":"subject"`) {
		t.Fatalf("posts: %+v", posts)
	}
}

// The delivery the alert sinks share: a webhook post and an SNS publish,
// each counted on failure.
func TestSinksPostAndPublish(t *testing.T) {
	var posts []posted
	pub := &fakeSNS{}
	var webhookFailed int
	s := &Sinks{WebhookURL: "http://example.test/hook", Post: poster(&posts, errors.New("boom")), TopicARN: testTopicARN, Pub: pub,
		WebhookFailed: func() { webhookFailed++ }}
	if !s.HasWebhook() || !s.HasSNS() {
		t.Fatal("both sinks are configured")
	}
	if err := s.PostWebhook([]byte(`{}`)); err == nil || webhookFailed != 1 {
		t.Fatalf("post: %v, %d failures", err, webhookFailed)
	}
	if err := s.PublishSNS(context.Background(), "subj", "msg"); err != nil || len(pub.in) != 1 || *pub.in[0].Subject != "subj" || pub.in[0].MessageAttributes != nil {
		t.Fatalf("publish: %v %+v", err, pub.in)
	}
	var none *Sinks
	if none.HasWebhook() || none.HasSNS() {
		t.Fatal("a nil sink set has no sinks")
	}
}

func TestParseTopicARN(t *testing.T) {
	for _, c := range []struct {
		in, region string
		ok         bool
	}{
		{testTopicARN, "eu-west-1", true},
		{" " + testTopicARN + " ", "eu-west-1", true},
		{"", "", false},
		{testTopicARN + ":sub-id", "", false},
		{"arn:aws:sqs:eu-west-1:271376211898:q", "", false},
		{"arn:aws:sns:eu-west-1:271376211898:topic.fifo", "", false},
	} {
		region, err := ParseTopicARN(c.in)
		if (err == nil) != c.ok || region != c.region {
			t.Errorf("ParseTopicARN(%q) = %q, %v", c.in, region, err)
		}
	}
}

// FromEnv is the console's sinks (moves Plan 5 Task 7, delta M14): the
// agent's two variables, the webhook through PostJSON and the topic's own
// region for SNS. A topic that does not parse, or whose client cannot be
// built, leaves SNS off and the webhook on; nothing set is no sink.
func TestFromEnvBuildsTheConsoleSinks(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	var asked []string
	client := func(_ context.Context, region string) (Publisher, error) {
		asked = append(asked, region)
		return &fakeSNS{}, nil
	}
	s := FromEnv(context.Background(), env(map[string]string{"CARLOS_ALERT_WEBHOOK": " http://example.test/hook ", "CARLOS_ALERT_SNS_TOPIC_ARN": testTopicARN}), client)
	if !s.HasWebhook() || s.WebhookURL != "http://example.test/hook" || !s.HasSNS() || s.TopicARN != testTopicARN {
		t.Fatalf("both sinks: %+v", s)
	}
	if len(asked) != 1 || asked[0] != "eu-west-1" {
		t.Fatalf("the SNS client was built for %v, want the topic's region", asked)
	}
	buf := captureLog(t)
	s = FromEnv(context.Background(), env(map[string]string{"CARLOS_ALERT_WEBHOOK": "http://example.test/hook", "CARLOS_ALERT_SNS_TOPIC_ARN": "arn:aws:sns:eu-west-1:1:x:sub"}), client)
	if !s.HasWebhook() || s.HasSNS() || !strings.Contains(buf.String(), "SNS sink off") {
		t.Fatalf("a bad topic: %+v (log %q)", s, buf.String())
	}
	s = FromEnv(context.Background(), env(map[string]string{"CARLOS_ALERT_SNS_TOPIC_ARN": testTopicARN}), func(context.Context, string) (Publisher, error) { return nil, errors.New("no credentials") })
	if s.HasWebhook() || s.HasSNS() {
		t.Fatalf("a client that cannot be built: %+v", s)
	}
	s = FromEnv(context.Background(), env(nil), client)
	if s == nil || s.HasWebhook() || s.HasSNS() {
		t.Fatalf("nothing set: %+v", s)
	}
}

// slackText decodes a Slack incoming-webhook body and returns its text,
// failing when the body has any other key: Slack rejects a body it does not
// know, so nothing else may ride along.
func slackText(t *testing.T, body []byte) string {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("slack body %s: %v", body, err)
	}
	text, ok := got["text"].(string)
	if !ok || len(got) != 1 {
		t.Fatalf("slack body %s, want only a text string", body)
	}
	return text
}

// A page to a Slack incoming webhook goes as Slack's {"text"} body, the
// subject in bold over the body (fleet alerts spec §8). SNS is unchanged.
func TestPageSlackBody(t *testing.T) {
	var posts []posted
	pub := &fakeSNS{}
	url := "https://hooks.slack.com/services/T000/B000/XXXX"
	s := &Sinks{WebhookURL: url, Post: poster(&posts, nil), TopicARN: testTopicARN, Pub: pub}
	if err := s.Page(context.Background(), LevelIncident, "carlos move stuck: shop.example", "the body.\nsecond line."); err != nil {
		t.Fatal(err)
	}
	if len(posts) != 1 || posts[0].url != url {
		t.Fatalf("webhook posts: %+v", posts)
	}
	if got, want := slackText(t, posts[0].body), "*carlos move stuck: shop.example*\nthe body.\nsecond line."; got != want {
		t.Fatalf("slack text %q, want %q", got, want)
	}
	if len(pub.in) != 1 || *pub.in[0].Message != "the body.\nsecond line." {
		t.Fatalf("sns publish changed: %+v", pub.in)
	}
}

// Anything that is not an https URL on hooks.slack.com keeps today's
// {"kind":"page"} body, including look-alikes.
func TestPageNonSlackUnchanged(t *testing.T) {
	for _, url := range []string{
		"http://example.test/hook",
		"http://hooks.slack.com/services/T000/B000/XXXX",
		"https://hooks.slack.com.example.test/services/T000",
		"https://example.test/hooks.slack.com/services/T000",
		"https://example.test/?u=https://hooks.slack.com/",
		"not a url",
	} {
		var posts []posted
		s := &Sinks{WebhookURL: url, Post: poster(&posts, nil)}
		if err := s.Page(context.Background(), LevelWarning, "subj", "body"); err != nil {
			t.Fatal(err)
		}
		var got map[string]string
		if len(posts) != 1 || json.Unmarshal(posts[0].body, &got) != nil {
			t.Fatalf("%s: posts %+v", url, posts)
		}
		if got["kind"] != "page" || got["level"] != "warning" || got["subject"] != "subj" || got["body"] != "body" {
			t.Errorf("%s: payload %s, want the page body", url, posts[0].body)
		}
	}
}

func TestIsSlackWebhook(t *testing.T) {
	for url, want := range map[string]bool{
		"https://hooks.slack.com/services/T000/B000/XXXX": true,
		"https://HOOKS.slack.com/services/T000":           true,
		" https://hooks.slack.com/services/T000 ":         true,
		"http://hooks.slack.com/services/T000":            false,
		"https://hooks.slack.com.example.test/services":   false,
		"https://example.test/hooks.slack.com":            false,
		"https://user@example.test/":                      false,
		"":                                                false,
	} {
		if got := IsSlackWebhook(url); got != want {
			t.Errorf("IsSlackWebhook(%q) = %v, want %v", url, got, want)
		}
	}
}

// Slack reads &, < and > as markup (a <!channel> would ping everyone), so
// they are escaped the way Slack documents.
func TestSlackBodyEscapes(t *testing.T) {
	got := slackText(t, SlackBody("a <b> & c", "run carlos promote --retry v1 <channel>"))
	if want := "*a &lt;b&gt; &amp; c*\nrun carlos promote --retry v1 &lt;channel&gt;"; got != want {
		t.Fatalf("slack text %q, want %q", got, want)
	}
}

// PostJSON follows no redirect: a 3xx is the answer, and a non-2xx one is an
// error. The redirect's target is never contacted (fleet alerts constraints,
// outbound HTTP).
func TestPostJSONRefusesRedirect(t *testing.T) {
	var reached atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
	}))
	defer target.Close()
	for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/elsewhere", code)
		}))
		err := PostJSON(hook.URL, []byte(`{}`))
		hook.Close()
		if err == nil {
			t.Errorf("%d: PostJSON returned nil, want a non-2xx error", code)
		}
	}
	if n := reached.Load(); n != 0 {
		t.Fatalf("the redirect target was reached %d times", n)
	}
}

// refusedURL is a URL on 127.0.0.1 whose port nothing listens on, with the
// secret-looking path a Slack incoming webhook has.
func refusedURL(t *testing.T, path string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return "http://" + addr + path
}

// Fix round 1 (R-9 #1): a webhook URL is a secret (a Slack path lets anyone
// post to the channel), and PostJSON's errors are logged, so none of them
// carries it: not a refused connection, not a non-2xx status, not a URL
// that does not parse. Page returns the same error.
func TestPostJSONErrorsCarryNoURL(t *testing.T) {
	const secret = "sekrit-XYZ"
	refused := refusedURL(t, "/services/T000/B000/"+secret)
	err := PostJSON(refused, []byte(`{}`))
	if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), refused) {
		t.Fatalf("refused connection: %v", err)
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Errorf("refused connection lost its cause: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer srv.Close()
	if err := PostJSON(srv.URL+"/services/"+secret, []byte(`{}`)); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("non-2xx: %v", err)
	}
	if err := PostJSON("http://bad host/"+secret, []byte(`{}`)); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("bad url: %v", err)
	}

	s := &Sinks{WebhookURL: refused, Post: PostJSON}
	if err := s.Page(context.Background(), LevelIncident, "subj", "body"); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("page: %v", err)
	}
}

// Every restore-test reason has a label and a value that maps back to it;
// an unknown code, or a value no reason has, has neither.
func TestVerifyReasonValuesRoundTrip(t *testing.T) {
	seen := map[float64]bool{}
	for _, r := range VerifyReasons {
		v := VerifyReasonValue(r.Code)
		if v < 1 || seen[v] {
			t.Errorf("%s: value %v", r.Code, v)
		}
		seen[v] = true
		if l, ok := VerifyReasonLabel(v); !ok || l != r.Label || l == "" {
			t.Errorf("%s: label %q %v", r.Code, l, ok)
		}
	}
	if len(VerifyReasons) != 12 {
		t.Errorf("%d reasons, want the 12 in the copy record", len(VerifyReasons))
	}
	// Append only: a console reads the number a box of any version wrote.
	if v := VerifyReasonValue("storage_unavailable"); v != 11 {
		t.Errorf("storage_unavailable = %v, want 11, after every earlier reason", v)
	}
	if v := VerifyReasonValue("no_such_reason"); v != 0 {
		t.Errorf("unknown code = %v, want 0", v)
	}
	for _, v := range []float64{0, -1, 1.5, float64(len(VerifyReasons) + 1)} {
		if l, ok := VerifyReasonLabel(v); ok {
			t.Errorf("value %v has label %q", v, l)
		}
	}
	for _, rule := range []string{"verify_failed", "verify_unverified", "verify_snapshot", "verify_coverage"} {
		if tx := BoxRuleText[rule]; tx.Title == "" || tx.HowLong == "" || tx.WhatToDo == "" {
			t.Errorf("%s has no rule text: %+v", rule, tx)
		}
	}
}

// ctxSNS publishes only while the page's context is alive, as the SDK
// does, and records what it was handed.
type ctxSNS struct {
	published atomic.Int32
	expired   atomic.Int32
}

func (f *ctxSNS) Publish(ctx context.Context, _ *sns.PublishInput, _ ...func(*sns.Options)) (*sns.PublishOutput, error) {
	if err := ctx.Err(); err != nil {
		f.expired.Add(1)
		return nil, err
	}
	f.published.Add(1)
	return &sns.PublishOutput{}, nil
}

// A webhook that hangs cannot starve SNS on a bounded page (#2053, review
// round 5, P2-2): the sinks run side by side, each within the page's own
// context, so SNS publishes on a live context and PageBounded returns once
// that context ends, with the webhook's failure joined to
// ErrPartlyDelivered.
func TestPageBoundedAHangingWebhookDoesNotStarveSNS(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	pub := &ctxSNS{}
	s := &Sinks{
		WebhookURL: "https://hooks.example.com/x",
		Post: func(string, []byte) error {
			select {
			case <-release:
			case <-time.After(2 * time.Second):
			}
			return errors.New("webhook: post: timeout")
		},
		TopicARN: "arn:aws:sns:eu-west-1:000000000000:alerts",
		Pub:      pub,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := s.PageBounded(ctx, LevelIncident, "subject", "body")
	if took := time.Since(start); took > time.Second {
		t.Fatalf("PageBounded took %v with a 200ms budget", took)
	}
	if pub.published.Load() != 1 || pub.expired.Load() != 0 {
		t.Fatalf("SNS published %d, handed an expired context %d times; want one publish", pub.published.Load(), pub.expired.Load())
	}
	if !errors.Is(err, ErrPartlyDelivered) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("PageBounded = %v, want the webhook's deadline joined with ErrPartlyDelivered", err)
	}
}

// hangingHook is a real webhook that holds each post until the client goes
// away (gone) or the test ends; arrived closes as the first post comes in.
func hangingHook(t *testing.T) (s *Sinks, arrived, gone chan struct{}) {
	arrived, gone = make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body) // the server notices a client gone only once the body is read
		once.Do(func() { close(arrived) })
		select {
		case <-r.Context().Done(): // the client went away
			close(gone)
		case <-release:
		}
	}))
	t.Cleanup(hook.Close)
	t.Cleanup(func() { close(release) }) // runs first
	return FromEnv(context.Background(), func(k string) string {
		if k == "CARLOS_ALERT_WEBHOOK" {
			return hook.URL
		}
		return ""
	}, nil), arrived, gone
}

// #2053 round 12 (Astra P2-4): a bounded page's webhook post ends with its
// context, against a real server that hangs. Before, the post ran on for
// its own five seconds after the page had given up, and a sink that
// answered in that time delivered a page its caller had counted as failed.
func TestPageBoundedPostEndsWithItsContext(t *testing.T) {
	s, arrived, gone := hangingHook(t)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- s.PageBounded(ctx, LevelIncident, "subject", "body") }()
	<-arrived
	cancel()
	if err := <-errc; err == nil {
		t.Fatal("a page whose context ended reports delivered")
	}
	select {
	case <-gone:
	case <-time.After(2 * time.Second):
		t.Fatal("the webhook post ran on after the page's context ended")
	}
}

// Round 13 (Astra P2): an ordinary page behaves as on main, result
// included: with its context already ended it still reaches the webhook,
// and a webhook that answers 200 makes it nil, so a caller that records
// the attempt does not count a delivered page as failed and repeat it.
func TestPageWithAnEndedContextStillPosts(t *testing.T) {
	var posts atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		posts.Add(1)
	}))
	t.Cleanup(hook.Close)
	s := FromEnv(context.Background(), func(k string) string {
		if k == "CARLOS_ALERT_WEBHOOK" {
			return hook.URL
		}
		return ""
	}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Page(ctx, LevelIncident, "subject", "body"); err != nil || posts.Load() != 1 {
		t.Fatalf("Page with an ended context: err %v, %d posts; want nil and the one post the webhook answered 200", err, posts.Load())
	}
}
