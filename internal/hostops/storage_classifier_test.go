package hostops

import (
	"context"
	"errors"
	"testing"
)

func TestReviewedStorageFamiliesRefuseLookalikes(t *testing.T) {
	keys := []string{"economics/active.json", "economics/bills/2026-10.json", "economics/scenarios/test.json", "infra/inventory.json", "usage/census/2026-10-07.json", "usage/storage/2026-10-07.json", "usage/accounts/bab/2026-10.json", "status/consoles/console-a.json", "control/moves-console.json", "accounts/bab/telemetry.json", "system/antivirus.json", "bootstrap/router/66587fa/carlos-linux-arm64", "control/system/router/canary.json"}
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			if _, check := deploymentFamily(key); check == nil {
				t.Fatalf("family not recognized: %s", key)
			}
			for _, bad := range []string{key + "/apps/bab/demo", key + ".extra", "unknown/" + key} {
				if _, check := deploymentFamily(bad); check != nil {
					t.Fatalf("lookalike admitted: %s", bad)
				}
			}
			if _, _, err := classifyDeploymentFamily(nil, MutationTarget{Method: "Delete", Key: key}); !errors.Is(err, ErrUnclassified) {
				t.Fatalf("delete allowed: %v", err)
			}
			if _, _, err := classifyDeploymentFamily(nil, MutationTarget{Method: "Put", Key: key, After: []byte(`{"app":"demo","unknown":true}`)}); err == nil && key != "bootstrap/router/66587fa/carlos-linux-arm64" {
				t.Fatal("unknown body allowed")
			}
		})
	}
	for _, key := range []string{"usage/apps/bab/demo.json", "economics/apps/bab/demo.json", "accounts/bab/telemetry/demo.json", "bootstrap/router/../carlos-linux-arm64", "usage/accounts/bab/not-a-month.json", "usage/census/2026-99-99.json", "control/system/router/other.json"} {
		if _, err := ClassifyMutation(context.Background(), nil, nil, MutationTarget{Method: "Put", Key: key, After: []byte(`{}`)}); err == nil {
			t.Fatalf("unknown family admitted: %s", key)
		}
	}
}

func TestReviewedStorageBodiesBindIdentityAndScope(t *testing.T) {
	for _, tc := range []struct {
		key, body string
		ok        bool
	}{
		{"accounts/bab/telemetry.json", `{"analytics":{"count":"edge","door":"on"},"errors":{"log_level":"warn"}}`, true},
		{"accounts/bab/telemetry.json", `{"app":"demo","analytics":{"count":"edge"}}`, false},
		{"accounts/bab/telemetry.json", `{"analytics":{"count":"unknown"}}`, false},
		{"usage/census/2026-10-07.json", `{"v":1,"date":"2026-10-08"}`, false},
		{"usage/storage/2026-10-07.json", `{"v":99,"date":"2026-10-07"}`, false},
		{"usage/accounts/bab/2026-10.json", `{"v":1,"account":"cac","month":"2026-10"}`, false},
		{"status/consoles/console-a.json", `{"component":"console","actor":"console-b","instance_id":"console-b"}`, false},
		{"control/moves-console.json", `{"v":99,"protocol":1}`, false},
		{"economics/bills/2026-10.json", `{"schema":1,"month":"2026-09","source":"manual"}`, false},
	} {
		t.Run(tc.key+tc.body, func(t *testing.T) {
			_, _, err := classifyDeploymentFamily(nil, MutationTarget{Method: "Put", Key: tc.key, After: []byte(tc.body)})
			if (err == nil) != tc.ok {
				t.Fatalf("err=%v want ok=%v", err, tc.ok)
			}
		})
	}
	for _, key := range []string{"usage/census/2026-10-07.json", "usage/storage/2026-10-07.json", "bootstrap/router/66587fa/carlos-linux-arm64"} {
		if _, _, err := classifyDeploymentFamily(nil, MutationTarget{Method: "Put", Key: key, ETag: "existing", After: []byte(`{}`)}); err == nil {
			t.Fatalf("immutable overwrite admitted: %s", key)
		}
	}
}
