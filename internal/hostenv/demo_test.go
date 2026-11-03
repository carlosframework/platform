package hostenv

import "testing"

func TestDemoBoxKeysAllowed(t *testing.T) {
	for _, key := range []string{"CARLOS_DEMO_BOX", "CARLOS_DEMO_ACCOUNT", "CARLOS_DEMO_FLEET", "CARLOS_DEMO_DOMAIN"} {
		if !Allowed(key) {
			t.Errorf("not allowed: %s", key)
		}
	}
}
