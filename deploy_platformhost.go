package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// platformHost asks the console's platform-host door (platform accounts
// spec §6.3) to give app its first host, <app>.<sqid>.<apps-domain>, as a
// static record on channel: the service credential's way to the host a
// person gets through the instances-manifest door, which is person-only.
// The door's answer is the create door's, so the record decodes the same.
//
// Only the refusals the deploy's fallbacks act on are an *enableError, which
// carries the status: 404 (a console without this door, which
// mintPlatformHost answers with the manifest door's 403) and 503 (no apps
// domain, which runDeploy's enableUnavailable turns into its own refusal).
// Every other refusal is a plain error with the door's sentence, so a cap,
// a host already held or another operation in progress stops the deploy
// saying so, as the person path's create does. The 409 for an instance
// domain an operator pinned elsewhere is among them: no code tells it apart
// from the create's own 409s.
func (s *apiSession) platformHost(ctx context.Context, a apiAcct, app, channel, message string) (apiInstanceRecord, error) {
	in := struct {
		Channel string `json:"channel"`
		Message string `json:"message,omitempty"`
	}{channel, message}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/platform-host"), in)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	switch status {
	case http.StatusCreated:
	case http.StatusNotFound, http.StatusServiceUnavailable:
		return apiInstanceRecord{}, &enableError{status: status, msg: apiErrorFromBody(status, body).Error()}
	default:
		return apiInstanceRecord{}, apiErrorFromBody(status, body)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, fmt.Errorf(cliPlatformCopyPlatformHostUnreadable, err)
	}
	return out, nil
}
