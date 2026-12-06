package awsmanaged

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/carlosframework/platform/internal/compute"
)

func encode(lines ...string) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(lines, "\n")))
}

func TestAWSComputeConsoleOutput(t *testing.T) {
	private := []string{
		"enrol token " + secretText + "-enrol",
		"CARLOS_TUNNEL_TOKEN=" + secretText + "-tunnel",
		"AWS_SECRET_ACCESS_KEY=" + secretText + "-access",
		"-----BEGIN PRIVATE KEY-----" + secretText + "-private",
		"+ curl -H 'Authorization: Bearer " + secretText + "-trace' https://example.com",
		"CARLOS_BOOT:enrol_pending " + secretText,
		"CARLOS_BOOT:" + secretText,
		"CARLOS_BOOT:unknown_code",
		" CARLOS_BOOT:joining",
		"xCARLOS_BOOT:joining",
		"CARLOS_BOOT:joining:" + secretText,
		"carlos_boot:joining",
	}
	t.Run("recognized codes only", func(t *testing.T) {
		in := append([]string{"[    1.0] boot", "CARLOS_BOOT:seed_verified"}, private...)
		in = append(in, "CARLOS_BOOT:enrol_pending\r", "CARLOS_BOOT:enrol_failed", "CARLOS_BOOT:stable_verified", "CARLOS_BOOT:joining", "CARLOS_BOOT:bootstrap_failed")
		got, err := sanitizeConsoleOutput(encode(in...))
		if err != nil {
			t.Fatal(err)
		}
		if want := "seed_verified\nenrol_pending\nenrol_failed\nstable_verified\njoining\nbootstrap_failed"; got != want {
			t.Fatalf("got %q", got)
		}
		noLeak(t, got)
	})
	t.Run("only private lines", func(t *testing.T) {
		got, err := sanitizeConsoleOutput(encode(private...))
		if err != nil || got != "" {
			t.Fatalf("%q %v", got, err)
		}
	})
	t.Run("empty", func(t *testing.T) {
		if got, err := sanitizeConsoleOutput(""); err != nil || got != "" {
			t.Fatalf("%q %v", got, err)
		}
	})
	t.Run("at most 32 codes", func(t *testing.T) {
		var in []string
		for i := range 40 {
			in = append(in, []string{"CARLOS_BOOT:seed_verified", "CARLOS_BOOT:joining"}[i%2])
		}
		in = append(in, "CARLOS_BOOT:bootstrap_failed")
		got, err := sanitizeConsoleOutput(encode(in...))
		codes := strings.Split(got, "\n")
		if err != nil || len(codes) != maxBreadcrumbs || codes[len(codes)-1] != "bootstrap_failed" {
			t.Fatalf("%d codes %q %v", len(codes), got, err)
		}
	})
	for name, encoded := range map[string]string{
		"malformed base64": "!!!" + secretText,
		"encoded too long": strings.Repeat("A", maxEncodedConsole+4),
		// One byte over the decoded cap still encodes within the encoded cap,
		// so only the check after decoding can refuse it.
		"decoded too long": base64.StdEncoding.EncodeToString([]byte(strings.Repeat(secretText+"\n", maxDecodedConsole/len(secretText)+1)[:maxDecodedConsole+1])),
	} {
		t.Run(name, func(t *testing.T) {
			if name == "decoded too long" && len(encoded) > maxEncodedConsole {
				t.Fatalf("%d encoded characters trip the encoded cap first", len(encoded))
			}
			got, err := sanitizeConsoleOutput(encoded)
			if err == nil || got != "" {
				t.Fatalf("%q %v", got, err)
			}
			noLeak(t, err.Error())
		})
	}
	t.Run("the decoded cap is accepted", func(t *testing.T) {
		body := strings.Repeat("x", maxDecodedConsole-len("\nCARLOS_BOOT:joining")) + "\nCARLOS_BOOT:joining"
		got, err := sanitizeConsoleOutput(base64.StdEncoding.EncodeToString([]byte(body)))
		if err != nil || got != "joining" {
			t.Fatalf("%q %v", got, err)
		}
	})

	ctx := context.Background()
	t.Run("adapter checks the instance first", func(t *testing.T) {
		f := newFakeEC2(t, testRegion)
		inst := f.add(identityTags(testIdentity()), types.InstanceStateNameRunning)
		f.consoleOutput = &ec2.GetConsoleOutputOutput{InstanceId: aws.String(inst.id), Output: aws.String(encode(append(private, "CARLOS_BOOT:joining")...))}
		got, err := newTestCompute(t, f).ConsoleOutput(ctx, testRegion, inst.id)
		if err != nil || got != "joining" {
			t.Fatalf("%q %v", got, err)
		}
		if f.callCount("DescribeInstances") != 1 || f.callCount("GetConsoleOutput") != 1 || aws.ToString(f.consoleInputs[0].InstanceId) != inst.id || !aws.ToBool(f.consoleInputs[0].Latest) {
			t.Fatalf("calls %v", f.calls)
		}
		if in := f.describeInputs[0]; in.Filters != nil || len(in.InstanceIds) != 1 || in.InstanceIds[0] != inst.id {
			t.Fatalf("describe %+v", in)
		}
	})
	for name, tags := range map[string]map[string]string{
		"other deployment": identityTags(compute.Identity{Deployment: "staging", Fleet: "shop", Label: "box-1", Operation: "x"}),
		"no fleet":         {"carlos:deployment": testDeployment, "carlos:label": "box-1", "carlos:operation": "x"},
		"no label":         {"carlos:deployment": testDeployment, "carlos:fleet": "shop", "carlos:operation": "x"},
		"no operation":     {"carlos:deployment": testDeployment, "carlos:fleet": "shop", "carlos:label": "box-1"},
		"empty operation":  {"carlos:deployment": testDeployment, "carlos:fleet": "shop", "carlos:label": "box-1", "carlos:operation": ""},
		"untagged":         {"Name": "other"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeEC2(t, testRegion)
			inst := f.add(tags, types.InstanceStateNameRunning)
			_, err := newTestCompute(t, f).ConsoleOutput(ctx, testRegion, inst.id)
			if !errors.Is(err, compute.ErrIdentityMismatch) || f.callCount("GetConsoleOutput") != 0 {
				t.Fatalf("%v calls %v", err, f.calls)
			}
		})
	}
	for name, set := range map[string]func(f *fakeEC2, id string){
		"not found":          func(f *fakeEC2, id string) { f.instances = nil },
		"describe throttled": func(f *fakeEC2, id string) { f.describeErr = apiErr("RequestLimitExceeded") },
		"output error":       func(f *fakeEC2, id string) { f.consoleErr = apiErr("UnauthorizedOperation") },
		"output for other id": func(f *fakeEC2, id string) {
			f.consoleOutput = &ec2.GetConsoleOutputOutput{InstanceId: aws.String("i-0bbbbbbbbbbbbbbbb"), Output: aws.String(encode("CARLOS_BOOT:joining"))}
		},
		"malformed output": func(f *fakeEC2, id string) {
			f.consoleOutput = &ec2.GetConsoleOutputOutput{InstanceId: aws.String(id), Output: aws.String("%%" + secretText)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeEC2(t, testRegion)
			inst := f.add(identityTags(testIdentity()), types.InstanceStateNameRunning)
			set(f, inst.id)
			got, err := newTestCompute(t, f).ConsoleOutput(ctx, testRegion, inst.id)
			if err == nil || got != "" || errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%q %v", got, err)
			}
			noLeak(t, err.Error())
		})
	}
	for name, call := range map[string]func(c *Compute) error{
		"unconfigured region": func(c *Compute) error { _, err := c.ConsoleOutput(ctx, "us-east-1", "i-0aaaaaaaaaaaaaaaa"); return err },
		"invalid id":          func(c *Compute) error { _, err := c.ConsoleOutput(ctx, testRegion, "i-"+secretText); return err },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeEC2(t, testRegion)
			err := call(newTestCompute(t, f))
			if err == nil || f.totalCalls() != 0 {
				t.Fatal(fmt.Sprint(err, f.calls))
			}
			noLeak(t, err.Error())
		})
	}
}
