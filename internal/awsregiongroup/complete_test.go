package awsregiongroup

import (
	"context"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/groupadmission"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestGroupComplete(t *testing.T) {
	l := groupadmission.Launch{Group: "dev-ie", Hook: "carlos-initial-launch", Instance: "i-0123456789abcdef0"}
	n := 0
	c := &Completer{launch: l, cloud: boxid.Cloud{Provider: "aws", Account: "123456789012", Region: "eu-west-1", InstanceID: l.Instance}, call: func(ctx context.Context, in *autoscaling.CompleteLifecycleActionInput, opts ...func(*autoscaling.Options)) (*autoscaling.CompleteLifecycleActionOutput, error) {
		n++
		o := autoscaling.Options{}
		for _, f := range opts {
			f(&o)
		}
		if aws.ToString(in.InstanceId) != l.Instance || in.LifecycleActionToken != nil || aws.ToString(in.LifecycleActionResult) != "CONTINUE" || aws.ToString(in.AutoScalingGroupName) != l.Group || aws.ToString(in.LifecycleHookName) != l.Hook || o.RetryMaxAttempts != 1 {
			t.Fatal(in, o.RetryMaxAttempts)
		}
		return &autoscaling.CompleteLifecycleActionOutput{}, nil
	}}
	if err := c.Complete(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	wrong := l
	wrong.Instance = "i-other"
	if c.Complete(t.Context(), wrong) == nil || n != 1 {
		t.Fatal("wrong identity called AWS")
	}
}

func TestGroupCompleteSignedIdentity(t *testing.T) {
	signer := boxidtest.NewSigner(t)
	_, raw := signer.Record(t, "self", "123456789012", "eu-west-1", "i-0123456789abcdef0")
	launch := groupadmission.Launch{Group: "dev-ie", Hook: "carlos-initial-launch", Instance: "i-0123456789abcdef0"}
	verifier := boxid.Verifier{Account: "123456789012", Certs: signer.Certs()}
	expect := boxid.Expect{Box: "self", AWSRegion: "eu-west-1", TofuInstanceID: launch.Instance}
	calls := 0
	cfg := aws.Config{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("test", "test", ""), HTTPClient: groupHTTPFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`<CompleteLifecycleActionResponse xmlns="http://autoscaling.amazonaws.com/doc/2011-01-01/"><CompleteLifecycleActionResult/><ResponseMetadata><RequestId>test</RequestId></ResponseMetadata></CompleteLifecycleActionResponse>`))}, nil
	})}
	c, err := New(cfg, raw, verifier, expect, launch)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Complete(t.Context(), launch); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	verifier.Account = "999999999999"
	if _, err = New(cfg, raw, verifier, expect, launch); err == nil {
		t.Fatal("foreign account")
	}
	verifier.Account = "123456789012"
	expect.TofuInstanceID = "i-1123456789abcdef0"
	if _, err = New(cfg, raw, verifier, expect, launch); err == nil {
		t.Fatal("foreign iid")
	}
	expect.TofuInstanceID = launch.Instance
	cfg.Region = "us-east-1"
	if _, err = New(cfg, raw, verifier, expect, launch); err == nil {
		t.Fatal("foreign region")
	}
	if calls != 1 {
		t.Fatal("identity failures called provider")
	}
}

type groupHTTPFunc func(*http.Request) (*http.Response, error)

func (f groupHTTPFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }
