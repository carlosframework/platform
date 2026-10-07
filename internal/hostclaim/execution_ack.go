package hostclaim

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrAckAlreadyApplied = errors.New("hostclaim: execution acknowledgement already applied")

type ExecutionAcknowledgement struct {
	Op           string    `json:"op"`
	Enrollment   string    `json:"enrollment"`
	BootID       string    `json:"boot_id"`
	ControllerID string    `json:"controller_id"`
	LeaseETag    string    `json:"lease_etag"`
	Expires      time.Time `json:"expires"`
}

// AcknowledgeExecution records the first acknowledged lease for one required
// participant. The lease write and durable local state happen before this
// transition; a conflicting acknowledgement is never overwritten.
func AcknowledgeExecution(box string, ack ExecutionAcknowledgement) func(*Claim) error {
	return func(c *Claim) error {
		if !validBoxReference(box) || c.Op.Kind == "" || c.Op.Kind == KindServing || c.Op.ID == "" || ack.Op != c.Op.ID ||
			ack.Enrollment == "" || ack.BootID == "" || ack.ControllerID == "" || ack.LeaseETag == "" || ack.Expires.IsZero() ||
			!stringPresent(c.Op.Participants, box) {
			return fmt.Errorf("%w: execution acknowledgement is not for a required active participant", ErrWrongState)
		}
		raw, err := json.Marshal(ack)
		if err != nil {
			return err
		}
		if c.Op.Journal == nil {
			c.Op.Journal = map[string]string{}
		}
		key := "exec_ack." + box
		if previous, ok := c.Op.Journal[key]; ok {
			if previous == string(raw) {
				return ErrAckAlreadyApplied
			}
			return fmt.Errorf("%w: participant already acknowledged different lease", ErrWrongState)
		}
		c.Op.Journal[key] = string(raw)
		return nil
	}
}

func validBoxReference(box string) bool {
	if box == "" || len(box) > 128 || strings.ContainsAny(box, "/\\\x00\r\n\t ") {
		return false
	}
	return true
}
