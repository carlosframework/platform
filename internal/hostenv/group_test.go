package hostenv

import (
	"context"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"strings"
	"testing"
)

func groupEnvFixture() (GroupConfig, map[string]string) {
	placement := ""
	c := GroupConfig{V: 1, Account: "123456789012", AWSRegion: "eu-west-1", DeploymentAWSRegion: "us-east-1", Region: "ie", Deployment: "dev", Bucket: "deploy", DataBucket: "data", Group: "dev-ie", Hook: "carlos-initial-launch", Placement: &placement, Pools: []string{"hapair"}, KnownReaders: []string{"fixed"}, Release: "v1.2.3", Floor: "absent-expected"}
	env := map[string]string{}
	for _, k := range Required {
		env[k] = "value"
	}
	env["CARLOS_REGION"] = ""
	env["CARLOS_REGION_HA"] = "true"
	env["CARLOS_GROUP_ADMISSION"] = "1"
	env["CARLOS_CHANGE_INDEX"] = "read"
	env["CARLOS_POOLS"] = "hapair"
	env["AWS_REGION"] = "us-east-1"
	env["CARLOS_DEPLOYMENT_BUCKET"] = "deploy"
	env["CARLOS_HIBERNATE_REGION"] = "eu-west-1"
	env["CARLOS_HIBERNATE_BUCKET"] = "data"
	return c, env
}
func TestGroupHostEnvNoClaims(t *testing.T) {
	c, env := groupEnvFixture()
	env["CARLOS_HOST_CLAIM_UNKNOWN"] = "true"
	env["CARLOS_TERMINATION_QUEUE_URL"] = "fixed-queue"
	got, err := AssembleGroup(nil, env, c, "group-queue")
	if err != nil {
		t.Fatal(err)
	}
	for k := range got {
		if strings.HasPrefix(k, "CARLOS_HOST_CLAIM") {
			t.Fatal(k)
		}
	}
	if got["CARLOS_TERMINATION_QUEUE_URL"] != "group-queue" {
		t.Fatal("boot queue must override seeded fixed queue")
	}
	if got[BoxReference] != GroupReference {
		t.Fatal(got)
	}
}
func TestGroupHostEnvPools(t *testing.T) {
	for _, value := range []string{"", "shared", "hapair,hapair", "../x", "hapair,shared"} {
		c, env := groupEnvFixture()
		env["CARLOS_POOLS"] = value
		if _, err := AssembleGroup(nil, env, c, "queue"); err == nil {
			t.Fatal(value)
		}
	}
	c, env := groupEnvFixture()
	c.Deployment = "prod"
	if _, err := AssembleGroup(nil, env, c, "queue"); err == nil {
		t.Fatal("hapair outside dev")
	}
}
func TestGroupHostEnvRegions(t *testing.T) {
	for _, key := range []string{"CARLOS_REGION", "AWS_REGION", "CARLOS_DEPLOYMENT_BUCKET", "CARLOS_HIBERNATE_REGION", "CARLOS_REGION_HA", "CARLOS_CHANGE_INDEX", "CARLOS_GROUP_ADMISSION"} {
		c, env := groupEnvFixture()
		env[key] = "wrong"
		if _, err := AssembleGroup(nil, env, c, "queue"); err == nil {
			t.Fatal(key)
		}
	}
	c, env := groupEnvFixture()
	if _, err := AssembleGroup(map[string]string{"CARLOS_POOLS": "hapair"}, env, c, "queue"); err == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestGroupBootRequestBudgetSSM(t *testing.T) {
	for _, mode := range []string{"empty-pages", "values", "duplicate", "nested", "two-scopes"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			p := &ssmParams{group: true, getByPath: func(_ context.Context, in *ssm.GetParametersByPathInput, opts ...func(*ssm.Options)) (*ssm.GetParametersByPathOutput, error) {
				calls++
				o := ssm.Options{}
				for _, f := range opts {
					f(&o)
				}
				if aws.ToInt32(in.MaxResults) != 10 || aws.ToBool(in.Recursive) || !aws.ToBool(in.WithDecryption) || o.RetryMaxAttempts != 1 {
					t.Fatal("SSM budget configuration", in, o.RetryMaxAttempts)
				}
				out := &ssm.GetParametersByPathOutput{NextToken: aws.String("next")}
				switch mode {
				case "empty-pages":
				case "duplicate":
					out.Parameters = []ssmtypes.Parameter{{Name: aws.String("/prefix/A"), Value: aws.String("v")}}
				case "nested":
					out.Parameters = []ssmtypes.Parameter{{Name: aws.String("/prefix/boot/A"), Value: aws.String("v")}}
				case "values", "two-scopes":
					for n := 0; n < 10; n++ {
						out.Parameters = append(out.Parameters, ssmtypes.Parameter{Name: aws.String(fmt.Sprintf("/prefix/K%d_%d", calls, n)), Value: aws.String("v")})
					}
					if mode == "two-scopes" && calls == 6 {
						out.NextToken = nil
					}
				}
				return out, nil
			}}
			_, err := p.ByPath(t.Context(), "/prefix/")
			if mode == "two-scopes" {
				if err != nil {
					t.Fatal(err)
				}
				_, err = p.ByPath(t.Context(), "/prefix/")
			}
			if err == nil || calls > 20 || p.values > 101 {
				t.Fatal(mode, calls, p.values, err)
			}
			if mode == "empty-pages" && calls != 20 {
				t.Fatal(calls)
			}
		})
	}
}

func TestDemoAPIHostEnvGroup(t *testing.T) {
	for _, present := range []bool{false, true} {
		c, env := groupEnvFixture()
		c.QueueURL = "group-queue"
		if present {
			env["CARLOS_DEMO_API_ORIGIN"] = "https://example.com"
			env["CARLOS_DEMO_API_CONSOLE_ORIGIN"] = "https://console.example.com"
		}
		p := &fakeParams{vals: map[string]string{}}
		shared, regional := Split(env)
		for scope, values := range map[string]map[string]string{SharedScope: shared, c.Region: regional} {
			prefix, err := Prefix(c.Deployment, scope)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range values {
				p.vals[prefix+k] = v
			}
		}
		body, err := FetchGroup(t.Context(), p, c)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Parse(body)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"CARLOS_DEMO_API_ORIGIN", "CARLOS_DEMO_API_CONSOLE_ORIGIN"} {
			if got[k] != env[k] {
				t.Errorf("group round trip lost %s", k)
			}
		}
	}
}
