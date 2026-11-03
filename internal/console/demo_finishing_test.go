package console

import (
	"testing"
)

func TestDemoSettlementStatusFinishing(t *testing.T) {
	s, _, j := demoSettlementFixture(t, true)
	for _, stage := range []string{"settling:failed", "rollback:v0.0.0-demo.1", "restoring:v0.0.0-demo.1"} {
		if _, err := s.store.db.Exec(`UPDATE demo_jobs SET publish_stage=? WHERE id=?`, stage, j.ID); err != nil {
			t.Fatal(err)
		}
		got := demoSettlementStatus(t, s, j)
		if got["status"] != "starting" || got["message"] != "The update is finishing. Try again shortly." || got["url"] != nil {
			t.Errorf("%s: misleading settlement response: %v", stage, got)
		}
	}
}
