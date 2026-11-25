package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/awsmanaged"
)

// TestManagedProvidersFromEnv: managed fleet providers exist only on an
// explicit opt-in. Opted in, every missing or invalid setting is an error
// naming its variable (the console stops, as the app-store backend does);
// a backend other than aws is refused and never replaced by a fake.
func TestManagedProvidersFromEnv(t *testing.T) {
	// The SDK loads with dummy credentials, no shared files and no metadata
	// service: nothing here may reach AWS.
	dir := t.TempDir()
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "example-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_DEFAULT_PROFILE", "")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "none"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "none"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	valid := map[string]string{
		"CARLOS_MANAGED_FLEETS_BACKEND":      "aws",
		"CARLOS_MANAGED_FLEET_DEPLOYMENT":    "dev",
		"CARLOS_MANAGED_FLEET_ACCOUNT_ID":    "123456789012",
		"CARLOS_MANAGED_FLEET_REGIONS":       "eu-west-1, us-east-1",
		"CARLOS_MANAGED_FLEET_IAM_REGION":    "us-east-1",
		"CARLOS_MANAGED_FLEET_BUCKET_PREFIX": "carlos-dev-fleet-",
		"CARLOS_MANAGED_FLEET_USER_PATH":     "/carlos-managed-fleet/",
		"CARLOS_MANAGED_FLEET_BOUNDARY":      "arn:aws:iam::123456789012:policy/carlos-managed-fleet-boundary",
		"CARLOS_TUNNEL_HOST":                 "tunnel.example.com",
		"CARLOS_RELEASE_KEY":                 base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)),
		"CARLOS_RELEASE_PUBKEY":              base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32)).Public().(ed25519.PublicKey)),
	}
	env := func(edit map[string]string) func(string) string {
		m := map[string]string{}
		for k, v := range valid {
			m[k] = v
		}
		for k, v := range edit {
			m[k] = v
		}
		return func(k string) string { return m[k] }
	}
	ctx := context.Background()

	t.Run("off", func(t *testing.T) {
		c, s, dep, err := managedProvidersFromEnv(ctx, env(map[string]string{"CARLOS_MANAGED_FLEETS_BACKEND": ""}))
		if c != nil || s != nil || dep != "" || err != nil {
			t.Fatalf("unset backend: %v %v %q %v", c, s, dep, err)
		}
		c, s, dep, err = managedProvidersFromEnv(ctx, func(string) string { return "" })
		if c != nil || s != nil || dep != "" || err != nil {
			t.Fatalf("empty environment: %v %v %q %v", c, s, dep, err)
		}
	})
	t.Run("valid", func(t *testing.T) {
		c, s, dep, err := managedProvidersFromEnv(ctx, env(nil))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := c.(*awsmanaged.Compute); !ok {
			t.Fatalf("compute %T", c)
		}
		if _, ok := s.(*awsmanaged.Storage); !ok {
			t.Fatalf("storage %T", s)
		}
		if dep != "dev" {
			t.Fatalf("deployment %q", dep)
		}
	})
	for _, c := range []struct {
		name, key, value string
	}{
		{"fake backend", "CARLOS_MANAGED_FLEETS_BACKEND", "fake"},
		{"other backend", "CARLOS_MANAGED_FLEETS_BACKEND", "gcp"},
		{"no deployment", "CARLOS_MANAGED_FLEET_DEPLOYMENT", ""},
		{"bad deployment", "CARLOS_MANAGED_FLEET_DEPLOYMENT", "dev box"},
		{"no account", "CARLOS_MANAGED_FLEET_ACCOUNT_ID", ""},
		{"short account", "CARLOS_MANAGED_FLEET_ACCOUNT_ID", "12345678901"},
		{"lettered account", "CARLOS_MANAGED_FLEET_ACCOUNT_ID", "12345678901a"},
		{"no regions", "CARLOS_MANAGED_FLEET_REGIONS", ""},
		{"region not a region", "CARLOS_MANAGED_FLEET_REGIONS", "eu-west-1,europe"},
		{"region twice", "CARLOS_MANAGED_FLEET_REGIONS", "eu-west-1,eu-west-1"},
		{"empty region in list", "CARLOS_MANAGED_FLEET_REGIONS", "eu-west-1,"},
		{"no iam region", "CARLOS_MANAGED_FLEET_IAM_REGION", ""},
		{"bad iam region", "CARLOS_MANAGED_FLEET_IAM_REGION", "global"},
		{"no prefix", "CARLOS_MANAGED_FLEET_BUCKET_PREFIX", ""},
		{"upper prefix", "CARLOS_MANAGED_FLEET_BUCKET_PREFIX", "Carlos-"},
		{"no user path", "CARLOS_MANAGED_FLEET_USER_PATH", ""},
		{"root user path", "CARLOS_MANAGED_FLEET_USER_PATH", "/"},
		{"store user path", "CARLOS_MANAGED_FLEET_USER_PATH", "/carlos-store/"},
		{"store parent path", "CARLOS_MANAGED_FLEET_USER_PATH", "/carlos-store/fleets/"},
		{"no boundary", "CARLOS_MANAGED_FLEET_BOUNDARY", ""},
		{"boundary in another account", "CARLOS_MANAGED_FLEET_BOUNDARY", "arn:aws:iam::210987654321:policy/carlos-managed-fleet-boundary"},
		{"boundary not a policy", "CARLOS_MANAGED_FLEET_BOUNDARY", "arn:aws:iam::123456789012:role/carlos"},
		{"no hub host", "CARLOS_TUNNEL_HOST", ""},
		{"dot hub host", "CARLOS_TUNNEL_HOST", "."},
		{"URL hub host", "CARLOS_TUNNEL_HOST", "https://tunnel.example.com"},
		{"hub host with port", "CARLOS_TUNNEL_HOST", "tunnel.example.com:443"},
		{"hub host with path", "CARLOS_TUNNEL_HOST", "tunnel.example.com/x"},
		{"no release key", "CARLOS_RELEASE_KEY", ""},
		{"malformed release key", "CARLOS_RELEASE_KEY", "set"},
		{"no release public key", "CARLOS_RELEASE_PUBKEY", ""},
		{"another release public key", "CARLOS_RELEASE_PUBKEY", base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{8}, 32)).Public().(ed25519.PublicKey))},
		{"scoped release key", "CARLOS_RELEASE_KEY", "scoped:" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))},
		{"punycode prefix", "CARLOS_MANAGED_FLEET_BUCKET_PREFIX", "xn--fleet-"},
		{"sthree prefix", "CARLOS_MANAGED_FLEET_BUCKET_PREFIX", "sthree-fleet-"},
		{"demo prefix", "CARLOS_MANAGED_FLEET_BUCKET_PREFIX", "amzn-s3-demo-"},
		{"long user path", "CARLOS_MANAGED_FLEET_USER_PATH", "/" + strings.Repeat("a/", 256)},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, s, dep, err := managedProvidersFromEnv(ctx, env(map[string]string{c.key: c.value}))
			if err == nil || p != nil || s != nil || dep != "" {
				t.Fatalf("accepted: %v %v %q %v", p, s, dep, err)
			}
			if !strings.Contains(err.Error(), c.key) {
				t.Fatalf("error does not name %s: %v", c.key, err)
			}
			if c.key == "CARLOS_RELEASE_PUBKEY" && !strings.Contains(err.Error(), "CARLOS_RELEASE_KEY ") {
				t.Fatalf("a mismatched pair names only one variable: %v", err)
			}
		})
	}
}
