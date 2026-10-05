package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sns"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/status"
)

// Alert sinks: where a firing or clearing transition from metrics.Evaluate
// goes once alertTick has published the new state to the bucket.
//
// Two sinks, either, both, or neither:
//
//	CARLOS_ALERT_WEBHOOK        the event as JSON, POSTed (httpPostWebhook)
//	CARLOS_ALERT_SNS_TOPIC_ARN  a plain-text subject and message, published
//	                            to that SNS topic with the box's instance role
//
// SNS is here because a webhook cannot reach it: Publish needs a SigV4
// signature, which only the AWS SDK on a box holding the role can make. The
// flagship's topics (carlos-flagship-<region>-alerts) already carry confirmed
// email subscriptions, so this is the path from a disk at 91% to an inbox
// (discussion #192).
//
// Delivery is best effort and never fatal. A sink that fails is logged and
// counted, the other sink still runs, and the tick carries on. Failed sends
// are not rescheduled by a later tick: Evaluate emits an event only on a
// transition, so the next tick has no event to resend. (The SDK itself tries a
// retryable failure up to three times inside one publish, and a failed bucket
// write in alertTick repeats the whole transition next tick, delivery
// included.) The count is what makes a lost send visible, through
// status.AlertDelivery in the box snapshot.

// snsPublisher is the one SNS call this file makes.
type snsPublisher interface {
	Publish(context.Context, *sns.PublishInput, ...func(*sns.Options)) (*sns.PublishOutput, error)
}

// alertPublishTimeout bounds one SNS publish, so a black-holed endpoint
// cannot hold the 60 second sampler tick for the SDK's own default retries.
const alertPublishTimeout = 10 * time.Second

// alertCounters counts failed sends since the process started, and holds the
// one fact the status loop cannot derive from the env: whether the SNS client
// was actually built. They are separate goroutines, so this is their seam.
type alertCounters struct {
	webhook atomic.Int64
	sns     atomic.Int64
	// snsInit is snsInitUnknown until buildAlertSinks has run for a valid
	// topic ARN, then snsInitOK or snsInitFailed.
	snsInit atomic.Int32
}

const (
	snsInitUnknown int32 = iota
	snsInitOK
	snsInitFailed
)

// processAlertCounters is the process-wide count the metrics loop writes
// and the status loop reads. They are separate goroutines with no other
// shared state, so this is the seam between them.
var processAlertCounters alertCounters

// alertSinks is the configured delivery for one agent.
type alertSinks struct {
	webhookURL string
	post       func(url string, body []byte) error
	topicARN   string
	pub        snsPublisher
	counts     *alertCounters
}

// newAlertSinks builds a sink set. An empty webhookURL or topicARN switches
// that sink off; a nil publisher does the same for SNS.
func newAlertSinks(webhookURL string, post func(url string, body []byte) error,
	topicARN string, pub snsPublisher, counts *alertCounters) *alertSinks {
	if counts == nil {
		counts = &processAlertCounters
	}
	return &alertSinks{webhookURL: webhookURL, post: post, topicARN: topicARN, pub: pub, counts: counts}
}

// deliver sends one transition to every configured sink. Safe on a nil
// receiver, which means "no sinks".
func (a *alertSinks) deliver(ctx context.Context, rules metrics.Rules, at time.Time, ev metrics.Event) {
	if a == nil {
		return
	}
	if a.webhookURL != "" && a.post != nil {
		evBody, err := json.Marshal(ev)
		if err != nil {
			log.Printf("host: alert event %s: marshal: %v", ev.Rule, err)
		} else if err := a.post(a.webhookURL, evBody); err != nil {
			a.counts.webhook.Add(1)
			log.Printf("host: alert webhook post (rule %s): %v", ev.Rule, err)
		}
	}
	if a.topicARN != "" && a.pub != nil {
		subject, message := formatAlert(rules, at, ev)
		pctx, cancel := context.WithTimeout(ctx, alertPublishTimeout)
		defer cancel()
		_, err := a.pub.Publish(pctx, &sns.PublishInput{
			TopicArn: &a.topicARN,
			Subject:  &subject,
			Message:  &message,
		})
		if err != nil {
			a.counts.sns.Add(1)
			log.Printf("host: alert sns publish (rule %s): %v", ev.Rule, err)
		}
	}
}

// topicARNPattern is the whole shape of a standard SNS topic ARN: partition,
// region, a 12 digit account, and a topic name that is only letters, digits,
// hyphen and underscore. The name has no colon, so a subscription ARN
// (topic ARN plus ":<subscription-id>") does not match, and no dot, so FIFO
// topics (which need a message group id this sink does not send) do not
// either.
var topicARNPattern = regexp.MustCompile(`^arn:aws(-cn|-us-gov)?:sns:([a-z0-9-]+):[0-9]{12}:[A-Za-z0-9_-]{1,256}$`)

// parseAlertTopicARN checks CARLOS_ALERT_SNS_TOPIC_ARN and returns the
// region the topic lives in. SNS is regional and a topic is reached only
// through its own region's endpoint, so the region is read from the ARN and
// not from AWS_REGION (host.env pins that to the deployment bucket's region
// on every flagship box, which would aim three of the four at the wrong
// place).
func parseAlertTopicARN(s string) (region string, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("empty")
	}
	a, err := arn.Parse(s)
	if err != nil {
		return "", err
	}
	if a.Service != "sns" {
		return "", fmt.Errorf("service %q, want sns", a.Service)
	}
	if !topicARNPattern.MatchString(s) {
		return "", errors.New("not a topic arn (want arn:aws:sns:<region>:<12 digit account>:<topic name>)")
	}
	return a.Region, nil
}

// alertDeliveryProbe is the box's answer to "do my alert rules have anywhere
// to go". The webhook and the ARN's shape come from the same env
// buildAlertSinks reads; whether the SNS client was actually built comes from
// counts, which buildAlertSinks fills in. So the snapshot reports the sink the
// agent really holds: a topic ARN that does not parse is not a sink, and one
// whose client failed to build reads SNS=false, SNSUnavailable=true.
func alertDeliveryProbe(getenv func(string) string, counts *alertCounters) *status.AlertDelivery {
	if counts == nil {
		counts = &processAlertCounters
	}
	out := &status.AlertDelivery{
		Webhook:         strings.TrimSpace(getenv("CARLOS_ALERT_WEBHOOK")) != "",
		WebhookFailures: counts.webhook.Load(),
		SNSFailures:     counts.sns.Load(),
	}
	if _, err := parseAlertTopicARN(getenv("CARLOS_ALERT_SNS_TOPIC_ARN")); err == nil {
		// Only an initialised client is a sink. snsInitUnknown (not built
		// yet, or the metrics loop never got there) is neither available
		// nor unavailable: the box has no working SNS sink to report.
		switch counts.snsInit.Load() {
		case snsInitOK:
			out.SNS = true
		case snsInitFailed:
			out.SNSUnavailable = true
		}
	}
	return out
}

// snsClientFactory builds the publisher for a region. It is a parameter so
// tests can make client construction fail without an AWS config.
type snsClientFactory func(ctx context.Context, region string) (snsPublisher, error)

// newSNSClient is the production factory: the default credential chain (the
// box's instance role), aimed at the topic's own region.
func newSNSClient(ctx context.Context, region string) (snsPublisher, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, err
	}
	return sns.NewFromConfig(cfg), nil
}

// buildAlertSinks reads the sink env and builds the sinks. A bad topic ARN
// is logged once and leaves SNS off; a client that cannot be built does the
// same, and is also recorded in counts (state and one counted failure) so the
// status snapshot reports the sink the agent really has. Neither stops the
// metrics loop. With nothing configured it says so in the journal, because
// that is the state that used to be silent.
func buildAlertSinks(ctx context.Context, getenv func(string) string, counts *alertCounters, newClient snsClientFactory) *alertSinks {
	webhook := strings.TrimSpace(getenv("CARLOS_ALERT_WEBHOOK"))
	topic := strings.TrimSpace(getenv("CARLOS_ALERT_SNS_TOPIC_ARN"))

	var pub snsPublisher
	if topic != "" {
		region, err := parseAlertTopicARN(topic)
		if err != nil {
			log.Printf("agent: alerts: CARLOS_ALERT_SNS_TOPIC_ARN is not usable, SNS sink off: %v", err)
			topic = ""
		} else if p, err := newClient(ctx, region); err != nil {
			log.Printf("agent: alerts: build SNS client, SNS sink off: %v", err)
			counts.sns.Add(1)
			counts.snsInit.Store(snsInitFailed)
			topic = ""
		} else {
			counts.snsInit.Store(snsInitOK)
			pub = p
		}
	}

	switch {
	case webhook == "" && topic == "":
		log.Printf("agent: alerts: NO SINK CONFIGURED (set CARLOS_ALERT_SNS_TOPIC_ARN or CARLOS_ALERT_WEBHOOK); disk, memory and cpu alerts will be published to the bucket and delivered nowhere")
	case webhook != "" && topic != "":
		log.Printf("agent: alerts: delivering to webhook and SNS topic %s", topic)
	case topic != "":
		log.Printf("agent: alerts: delivering to SNS topic %s", topic)
	default:
		log.Printf("agent: alerts: delivering to webhook")
	}
	return newAlertSinks(webhook, httpPostWebhook, topic, pub, counts)
}

// formatAlert renders one transition as an email: a one-line subject and a
// short plain-text body. The inputs are the event, the rule levels and a
// time, and nothing else, so no URL, ARN or credential can reach the
// message. The subject is ASCII with no newline and under 100 characters,
// which is what SNS accepts.
func formatAlert(rules metrics.Rules, at time.Time, ev metrics.Event) (subject, body string) {
	subjectLine := alertSubject(ev)
	var b strings.Builder
	if ev.Firing {
		fmt.Fprintf(&b, "%s.\n\n", alertSentence(ev))
	} else {
		fmt.Fprintf(&b, "%s.\n\n", alertClearSentence(ev))
	}
	if level, ok := alertLevel(rules, ev.Rule); ok {
		fmt.Fprintf(&b, "the alert level is %s.\n", level)
	}
	if ev.Firing {
		if d := alertSustain(rules, ev.Rule); d > 0 {
			fmt.Fprintf(&b, "it stayed above that level for %d minutes before this alert was raised.\n", int(d.Minutes()))
		}
	}
	fmt.Fprintf(&b, "this was reported at %s.\n", at.UTC().Format("2006-01-02 15:04 MST"))
	if ev.Firing {
		b.WriteString("you will get another email when it clears.\n")
	}
	fmt.Fprintf(&b, "\nrule: %s\nbox: %s\n", ev.Rule, ev.Box)
	return subjectLine, b.String()
}

func alertSubject(ev metrics.Event) string {
	if ev.Firing {
		return "carlos alert: " + alertSentence(ev)
	}
	return "carlos alert cleared: " + alertClearSentence(ev)
}

// alertSentence is the lower-case "what is wrong" clause, shared by the
// subject and the body.
func alertSentence(ev metrics.Event) string {
	switch ev.Rule {
	case "disk":
		return fmt.Sprintf("disk is %s full on %s", pct(ev.Value), ev.Box)
	case "mem":
		return fmt.Sprintf("memory use is %s on %s", pct(ev.Value), ev.Box)
	case "cpu":
		return fmt.Sprintf("cpu use is %s on %s", pct(ev.Value), ev.Box)
	case "lag":
		return fmt.Sprintf("mail relay lag is %d seconds on %s", int64(ev.Value), ev.Box)
	default:
		return fmt.Sprintf("%s is firing on %s", ev.Rule, ev.Box)
	}
}

func alertClearSentence(ev metrics.Event) string {
	switch ev.Rule {
	case "disk":
		return fmt.Sprintf("disk is back to %s full on %s", pct(ev.Value), ev.Box)
	case "mem":
		return fmt.Sprintf("memory use is back to %s on %s", pct(ev.Value), ev.Box)
	case "cpu":
		return fmt.Sprintf("cpu use is back to %s on %s", pct(ev.Value), ev.Box)
	case "lag":
		return fmt.Sprintf("mail relay lag is back to %d seconds on %s", int64(ev.Value), ev.Box)
	default:
		return fmt.Sprintf("%s has cleared on %s", ev.Rule, ev.Box)
	}
}

func alertLevel(r metrics.Rules, rule string) (string, bool) {
	switch rule {
	case "disk":
		return pct(r.DiskFrac), true
	case "mem":
		return pct(r.MemFrac), true
	case "cpu":
		return pct(r.CPUFrac), true
	case "lag":
		return fmt.Sprintf("%d seconds", r.LagSecs), true
	}
	return "", false
}

func alertSustain(r metrics.Rules, rule string) time.Duration {
	switch rule {
	case "mem":
		return r.MemSustain
	case "cpu":
		return r.CPUSustain
	}
	return 0
}

// pct renders a 0..1 fraction as a whole percent.
func pct(f float64) string { return fmt.Sprintf("%d%%", int(math.Round(f*100))) }
