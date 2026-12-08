package inferencebox

import (
	"crypto/ed25519"
	"encoding/base64"
	"testing"
)

// testPub is a fixed public key, base64 as CARLOS_RELEASE_PUBKEY holds it.
func testPub(t *testing.T) (ed25519.PublicKey, string) {
	t.Helper()
	pub := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey)
	return pub, base64.StdEncoding.EncodeToString(pub)
}

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestReadEnv(t *testing.T) {
	pub, pubB64 := testPub(t)
	base := func(extra map[string]string) map[string]string {
		m := map[string]string{"CARLOS_RELEASE_PUBKEY": pubB64}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		euid int
		want Env
	}{
		{"bucket", base(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "deploy-b", "CARLOS_DEPLOYMENT_REGION": "eu-west-1"}), 990,
			Env{Bucket: "deploy-b", Region: "eu-west-1", Pub: pub}},
		{"AWS_REGION", base(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "b", "AWS_REGION": "us-east-1"}), 990,
			Env{Bucket: "b", Region: "us-east-1", Pub: pub}},
		{"both, bucket wins", base(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "deploy-b", "CARLOS_DEPLOYMENT_DIR": "/srv/deploy"}), 990,
			Env{Bucket: "deploy-b", Pub: pub}},
		{"deployment region wins over AWS_REGION", base(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "b", "CARLOS_DEPLOYMENT_REGION": "eu-central-1", "AWS_REGION": "us-east-1"}), 990,
			Env{Bucket: "b", Region: "eu-central-1", Pub: pub}},
		// F11: the endpoint is CARLOS_S3_ENDPOINT through getenv, trimmed as s3compat trims it.
		{"endpoint", base(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "b", "CARLOS_S3_ENDPOINT": "  https://nbg1.your-objectstorage.com \n"}), 990,
			Env{Bucket: "b", Endpoint: "https://nbg1.your-objectstorage.com", Pub: pub}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadEnv(envOf(tc.env), tc.euid)
			if err != nil {
				t.Fatalf("ReadEnv: %v", err)
			}
			if got.Bucket != tc.want.Bucket || got.Region != tc.want.Region ||
				got.Endpoint != tc.want.Endpoint || !got.Pub.Equal(tc.want.Pub) {
				t.Fatalf("ReadEnv = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestReadEnvRefuses: each refusal is the approved line, nothing more.
func TestReadEnvRefuses(t *testing.T) {
	_, pubB64 := testPub(t)
	for _, tc := range []struct {
		name string
		env  map[string]string
		euid int
		want string
	}{
		{"neither", map[string]string{"CARLOS_RELEASE_PUBKEY": pubB64}, 990, msgEnvNoStore},
		{"neither, fleet box", map[string]string{"CARLOS_RELEASE_PUBKEY": pubB64, "CARLOS_FLEET": "f1"}, 990, msgEnvFleet},
		{"dir only", map[string]string{"CARLOS_RELEASE_PUBKEY": pubB64, "CARLOS_DEPLOYMENT_DIR": "/srv/deploy"}, 990, msgEnvDirStore},
		{"no public key", map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "b"}, 990, msgEnvNoPubkey},
		{"blank public key", map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "b", "CARLOS_RELEASE_PUBKEY": "  "}, 990, msgEnvNoPubkey},
		{"bad public key", map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "b", "CARLOS_RELEASE_PUBKEY": "bm90IGEga2V5"}, 990,
			"CARLOS_RELEASE_PUBKEY: expected a base64 32-byte Ed25519 public key"},
		{"root", map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "b", "CARLOS_RELEASE_PUBKEY": pubB64}, 0, msgEnvRoot},
		// Root is refused before anything else is read.
		{"root, nothing set", map[string]string{}, 0, msgEnvRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadEnv(envOf(tc.env), tc.euid)
			if err == nil {
				t.Fatalf("ReadEnv = %+v, want refusal %q", got, tc.want)
			}
			if err.Error() != tc.want {
				t.Fatalf("refusal\n got %q\nwant %q", err.Error(), tc.want)
			}
		})
	}
}
