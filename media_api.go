// media_api.go is the console API client for media conversion and browser
// uploads (media conversion spec §5.2, §5.5, §5.6): the doors' answers,
// decoded into local structs (the root package never imports
// internal/media or internal/mediajobs), and one round trip per call
// through apiSession. The verbs that print them are media_cli.go and
// store_uploads.go.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// apiUploadsReply is both browser-uploads doors' answer
// (internal/console/apistoreuploads.go uploadsAnswer).
type apiUploadsReply struct {
	Enabled       bool     `json:"enabled"`
	Origins       []string `json:"origins"`
	BucketMatches bool     `json:"bucket_matches"`
	Mismatch      string   `json:"mismatch"`
}

// storeUploadsCall is one round trip to .../store/uploads: GET when in is
// nil, else POST.
func (s *apiSession) storeUploadsCall(ctx context.Context, a apiAcct, app string, in any) (apiUploadsReply, error) {
	path := apiPath(a, app, "/store/uploads")
	var status int
	var body []byte
	var err error
	if in == nil {
		status, body, err = s.getJSON(ctx, path)
	} else {
		status, body, err = s.postJSON(ctx, path, in)
	}
	if err != nil {
		return apiUploadsReply{}, err
	}
	if status != http.StatusOK {
		return apiUploadsReply{}, apiErrorFromBody(status, body)
	}
	var out apiUploadsReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiUploadsReply{}, fmt.Errorf(storeUploadsText("cli.uploads.unreadable"), err)
	}
	return out, nil
}

// storeUploadsSet turns browser uploads on (with origins, none meaning the
// app's hostnames) or off.
func (s *apiSession) storeUploadsSet(ctx context.Context, a apiAcct, app string, enabled bool, origins []string) (apiUploadsReply, error) {
	in := struct {
		Enabled bool     `json:"enabled"`
		Origins []string `json:"origins,omitempty"`
	}{enabled, origins}
	return s.storeUploadsCall(ctx, a, app, in)
}

// storeUploadsStatus reads browser uploads' state and whether the bucket
// still holds the rules the platform wrote.
func (s *apiSession) storeUploadsStatus(ctx context.Context, a apiAcct, app string) (apiUploadsReply, error) {
	return s.storeUploadsCall(ctx, a, app, nil)
}

// mediaJobAnswer mirrors the console's answer for one conversion.
type mediaJobAnswer struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Key    string `json:"key"`
	Preset string `json:"preset"`
	Class  string `json:"class"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Source *struct {
		DurationMS int64 `json:"duration_ms"`
		Width      int   `json:"width"`
		Height     int   `json:"height"`
	} `json:"source"`
	Outputs []struct {
		Key    string `json:"key"`
		Bytes  int64  `json:"bytes"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	} `json:"outputs"`
}

func (j mediaJobAnswer) settled() bool { return j.State == "done" || j.State == "failed" }

// mediaConvert POSTs a conversion; 200 (an existing job) and 202 (a new
// one) both answer a job.
func (a *apiSession) mediaConvert(ctx context.Context, acct apiAcct, app string, body map[string]string) (mediaJobAnswer, int, error) {
	status, resp, err := a.postJSON(ctx, apiPath(acct, app, "/media/conversions"), body)
	if err != nil {
		return mediaJobAnswer{}, 0, err
	}
	if status != http.StatusOK && status != http.StatusAccepted {
		return mediaJobAnswer{}, status, apiErrorFromBody(status, resp)
	}
	return decodeMediaJob(status, resp)
}

// mediaJob reads one conversion.
func (a *apiSession) mediaJob(ctx context.Context, acct apiAcct, app, id string) (mediaJobAnswer, int, error) {
	status, resp, err := a.getJSON(ctx, apiPath(acct, app, "/media/conversions/"+url.PathEscape(id)))
	if err != nil {
		return mediaJobAnswer{}, 0, err
	}
	if status != http.StatusOK {
		return mediaJobAnswer{}, status, apiErrorFromBody(status, resp)
	}
	return decodeMediaJob(status, resp)
}

func decodeMediaJob(status int, resp []byte) (mediaJobAnswer, int, error) {
	var out mediaJobAnswer
	if err := json.Unmarshal(resp, &out); err != nil {
		return mediaJobAnswer{}, status, fmt.Errorf("media: unreadable response: %w", err)
	}
	return out, status, nil
}

// mediaSystemStatus mirrors GET /api/cli/system/media.
type mediaSystemStatus struct {
	Configured bool   `json:"configured"`
	Region     string `json:"region"`
	Image      struct {
		Digest  string `json:"digest"`
		BuiltAt string `json:"built_at"`
		FFmpeg  string `json:"ffmpeg"`
		AgeDays *int   `json:"age_days"`
	} `json:"image"`
	Checks     map[string]string `json:"checks"`
	Queued     map[string]int    `json:"queued"`
	Running    map[string]int    `json:"running"`
	Done24h    int               `json:"done_24h"`
	Failed24h  int               `json:"failed_24h"`
	FailedBy24 map[string]int    `json:"failed_by_code_24h"`
}

func (a *apiSession) systemMediaStatus(ctx context.Context) (mediaSystemStatus, error) {
	status, body, err := a.getJSON(ctx, "/api/cli/system/media")
	if err != nil {
		return mediaSystemStatus{}, err
	}
	if status != http.StatusOK {
		return mediaSystemStatus{}, apiErrorFromBody(status, body)
	}
	var out mediaSystemStatus
	if err := json.Unmarshal(body, &out); err != nil {
		return mediaSystemStatus{}, fmt.Errorf("system media status: unreadable response: %w", err)
	}
	return out, nil
}
