package main

import (
	"os"
	"regexp"
	"testing"
)

// TestEveryRegisteredClaimWorkerIsStarted: registerClaimWorkers
// (internal/console/claim_workers.go) names each background worker, but only
// serve's explicit RunClaimWorker list starts one. A worker registered and
// never started passes every console test and does nothing in production.
func TestEveryRegisteredClaimWorkerIsStarted(t *testing.T) {
	reg, err := os.ReadFile("../../internal/console/claim_workers.go")
	if err != nil {
		t.Fatal(err)
	}
	main, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	registered := regexp.MustCompile(`(?m)^\t\t"([A-Za-z]+)":\s+s\.`).FindAllSubmatch(reg, -1)
	if len(registered) < 10 {
		t.Fatalf("found only %d registered workers; the pattern no longer matches claim_workers.go", len(registered))
	}
	// Each is started through startClaimWorker, which runs it on the stop's
	// worker context (stop.go), never on a background one a stop cannot
	// cancel or wait for.
	started := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\tstartClaimWorker\("([A-Za-z]+)"\)$`).FindAllSubmatch(main, -1) {
		started[string(m[1])] = true
	}
	if !regexp.MustCompile(`startClaimWorker := func\(name string\) \{\s+work\.Go\(name, func\(ctx context\.Context\) \{ srv\.RunClaimWorker\(ctx, name\) \}\)`).Match(main) {
		t.Error("startClaimWorker no longer runs RunClaimWorker on work's context")
	}
	if regexp.MustCompile(`RunClaimWorker\(context\.Background\(\)`).Match(main) {
		t.Error("a claim worker is started on context.Background(), which a stop cannot cancel or wait for")
	}
	names := map[string]bool{}
	for _, m := range registered {
		name := string(m[1])
		names[name] = true
		if !started[name] {
			t.Errorf("claim worker %s is registered but serve never starts it", name)
		}
	}
	// Managed fleets 1b, Task 6: the relabel worker is one of them.
	if !names["FleetRelabel"] || !started["FleetRelabel"] {
		t.Error("the FleetRelabel worker is not registered and started")
	}
}

func TestManagedWorkerStartup(t *testing.T) {
	TestEveryRegisteredClaimWorkerIsStarted(t)
	reg, err := os.ReadFile("../../internal/console/claim_workers.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`"ManagedFleets":\s+s.StartManagedFleets`).Match(reg) {
		t.Fatal("managed worker missing")
	}
}
