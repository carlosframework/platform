package main

import (
	"encoding/json"

	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/release"
)

// binaryShipMeta is the meta part of a binary or static ship
// (handleAPIShip, internal/console/apicli.go). Every field past kind is
// omitempty, so a ship that sets none of them sends the bytes it sent
// before the field existed.
type binaryShipMeta struct {
	Version       string          `json:"version"`
	Kind          string          `json:"kind"`
	Label         string          `json:"label,omitempty"`
	Notes         string          `json:"notes,omitempty"`
	Message       string          `json:"message,omitempty"`
	Capabilities  json.RawMessage `json:"capabilities,omitempty"`
	ProgramChange bool            `json:"program_change,omitempty"`
	Swap          string          `json:"swap,omitempty"`
	Stateless     bool            `json:"stateless,omitempty"`
	Assets        *release.Assets `json:"assets,omitempty"`
	Mail          string          `json:"mail,omitempty"`
	// JIT is `carlos ship --jit` on a binary release (#405), carried on the
	// session as shipStateless is.
	JIT bool `json:"jit,omitempty"`
}

// binaryShipMetaJSON is ship's meta part: the arguments, and the
// declarations runShip set on the session. capsSet is sent as its
// canonical re-marshal (see ship).
func (s *apiSession) binaryShipMetaJSON(version, kind, label, notes, message string, capsSet *caps.Set, programChange bool) ([]byte, error) {
	var capsRaw json.RawMessage
	if capsSet != nil {
		b, err := json.Marshal(capsSet)
		if err != nil {
			return nil, err
		}
		capsRaw = b
	}
	return json.Marshal(binaryShipMeta{
		Version: version, Kind: kind, Label: label, Notes: notes, Message: message,
		Capabilities: capsRaw, ProgramChange: programChange,
		Swap: s.shipSwap, Stateless: s.shipStateless,
		Assets: shipAssetsBlock(s.shipAssets, s.shipImageSizes),
		Mail:   s.shipMail, JIT: s.shipJIT,
	})
}

// shipKindRefusal refuses a declaration the release's kind cannot carry,
// --stateless or --jit on a static site, before the mode split, so both
// doors refuse it with one sentence.
func shipKindRefusal(kind string, stateless, jit bool) error {
	if err := shipStatelessRefusal(kind, stateless); err != nil {
		return err
	}
	return release.ValidateJIT(&release.Manifest{Kind: kind, JIT: jit})
}
