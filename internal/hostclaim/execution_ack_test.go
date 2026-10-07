package hostclaim

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestAcknowledgeExecutionWritesExactJournalValue(t *testing.T) {
	expires := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	ack := ExecutionAcknowledgement{Op: "op-move", Enrollment: "enrollment-1", BootID: "boot-1", ControllerID: "controller-1", LeaseETag: `"lease-etag"`, Expires: expires}
	c := &Claim{Op: Op{Kind: KindMoving, ID: "op-move", Participants: []string{"box-a"}}}
	if err := AcknowledgeExecution("box-a", ack)(c); err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(ack)
	if got := c.Op.Journal["exec_ack.box-a"]; got != string(want) {
		t.Fatalf("journal = %q, want %q", got, want)
	}
	if err := AcknowledgeExecution("box-a", ack)(c); !errors.Is(err, ErrAckAlreadyApplied) {
		t.Fatalf("idempotent retry = %v", err)
	}
	changed := ack
	changed.LeaseETag = `"other"`
	if err := AcknowledgeExecution("box-a", changed)(c); !errors.Is(err, ErrWrongState) {
		t.Fatalf("conflicting ack = %v", err)
	}
}

func TestAcknowledgeExecutionRefusesServingAndNonparticipants(t *testing.T) {
	ack := ExecutionAcknowledgement{Op: "op", Enrollment: "e", BootID: "b", ControllerID: "c", LeaseETag: "tag", Expires: time.Now()}
	for name, c := range map[string]*Claim{
		"serving":        {Op: Op{Kind: KindServing, Participants: []string{"box"}}},
		"nonparticipant": {Op: Op{Kind: KindMoving, ID: "op", Participants: []string{"other"}}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := AcknowledgeExecution("box", ack)(c); !errors.Is(err, ErrWrongState) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}
