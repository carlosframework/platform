package hostbox

import "testing"

func TestPlan11CompletedProducerDoesNotCloseLaunches(t *testing.T) {
	j, r := roleLaunchFixture(t)
	if err := j.RecordProducer(t.Context(), r.Target, "timer-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := j.CompleteProducer(t.Context(), r.Target, "timer-1", ProducerCompletion{}); err != nil {
		t.Fatal(err)
	}
	if err := j.IntendUnit(t.Context(), r); err != nil {
		t.Fatalf("ordinary completion closed writer admission: %v", err)
	}
}
