package wire

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// StatusOf is spec §2.3's closed table: every code the gateway answers
// with, and its one status. Nothing else is ever returned.
var StatusOf = map[string]int{
	"invalid_request_error": http.StatusBadRequest,
	"invalid_api_key":       http.StatusUnauthorized,
	"token_expired":         http.StatusUnauthorized,
	"insufficient_balance":  http.StatusPaymentRequired,
	"spend_cap_reached":     http.StatusPaymentRequired,
	"permission_denied":     http.StatusForbidden,
	"model_not_found":       http.StatusNotFound,
	"not_found":             http.StatusNotFound,
	"grant_closed":          http.StatusConflict,
	"request_too_large":     http.StatusRequestEntityTooLarge,
	"rate_limit_exceeded":   http.StatusTooManyRequests,
	"vendor_error":          http.StatusBadGateway,
	"service_unavailable":   http.StatusServiceUnavailable,
}

// DefaultRetryAfter is the Retry-After a 503 carries when its Error does
// not set one: §2.3 says every 503 has the header.
const DefaultRetryAfter = 5 * time.Second

// Error is one refusal in OpenAI's envelope,
// {"error":{"message","type","code","param"}}. Code is a §2.3 code;
// Extra adds members inside "error" (a 402's available, remaining and
// currency) and can never replace the four.
type Error struct {
	Status               int
	Code, Message, Param string
	RetryAfter           time.Duration
	Extra                map[string]string
}

// Type is OpenAI's error type for the status.
func (e Error) Type() string {
	switch e.Status {
	case http.StatusBadRequest, http.StatusConflict, http.StatusRequestEntityTooLarge:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusPaymentRequired:
		return "insufficient_quota"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	default:
		return "api_error"
	}
}

// envelope is the JSON body: the four keys, then any extras that do not
// collide with them. Param is null when empty. json.Marshal sorts map keys,
// so the bytes are deterministic.
func (e Error) envelope() []byte {
	inner := make(map[string]any, 4+len(e.Extra))
	for k, v := range e.Extra {
		inner[k] = v
	}
	inner["message"] = e.Message
	inner["type"] = e.Type()
	inner["code"] = e.Code
	inner["param"] = nil
	if e.Param != "" {
		inner["param"] = e.Param
	}
	b, err := json.Marshal(map[string]any{"error": inner})
	if err != nil {
		// Only strings go in, so this cannot happen; answer something valid.
		return []byte(`{"error":{"code":"service_unavailable","message":"","param":null,"type":"api_error"}}`)
	}
	return b
}

// WriteError sends e as the whole response. A 503 always carries
// Retry-After (DefaultRetryAfter when e has none); any other status carries
// it when e.RetryAfter is set. Seconds round up.
func WriteError(w http.ResponseWriter, e Error) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	ra := e.RetryAfter
	if e.Status == http.StatusServiceUnavailable && ra <= 0 {
		ra = DefaultRetryAfter
	}
	if ra > 0 {
		h.Set("Retry-After", strconv.FormatInt(int64(math.Ceil(ra.Seconds())), 10))
	}
	w.WriteHeader(e.Status)
	_, _ = w.Write(e.envelope())
}

// StreamError is OpenAI's in-stream error event, for a stream whose 200 is
// already on the wire (§2.3): one data line and its blank terminator.
func StreamError(e Error) []byte {
	b := append([]byte("data: "), e.envelope()...)
	return append(b, "\n\n"...)
}

// Msg is one approved message: its key in
// docs/superpowers/notes/inference-gateway-copy.md, its §2.3 code, and its
// text, where each %s is a field path and never a value the caller sent.
// approved_copy_test.go pins every Msg to the note; nothing else in
// internal/inference writes a message of its own (preflight ruling F31).
type Msg struct{ Key, Code, Text string }

// Err builds the refusal: the code's status, param, and the text with each
// %s filled. With no fills, every %s is param; max_tokens_conflict passes
// its two field names.
func (m Msg) Err(param string, fills ...string) Error {
	pieces := strings.Split(m.Text, "%s")
	var b strings.Builder
	for i, p := range pieces {
		if i > 0 {
			fill := param
			if len(fills) > 0 {
				fill = fills[min(i-1, len(fills)-1)]
			}
			b.WriteString(fill)
		}
		b.WriteString(p)
	}
	return Error{Status: StatusOf[m.Code], Code: m.Code, Message: b.String(), Param: param}
}

const badRequest = "invalid_request_error"

// The approved strings, verbatim. Change one only with a new copy review.
var (
	MsgNotJSON               = Msg{"invalid_request_error.not_json", badRequest, "The request body must be one JSON object."}
	MsgUnknownField          = Msg{"invalid_request_error.unknown_field", badRequest, "Unknown field %s. Remove it and try again."}
	MsgRequired              = Msg{"invalid_request_error.required", badRequest, "%s is required."}
	MsgInvalidValue          = Msg{"invalid_request_error.invalid_value", badRequest, "%s has an invalid value."}
	MsgRefusedN              = Msg{"invalid_request_error.refused_n", badRequest, "%s must be 1 or left out. Send one request for each completion you need."}
	MsgRefusedLogprobs       = Msg{"invalid_request_error.refused_logprobs", badRequest, "Log probabilities are not available. Remove %s and try again."}
	MsgRefusedMedia          = Msg{"invalid_request_error.refused_media", badRequest, "Only text content is supported, and %s is not text. Send text parts only."}
	MsgRefusedToolKind       = Msg{"invalid_request_error.refused_tool_kind", badRequest, "%s is not supported. Use function tools instead."}
	MsgRefusedVendorExtra    = Msg{"invalid_request_error.refused_vendor_extra", badRequest, "%s is a setting for the model provider and is not supported. Remove it and try again."}
	MsgRefusedFeature        = Msg{"invalid_request_error.refused_feature", badRequest, "%s is not supported. Remove it and try again."}
	MsgRefusedStore          = Msg{"invalid_request_error.refused_store", badRequest, "Completions are never stored. %s must be false or left out."}
	MsgUnknownRole           = Msg{"invalid_request_error.unknown_role", badRequest, "%s is not a supported role. Use system, developer, user, assistant or tool."}
	MsgEmptyAssistant        = Msg{"invalid_request_error.empty_assistant", badRequest, "%s is empty. An assistant message needs content, tool calls or reasoning."}
	MsgTwoReasoningFields    = Msg{"invalid_request_error.two_reasoning_fields", badRequest, "%s is a second reasoning field. An assistant message can have only one."}
	MsgInputCap              = Msg{"invalid_request_error.input_cap", badRequest, "The request is too long for this model. Shorten %s or the tool definitions and try again."}
	MsgTokenCap              = Msg{"invalid_request_error.token_cap", badRequest, "%s is above this model's limit. Lower it, or leave it out to use the model's default."}
	MsgReasoningNotSupported = Msg{"invalid_request_error.reasoning_not_supported", badRequest, "%s is not supported on this model. Remove it, or use a reasoning model."}
	MsgReasoningValue        = Msg{"invalid_request_error.reasoning_value", badRequest, "%s has a value this model does not accept."}
	MsgMaxTokensConflict     = Msg{"invalid_request_error.max_tokens_conflict", badRequest, "%s and %s have different values. Send only one of them."}
	MsgVendorRejected        = Msg{"invalid_request_error.vendor_rejected", badRequest, "The model provider rejected this request as invalid. Check the request and try again."}

	MsgGrantCap         = Msg{"invalid_request_error.grant_cap", badRequest, "%s must be a positive amount as a decimal string, with at most six decimal places."}
	MsgGrantCapTooLarge = Msg{"invalid_request_error.grant_cap_too_large", badRequest, "%s is above the largest spend cap allowed."}
	MsgGrantLabelKey    = Msg{"invalid_request_error.grant_label_key", badRequest, "%s is not a supported label."}
	MsgGrantLabelValue  = Msg{"invalid_request_error.grant_label_value", badRequest, "%s must be at most 64 characters of letters, digits, dots, underscores, colons or hyphens. Use an opaque id, not a name or email address."}
	MsgGrantModels      = Msg{"invalid_request_error.grant_models", badRequest, "%s names a model that does not exist or is not offered in this account's currency."}
	MsgGrantMaxInflight = Msg{"invalid_request_error.grant_max_inflight", badRequest, "%s must be a whole number from 1 to 16."}
	MsgGrantExpiresIn   = Msg{"invalid_request_error.grant_expires_in", badRequest, "%s must be a positive whole number of seconds, at most 86400 (24 hours). For longer work, start a new grant."}
	MsgGrantTokenTTL    = Msg{"invalid_request_error.grant_token_ttl", badRequest, "%s must be a positive whole number of seconds, at most 900 (15 minutes)."}
	MsgUsageDate        = Msg{"invalid_request_error.usage_date", badRequest, "%s must be a date in the form YYYY-MM-DD."}
	MsgUsageOrder       = Msg{"invalid_request_error.usage_order", badRequest, "%s is before the start of the range."}
	MsgUsageWindow      = Msg{"invalid_request_error.usage_window", badRequest, "%s makes the range longer than 35 days. Ask for 35 days or fewer at a time."}
	MsgUsageGroupBy     = Msg{"invalid_request_error.usage_group_by", badRequest, "%s must be person, task or grant."}

	MsgKeyMissing          = Msg{"invalid_api_key.missing", "invalid_api_key", "No key or token was sent. Send one as a bearer token in the Authorization header."}
	MsgKeyInvalid          = Msg{"invalid_api_key", "invalid_api_key", "This key or token is unknown, retired or revoked. Stop using it."}
	MsgTokenExpired        = Msg{"token_expired", "token_expired", "This task token has expired. Get a new token for the grant and try again."}
	MsgInsufficientBalance = Msg{"insufficient_balance", "insufficient_balance", "The account balance cannot cover this request. Top up the account, then try again."}
	MsgSpendCapReached     = Msg{"spend_cap_reached", "spend_cap_reached", "What is left of this grant's spend cap cannot cover this request. Stop this task, or start a new grant with a larger cap."}
	MsgPermissionTaskToken = Msg{"permission_denied.task_token", "permission_denied", "A task token cannot be used on this path. Use the app key."}
	MsgPermissionModel     = Msg{"permission_denied.model", "permission_denied", "This grant does not allow this model. Use a model the grant lists."}
	MsgModelNotFound       = Msg{"model_not_found", "model_not_found", "This model does not exist, or is not offered in this account's currency. GET /v1/models lists the models you can use."}
	MsgNotFoundGrant       = Msg{"not_found.grant", "not_found", "This grant does not exist."}
	MsgNotFoundPath        = Msg{"not_found.path", "not_found", "Nothing is served at this path."}
	MsgGrantClosed         = Msg{"grant_closed", "grant_closed", "This grant is closing, revoked or expired, so it cannot be renewed. Start a new grant."}
	MsgRequestTooLarge     = Msg{"request_too_large", "request_too_large", "The request body is over the 4 MiB limit. Shorten the request and try again."}
	MsgRateAccountInflight = Msg{"rate_limit_exceeded.account_inflight", "rate_limit_exceeded", "This account has too many requests in progress. Wait for one to finish, then try again."}
	MsgRateGrantInflight   = Msg{"rate_limit_exceeded.grant_inflight", "rate_limit_exceeded", "This grant has too many requests in progress. Wait for one to finish, then try again."}
	MsgRateMint            = Msg{"rate_limit_exceeded.mint_rate", "rate_limit_exceeded", "This app is creating grants and tokens too quickly. Wait a second, then try again."}
	MsgRateOpenGrants      = Msg{"rate_limit_exceeded.open_grants", "rate_limit_exceeded", "This app has too many open grants. Revoke the ones you no longer need, or wait for them to expire."}
	MsgVendorError         = Msg{"vendor_error", "vendor_error", "The model provider failed partway through the response. Try again."}
	MsgVendorRefused       = Msg{"service_unavailable.vendor_refused", "service_unavailable", "The model provider could not take this request. Wait for the time in the Retry-After header, then try again."}
	MsgAuthorityStale      = Msg{"service_unavailable.authority_stale", "service_unavailable", "Access cannot be checked right now. Wait for the time in the Retry-After header, then try again."}
	MsgNotReady            = Msg{"service_unavailable.not_ready", "service_unavailable", "The service is starting or restarting. Wait for the time in the Retry-After header, then try again."}
	MsgModelUnavailable    = Msg{"service_unavailable.model_unavailable", "service_unavailable", "This model is not available right now. Wait for the time in the Retry-After header, then try again."}
	MsgRetry               = Msg{"service_unavailable.retry", "service_unavailable", "The request could not be started. Wait for the time in the Retry-After header, then try again."}
	MsgRevokeNotSaved      = Msg{"service_unavailable.revoke_not_saved", "service_unavailable", "The grant is closed for now, but the revocation was not saved. Wait for the time in the Retry-After header, then send the same request again to finish it."}
	MsgStreamVendorError   = Msg{"stream.vendor_error", "vendor_error", "The model provider failed partway through the response, and the stream has ended. Try again."}
)

// Approved lists every approved message, for the pin test.
var Approved = []Msg{
	MsgNotJSON, MsgUnknownField, MsgRequired, MsgInvalidValue, MsgRefusedN,
	MsgRefusedLogprobs, MsgRefusedMedia, MsgRefusedToolKind, MsgRefusedVendorExtra,
	MsgRefusedFeature, MsgRefusedStore, MsgUnknownRole, MsgEmptyAssistant,
	MsgTwoReasoningFields, MsgInputCap, MsgTokenCap, MsgReasoningNotSupported,
	MsgReasoningValue, MsgMaxTokensConflict, MsgVendorRejected,
	MsgGrantCap, MsgGrantCapTooLarge, MsgGrantLabelKey, MsgGrantLabelValue,
	MsgGrantModels, MsgGrantMaxInflight, MsgGrantExpiresIn, MsgGrantTokenTTL,
	MsgUsageDate, MsgUsageOrder, MsgUsageWindow, MsgUsageGroupBy,
	MsgKeyMissing, MsgKeyInvalid, MsgTokenExpired, MsgInsufficientBalance,
	MsgSpendCapReached, MsgPermissionTaskToken, MsgPermissionModel,
	MsgModelNotFound, MsgNotFoundGrant, MsgNotFoundPath, MsgGrantClosed,
	MsgRequestTooLarge, MsgRateAccountInflight, MsgRateGrantInflight,
	MsgRateMint, MsgRateOpenGrants, MsgVendorError, MsgVendorRefused,
	MsgAuthorityStale, MsgNotReady, MsgModelUnavailable, MsgRetry,
	MsgRevokeNotSaved, MsgStreamVendorError,
}
