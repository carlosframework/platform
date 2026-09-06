package main

import "testing"

// The wiring resolver, whose refusals are otherwise a fatal path nobody can
// exercise.
func TestScannerWiring(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	t.Run("nothing set", func(t *testing.T) {
		addr, seed, err := scannerWiring(env(nil))
		if addr != "" || seed || err != nil {
			t.Fatalf("= %q, %v, %v", addr, seed, err)
		}
	})

	t.Run("explicit addr", func(t *testing.T) {
		addr, seed, err := scannerWiring(env(map[string]string{"CARLOS_CLAMD_ADDR": "scanner:3310"}))
		if addr != "scanner:3310" || seed || err != nil {
			t.Fatalf("= %q, %v, %v", addr, seed, err)
		}
	})

	// The deprecated variable is still a WIRING source, retaining the socket
	// default. Without this a deployment that set only CARLOS_STORE_SCANNER
	// would get no address, no Scanner and no pass — scanning stopping
	// silently on upgrade, which is the failure the migration exists to close.
	t.Run("deprecated var wires the default socket and asks for a seed", func(t *testing.T) {
		addr, seed, err := scannerWiring(env(map[string]string{"CARLOS_STORE_SCANNER": "clamav"}))
		if addr != "/run/clamav/clamd.ctl" || !seed || err != nil {
			t.Fatalf("= %q, %v, %v", addr, seed, err)
		}
	})

	t.Run("deprecated var does not override an explicit addr", func(t *testing.T) {
		addr, seed, err := scannerWiring(env(map[string]string{
			"CARLOS_STORE_SCANNER": "clamav", "CARLOS_CLAMD_ADDR": "scanner:3310",
		}))
		if addr != "scanner:3310" || !seed || err != nil {
			t.Fatalf("= %q, %v, %v", addr, seed, err)
		}
	})

	t.Run("socket alias", func(t *testing.T) {
		addr, _, err := scannerWiring(env(map[string]string{"CARLOS_CLAMD_SOCKET": "/tmp/c.sock"}))
		if addr != "/tmp/c.sock" || err != nil {
			t.Fatalf("= %q, %v", addr, err)
		}
	})

	t.Run("conflicting addr and socket", func(t *testing.T) {
		if _, _, err := scannerWiring(env(map[string]string{
			"CARLOS_CLAMD_ADDR": "a:1", "CARLOS_CLAMD_SOCKET": "/b",
		})); err == nil {
			t.Fatal("two disagreeing addresses were accepted")
		}
	})

	t.Run("unknown engine", func(t *testing.T) {
		if _, _, err := scannerWiring(env(map[string]string{"CARLOS_STORE_SCANNER": "guardduty"})); err == nil {
			t.Fatal("an unknown engine was accepted")
		}
	})
}
