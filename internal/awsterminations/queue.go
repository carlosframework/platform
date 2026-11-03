package awsterminations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/termfence"
)

var ErrQueueIdentity = errors.New("ha_queue_identity_invalid")
var ErrHint = errors.New("ha_termination_hint_invalid")
var iidPattern = regexp.MustCompile(`^i-([0-9a-f]{8}|[0-9a-f]{17})$`)
var accountPattern = regexp.MustCompile(`^[0-9]{12}$`)
var queuePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

type Queue struct {
	url     string
	receive func(context.Context, *sqs.ReceiveMessageInput, ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error)
	delete  func(context.Context, *sqs.DeleteMessageInput, ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error)
}

// New retains method values, so linking the adapter does not retain every SQS
// method. The caller supplies the combined five-second initialization context.
func New(ctx context.Context, cfg aws.Config, rawURL string, self boxid.Cloud) (*Queue, error) {
	expected, err := queueARN(rawURL, self)
	if err != nil || cfg.Region != self.Region {
		return nil, ErrQueueIdentity
	}
	cfg.RetryMaxAttempts = 1
	client := sqs.NewFromConfig(cfg)
	attrs, err := client.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{QueueUrl: aws.String(rawURL), AttributeNames: []types.QueueAttributeName{types.QueueAttributeNameQueueArn}})
	if err != nil {
		return nil, err
	}
	if attrs == nil || attrs.Attributes["QueueArn"] != expected {
		return nil, ErrQueueIdentity
	}
	return &Queue{url: rawURL, receive: client.ReceiveMessage, delete: client.DeleteMessage}, nil
}
func ValidateURL(rawURL string, self boxid.Cloud) error {
	_, err := queueARN(rawURL, self)
	return err
}
func queueARN(rawURL string, self boxid.Cloud) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || !self.Complete() || !accountPattern.MatchString(self.Account) || !iidPattern.MatchString(self.InstanceID) {
		return "", ErrQueueIdentity
	}
	suffix, partition := "amazonaws.com", "aws"
	if strings.HasPrefix(self.Region, "cn-") {
		suffix = "amazonaws.com.cn"
		partition = "aws-cn"
	} else if strings.HasPrefix(self.Region, "us-gov-") {
		partition = "aws-us-gov"
	}
	parts := strings.Split(u.Path, "/")
	if u.Scheme != "https" || u.Host != "sqs."+self.Region+"."+suffix || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || len(parts) != 3 || parts[1] != self.Account || !queuePattern.MatchString(parts[2]) {
		return "", ErrQueueIdentity
	}
	return "arn:" + partition + ":sqs:" + self.Region + ":" + self.Account + ":" + parts[2], nil
}
func (q *Queue) Receive(ctx context.Context, wait time.Duration) ([]hadeparture.Message, error) {
	if wait != hadeparture.LongPoll {
		return nil, errors.New("ha_queue_poll_invalid")
	}
	out, err := q.receive(ctx, &sqs.ReceiveMessageInput{QueueUrl: aws.String(q.url), MaxNumberOfMessages: 1, WaitTimeSeconds: 20, VisibilityTimeout: 120})
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errors.New("ha_queue_response_missing")
	}
	messages := make([]hadeparture.Message, 0, len(out.Messages))
	for _, m := range out.Messages {
		messages = append(messages, hadeparture.Message{ID: aws.ToString(m.MessageId), Receipt: aws.ToString(m.ReceiptHandle), Body: []byte(aws.ToString(m.Body))})
	}
	return messages, nil
}
func (q *Queue) Delete(ctx context.Context, receipt string) error {
	if receipt == "" {
		return errors.New("ha_queue_receipt_missing")
	}
	_, err := q.delete(ctx, &sqs.DeleteMessageInput{QueueUrl: aws.String(q.url), ReceiptHandle: aws.String(receipt)})
	return err
}

// Hint returns an iid to resolve through verified immutable records. Neither an
// accepted event nor its receipt proves termination or permits adoption.
func Hint(body []byte, self boxid.Cloud) (string, error) {
	if len(body) > hadeparture.MaxBodyBytes || !self.Complete() {
		return "", ErrHint
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := uniqueJSON(dec); err != nil {
		return "", ErrHint
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", ErrHint
	}
	o, err := termfence.FromEvent(body)
	if err != nil || !o.Found || o.State != "terminated" || o.Account != self.Account || o.Region != self.Region || o.InstanceID == self.InstanceID || !iidPattern.MatchString(o.InstanceID) {
		return "", ErrHint
	}
	return o.InstanceID, nil
}
func uniqueJSON(d *json.Decoder) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := k.(string)
			if !ok || seen[name] {
				return ErrHint
			}
			seen[name] = true
			if err = uniqueJSON(d); err != nil {
				return err
			}
		}
	case '[':
		for d.More() {
			if err = uniqueJSON(d); err != nil {
				return err
			}
		}
	default:
		return ErrHint
	}
	_, err = d.Token()
	return err
}
