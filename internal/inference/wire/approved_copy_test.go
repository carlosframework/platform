package wire

import (
	"bufio"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// approvedCopy is docs/superpowers/notes/inference-gateway-copy.md's table,
// copied verbatim. A string changes only with a new copy review: change the
// note first, then this table, then the Msg in errors.go.
var approvedCopy = []struct {
	key, status, code, message string
}{
	{"invalid_request_error.not_json", "400", "invalid_request_error", "The request body must be one JSON object."},
	{"invalid_request_error.unknown_field", "400", "invalid_request_error", "Unknown field %s. Remove it and try again."},
	{"invalid_request_error.required", "400", "invalid_request_error", "%s is required."},
	{"invalid_request_error.invalid_value", "400", "invalid_request_error", "%s has an invalid value."},
	{"invalid_request_error.refused_n", "400", "invalid_request_error", "%s must be 1 or left out. Send one request for each completion you need."},
	{"invalid_request_error.refused_logprobs", "400", "invalid_request_error", "Log probabilities are not available. Remove %s and try again."},
	{"invalid_request_error.refused_media", "400", "invalid_request_error", "Only text content is supported, and %s is not text. Send text parts only."},
	{"invalid_request_error.refused_tool_kind", "400", "invalid_request_error", "%s is not supported. Use function tools instead."},
	{"invalid_request_error.refused_vendor_extra", "400", "invalid_request_error", "%s is a setting for the model provider and is not supported. Remove it and try again."},
	{"invalid_request_error.refused_feature", "400", "invalid_request_error", "%s is not supported. Remove it and try again."},
	{"invalid_request_error.refused_store", "400", "invalid_request_error", "Completions are never stored. %s must be false or left out."},
	{"invalid_request_error.unknown_role", "400", "invalid_request_error", "%s is not a supported role. Use system, developer, user, assistant or tool."},
	{"invalid_request_error.empty_assistant", "400", "invalid_request_error", "%s is empty. An assistant message needs content, tool calls or reasoning."},
	{"invalid_request_error.two_reasoning_fields", "400", "invalid_request_error", "%s is a second reasoning field. An assistant message can have only one."},
	{"invalid_request_error.input_cap", "400", "invalid_request_error", "The request is too long for this model. Shorten %s or the tool definitions and try again."},
	{"invalid_request_error.token_cap", "400", "invalid_request_error", "%s is above this model's limit. Lower it, or leave it out to use the model's default."},
	{"invalid_request_error.reasoning_not_supported", "400", "invalid_request_error", "%s is not supported on this model. Remove it, or use a reasoning model."},
	{"invalid_request_error.reasoning_value", "400", "invalid_request_error", "%s has a value this model does not accept."},
	{"invalid_request_error.max_tokens_conflict", "400", "invalid_request_error", "%s and %s have different values. Send only one of them."},
	{"invalid_request_error.vendor_rejected", "400", "invalid_request_error", "The model provider rejected this request as invalid. Check the request and try again."},
	{"invalid_request_error.grant_cap", "400", "invalid_request_error", "%s must be a positive amount as a decimal string, with at most six decimal places."},
	{"invalid_request_error.grant_cap_too_large", "400", "invalid_request_error", "%s is above the largest spend cap allowed."},
	{"invalid_request_error.grant_label_key", "400", "invalid_request_error", "%s is not a supported label."},
	{"invalid_request_error.grant_label_value", "400", "invalid_request_error", "%s must be at most 64 characters of letters, digits, dots, underscores, colons or hyphens. Use an opaque id, not a name or email address."},
	{"invalid_request_error.grant_models", "400", "invalid_request_error", "%s names a model that does not exist or is not offered in this account's currency."},
	{"invalid_request_error.grant_max_inflight", "400", "invalid_request_error", "%s must be a whole number from 1 to 16."},
	{"invalid_request_error.grant_expires_in", "400", "invalid_request_error", "%s must be a positive whole number of seconds, at most 86400 (24 hours). For longer work, start a new grant."},
	{"invalid_request_error.grant_token_ttl", "400", "invalid_request_error", "%s must be a positive whole number of seconds, at most 900 (15 minutes)."},
	{"invalid_request_error.usage_date", "400", "invalid_request_error", "%s must be a date in the form YYYY-MM-DD."},
	{"invalid_request_error.usage_order", "400", "invalid_request_error", "%s is before the start of the range."},
	{"invalid_request_error.usage_window", "400", "invalid_request_error", "%s makes the range longer than 35 days. Ask for 35 days or fewer at a time."},
	{"invalid_request_error.usage_group_by", "400", "invalid_request_error", "%s must be person, task or grant."},
	{"invalid_api_key.missing", "401", "invalid_api_key", "No key or token was sent. Send one as a bearer token in the Authorization header."},
	{"invalid_api_key", "401", "invalid_api_key", "This key or token is unknown, retired or revoked. Stop using it."},
	{"token_expired", "401", "token_expired", "This task token has expired. Get a new token for the grant and try again."},
	{"insufficient_balance", "402", "insufficient_balance", "The account balance cannot cover this request. Top up the account, then try again."},
	{"spend_cap_reached", "402", "spend_cap_reached", "What is left of this grant's spend cap cannot cover this request. Stop this task, or start a new grant with a larger cap."},
	{"permission_denied.task_token", "403", "permission_denied", "A task token cannot be used on this path. Use the app key."},
	{"permission_denied.model", "403", "permission_denied", "This grant does not allow this model. Use a model the grant lists."},
	{"model_not_found", "404", "model_not_found", "This model does not exist, or is not offered in this account's currency. GET /v1/models lists the models you can use."},
	{"not_found.grant", "404", "not_found", "This grant does not exist."},
	{"not_found.path", "404", "not_found", "Nothing is served at this path."},
	{"grant_closed", "409", "grant_closed", "This grant is closing, revoked or expired, so it cannot be renewed. Start a new grant."},
	{"request_too_large", "413", "request_too_large", "The request body is over the 4 MiB limit. Shorten the request and try again."},
	{"rate_limit_exceeded.account_inflight", "429", "rate_limit_exceeded", "This account has too many requests in progress. Wait for one to finish, then try again."},
	{"rate_limit_exceeded.grant_inflight", "429", "rate_limit_exceeded", "This grant has too many requests in progress. Wait for one to finish, then try again."},
	{"rate_limit_exceeded.mint_rate", "429", "rate_limit_exceeded", "This app is creating grants and tokens too quickly. Wait a second, then try again."},
	{"rate_limit_exceeded.open_grants", "429", "rate_limit_exceeded", "This app has too many open grants. Revoke the ones you no longer need, or wait for them to expire."},
	{"vendor_error", "502", "vendor_error", "The model provider failed partway through the response. Try again."},
	{"service_unavailable.vendor_refused", "503", "service_unavailable", "The model provider could not take this request. Wait for the time in the Retry-After header, then try again."},
	{"service_unavailable.authority_stale", "503", "service_unavailable", "Access cannot be checked right now. Wait for the time in the Retry-After header, then try again."},
	{"service_unavailable.not_ready", "503", "service_unavailable", "The service is starting or restarting. Wait for the time in the Retry-After header, then try again."},
	{"service_unavailable.model_unavailable", "503", "service_unavailable", "This model is not available right now. Wait for the time in the Retry-After header, then try again."},
	{"service_unavailable.retry", "503", "service_unavailable", "The request could not be started. Wait for the time in the Retry-After header, then try again."},
	{"service_unavailable.revoke_not_saved", "503", "service_unavailable", "The grant is closed for now, but the revocation was not saved. Wait for the time in the Retry-After header, then send the same request again to finish it."},
	{"stream.vendor_error", "200 (in-stream)", "vendor_error", "The model provider failed partway through the response, and the stream has ended. Try again."},
}

// TestApprovedCopyPinned: wire's messages are exactly the approved table:
// same keys, codes and text, and each code's status is the table's.
func TestApprovedCopyPinned(t *testing.T) {
	if len(approvedCopy) != 56 {
		t.Fatalf("pinned table has %d rows, the note approves 56", len(approvedCopy))
	}
	got := map[string]Msg{}
	for _, m := range Approved {
		if _, dup := got[m.Key]; dup {
			t.Fatalf("Approved lists %q twice", m.Key)
		}
		got[m.Key] = m
	}
	if len(got) != len(approvedCopy) {
		t.Errorf("Approved has %d messages, the note has %d", len(got), len(approvedCopy))
	}
	for _, row := range approvedCopy {
		m, ok := got[row.key]
		if !ok {
			t.Errorf("%s: not in wire.Approved", row.key)
			continue
		}
		if m.Code != row.code {
			t.Errorf("%s: code %q, approved %q", row.key, m.Code, row.code)
		}
		if m.Text != row.message {
			t.Errorf("%s: text\n got %q\nwant %q", row.key, m.Text, row.message)
		}
		wantStatus := row.status
		if row.key == "stream.vendor_error" {
			wantStatus = "502" // the code's status; in a stream the 200 is already sent
		}
		if s := strconv.Itoa(StatusOf[m.Code]); s != wantStatus {
			t.Errorf("%s: StatusOf[%s] = %s, approved %s", row.key, m.Code, s, wantStatus)
		}
		if strings.ContainsRune(m.Text, '—') {
			t.Errorf("%s: em dash in approved text", row.key)
		}
	}
}

// TestApprovedCopyMatchesNote: the pinned table is the note's table, so the
// note and the code cannot drift apart without this failing.
func TestApprovedCopyMatchesNote(t *testing.T) {
	f, err := os.Open("../../../docs/superpowers/notes/inference-gateway-copy.md")
	if err != nil {
		t.Fatalf("open the copy note: %v", err)
	}
	defer f.Close()
	row := regexp.MustCompile("^\\| `([a-z_.]+)` \\| ([^|]+) \\| `([a-z_]+)` \\| (.+) \\|$")
	note := map[string][3]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if m := row.FindStringSubmatch(sc.Text()); m != nil {
			note[m[1]] = [3]string{strings.TrimSpace(m[2]), m[3], m[4]}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(note) != len(approvedCopy) {
		t.Errorf("note has %d rows, pinned table %d", len(note), len(approvedCopy))
	}
	for _, r := range approvedCopy {
		n, ok := note[r.key]
		if !ok {
			t.Errorf("%s: not in the note", r.key)
			continue
		}
		if n != [3]string{r.status, r.code, r.message} {
			t.Errorf("%s: note %q, pinned %q", r.key, n, [3]string{r.status, r.code, r.message})
		}
	}
}

// TestMsgErrFillsParam: every %s is the param; the result carries the
// code's status and the param; max_tokens_conflict fills two names.
func TestMsgErrFillsParam(t *testing.T) {
	for _, m := range Approved {
		e := m.Err("p.q")
		if strings.Contains(e.Message, "%") {
			t.Errorf("%s: unfilled placeholder in %q", m.Key, e.Message)
		}
		if want := strings.ReplaceAll(m.Text, "%s", "p.q"); e.Message != want {
			t.Errorf("%s: %q, want %q", m.Key, e.Message, want)
		}
		if e.Code != m.Code || e.Param != "p.q" || e.Status != StatusOf[m.Code] {
			t.Errorf("%s: %+v", m.Key, e)
		}
	}
	e := MsgMaxTokensConflict.Err("max_tokens", "max_tokens", "max_completion_tokens")
	if want := "max_tokens and max_completion_tokens have different values. Send only one of them."; e.Message != want {
		t.Errorf("conflict: %q", e.Message)
	}
	if e.Param != "max_tokens" {
		t.Errorf("conflict param %q", e.Param)
	}
	// A param holding "%s" is text, not a placeholder.
	if e := MsgRequired.Err("%s"); e.Message != "%s is required." {
		t.Errorf("%%s param: %q", e.Message)
	}
}
