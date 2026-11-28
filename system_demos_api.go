package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"github.com/carlosframework/platform/internal/demo"
)

type systemDemoView struct {
	Host             string           `json:"host"`
	State            string           `json:"state"`
	Caps             demo.TrafficCaps `json:"caps"`
	ServingDesired   bool             `json:"servingDesired"`
	ServingConfirmed bool             `json:"servingConfirmed"`
	Cleanup          string           `json:"cleanup"`
	Demos            []systemDemoView `json:"demos"`
}

func (s *apiSession) systemDemos(ctx context.Context, verb, host string, enabled bool) (systemDemoView, error) {
	path := "/api/cli/system/demos"
	method := http.MethodGet
	var in any
	switch verb {
	case "serving":
		path += "/serving"
		method = http.MethodPut
		in = struct {
			Enabled bool `json:"enabled"`
		}{enabled}
	case "takedown":
		path += "/takedown"
		method = http.MethodPost
		in = struct {
			Host string `json:"host"`
		}{host}
	case "takedown-status":
		path += "/takedown?host=" + url.QueryEscape(host)
	}
	var code int
	var raw []byte
	var err error
	if method == http.MethodGet {
		code, raw, err = s.getJSON(ctx, path)
	} else {
		code, raw, err = s.sendJSON(ctx, method, path, in)
	}
	var out systemDemoView
	if err != nil {
		return out, err
	}
	if code != 200 && code != 202 {
		return out, apiErrorFromBody(code, raw)
	}
	err = json.Unmarshal(raw, &out)
	return out, err
}

// systemDemosSandboxIntent sets the demo boxes' sandbox intent and returns
// the console's record of it.
func (s *apiSession) systemDemosSandboxIntent(ctx context.Context, intent string) (string, error) {
	code, raw, err := s.sendJSON(ctx, http.MethodPut, "/api/cli/system/demos/sandbox-intent", struct {
		Intent string `json:"intent"`
	}{intent})
	if err != nil {
		return "", err
	}
	if code != http.StatusOK {
		return "", apiErrorFromBody(code, raw)
	}
	var out struct {
		Intent string `json:"intent"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	return out.Intent, nil
}

type systemDemoReports struct {
	Reports []struct {
		ID        string `json:"id"`
		Host      string `json:"host"`
		Category  string `json:"category"`
		Details   string `json:"details"`
		State     string `json:"state"`
		CreatedAt int64  `json:"createdAt"`
	} `json:"reports"`
	Next string `json:"next"`
}

func (s *apiSession) systemDemosReports(ctx context.Context, after string, limit int, id string) (systemDemoReports, error) {
	path := "/api/cli/system/demos/reports"
	var out systemDemoReports
	var code int
	var raw []byte
	var err error
	if id != "" {
		code, raw, err = s.sendJSON(ctx, http.MethodPost, path+"/"+url.PathEscape(id)+"/resolve", struct{}{})
	} else {
		q := url.Values{"limit": {strconv.Itoa(limit)}}
		if after != "" {
			q.Set("after", after)
		}
		code, raw, err = s.getJSON(ctx, path+"?"+q.Encode())
	}
	if err != nil {
		return out, err
	}
	if code != 200 {
		return out, apiErrorFromBody(code, raw)
	}
	if id == "" {
		err = json.Unmarshal(raw, &out)
	}
	return out, err
}
