package main

// The image key doors: /api/cli/apps/{account}/{app}/images (carlos images).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// apiImagesResult mirrors an image key door's reply (imageKeyReply).
type apiImagesResult struct {
	Kid         string `json:"kid"`
	Created     bool   `json:"created"` // the request drew Kid
	PreviousKid string `json:"previous_kid"`
	Config      struct {
		OK bool `json:"ok"`
	} `json:"config"`
	Instances []struct {
		Host string `json:"host"`
		OK   bool   `json:"ok"`
	} `json:"instances"`
	Complete bool `json:"complete"`
}

// imagesKey creates the app's image key, or with del removes its keys. Both
// also finish a change that stopped part way, which is a 200 with complete
// false, not an error.
func (s *apiSession) imagesKey(ctx context.Context, a apiAcct, app string, del bool, messages ...string) (apiImagesResult, error) {
	if del {
		return imagesResult(s.deleteJSON(ctx, apiPath(a, app, "/images/key"), messages...))
	}
	return s.imagesPost(ctx, apiPath(a, app, "/images/key"), messages)
}

// imagesRotateKey makes a new image key and keeps the current one as the
// previous. It is never the retry of a rotation that stopped part way:
// imagesKey is.
func (s *apiSession) imagesRotateKey(ctx context.Context, a apiAcct, app string, messages ...string) (apiImagesResult, error) {
	return s.imagesPost(ctx, apiPath(a, app, "/images/rotate-key"), messages)
}

func (s *apiSession) imagesPost(ctx context.Context, path string, messages []string) (apiImagesResult, error) {
	return imagesResult(s.postJSON(ctx, path, struct {
		Message string `json:"message,omitempty"`
	}{firstMutationMessage(messages)}))
}

func imagesResult(status int, body []byte, err error) (apiImagesResult, error) {
	var res apiImagesResult
	switch {
	case err != nil:
		return res, err
	case status == http.StatusNotFound:
		// The mux answers an older console, an unknown account and an app
		// that is not there with the same bytes (assetsOlderConsole).
		return res, fmt.Errorf("%w, or %s", apiErrorFromBody(status, body),
			"this console predates `carlos images` (deploy a console built from current main)")
	case status != http.StatusOK:
		return res, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return res, fmt.Errorf("unreadable response: %w", err)
	}
	return res, nil
}
