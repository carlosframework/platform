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
	// The refused breakdowns are absent from consoles before #1870.
	RefusedByReason []systemPDFReasonCount   `json:"refused_by_reason_24h"`
	RefusedByApp    []systemPDFRefusedSource `json:"refused_by_app_24h"`
}

type systemPDFReasonCount struct {
	Reason string `json:"reason"`
	Count  int64  `json:"count"`
}

type systemPDFRefusedSource struct {
	Account    string `json:"account"`
	App        string `json:"app"`
	Credential string `json:"credential"`
	Reason     string `json:"reason"`
	Route      string `json:"route"`
	Count      int64  `json:"count"`
}

type systemPDFLimits struct {
	AppInflight     int `json:"app_inflight"`
	AccountInflight int `json:"account_inflight"`
	PerMinute       int `json:"per_minute"`
	Burst           int `json:"burst"`
	TotalInflight   int `json:"total_inflight"`
}

func (a *apiSession) systemPDFStatus(ctx context.Context) (systemPDFStatus, error) {
	st, _, err := a.systemPDFStatusBody(ctx)
	return st, err
}

// systemPDFStatusBody is systemPDFStatus with the console's answer as it
// came, for --json.
func (a *apiSession) systemPDFStatusBody(ctx context.Context) (systemPDFStatus, []byte, error) {
	status, body, err := a.getJSON(ctx, "/api/cli/system/pdf")
	if err != nil {
		return systemPDFStatus{}, nil, err
	}
	if status != http.StatusOK {
		return systemPDFStatus{}, nil, apiErrorFromBody(status, body)
	}
	var out systemPDFStatus
	if err := json.Unmarshal(body, &out); err != nil {
		return systemPDFStatus{}, nil, err
	}
	return out, body, nil
}
