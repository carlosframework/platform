package hostenv

import "testing"

func TestDemoBoxKeysArePerBoxOnly(t *testing.T) {
	for _, key := range []string{"CARLOS_DEMO_BOX", "CARLOS_DEMO_ACCOUNT", "CARLOS_DEMO_FLEET", "CARLOS_DEMO_DOMAIN"} {
		if Allowed(key) {
			t.Errorf("box authority allowed in shared/region parameters: %s", key)
		}
	}
}
