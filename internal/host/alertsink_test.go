package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/sns"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
)

// fakeSNS records every Publish and can be told to fail. It is the only SNS
// the tests in this file ever talk to.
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

var sinkTestAt = time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)

func TestFormatAlertFireAndClear(t *testing.T) {
	rules := metrics.DefaultRules()
	cases := []struct {
		name        string
		ev          metrics.Event
		subjectHas  []string
		bodyHas     []string
		subjectNot  []string
		bodyNotHave []string
	}{
		{
			name:       "disk fires",
			ev:         metrics.Event{Rule: "disk", Firing: true, Value: 0.917, Box: "ada-stargazing"},
			subjectHas: []string{"carlos alert", "disk", "92%", "ada-stargazing"},
			bodyHas:    []string{"disk", "92%", "ada-stargazing", "90%", "2026-10-05 12:00 UTC", "clears"},
		},
		{
			name:       "disk clears",
			ev:         metrics.Event{Rule: "disk", Firing: false, Value: 0.30, Box: "ada-stargazing"},
			subjectHas: []string{"carlos alert cleared", "disk", "30%", "ada-stargazing"},
			bodyHas:    []string{"back", "30%", "ada-stargazing"},
		},
		{
			name:       "restarts fires and names the unit",
			ev:         metrics.Event{Rule: "restarts@carlos-litestream.service", Firing: true, Value: 6, Box: "box-a"},
			subjectHas: []string{"carlos alert", "carlos-litestream.service", "restarted 6 times", "10 minutes", "box-a"},
			bodyHas: []string{"carlos-litestream.service", "more than 3 restarts in 10 minutes", "clears",
				// The rule's own lines, looked up by its kind, and the footer
				// naming the unit beside the rule's display name.
				alerting.BoxRuleText["restarts"].HowLong, alerting.BoxRuleText["restarts"].WhatToDo,
				"rule: Restart loop (carlos-litestream.service)\n"},
		},
		{
			name:       "restarts clears",
			ev:         metrics.Event{Rule: "restarts@carlos-litestream.service", Firing: false, Value: 0, Box: "box-a"},
			subjectHas: []string{"carlos alert cleared", "carlos-litestream.service", "stopped restarting", "box-a"},
			bodyHas:    []string{"carlos-litestream.service", "stopped restarting"},
		},
		{
			name:       "mem fires with its sustain window",
			ev:         metrics.Event{Rule: "mem", Firing: true, Value: 0.94, Box: "box-a"},
			subjectHas: []string{"memory", "94%", "box-a"},
			bodyHas:    []string{"10 minutes", "90%"},
		},
		{
			name:       "cpu fires with its sustain window",
			ev:         metrics.Event{Rule: "cpu", Firing: true, Value: 0.97, Box: "box-a"},
			subjectHas: []string{"cpu", "97%", "box-a"},
			bodyHas:    []string{"15 minutes", "95%"},
		},
		{
			name:       "lag is seconds not a percentage",
			ev:         metrics.Event{Rule: "lag", Firing: true, Value: 1200, Box: "box-a"},
			subjectHas: []string{"lag", "1200 seconds"},
			subjectNot: []string{"%"},
			bodyHas:    []string{"900 seconds"},
		},
		{
			name:       "an unknown rule still reads",
			ev:         metrics.Event{Rule: "newrule", Firing: true, Value: 0.5, Box: "box-a"},
			subjectHas: []string{"newrule", "box-a"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			subject, body := formatAlert(rules, sinkTestAt, c.ev)
			for _, w := range c.subjectHas {
				if !strings.Contains(subject, w) {
					t.Errorf("subject %q missing %q", subject, w)
				}
			}
			for _, w := range c.subjectNot {
				if strings.Contains(subject, w) {
					t.Errorf("subject %q should not contain %q", subject, w)
				}
			}
			for _, w := range c.bodyHas {
				if !strings.Contains(body, w) {
					t.Errorf("body missing %q:\n%s", w, body)
				}
			}
			// SNS rejects a subject over 100 chars, or with a newline or
			// any non-printable-ASCII byte; the mail would never be sent.
			if len(subject) == 0 || len(subject) > 100 {
				t.Errorf("subject length %d, want 1..100: %q", len(subject), subject)
			}
			for _, r := range subject {
				if r < 0x20 || r > 0x7e {
					t.Errorf("subject has a character SNS refuses: %q", subject)
					break
				}
			}
			for _, s := range []string{subject, body} {
				if strings.ContainsRune(s, '\u2014') || strings.ContainsRune(s, '\u2013') {
					t.Errorf("em or en dash in copy: %q", s)
				}
			}
		})
	}
}

// TestFormatAlertCarriesNoSecrets: the message is the event, the rule's
// level and a time. No URL, ARN, credential, or env value can reach it,
// because nothing but those three inputs is passed in.
func TestFormatAlertCarriesNoSecrets(t *testing.T) {
	subject, body := formatAlert(metrics.DefaultRules(), sinkTestAt,
		metrics.Event{Rule: "disk", Firing: true, Value: 0.95, Box: "box-a"})
	for _, banned := range []string{"http", "arn:", "secret", "token", "key", "password"} {
		if strings.Contains(strings.ToLower(subject+body), banned) {
			t.Errorf("message contains %q:\n%s\n%s", banned, subject, body)
		}
	}
}

func TestAlertSinksDeliverSNSOnly(t *testing.T) {
	pub := &fakeSNS{}
	counts := &alertCounters{}
	s := newAlertSinks("", nil, testTopicARN, pub, counts)
	s.deliver(context.Background(), metrics.DefaultRules(), sinkTestAt,
		metrics.Event{Rule: "disk", Firing: true, Value: 0.95, Box: "box-a"})
	if len(pub.in) != 1 {
		t.Fatalf("publishes = %d, want 1", len(pub.in))
	}
	in := pub.in[0]
	if got := deref(in.TopicArn); got != testTopicARN {
		t.Errorf("TopicArn = %q", got)
	}
	if !strings.Contains(deref(in.Subject), "disk") || !strings.Contains(deref(in.Message), "box-a") {
		t.Errorf("subject/message not readable: %q / %q", deref(in.Subject), deref(in.Message))
	}
	if counts.sns.Load() != 0 || counts.webhook.Load() != 0 {
		t.Errorf("no failures expected, got sns=%d webhook=%d", counts.sns.Load(), counts.webhook.Load())
	}
}

func TestAlertSinksDeliverWebhookOnlyIsUnchanged(t *testing.T) {
	var posts [][]byte
	var urls []string
	post := func(url string, body []byte) error {
		urls = append(urls, url)
		posts = append(posts, body)
		return nil
	}
	s := newAlertSinks("http://example.test/hook", post, "", nil, &alertCounters{})
	s.deliver(context.Background(), metrics.DefaultRules(), sinkTestAt,
		metrics.Event{Rule: "disk", Firing: true, Value: 0.95, Box: "box-a"})
	if len(posts) != 1 || urls[0] != "http://example.test/hook" {
		t.Fatalf("posts = %d urls = %v", len(posts), urls)
	}
	if string(posts[0]) != `{"rule":"disk","firing":true,"value":0.95,"box":"box-a"}` {
		t.Errorf("webhook payload changed: %s", posts[0])
	}
}

func TestAlertSinksBothAreUsed(t *testing.T) {
	pub := &fakeSNS{}
	posts := 0
	post := func(string, []byte) error { posts++; return nil }
	s := newAlertSinks("http://example.test/hook", post, testTopicARN, pub, &alertCounters{})
	s.deliver(context.Background(), metrics.DefaultRules(), sinkTestAt,
		metrics.Event{Rule: "mem", Firing: true, Value: 0.95, Box: "box-a"})
	if posts != 1 || len(pub.in) != 1 {
		t.Errorf("webhook posts = %d, sns publishes = %d, want 1 and 1", posts, len(pub.in))
	}
}

func TestAlertSinksNoneConfiguredDoesNothing(t *testing.T) {
	s := newAlertSinks("", nil, "", nil, &alertCounters{})
	s.deliver(context.Background(), metrics.DefaultRules(), sinkTestAt,
		metrics.Event{Rule: "disk", Firing: true, Value: 0.95, Box: "box-a"})
	var nilSinks *alertSinks
	nilSinks.deliver(context.Background(), metrics.DefaultRules(), sinkTestAt,
		metrics.Event{Rule: "disk", Firing: true, Value: 0.95, Box: "box-a"})
}

// TestAlertSinksSNSFailureIsCountedAndNeverBlocksTheWebhook: a failing sink
// is logged and counted, the other sink still runs, and nothing panics or
// returns an error that could fail the tick.
func TestAlertSinksSNSFailureIsCountedAndNeverBlocksTheWebhook(t *testing.T) {
	pub := &fakeSNS{err: errors.New("AccessDenied: not authorized to perform sns:Publish")}
	posts := 0
	post := func(string, []byte) error { posts++; return nil }
	counts := &alertCounters{}
	s := newAlertSinks("http://example.test/hook", post, testTopicARN, pub, counts)
	s.deliver(context.Background(), metrics.DefaultRules(), sinkTestAt,
		metrics.Event{Rule: "disk", Firing: true, Value: 0.95, Box: "box-a"})
	if posts != 1 {
		t.Errorf("webhook posts = %d, want 1 even though sns failed", posts)
	}
	if counts.sns.Load() != 1 {
		t.Errorf("sns failures = %d, want 1", counts.sns.Load())
	}
	if counts.webhook.Load() != 0 {
		t.Errorf("webhook failures = %d, want 0", counts.webhook.Load())
	}
}

func TestAlertSinksWebhookFailureIsCounted(t *testing.T) {
	pub := &fakeSNS{}
	post := func(string, []byte) error { return errors.New("boom") }
	counts := &alertCounters{}
	s := newAlertSinks("http://example.test/hook", post, testTopicARN, pub, counts)
	s.deliver(context.Background(), metrics.DefaultRules(), sinkTestAt,
		metrics.Event{Rule: "disk", Firing: true, Value: 0.95, Box: "box-a"})
	if counts.webhook.Load() != 1 || len(pub.in) != 1 {
		t.Errorf("webhook failures = %d (want 1), sns publishes = %d (want 1)", counts.webhook.Load(), len(pub.in))
	}
}

// TestAlertTickDeliversThroughSinks: alertTick hands each transition to the
// sinks exactly once, and a steady state sends nothing more.
func TestAlertTickDeliversThroughSinks(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	statePath := filepath.Join(t.TempDir(), "monitor", "alerts.json")
	box := "box-a"
	rules := metrics.DefaultRules()
	st := &metrics.AlertState{V: 1, Box: box, Rules: map[string]metrics.RuleState{}}
	pub := &fakeSNS{}
	sinks := newAlertSinks("", nil, testTopicARN, pub, &alertCounters{})

	disk := 0.95
	latest := metrics.Sample{At: sinkTestAt, Host: metrics.HostSample{DiskFrac: &disk}}
	if err := alertTick(ctx, store, box, rules, st, latest, alertReadings{}, statePath, sinks, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := alertTick(ctx, store, box, rules, st, latest, alertReadings{}, statePath, sinks, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(pub.in) != 1 {
		t.Fatalf("publishes = %d, want 1 (second tick has no transition)", len(pub.in))
	}
	if !strings.Contains(deref(pub.in[0].Message), box) {
		t.Errorf("message does not name the box: %q", deref(pub.in[0].Message))
	}

	// Clearing is a transition too.
	low := 0.30
	cleared := metrics.Sample{At: sinkTestAt.Add(time.Minute), Host: metrics.HostSample{DiskFrac: &low}}
	if err := alertTick(ctx, store, box, rules, st, cleared, alertReadings{}, statePath, sinks, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(pub.in) != 2 || !strings.Contains(deref(pub.in[1].Subject), "cleared") {
		t.Errorf("clear not published: %d publishes", len(pub.in))
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Errorf("state not persisted: %v", err)
	}
}

func TestParseAlertTopicARN(t *testing.T) {
	cases := []struct {
		in         string
		wantRegion string
		wantErr    bool
	}{
		{testTopicARN, "eu-west-1", false},
		{"arn:aws:sns:ap-southeast-2:271376211898:carlos-flagship-au-alerts", "ap-southeast-2", false},
		{"  " + testTopicARN + "\n", "eu-west-1", false},
		{"", "", true},
		{"not-an-arn", "", true},
		{"arn:aws:s3:::some-bucket", "", true},
		{"arn:aws:sqs:eu-west-1:271376211898:queue", "", true},
		{"arn:aws:sns:::topic", "", true},
		{"arn:aws:sns:eu-west-1:271376211898:", "", true},
		// A subscription ARN is topic ARN plus ":<subscription-id>". It is
		// an sns ARN with all the right fields, and publishing to it fails.
		{testTopicARN + ":8f4c0e7a-1b2c-4d3e-9f50-0123456789ab", "", true},
		{"arn:aws:sns:eu-west-1:271376211898:topic:subscription-id", "", true},
		{"arn:aws:sns:eu-west-1:271376211898:a:b", "", true},
		{"arn:aws:sns:eu-west-1:271376211898:name.fifo", "", true},
		{"arn:aws:sns:eu-west-1:271376211898:bad name", "", true},
		{"arn:aws:sns:eu-west-1:27137621189:carlos-alerts", "", true},
		{"arn:aws:sns:eu-west-1:abcdefghijkl:carlos-alerts", "", true},
		{"arn:aws:sns:eu-west-1:271376211898:carlos-alerts\nx", "", true},
		{"arn:aws:sns:eu-west-1:271376211898:*", "", true},
	}
	for _, c := range cases {
		region, err := parseAlertTopicARN(c.in)
		if (err != nil) != c.wantErr || region != c.wantRegion {
			t.Errorf("parseAlertTopicARN(%q) = %q, %v; want %q, err=%v", c.in, region, err, c.wantRegion, c.wantErr)
		}
	}
}

func TestAlertDeliveryProbe(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	counts := &alertCounters{}
	got := alertDeliveryProbe(env(nil), counts, 1000)
	if got.Webhook || got.SNS || got.Delivered() {
		t.Errorf("nothing set: %+v, want nothing delivered", got)
	}

	got = alertDeliveryProbe(env(map[string]string{"CARLOS_ALERT_WEBHOOK": "http://x"}), counts, 1000)
	if !got.Webhook || got.SNS || !got.Delivered() {
		t.Errorf("webhook only: %+v", got)
	}

	// A valid ARN alone is not a sink until buildAlertSinks has built the
	// client: before that (a stalled build, or a metrics loop that exited
	// first) the box must not claim sns.
	got = alertDeliveryProbe(env(map[string]string{"CARLOS_ALERT_SNS_TOPIC_ARN": testTopicARN}), counts, 1000)
	if got.SNS || got.SNSUnavailable || got.Delivered() {
		t.Errorf("sink not yet built must not read as sns: %+v", got)
	}

	counts.snsInit.Store(snsInitOK)
	got = alertDeliveryProbe(env(map[string]string{"CARLOS_ALERT_SNS_TOPIC_ARN": testTopicARN}), counts, 1000)
	if got.Webhook || !got.SNS || !got.Delivered() {
		t.Errorf("sns only: %+v", got)
	}

	// A malformed ARN is not a sink: the box has nowhere to deliver, and
	// the snapshot must say so rather than claim an sns sink it cannot use.
	got = alertDeliveryProbe(env(map[string]string{"CARLOS_ALERT_SNS_TOPIC_ARN": "nonsense"}), counts, 1000)
	if got.SNS || got.Delivered() {
		t.Errorf("bad arn counted as a sink: %+v", got)
	}

	counts.sns.Add(3)
	counts.webhook.Add(2)
	got = alertDeliveryProbe(env(map[string]string{"CARLOS_ALERT_SNS_TOPIC_ARN": testTopicARN}), counts, 1000)
	if got.SNSFailures != 3 || got.WebhookFailures != 2 {
		t.Errorf("failure counts not carried: %+v", got)
	}
}

// The engine-beat answer rides the alerts block: absent with the env unset,
// on for a non-root agent with a usable path, and off with the reason for a
// root-run one (Paul's ruling, 2026-10-31).
func TestAlertDeliveryProbeEngineBeat(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	beat := map[string]string{"CARLOS_ALERT_ENGINE_BEAT": "/data/console/alert-engine.beat"}
	cases := []struct {
		name    string
		env     map[string]string
		euid    int
		want    string
		wantWhy string
	}{
		{"unset", nil, 1000, "", ""},
		{"unset as root", nil, 0, "", ""},
		{"armed", beat, 1000, "on", ""},
		{"root", beat, 0, "off", "agent runs as root, so the backstop is off"},
		{"relative path", map[string]string{"CARLOS_ALERT_ENGINE_BEAT": "alert-engine.beat"}, 1000, "off", "CARLOS_ALERT_ENGINE_BEAT is not an absolute path"},
	}
	for _, c := range cases {
		got := alertDeliveryProbe(env(c.env), &alertCounters{}, c.euid)
		if got.EngineBeat != c.want || got.EngineBeatWhy != c.wantWhy {
			t.Errorf("%s: engine beat %q (%q), want %q (%q)", c.name, got.EngineBeat, got.EngineBeatWhy, c.want, c.wantWhy)
		}
	}
}

// TestBoxDeliverSlackBody: with a Slack incoming-webhook URL the box posts
// Slack's {"text"} body (the email's subject in bold over its body), not the
// raw event Slack would reject (fleet alerts spec §8). Release refusals take
// the same shape. Any other URL keeps the event JSON.
func TestBoxDeliverSlackBody(t *testing.T) {
	var bodies [][]byte
	post := func(_ string, body []byte) error { bodies = append(bodies, body); return nil }
	s := newAlertSinks("https://hooks.slack.com/services/T000/B000/XXXX", post, "", nil, &alertCounters{})
	ev := metrics.Event{Rule: "disk", Firing: true, Value: 0.95, Box: "box-a"}
	s.deliver(context.Background(), metrics.DefaultRules(), sinkTestAt, ev)
	if len(bodies) != 1 {
		t.Fatalf("posts = %d, want 1", len(bodies))
	}
	var got map[string]any
	if err := json.Unmarshal(bodies[0], &got); err != nil || len(got) != 1 {
		t.Fatalf("slack body %s: %v, want only text", bodies[0], err)
	}
	subject, message := formatAlert(metrics.DefaultRules(), sinkTestAt, ev)
	if want := "*" + subject + "*\n" + message; got["text"] != want {
		t.Fatalf("slack text %q, want %q", got["text"], want)
	}

	s.deliverRelease(context.Background(), release.Refusal{Host: "shop.example", Version: "v2", RestoredVersion: "v1", Recovered: true, RefusedAt: sinkTestAt, Reason: "did not start"})
	got = nil
	if len(bodies) != 2 || json.Unmarshal(bodies[1], &got) != nil || len(got) != 1 {
		t.Fatalf("release refusal slack body: %s", bodies[len(bodies)-1])
	}
	if text, _ := got["text"].(string); !strings.HasPrefix(text, "*shop.example: v2 did not start, rolled back to v1*\n") {
		t.Fatalf("release refusal slack text %q", text)
	}

	bodies = nil
	webhookSinks("https://example.test/hook", post).deliver(context.Background(), metrics.DefaultRules(), sinkTestAt, ev)
	var raw metrics.Event
	if len(bodies) != 1 || json.Unmarshal(bodies[0], &raw) != nil || raw != ev {
		t.Fatalf("non-slack body %s, want the event", bodies)
	}
}

// Fix round 1 (R-9 #1): a failed post through the production webhook post
// logs no part of the webhook URL. A Slack incoming-webhook path is a
// secret, and the journal is not.
func TestBoxDeliverLogsNoWebhookURL(t *testing.T) {
	const secret = "sekrit-XYZ"
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := "http://" + l.Addr().String() + "/services/T000/B000/" + secret
	l.Close()

	buf := captureLogBuffer(t)

	counts := &alertCounters{}
	s := newAlertSinks(refused, httpPostWebhook, "", nil, counts)
	s.deliver(context.Background(), metrics.DefaultRules(), sinkTestAt,
		metrics.Event{Rule: "disk", Firing: true, Value: 0.95, Box: "box-a"})
	s.deliverRelease(context.Background(), release.Refusal{Host: "shop.example", Version: "v2", RefusedAt: sinkTestAt})
	err = s.PageOperator(context.Background(), "incident", "subj", "body")

	if counts.webhook.Load() != 3 {
		t.Fatalf("webhook failures = %d, want 3 (the posts must have failed)", counts.webhook.Load())
	}
	if !strings.Contains(buf.String(), "alert webhook post") {
		t.Fatalf("no failure was logged: %q", buf.String())
	}
	if strings.Contains(buf.String(), secret) {
		t.Fatalf("the journal carries the webhook URL: %q", buf.String())
	}
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("page error: %v", err)
	}
}

// fakeClientFactory is the buildAlertSinks seam: it records the region it
// was asked for and either hands back a fake or fails.
type fakeClientFactory struct {
	regions []string
	err     error
	pub     *fakeSNS
}

func (f *fakeClientFactory) build(_ context.Context, region string) (snsPublisher, error) {
	f.regions = append(f.regions, region)
	if f.err != nil {
		return nil, f.err
	}
	return f.pub, nil
}

func TestBuildAlertSinksInitialisedSNS(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	counts := &alertCounters{}
	f := &fakeClientFactory{pub: &fakeSNS{}}
	sinks := buildAlertSinks(context.Background(), env(map[string]string{"CARLOS_ALERT_SNS_TOPIC_ARN": testTopicARN}), counts, f.build)
	if len(f.regions) != 1 || f.regions[0] != "eu-west-1" {
		t.Fatalf("client built for %v, want the ARN's region eu-west-1", f.regions)
	}
	sinks.deliver(context.Background(), metrics.DefaultRules(), sinkTestAt,
		metrics.Event{Rule: "disk", Firing: true, Value: 0.95, Box: "box-a"})
	if len(f.pub.in) != 1 {
		t.Fatalf("publishes = %d, want 1", len(f.pub.in))
	}
	got := alertDeliveryProbe(env(map[string]string{"CARLOS_ALERT_SNS_TOPIC_ARN": testTopicARN}), counts, 1000)
	if !got.SNS || got.SNSUnavailable || got.SNSFailures != 0 {
		t.Errorf("a working sink must read as sns: %+v", got)
	}
}

// TestBuildAlertSinksClientFailureIsVisible is the review's finding: with a
// valid ARN in the env but a client that cannot be built (no region, bad
// profile), the sink is off. The status probe must say so, not report the
// env as if it were a working sink with zero failures.
func TestBuildAlertSinksClientFailureIsVisible(t *testing.T) {
	envMap := map[string]string{"CARLOS_ALERT_SNS_TOPIC_ARN": testTopicARN}
	env := func(k string) string { return envMap[k] }
	counts := &alertCounters{}
	f := &fakeClientFactory{err: errors.New("failed to get shared config profile")}
	sinks := buildAlertSinks(context.Background(), env, counts, f.build)
	// Delivering must neither panic nor publish.
	sinks.deliver(context.Background(), metrics.DefaultRules(), sinkTestAt,
		metrics.Event{Rule: "disk", Firing: true, Value: 0.95, Box: "box-a"})

	got := alertDeliveryProbe(env, counts, 1000)
	if got.SNS || !got.SNSUnavailable || got.Delivered() {
		t.Errorf("failed init must read as unavailable and not delivered: %+v", got)
	}
	if got.SNSFailures < 1 {
		t.Errorf("failed init must be counted, got %d", got.SNSFailures)
	}

	// With a webhook as well, the box still delivers, and says what is wrong.
	envMap["CARLOS_ALERT_WEBHOOK"] = "http://example.test/hook"
	got = alertDeliveryProbe(env, counts, 1000)
	if !got.Webhook || got.SNS || !got.SNSUnavailable || !got.Delivered() {
		t.Errorf("webhook alone must still deliver: %+v", got)
	}
}

func TestBuildAlertSinksBadARNIsNotASinkAndBuildsNoClient(t *testing.T) {
	counts := &alertCounters{}
	f := &fakeClientFactory{pub: &fakeSNS{}}
	env := func(k string) string {
		if k == "CARLOS_ALERT_SNS_TOPIC_ARN" {
			return testTopicARN + ":subscription-id"
		}
		return ""
	}
	buildAlertSinks(context.Background(), env, counts, f.build)
	if len(f.regions) != 0 {
		t.Errorf("a subscription ARN must not build a client: %v", f.regions)
	}
	got := alertDeliveryProbe(env, counts, 1000)
	if got.SNS || got.Delivered() {
		t.Errorf("subscription ARN counted as a sink: %+v", got)
	}
}

func TestBuildAlertSinksNothingConfigured(t *testing.T) {
	counts := &alertCounters{}
	f := &fakeClientFactory{pub: &fakeSNS{}}
	buildAlertSinks(context.Background(), func(string) string { return "" }, counts, f.build)
	if len(f.regions) != 0 {
		t.Errorf("no ARN set, yet a client was built: %v", f.regions)
	}
	got := alertDeliveryProbe(func(string) string { return "" }, counts, 1000)
	if got.Delivered() || got.SNSUnavailable {
		t.Errorf("nothing configured: %+v", got)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// The box's own text is the approved copy (fleet alerts copy review, ruling
// R-31): the rule is named by its display name, a fire carries the rule's
// "how long you have" and "what to do" lines, and no line names a channel.
func TestFormatAlertApprovedCopy(t *testing.T) {
	rules := metrics.DefaultRules()
	fire := func(rule string, v float64) (string, string) {
		return formatAlert(rules, sinkTestAt, metrics.Event{Rule: rule, Firing: true, Value: v, Box: "box-a"})
	}
	clear := func(rule string) (string, string) {
		return formatAlert(rules, sinkTestAt, metrics.Event{Rule: rule, Firing: false, Value: 0.3, Box: "box-a"})
	}

	subject, body := fire("disk_eta", 52)
	if want := "carlos alert: the disk on box-a is filling up"; subject != want {
		t.Errorf("disk_eta subject = %q, want %q", subject, want)
	}
	for _, want := range []string{
		"Reading: 52 hours to full.\n",
		"How long you have: The last reading gives the time to full.\n",
		"What to do: Free space on it, or give it a bigger disk before it is full.\n",
		"it will be reported again when it clears.\n",
		"\nrule: Disk full forecast\nbox: box-a\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("disk_eta body lacks %q:\n%s", want, body)
		}
	}
	subject, body = fire("engine_silent", 0)
	if want := "carlos alert: the alert engine on box-a has gone quiet"; subject != want {
		t.Errorf("engine_silent subject = %q, want %q", subject, want)
	}
	for _, want := range []string{
		"How long you have: Until it runs again, the console sends no alerts. Each box still sends its own.\n",
		"What to do: Check the console service on that box and restart it if it is stuck.\n",
		"\nrule: Alert engine silent\nbox: box-a\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("engine_silent body lacks %q:\n%s", want, body)
		}
	}
	if subject, _ = clear("disk_eta"); subject != "carlos alert cleared: the disk on box-a is no longer filling up" {
		t.Errorf("disk_eta clear subject = %q", subject)
	}
	if subject, _ = clear("engine_silent"); subject != "carlos alert cleared: the alert engine on box-a is running again" {
		t.Errorf("engine_silent clear subject = %q", subject)
	}
	// A rule this agent has no name for keeps its ID, and has no lines.
	if subject, body = fire("newrule", 0.5); subject != "carlos alert: newrule is firing on box-a" || strings.Contains(body, "How long") {
		t.Errorf("unknown rule: %q\n%s", subject, body)
	}

	for _, rule := range []string{"disk", "mem", "cpu", "lag", "geoip", "disk_eta", "engine_silent", "newrule"} {
		for _, firing := range []bool{true, false} {
			for _, v := range []float64{0, 1, 2, 3, 4, 5, 6, 0.5} {
				subject, body := formatAlert(rules, sinkTestAt, metrics.Event{Rule: rule, Firing: firing, Value: v, Box: "box-a"})
				for _, s := range []string{subject, body} {
					if strings.Contains(s, "%!") || strings.Contains(strings.ToLower(s), "email") || strings.Contains(strings.ToLower(s), "slack") {
						t.Errorf("%s firing=%v value=%v: debris, or a channel promised: %q", rule, firing, v, s)
					}
					if rule != "newrule" && strings.Contains(s, "rule: "+rule+"\n") {
						t.Errorf("%s: the footer names the raw rule ID: %q", rule, s)
					}
				}
			}
		}
	}
}

// #2053 round 12: the agent's own sinks post a page under its context, so
// a page given up on is not delivered after all (alerting.PostJSONContext).
func TestBuildAlertSinksPostsPagesUnderTheirContext(t *testing.T) {
	env := func(k string) string { return map[string]string{"CARLOS_ALERT_WEBHOOK": "http://example.test/hook"}[k] }
	sinks := buildAlertSinks(context.Background(), env, &alertCounters{}, (&fakeClientFactory{}).build)
	if sinks.sinks.PostContext == nil {
		t.Fatal("the agent's webhook posts pages with no context")
	}
}
