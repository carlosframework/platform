package activator

import (
	"strings"
	"testing"
)

func TestTerminationProofCredentials(t *testing.T) {
	for _, key := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_SHARED_CREDENTIALS_FILE", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_CREDENTIALS_FULL_URI"} {
		t.Setenv(key, "box-role-only")
	}
	for _, kv := range childEnv(nil) {
		if strings.HasSuffix(kv, "=box-role-only") {
			t.Fatal("inherited box credential configuration", strings.SplitN(kv, "=", 2)[0])
		}
	}
	env := childEnv(map[string]string{"AWS_ACCESS_KEY_ID": "tenant-store-key"})
	found := false
	for _, kv := range env {
		if kv == "AWS_ACCESS_KEY_ID=tenant-store-key" {
			found = true
		}
	}
	if !found {
		t.Fatal("tenant-scoped delivered credential removed")
	}
}

func TestTerminationChildEnvironmentKeepsAWSSettings(t *testing.T) {
	for _, key := range []string{"AWS_REGION", "AWS_DEFAULT_REGION", "AWS_CA_BUNDLE"} {
		t.Setenv(key, "configured")
		found := false
		for _, kv := range childEnv(nil) {
			if kv == key+"=configured" {
				found = true
			}
		}
		if !found {
			t.Errorf("lost %s", key)
		}
	}
}
