package console

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// The controller prepares a disposable demo near its original expiry, running
// the SQLite starter with a known committed value. Its mailbox harness writes
// only the new six-digit claim code to CodeFile. Secrets stay out of test logs.
// Run this prebuilt console test on the workstation, never on the demo box.
func TestDemoClaimDevAcceptance(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_CLAIM_DEV_WITNESS") != "1" {
		t.Skip("R6: dev API acceptance outstanding; needs designated sandbox and prebuilt host/instance-control witnesses")
	}
	var cfg struct {
		Console, SourceURL, ClaimToken, Email, CodeFile, AccountID, OperatorToken string
		ExpectedBody, ExpectedVersion                                             string
		ExpiresAt                                                                 int64
	}
	raw, err := os.ReadFile(os.Getenv("CARLOS_DEMO_CLAIM_DEV_CONFIG"))
	if err != nil {
		t.Fatal("read designated dev fixture configuration:", err)
	}
	if err = json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal("invalid designated dev fixture configuration")
	}
	validURL := func(raw string) bool {
		u, e := url.Parse(raw)
		return e == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
	}
	remaining := time.Until(time.Unix(cfg.ExpiresAt, 0))
	if !validURL(cfg.Console) || !validURL(cfg.SourceURL) || cfg.ClaimToken == "" || cfg.Email == "" || cfg.CodeFile == "" || cfg.OperatorToken == "" || cfg.ExpectedBody == "" || cfg.ExpectedVersion == "" || remaining < 2*time.Minute || remaining > 10*time.Minute {
		t.Fatal("fixture needs HTTPS console/source, private claim and operator tokens, mailbox code file, expected body/version, and original expiry between two and ten minutes away")
	}
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	request := func(method, address, bearer string, payload any) (int, []byte, http.Header) {
		t.Helper()
		var body []byte
		if payload != nil {
			body, err = json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
		}
		r, e := http.NewRequestWithContext(t.Context(), method, address, bytes.NewReader(body))
		if e != nil {
			t.Fatal("construct witness request")
		}
		if payload != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, e := client.Do(r)
		if e != nil {
			t.Fatal("dev request failed")
		}
		b, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if e != nil {
			t.Fatal("read dev response")
		}
		return resp.StatusCode, b, resp.Header
	}
	code, body, headers := request("GET", cfg.SourceURL, "", nil)
	if code != 200 || string(body) != cfg.ExpectedBody || headers.Get("X-Carlos-Version") != cfg.ExpectedVersion {
		t.Fatal("source does not match the prepared SQLite fixture")
	}
	mailStarted := time.Now()
	code, body, _ = request("POST", cfg.Console+"/api/demo/claims", "", map[string]string{"claimToken": cfg.ClaimToken, "email": cfg.Email})
	var reply struct {
		State, FlowToken, Phase, URL, AccountID, App, Next string
		ExpiresAt                                          int64
	}
	if code != 202 || json.Unmarshal(body, &reply) != nil || reply.State != "email_required" || reply.FlowToken == "" {
		t.Fatal("dev claim email unavailable")
	}
	flow := reply.FlowToken
	var proof string
	until := time.Now().Add(60 * time.Second)
	for time.Now().Before(until) {
		if st, e := os.Stat(cfg.CodeFile); e == nil && st.ModTime().After(mailStarted) {
			b, e := os.ReadFile(cfg.CodeFile)
			if e == nil {
				proof = strings.TrimSpace(string(b))
				if len(proof) == 6 {
					break
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if len(proof) != 6 {
		t.Fatal("mailbox harness did not provide the new code within one minute")
	}
	started := time.Now()
	code, body, _ = request("POST", cfg.Console+"/api/demo/claims/verify", "", map[string]string{"flowToken": flow, "code": proof})
	reply.State = ""
	if json.Unmarshal(body, &reply) != nil {
		t.Fatal("invalid verification response")
	}
	if reply.State == "account_required" {
		if cfg.AccountID == "" {
			t.Fatal("fixture requires exact account selection")
		}
		code, body, _ = request("POST", cfg.Console+"/api/demo/claims/select", "", map[string]string{"flowToken": flow, "accountId": cfg.AccountID})
	}
	if code != 202 {
		t.Fatal("dev reservation refused")
	}
	for time.Since(started) < time.Minute {
		code, body, _ = request("GET", cfg.Console+"/api/demo/claims/status", flow, nil)
		reply.State = ""
		if json.Unmarshal(body, &reply) != nil {
			t.Fatal("invalid status response")
		}
		if code == 200 && reply.State == "claimed" {
			break
		}
		if code != 202 || reply.State != "claiming" {
			t.Fatal("claim did not recover to success")
		}
		time.Sleep(100 * time.Millisecond)
	}
	elapsed := time.Since(started)
	if reply.State != "claimed" || elapsed >= time.Minute || reply.Next != "cli_login" || !validURL(reply.URL) {
		t.Fatal("small app claim did not complete within one minute")
	}
	if cfg.AccountID != "" && reply.AccountID != cfg.AccountID {
		t.Fatal("wrong destination account")
	}
	code, body, headers = request("GET", reply.URL, "", nil)
	if code != 200 || string(body) != cfg.ExpectedBody || headers.Get("X-Carlos-Version") != cfg.ExpectedVersion {
		t.Fatal("permanent app lost latest data or artifact version")
	}
	code, body, headers = request("GET", cfg.SourceURL, "", nil)
	if code != 200 || !bytes.Contains(body, []byte(reply.URL)) || headers.Get("Location") != "" || headers.Get("Cache-Control") != "no-store" {
		t.Fatal("original host did not serve the moved notice")
	}
	code, _, _ = request("POST", cfg.Console+"/api/demo/claims", "", map[string]string{"claimToken": cfg.ClaimToken, "email": cfg.Email})
	if code != 401 {
		t.Fatal("committed demo token remains usable")
	}
	source, _ := url.Parse(cfg.SourceURL)
	cleanupURL := cfg.Console + "/api/cli/system/demos/takedown?host=" + url.QueryEscape(source.Hostname())
	var status demoOperatorDemo
	until = time.Now().Add(2 * time.Minute)
	for time.Now().Before(until) {
		code, body, _ = request("GET", cleanupURL, cfg.OperatorToken, nil)
		if (code == 200 || code == 202) && json.Unmarshal(body, &status) == nil && status.Cleanup == "complete" {
			break
		}
		time.Sleep(time.Second)
	}
	if status.Cleanup != "complete" {
		t.Fatal("root purge acknowledgment/cleanup not complete")
	}
	for time.Now().Before(time.Unix(cfg.ExpiresAt, 0).Add(time.Second)) {
		time.Sleep(time.Second)
	}
	code, body, _ = request("GET", cfg.SourceURL, "", nil)
	if code < 400 || bytes.Contains(body, []byte(reply.URL)) {
		t.Fatal("moved notice survived original expiry")
	}
	t.Logf("dev API: selected account, latest SQLite value and version, consumed token, moved notice/expiry and purge acknowledgment; claim elapsed %s", elapsed)
	t.Log("Pair with the prebuilt host freeze and instance-control snapshot-runtime witnesses for kernel isolation and freeze evidence; record artifact digest and first replica from the controller's deployment inspection.")
}
