package host

import (
	"encoding/json"
	"github.com/carlosframework/platform/internal/hostenv"
	"testing"
	"time"
)

func groupConfigFixture() (hostenv.GroupConfig, map[string]string) {
	p := ""
	c := hostenv.GroupConfig{V: 1, Account: "123456789012", AWSRegion: "eu-west-1", DeploymentAWSRegion: "us-east-1", Region: "ie", Deployment: "dev", Bucket: "deploy", DataBucket: "data", Group: "dev-ie", Hook: "carlos-initial-launch", Placement: &p, Pools: []string{"hapair"}, KnownReaders: []string{"fixed"}, Release: "v1.2.3", Floor: "absent-expected", InstanceID: "i-0123456789abcdef0", BootID: "boot", Deadline: time.Now().Add(time.Minute).Unix(), QueueURL: "https://sqs.eu-west-1.amazonaws.com/123456789012/group-queue"}
	c.ConfigDigest = c.Digest()
	env := map[string]string{}
	for _, k := range hostenv.Required {
		env[k] = "v"
	}
	for k := range env {
		if len(k) >= 17 && k[:17] == "CARLOS_HOST_CLAIM" {
			delete(env, k)
		}
	}
	delete(env, "CARLOS_HOST_CLAIM")
	delete(env, "CARLOS_HOST_CLAIM_ORIGINS")
	env["CARLOS_REGION"] = ""
	env["CARLOS_DEPLOYMENT_BUCKET"] = "deploy"
	env["AWS_REGION"] = "us-east-1"
	env["CARLOS_HIBERNATE_REGION"] = "eu-west-1"
	env["CARLOS_HIBERNATE_BUCKET"] = "data"
	env["CARLOS_REGION_HA"] = "true"
	env["CARLOS_CHANGE_INDEX"] = "read"
	env["CARLOS_POOLS"] = "hapair"
	env["CARLOS_BOX_REFERENCE"] = "group"
	env["CARLOS_GROUP_ADMISSION"] = "1"
	env["CARLOS_TERMINATION_QUEUE_URL"] = c.QueueURL
	return c, env
}
func TestGroupConfiguration(t *testing.T) {
	c, env := groupConfigFixture()
	raw, _ := json.Marshal(c)
	if _, err := hostenv.ParseGroupConfig(raw); err != nil {
		t.Fatal(err)
	}
	get := func(k string) string { return env[k] }
	if err := validateGroupEnvironment(c, get); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"CARLOS_BOX_REFERENCE", "CARLOS_GROUP_ADMISSION", "CARLOS_REGION_HA", "CARLOS_CHANGE_INDEX", "CARLOS_POOLS", "CARLOS_TERMINATION_QUEUE_URL", "CARLOS_HOST_CLAIM", "CARLOS_HIBERNATE_BUCKET", "AWS_REGION"} {
		old := env[k]
		env[k] = "wrong"
		if k == "CARLOS_HIBERNATE_BUCKET" {
			env[k] = ""
		}
		if err := validateGroupEnvironment(c, get); err == nil {
			t.Fatal(k)
		}
		env[k] = old
	}
	c.KnownReaders = []string{"different"}
	raw, _ = json.Marshal(c)
	if _, err := hostenv.ParseGroupConfig(raw); err == nil {
		t.Fatal("inventory not bound by digest")
	}
}

func TestGroupConfigurationFloor(t *testing.T) {
	for _, floor := range []string{"absent-expected", "required", "", "none"} {
		t.Run(floor, func(t *testing.T) {
			c, _ := groupConfigFixture()
			c.Floor = floor
			c.ConfigDigest = c.Digest()
			raw, _ := json.Marshal(c)
			_, err := hostenv.ParseGroupConfig(raw)
			if (err == nil) != (floor == "absent-expected" || floor == "required") {
				t.Fatalf("floor %q: %v", floor, err)
			}
		})
	}
	c, _ := groupConfigFixture()
	c.Floor = "required"
	raw, _ := json.Marshal(c)
	if _, err := hostenv.ParseGroupConfig(raw); err == nil {
		t.Fatal("floor change accepted without updating config_digest")
	}
}
