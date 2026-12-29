package main

import (
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/release"
)

const shipStatelessNote = "this release gets no local database or CARLOS_DB. an HA instance's database is still kept and replicated, but this release can't open it"
const shipStatelessNoEcho = "the console did not confirm the stateless declaration, so the ship could not be verified"

func shipStatelessRefusal(kind string, stateless bool) error {
	return release.ValidateStateless(&release.Manifest{Kind: kind, Stateless: stateless})
}

func checkStatelessEcho(sent bool, body []byte) error {
	if !sent {
		return nil
	}
	var echo struct {
		Stateless bool `json:"stateless"`
	}
	if err := json.Unmarshal(body, &echo); err != nil || !echo.Stateless {
		return errors.New(shipStatelessNoEcho)
	}
	return nil
}
