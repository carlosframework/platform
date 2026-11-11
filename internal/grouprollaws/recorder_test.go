package grouprollaws

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"github.com/carlosframework/platform/internal/grouproll"
)

// recorded is one request the SDK tried to send. Nothing leaves the process:
// the recorder is the clients' HTTP client.
type recorded struct {
	Host   string
	Action string // query Action, or the JSON X-Amz-Target operation
	Form   url.Values
	JSON   map[string]any
	Auth   string
}

type canned struct {
	status int
	body   string
	stall  bool // headers at once, then a body that never arrives
}

// recorder records every request and answers from canned bodies keyed by
// action. An action without a canned body answers 500 (an API failure).
type recorder struct {
	mu        sync.Mutex
	reqs      []recorded
	responses map[string][]canned
}

func newRecorder() *recorder { return &recorder{responses: map[string][]canned{}} }

// on queues one answer for action; the last queued answer repeats.
func (r *recorder) on(action, body string) *recorder { return r.onStatus(action, 200, body) }

// onStall answers action with headers and a stalled body.
func (r *recorder) onStall(action string) *recorder {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.responses[action] = append(r.responses[action], canned{status: 200, stall: true})
	return r
}

func (r *recorder) onStatus(action string, status int, body string) *recorder {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.responses[action] = append(r.responses[action], canned{status: status, body: body})
	return r
}

func (r *recorder) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	rec := recorded{Host: req.URL.Host, Auth: req.Header.Get("Authorization")}
	contentType := "text/xml"
	if target := req.Header.Get("X-Amz-Target"); target != "" {
		rec.Action = target[strings.LastIndex(target, ".")+1:]
		_ = json.Unmarshal(body, &rec.JSON)
		contentType = "application/x-amz-json-1.1"
	} else {
		rec.Form, _ = url.ParseQuery(string(body))
		rec.Action = rec.Form.Get("Action")
	}
	r.mu.Lock()
	r.reqs = append(r.reqs, rec)
	queue := r.responses[rec.Action]
	answer := canned{status: 500}
	if len(queue) > 0 {
		answer = queue[0]
		if len(queue) > 1 {
			r.responses[rec.Action] = queue[1:]
		}
	}
	r.mu.Unlock()
	if answer.status != 200 && answer.body == "" {
		if contentType == "text/xml" {
			answer.body = `<ErrorResponse><Error><Type>Receiver</Type><Code>InternalFailure</Code><Message>x</Message></Error><RequestId>r</RequestId></ErrorResponse>`
		} else {
			answer.body = `{"__type":"InternalServerError","message":"x"}`
		}
	}
	if answer.stall {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{contentType}},
			Body: &stallBody{closed: make(chan struct{})}, Request: req}, nil
	}
	return &http.Response{
		StatusCode: answer.status,
		Status:     http.StatusText(answer.status),
		Header:     http.Header{"Content-Type": []string{contentType}, "X-Amzn-Requestid": []string{"r"}},
		Body:       io.NopCloser(bytes.NewReader([]byte(answer.body))),
		Request:    req,
	}, nil
}

func (r *recorder) requests() []recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recorded(nil), r.reqs...)
}

func (r *recorder) actions() []string {
	var out []string
	for _, q := range r.requests() {
		out = append(out, q.Action)
	}
	return out
}

const (
	testIID   = "i-0123456789abcdef0"
	otherIID  = "i-0fedcba9876543210"
	thirdIID  = "i-00000000000000003"
	testGroup = "carlos-dev-g"
	testARN   = "arn:aws:autoscaling:eu-west-1:123456789012:autoScalingGroup:11111111-2222-3333-4444-555555555555:autoScalingGroupName/carlos-dev-g"
	testTG    = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/edge/0123456789abcdef"
)

func testConfig() grouproll.Config {
	return grouproll.Config{
		Deployment: "dev", Account: "123456789012", Region: "eu-west-1", Group: testGroup,
		GroupARN: testARN, Hook: "carlos-launch", TargetGroups: []string{testTG},
		Bucket: "carlos-dev-store", Document: "carlos-group-roll", Profile: "op",
	}
}

// testAdapter builds an adapter over the recorder with static credentials,
// as New does after its checks.
func testAdapter(t *testing.T, rec *recorder) *Adapter {
	t.Helper()
	return testAdapterWith(t, rec)
}

func testAdapterWith(t *testing.T, h aws.HTTPClient) *Adapter {
	t.Helper()
	return testAdapterIn(t, h, "eu-west-1")
}

// testAdapterIn is testAdapterWith with the config's region.
func testAdapterIn(t *testing.T, h aws.HTTPClient, region string) *Adapter {
	t.Helper()
	cfg := aws.Config{
		Region:           region,
		Credentials:      credentials.NewStaticCredentialsProvider("AKIATEST", "secret", ""),
		HTTPClient:       h,
		RetryMaxAttempts: 1,
	}
	return newAdapter(cfg, testConfig())
}

func refusalKey(t *testing.T, err error) string {
	t.Helper()
	r, ok := err.(grouproll.Refusal)
	if !ok {
		t.Fatalf("error %T %v, want a Refusal", err, err)
	}
	return r.Key
}

func uncertainKey(t *testing.T, err error) grouproll.Uncertain {
	t.Helper()
	u, ok := err.(grouproll.Uncertain)
	if !ok {
		t.Fatalf("error %T %v, want an Uncertain", err, err)
	}
	return u
}

var ctx = context.Background()

// groupXML is a DescribeAutoScalingGroups answer. members is iid -> state;
// every member is Healthy unless named in unhealthy.
func groupXML(min, desired, max int, members [][2]string, unhealthy ...string) string {
	var b strings.Builder
	b.WriteString(`<DescribeAutoScalingGroupsResponse xmlns="http://autoscaling.amazonaws.com/doc/2011-01-01/"><DescribeAutoScalingGroupsResult><AutoScalingGroups><member>`)
	b.WriteString(`<AutoScalingGroupName>` + testGroup + `</AutoScalingGroupName><AutoScalingGroupARN>` + testARN + `</AutoScalingGroupARN>`)
	b.WriteString(`<MinSize>` + itoa(min) + `</MinSize><DesiredCapacity>` + itoa(desired) + `</DesiredCapacity><MaxSize>` + itoa(max) + `</MaxSize>`)
	b.WriteString(`<Instances>`)
	for _, m := range members {
		health := "Healthy"
		for _, u := range unhealthy {
			if u == m[0] {
				health = "Unhealthy"
			}
		}
		b.WriteString(`<member><InstanceId>` + m[0] + `</InstanceId><LifecycleState>` + m[1] + `</LifecycleState><HealthStatus>` + health + `</HealthStatus></member>`)
	}
	b.WriteString(`</Instances><TargetGroupARNs><member>` + testTG + `</member></TargetGroupARNs>`)
	b.WriteString(`<LaunchTemplate><LaunchTemplateId>lt-0abc</LaunchTemplateId><LaunchTemplateName>carlos-dev</LaunchTemplateName><Version>7</Version></LaunchTemplate>`)
	b.WriteString(`<Tags><member><Key>carlos:deployment</Key><Value>dev</Value></member><member><Key>other</Key><Value>x</Value></member></Tags>`)
	b.WriteString(`</member></AutoScalingGroups></DescribeAutoScalingGroupsResult><ResponseMetadata><RequestId>r</RequestId></ResponseMetadata></DescribeAutoScalingGroupsResponse>`)
	return b.String()
}

func itoa(n int) string { return strconv.Itoa(n) }
