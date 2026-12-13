package activator

import (
	"errors"
	"testing"
)

// Hostname reuse remains #199's responsibility. A new lifetime still sees
// the predecessor's escrow under the same hostname and application key.
func TestEscrowHostnameReuseInheritsOrRefusesAfterKeyChange(t *testing.T) {
	for _, changeKey := range []bool{false, true} {
		name := "same-key-inherits"
		if changeKey {
			name = "changed-key-refuses"
		}
		t.Run(name, func(t *testing.T) {
			b, rt := escrowBackend(t, escrowHost)
			rt.Incarnation = 1
			if err := b.Registry.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			writeEnv(t, b, rt, envA)
			writeFiles(t, b, rt, map[string]string{"instance.key": "predecessor-key", "report.token": "predecessor-token"})
			mustPublish(t, b, rt)
			if err := b.Registry.Delete(rt.Host); err != nil {
				t.Fatal(err)
			}
			restartEscrow(t, b)
			next, nrt := otherBox(t, b, rt)
			nrt.Incarnation = 2
			if changeKey {
				next.EscrowKeys = testEscrowKeys(t)
			}
			if err := next.Registry.Upsert(nrt); err != nil {
				t.Fatal(err)
			}
			holdLease(t, next, nrt)
			counted := &escrowCountingStore{Store: next.FilesStore}
			next.FilesStore = counted
			env, err := next.launchEnvForTest(nrt)
			if changeKey {
				if !errors.Is(err, ErrEscrowNotReady) {
					t.Fatalf("new key must refuse predecessor escrow: %v", err)
				}
				if counted.puts.Load() != 0 || envFileBytes(t, next, nrt) != "" {
					t.Fatal("refused successor wrote or minted secrets")
				}
				return
			}
			if err != nil || env[InstanceKeyVar] != "key-a" || env["CARLOS_ADMIN_TOKEN"] != "tok-a" {
				t.Fatalf("same-key successor must inherit predecessor env: %v %v", env, err)
			}
			if readFile(t, next, nrt, "instance.key") != "predecessor-key" || readFile(t, next, nrt, "report.token") != "predecessor-token" {
				t.Fatal("same-key successor did not inherit predecessor trio")
			}
		})
	}
}
