package host

import (
	"encoding/json"

	"github.com/carlosframework/platform/internal/rootstate"
	"github.com/carlosframework/platform/internal/status"
)

// namedUnitsStatusMax caps the record the agent will carry in a heartbeat.
const namedUnitsStatusMax = 64 << 10

// namedUnitsStatusProbe reads root's named-units record for the heartbeat.
// Any failure (store absent, untrusted, unreadable, oversized, malformed,
// or a platform without rootstate) is nil: it never fails the heartbeat.
func namedUnitsStatusProbe() *status.NamedUnitsStatus {
	return readNamedUnitsStatus(namedUnitsStatusDir)
}

func readNamedUnitsStatus(dir string) *status.NamedUnitsStatus {
	s, err := rootstate.Open(dir, false, true)
	if err != nil {
		return nil
	}
	defer s.Close()
	raw, err := s.Read("status.json")
	if err != nil {
		return nil
	}
	return decodeNamedUnitsStatus(raw)
}

func decodeNamedUnitsStatus(raw []byte) *status.NamedUnitsStatus {
	if len(raw) > namedUnitsStatusMax {
		return nil
	}
	var st status.NamedUnitsStatus
	if json.Unmarshal(raw, &st) != nil {
		return nil
	}
	return &st
}
