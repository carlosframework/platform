package replicas

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

const (
	CoordinatorTTL          = 15 * time.Minute
	CoordinatorRenewAfter   = 5 * time.Minute
	CoordinatorSafetyMargin = 30 * time.Second
)

func CheckAuthority(current *Coordinator, term, box, boot string, now time.Time) error {
	if current == nil || term == "" || box == "" || boot == "" || current.Term != term || current.Box != box || current.BootID != boot || !now.Before(current.ExpiresAt) {
		return ErrFenced
	}
	return nil
}

func ChangeCoordinator(current *Coordinator, change CoordinatorChange, now time.Time) (Coordinator, error) {
	if change.Box == "" || change.BootID == "" || now.IsZero() {
		return Coordinator{}, ErrInvalid
	}
	if change.Op == "acquire" {
		if change.Term != "" {
			return Coordinator{}, ErrInvalid
		}
		if current != nil && now.Before(current.ExpiresAt) {
			return Coordinator{}, &CoordinatorHeldError{RetryAt: current.ExpiresAt}
		}
		var term [16]byte
		if _, err := rand.Read(term[:]); err != nil {
			return Coordinator{}, err
		}
		return Coordinator{Term: hex.EncodeToString(term[:]), Box: change.Box, BootID: change.BootID, ExpiresAt: now.Add(CoordinatorTTL)}, nil
	}
	if err := CheckAuthority(current, change.Term, change.Box, change.BootID, now); err != nil {
		return Coordinator{}, err
	}
	next := *current
	switch change.Op {
	case "renew":
		next.ExpiresAt = now.Add(CoordinatorTTL)
	case "release":
		next.ExpiresAt = now
	default:
		return Coordinator{}, ErrInvalid
	}
	return next, nil
}
