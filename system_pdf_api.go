package main

import (
	"context"
	"encoding/json"
	"net/http"
)

type systemPDFStatus struct {
	Configured  bool   `json:"configured"`
	Addr        string `json:"addr"`
	Healthy     bool   `json:"healthy"`
	Version     string `json:"version"`
	Error       string `json:"error"`
	Rendered24h int64  `json:"rendered_24h"`
	Refused24h  int64  `json:"refused_24h"`
	Failed24h   int64  `json:"failed_24h"`
	// Limits and Running are absent from consoles before #1816.
	Limits  systemPDFLimits `json:"limits"`
	Running int             `json:"running"`
}

type systemPDFLimits struct {
	AppInflight     int `json:"app_inflight"`
	AccountInflight int `json:"account_inflight"`
	PerMinute       int `json:"per_minute"`
	Burst           int `json:"burst"`
	TotalInflight   int `json:"total_inflight"`
}

func (a *apiSession) systemPDFStatus(ctx context.Context) (systemPDFStatus, error) {
	status, body, err := a.getJSON(ctx, "/api/cli/system/pdf")
	if err != nil {
		return systemPDFStatus{}, err
	}
	if status != http.StatusOK {
		return systemPDFStatus{}, apiErrorFromBody(status, body)
	}
	var out systemPDFStatus
	if err := json.Unmarshal(body, &out); err != nil {
		return systemPDFStatus{}, err
	}
	return out, nil
}
