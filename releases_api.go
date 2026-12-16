package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// The releases read of API mode, `carlos releases` through a console. It
// lives here rather than in apimode.go, whose file is at its code-health
// line cap.

// apiRelease is one row of GET .../releases: what `carlos releases` prints,
// already joined against the tags server-side (handleAPIReleasesList), so
// this client never issues a second call to fill the TAG column.
type apiRelease struct {
	Version string `json:"version"`
	Kind    string `json:"kind"`
	BuiltAt string `json:"built_at"`
	Label   string `json:"label"`
	Tag     string `json:"tag"`
	// JIT is the row's "jit" (#405), present only on a release shipped
	// with --jit; an older console never sends it, which reads as false.
	JIT bool `json:"jit,omitempty"`
}

func (s *apiSession) releases(ctx context.Context, a apiAcct, app string) ([]apiRelease, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/releases"))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var res struct {
		Releases []apiRelease `json:"releases"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("releases: unreadable response: %w", err)
	}
	return res.Releases, nil
}
