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

// Fable M1: what systemd hands the edge unit's own process (the notify
// socket for its file-descriptor store, the passed descriptors) never
// reaches a tenant's process, even if the agent still had it; an
// instance's own file value of the same name is its own.
func TestChildEnvDropsSystemdHandoff(t *testing.T) {
	keys := []string{"NOTIFY_SOCKET", "LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"}
	for _, k := range keys {
		t.Setenv(k, "agent-only")
	}
	t.Setenv("LISTEN_ADDR_KEPT", "kept")
	env := childEnv(nil)
	kept := false
	for _, kv := range env {
		if strings.HasSuffix(kv, "=agent-only") {
			t.Fatal("handed to the child:", strings.SplitN(kv, "=", 2)[0])
		}
		kept = kept || kv == "LISTEN_ADDR_KEPT=kept"
	}
	if !kept {
		t.Fatal("an unrelated variable was dropped")
	}
	found := false
	for _, kv := range childEnv(map[string]string{"NOTIFY_SOCKET": "/app/own"}) {
		found = found || kv == "NOTIFY_SOCKET=/app/own"
	}
	if !found {
		t.Fatal("the instance's own NOTIFY_SOCKET value was dropped")
	}
}
