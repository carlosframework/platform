package grouprollaws

import (
	"bytes"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"

	"github.com/carlosframework/platform/internal/grouproll"
)

// TestMissingCollectionsAreNeverAbsence: an omitted collection (or an empty
// body) is a malformed answer; only an explicit empty collection may mean
// "none". Instance evidence closes a lost member, so it matters most there.
func TestMissingCollectionsAreNeverAbsence(t *testing.T) {
	isAPI := func(err error) bool {
		switch e := err.(type) {
		case grouproll.Uncertain:
			return e.Key == "api"
		case grouproll.Refusal:
			return e.Key == "api"
		}
		return false
	}
	ec2Head := `<DescribeInstancesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>r</requestId>`
	instance := map[string]string{
		"omitted reservationSet":   ec2Head + `</DescribeInstancesResponse>`,
		"empty body":               "",
		"reservation no instances": ec2Head + `<reservationSet><item><reservationId>r-1</reservationId><ownerId>123456789012</ownerId></item></reservationSet></DescribeInstancesResponse>`,
	}
	for name, body := range instance {
		got, err := testAdapter(t, newRecorder().on("DescribeInstances", body)).Instance(ctx, testIID)
		if !isAPI(err) || got.State == "not-found" {
			t.Errorf("Instance %s: %+v %v, want api", name, got, err)
		}
	}
	// Script parity: the collection checks are the script's require(..., "api").
	if _, err := testAdapter(t, newRecorder().on("DescribeInstances", instance["omitted reservationSet"])).Instance(ctx, testIID); refusalKey(t, err) != "api" {
		t.Errorf("omitted reservationSet: %v", err)
	}
	if got, err := testAdapter(t, newRecorder().on("DescribeInstances", ec2Head+`<reservationSet/></DescribeInstancesResponse>`)).Instance(ctx, testIID); err != nil || got.State != "not-found" {
		t.Errorf("explicit empty reservationSet: %+v %v, want not-found", got, err)
	}

	asgHead := `<DescribeAutoScalingGroupsResponse xmlns="http://autoscaling.amazonaws.com/doc/2011-01-01/"><DescribeAutoScalingGroupsResult>`
	full := groupXML(2, 2, 2, [][2]string{{testIID, "InService"}})
	for name, body := range map[string]string{
		"omitted groups":  asgHead + `</DescribeAutoScalingGroupsResult></DescribeAutoScalingGroupsResponse>`,
		"empty body":      "",
		"omitted members": strings.Replace(full, `<Instances><member><InstanceId>`+testIID+`</InstanceId><LifecycleState>InService</LifecycleState><HealthStatus>Healthy</HealthStatus></member></Instances>`, "", 1),
		"omitted tg arns": strings.Replace(full, `<TargetGroupARNs><member>`+testTG+`</member></TargetGroupARNs>`, "", 1),
		"omitted tags":    full[:strings.Index(full, "<Tags>")] + full[strings.Index(full, "</Tags>")+len("</Tags>"):],
	} {
		if _, err := testAdapter(t, newRecorder().on("DescribeAutoScalingGroups", body)).Describe(ctx); uncertainKey(t, err).Key != "api" {
			t.Errorf("Describe %s: %v", name, err)
		}
	}
	emptyMembers := strings.Replace(full, `<Instances><member><InstanceId>`+testIID+`</InstanceId><LifecycleState>InService</LifecycleState><HealthStatus>Healthy</HealthStatus></member></Instances>`, "<Instances/>", 1)
	if g, err := testAdapter(t, newRecorder().on("DescribeAutoScalingGroups", emptyMembers)).Describe(ctx); err != nil || len(g.Members) != 0 || g.Members == nil {
		t.Errorf("explicit empty Instances: %+v %v", g, err)
	}

	for name, body := range map[string]string{
		"omitted rows": `<DescribeAutoScalingInstancesResponse><DescribeAutoScalingInstancesResult></DescribeAutoScalingInstancesResult></DescribeAutoScalingInstancesResponse>`,
		"empty body":   "",
	} {
		if _, found, err := testAdapter(t, newRecorder().on("DescribeAutoScalingInstances", body)).Membership(ctx, testIID); found || uncertainKey(t, err).Key != "api" {
			t.Errorf("Membership %s: %v %v", name, found, err)
		}
	}
	if _, found, err := testAdapter(t, newRecorder().on("DescribeAutoScalingInstances",
		`<DescribeAutoScalingInstancesResponse><DescribeAutoScalingInstancesResult><AutoScalingInstances/></DescribeAutoScalingInstancesResult></DescribeAutoScalingInstancesResponse>`)).Membership(ctx, testIID); found || err != nil {
		t.Errorf("explicit empty rows: %v %v", found, err)
	}

	// The other reads hold the same line.
	if _, err := testAdapter(t, newRecorder().on("DescribeTargetHealth", `<DescribeTargetHealthResponse><DescribeTargetHealthResult/></DescribeTargetHealthResponse>`)).Targets(ctx, testTG); uncertainKey(t, err).Key != "api" {
		t.Errorf("Targets omitted: %v", err)
	}
	if _, err := testAdapter(t, newRecorder().on("DescribeLifecycleHooks", `<DescribeLifecycleHooksResponse><DescribeLifecycleHooksResult/></DescribeLifecycleHooksResponse>`)).Hook(ctx); uncertainKey(t, err).Key != "api" {
		t.Errorf("Hook omitted: %v", err)
	}
	if _, err := testAdapter(t, newRecorder().on("DescribeInstanceInformation", `{}`)).Online(ctx, testIID); uncertainKey(t, err).Key != "api" {
		t.Errorf("Online omitted: %v", err)
	}
	if _, err := testAdapter(t, newRecorder().on("DescribeScalingActivities", `<DescribeScalingActivitiesResponse><DescribeScalingActivitiesResult/></DescribeScalingActivitiesResponse>`)).Activities(ctx, testIID); uncertainKey(t, err).Key != "api" {
		t.Errorf("Activities omitted: %v", err)
	}
}

// stallClient answers headers at once and then never sends the body.
type stallClient struct{}

type stallBody struct{ closed chan struct{} }

// Read blocks until Close, or gives up after 6 s with an empty answer, so a
// client without a read bound fails the elapsed-time check instead of hanging.
func (b *stallBody) Read([]byte) (int, error) {
	select {
	case <-b.closed:
		return 0, io.ErrClosedPipe
	case <-time.After(6 * time.Second):
		return 0, io.EOF
	}
}
func (b *stallBody) Close() error {
	select {
	case <-b.closed:
	default:
		close(b.closed)
	}
	return nil
}

func (stallClient) Do(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/xml"}},
		Body: &stallBody{closed: make(chan struct{})}, Request: req}, nil
}

func TestStalledBodyTimesOut(t *testing.T) {
	start := time.Now()
	_, err := testAdapterWith(t, stallClient{}).Describe(ctx)
	elapsed := time.Since(start)
	if elapsed < readTimeout || elapsed > readTimeout+3*time.Second {
		t.Fatalf("stalled body gave up after %v (%v), want about %v", elapsed, err, readTimeout)
	}
	u := uncertainKey(t, err)
	if u.Key != "api" || !u.Timeout {
		t.Fatalf("stalled body: %+v, want api with timeout", u)
	}
}

// bodyClient answers status with body.
type bodyClient struct {
	status int
	body   []byte
}

func (c bodyClient) Do(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: c.status, Header: http.Header{"Content-Type": []string{"text/xml"}},
		Body: io.NopCloser(bytes.NewReader(c.body)), Request: req}, nil
}

// padTo pads a group answer with an unknown element to exactly size bytes.
func padTo(t *testing.T, size int) []byte {
	t.Helper()
	body := groupXML(2, 2, 2, [][2]string{{testIID, "InService"}})
	open, close := "<Padding>", "</Padding>"
	n := size - len(body) - len(open) - len(close)
	if n < 0 {
		t.Fatal("size too small")
	}
	at := strings.Index(body, "<MinSize>")
	return []byte(body[:at] + open + strings.Repeat("x", n) + close + body[at:])
}

func TestOutputCap(t *testing.T) {
	// Exactly the cap decodes.
	if _, err := testAdapterWith(t, bodyClient{200, padTo(t, outputCap)}).Describe(ctx); err != nil {
		t.Fatalf("body at the cap: %v", err)
	}
	over := map[string]bodyClient{
		"success": {200, padTo(t, outputCap+1)},
		"error": {500, []byte(`<ErrorResponse><Error><Type>Receiver</Type><Code>InternalFailure</Code><Message>` +
			strings.Repeat("x", outputCap) + `</Message></Error><RequestId>r</RequestId></ErrorResponse>`)},
	}
	for name, c := range over {
		_, err := testAdapterWith(t, c).Describe(ctx)
		if err == nil {
			t.Fatalf("%s over the cap: accepted", name)
		}
		u := uncertainKey(t, err)
		if u.Key != "api" || !u.OutputTooLarge || u.Timeout {
			t.Errorf("%s over the cap: %+v", name, u)
		}
		if got := u.Details(); got["output_too_large"] != true {
			t.Errorf("%s details %v", name, got)
		}
	}
}

// effectiveTimeouts reads the dial, TLS and header timeouts a client uses.
func effectiveTimeouts(h aws.HTTPClient) (dial, tls, header time.Duration, frozen bool) {
	var b *awshttp.BuildableClient
	switch c := h.(type) {
	case *frozenClient:
		_, stillBuildable := c.next.(*awshttp.BuildableClient)
		frozen = !stillBuildable
		b = c.from
	case *awshttp.BuildableClient:
		b = c
	}
	if b == nil {
		return 0, 0, 0, frozen
	}
	tr := b.GetTransport()
	return b.GetDialer().Timeout, tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout, frozen
}

// TestDefaultsModeKeepsTimeouts: a profile selecting defaults_mode=standard
// (3.1 s connect in the SDK's table) does not replace the 2 s bounds.
func TestDefaultsModeKeepsTimeouts(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "config")
	writeFile(t, cfgFile, "[profile op]\ndefaults_mode = standard\naws_access_key_id = AKIAPROFILE\naws_secret_access_key = s\n")
	out := runHelperProcess(t, "transport", "op", "HOME="+filepath.Join(dir, "home"),
		"AWS_CONFIG_FILE="+cfgFile, "AWS_SHARED_CREDENTIALS_FILE="+filepath.Join(dir, "none"))
	if out.NewError != "" {
		t.Fatalf("New: %s", out.NewError)
	}
	want := "dial=2s tls=2s header=2s frozen=true"
	if len(out.Timeouts) != 5 {
		t.Fatalf("timeouts %v", out.Timeouts)
	}
	for client, got := range out.Timeouts {
		if got != want {
			t.Errorf("%s: %s, want %s", client, got, want)
		}
	}
}
