package host

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/rootaws"
)

// T4's probe client runs under the moves pass with no deadline of its own,
// so it carries rootaws's bounded HTTP client, and keeps the delivered
// credentials, region, endpoint and checksum settings it always had.
func TestProbeStoreClientCarriesStallBounds(t *testing.T) {
	bn, rn, en, ak, sk := objstore.EnvNames("STORE")
	env := map[string]string{bn: "bkt", rn: "eu-west-2", en: "https://store.example.com", ak: "AK", sk: "SK"}
	o := probeStoreOptions(env, "STORE")

	if !rootaws.IsBounded(o.HTTPClient) {
		t.Fatalf("HTTP client is %T, want rootaws's bounded client", o.HTTPClient)
	}

	creds, err := o.Credentials.Retrieve(context.Background())
	if err != nil || creds.AccessKeyID != "AK" || creds.SecretAccessKey != "SK" {
		t.Fatalf("credentials changed: %+v %v", creds, err)
	}
	if o.Region != "eu-west-2" || o.BaseEndpoint == nil || *o.BaseEndpoint != "https://store.example.com" || !o.UsePathStyle {
		t.Fatalf("region or endpoint changed: %s %v %v", o.Region, o.BaseEndpoint, o.UsePathStyle)
	}
	if o.RequestChecksumCalculation != aws.RequestChecksumCalculationWhenRequired || o.ResponseChecksumValidation != aws.ResponseChecksumValidationWhenRequired {
		t.Fatalf("checksum settings changed: %v %v", o.RequestChecksumCalculation, o.ResponseChecksumValidation)
	}
}
