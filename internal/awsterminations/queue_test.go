package awsterminations

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/carlosframework/platform/internal/boxid"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) Do(r *http.Request) (*http.Response, error) { return f(r) }

const queueURL = "https://sqs.eu-west-1.amazonaws.com/123456789012/terminations"

func own() boxid.Cloud {
	return boxid.Cloud{Provider: "aws", Account: "123456789012", Region: "eu-west-1", InstanceID: "i-0123456789abcdef0"}
}
func TestTerminationQueueAdapter(t *testing.T) {
	var targets []string
	cfg := aws.Config{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("key", "secret", ""), RetryMaxAttempts: 1, HTTPClient: transport(func(r *http.Request) (*http.Response, error) {
		target := r.Header.Get("X-Amz-Target")
		targets = append(targets, target)
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Fatal(err)
		}
		if in["QueueUrl"] != queueURL {
			t.Fatal(in)
		}
		body := `{}`
		switch target {
		case "AmazonSQS.GetQueueAttributes":
			body = `{"Attributes":{"QueueArn":"arn:aws:sqs:eu-west-1:123456789012:terminations"}}`
		case "AmazonSQS.ReceiveMessage":
			if in["MaxNumberOfMessages"] != float64(1) || in["WaitTimeSeconds"] != float64(20) || in["VisibilityTimeout"] != float64(120) {
				t.Fatal(in)
			}
			body = `{"Messages":[{"MessageId":"event","ReceiptHandle":"private","Body":"payload"}]}`
		case "AmazonSQS.DeleteMessage":
			if in["ReceiptHandle"] != "private" {
				t.Fatal(in)
			}
		default:
			t.Fatal(target)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/x-amz-json-1.0"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	q, err := New(context.Background(), cfg, queueURL, own())
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := q.Receive(context.Background(), 20*time.Second)
	if err != nil || len(msgs) != 1 || msgs[0].ID != "event" || msgs[0].Receipt != "private" || string(msgs[0].Body) != "payload" {
		t.Fatalf("%v %v", msgs, err)
	}
	if err = q.Delete(context.Background(), msgs[0].Receipt); err != nil {
		t.Fatal(err)
	}
	if len(targets) != 3 {
		t.Fatal(targets)
	}
	if _, err = q.Receive(context.Background(), 0); err == nil {
		t.Fatal("short poll")
	}
}
func TestTerminationQueueIdentity(t *testing.T) {
	for _, url := range []string{"", strings.Replace(queueURL, "https:", "http:", 1), queueURL + "?x=y", queueURL + "#x", strings.Replace(queueURL, "123456789012", "999999999999", 1), strings.Replace(queueURL, "eu-west-1", "eu-west-2", 1), strings.Replace(queueURL, "sqs.eu-west-1.amazonaws.com", "attacker.example.com", 1), queueURL + "/extra", queueURL + "%2fextra", strings.Replace(queueURL, "https://", "https://user@", 1)} {
		t.Run(url, func(t *testing.T) {
			cfg := aws.Config{Region: "eu-west-1", HTTPClient: transport(func(*http.Request) (*http.Response, error) { t.Fatal("request for invalid URL"); return nil, nil })}
			if _, err := New(context.Background(), cfg, url, own()); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	for _, reply := range []string{`{}`, `{"Attributes":{"QueueArn":"arn:aws:sqs:eu-west-1:999999999999:terminations"}}`, `{"Attributes":{"QueueArn":"arn:aws:sqs:eu-west-2:123456789012:terminations"}}`, `{"Attributes":{"QueueArn":"arn:aws:sqs:eu-west-1:123456789012:other"}}`} {
		cfg := aws.Config{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("key", "secret", ""), HTTPClient: transport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(reply))}, nil
		})}
		if _, err := New(context.Background(), cfg, queueURL, own()); err == nil {
			t.Fatal("accepted bad attributes")
		}
	}
}
func TestTerminationEventEvidence(t *testing.T) {
	valid := `{"id":"event","source":"aws.ec2","detail-type":"EC2 Instance State-change Notification","account":"123456789012","region":"eu-west-1","detail":{"instance-id":"i-1123456789abcdef0","state":"terminated"}}`
	if iid, err := Hint([]byte(valid), own()); err != nil || iid != "i-1123456789abcdef0" {
		t.Fatalf("%s %v", iid, err)
	}
	for _, body := range []string{strings.Replace(valid, "terminated", "stopped", 1), strings.Replace(valid, "terminated", "shutting-down", 1), strings.Replace(valid, "123456789012", "999999999999", 1), strings.Replace(valid, "eu-west-1", "eu-west-2", 1), strings.Replace(valid, "i-1123456789abcdef0", own().InstanceID, 1), strings.Replace(valid, "i-1123456789abcdef0", "../../key", 1), strings.Replace(valid, "aws.ec2", "aws.other", 1), strings.Repeat("x", 65537), `{}`, valid + valid, strings.Replace(valid, `"id":"event"`, `"id":"event","id":"duplicate"`, 1)} {
		if _, err := Hint([]byte(body), own()); err == nil {
			t.Fatalf("accepted %s", body[:min(200, len(body))])
		}
	}
}
