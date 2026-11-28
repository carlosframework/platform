// Package pushsubmit is the part of platform push submission that the
// agent and the box-local pusher share (platform push submission design,
// docs/superpowers/specs/2026-11-20-platform-push-submission-design.md §4):
// the instance's request on POST /v1/push, the stamped request the agent
// forwards to the pusher, the answers both give, and the request rules
// both check. Validate is the one copy of §4.1's rules: the agent runs it
// before forwarding, and the pusher again before anything reaches Apple.
//
// A device token or a payload is never put in an error, a log line or a
// panic message by anything here (decision 11).
package pushsubmit

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

// PusherSocket is the box-local pusher's socket (carlos-pusher.socket), in
// /run/carlos-pusher: 0750 root:carlos, so the agent can dial it and no
// carlos process can replace it, and hidden from every instance template.
const PusherSocket = "/run/carlos-pusher/pusher.sock"

// Request is the instance's body on POST /v1/push (design §4.1). Unknown
// fields are ignored and never read: in particular, nothing in it names
// the account, app or host.
type Request struct {
	DeviceToken string `json:"device_token"`
	Topic       string `json:"topic"`
	PushType    string `json:"push_type"`
	Priority    int    `json:"priority"`
	CollapseID  string `json:"collapse_id,omitempty"`
	// Expiration is Unix seconds. Nil sends no apns-expiration header;
	// 0 means deliver once or drop.
	Expiration  *int64          `json:"expiration,omitempty"`
	APNsID      string          `json:"apns_id,omitempty"`
	Environment string          `json:"environment"`
	Payload     json.RawMessage `json:"payload"`
}

// SendRequest is the agent's stamped request to the pusher's POST
// /v1/send (design §4.3): the instance's request with Account, App and
// Host set by the agent from the socket's route, never from the body.
type SendRequest struct {
	Account string `json:"account"`
	App     string `json:"app"`
	Host    string `json:"host"`
	Request
}

// Answer is the pusher's answer, and the verb's (design §4.2). On a 200 it
// is Apple's answer: Status is Apple's HTTP status, APNsID its apns-id,
// Reason its reason verbatim, and Timestamp (milliseconds, a 410 only)
// when Apple last knew the token valid. On any other status it is the
// platform's refusal, and Code says which.
type Answer struct {
	Status    int    `json:"status,omitempty"`
	APNsID    string `json:"apns_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Timestamp int64  `json:"timestamp,omitempty"`
	Code      string `json:"code,omitempty"`
}

// The platform's refusal codes (design §4.2).
const (
	CodeBadRequest          = "BAD_REQUEST"
	CodePayloadTooLarge     = "PAYLOAD_TOO_LARGE"
	CodeTopicNotAllowed     = "TOPIC_NOT_ALLOWED"
	CodeEnvironmentNotArmed = "ENVIRONMENT_NOT_ARMED"
	CodePaused              = "PAUSED"
	CodeRate                = "RATE"
	CodePusherUnavailable   = "PUSHER_UNAVAILABLE"
	CodeAPNsUnavailable     = "APNS_UNAVAILABLE"
)

// The Retry-After each refusal that has one carries, in seconds (design
// §4.2: every 429 and 503 carries one).
const (
	RetryPaused            = "300"
	RetryRate              = "1"
	RetryPusherUnavailable = "5"
	RetryAPNsUnavailable   = "60"
)

// Limits (design §4.1 and the plan's Global Constraints).
const (
	// MaxBody is the instance's whole request body on the control socket.
	MaxBody = 8 << 10
	// MaxSendBody is the agent's stamped request to the pusher: MaxBody
	// and room for the three stamped fields.
	MaxSendBody = MaxBody + 1<<10
	// MaxPayload is Apple's limit on a payload, after json.Compact.
	MaxPayload = 4096
	// MaxDeviceTokenHex is the platform's cap on a device token, not
	// Apple's: Apple says tokens vary in length, so nothing checks a
	// minimum or an exact length (round 1, P2-6).
	MaxDeviceTokenHex = 1024
	// MaxCollapseID is Apple's limit on apns-collapse-id, in bytes.
	MaxCollapseID = 64
	// MaxInFlightPerSocket is how many pushes one control socket may have
	// in the agent at once. The next is answered 429 RATE.
	MaxInFlightPerSocket = 4
	// MaxInFlight is how many pushes every control socket of the agent
	// together may have in it at once. The next is answered 503
	// PUSHER_UNAVAILABLE.
	MaxInFlight = 16
)

// The push types the verb takes (design §4.1). No voip, complication,
// fileprovider, location or mdm: each needs its own key or entitlement.
const (
	PushAlert        = "alert"
	PushBackground   = "background"
	PushLiveActivity = "liveactivity"
)

// The APNs environments.
const (
	EnvProduction  = "production"
	EnvDevelopment = "development"
)

// LiveActivitySuffix ends a Live Activity push's topic: the app's bundle
// ID and then this.
const LiveActivitySuffix = ".push-type.liveactivity"

var (
	bundleRe = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
	hexRe    = regexp.MustCompile(`^[0-9A-Fa-f]+$`)
	uuidRe   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// ValidBundle reports whether s is a bundle ID as the grant file and the
// verb take one: dot-separated parts of letters, digits and hyphens, at
// least two of them, and not itself a Live Activity topic.
func ValidBundle(s string) bool {
	return bundleRe.MatchString(s) && !strings.HasSuffix(s, LiveActivitySuffix)
}

// Bundle is the bundle ID a topic belongs to: the topic itself, or a Live
// Activity topic without its suffix. The grant and the key are chosen by
// it, so a liveactivity topic is allowed whenever its bundle is.
func Bundle(topic string) string {
	return strings.TrimSuffix(topic, LiveActivitySuffix)
}

// Validate checks r against design §4.1 and returns the compacted payload,
// the bytes that are sent to Apple. code is "" when r is valid, else
// CodeBadRequest or CodePayloadTooLarge. It never says which field failed
// in a way that carries the field's value.
func (r Request) Validate() (payload []byte, code string) {
	tok := r.DeviceToken
	if tok == "" || len(tok)%2 != 0 || len(tok) > MaxDeviceTokenHex || !hexRe.MatchString(tok) {
		return nil, CodeBadRequest
	}
	switch r.PushType {
	case PushAlert, PushBackground, PushLiveActivity:
	default:
		return nil, CodeBadRequest
	}
	live := strings.HasSuffix(r.Topic, LiveActivitySuffix)
	if live != (r.PushType == PushLiveActivity) || !ValidBundle(Bundle(r.Topic)) {
		return nil, CodeBadRequest
	}
	switch {
	case r.Priority != 5 && r.Priority != 10:
		return nil, CodeBadRequest
	case r.PushType == PushBackground && r.Priority != 5:
		// Apple refuses priority 10 for a background push.
		return nil, CodeBadRequest
	}
	if len(r.CollapseID) > MaxCollapseID {
		return nil, CodeBadRequest
	}
	if r.Expiration != nil && *r.Expiration < 0 {
		return nil, CodeBadRequest
	}
	if r.APNsID != "" && !uuidRe.MatchString(r.APNsID) {
		return nil, CodeBadRequest
	}
	if r.Environment != EnvProduction && r.Environment != EnvDevelopment {
		return nil, CodeBadRequest
	}
	var buf bytes.Buffer
	if len(r.Payload) == 0 || json.Compact(&buf, r.Payload) != nil || buf.Len() == 0 || buf.Bytes()[0] != '{' {
		return nil, CodeBadRequest
	}
	if buf.Len() > MaxPayload {
		return nil, CodePayloadTooLarge
	}
	return buf.Bytes(), ""
}

// Encode is the JSON of v with HTML escaping off. encoding/json's Marshal
// rewrites <, > and & inside a json.RawMessage as \u003c and so on, which
// is the same JSON but not the same bytes, and up to six times longer: a
// payload Apple would have taken at 4096 bytes could reach it larger.
// Every hop that carries a payload encodes with this.
func Encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// PauseKey is the bucket key of one app's push pause record (design
// decision 6), written by the console's operator door and read by the
// agent through its deploy store.
func PauseKey(acct, app string) string {
	return "apps/" + acct + "/" + app + "/push/pause.json"
}

// Pause is the pause record. An absent record is "not paused".
type Pause struct {
	Paused bool   `json:"paused"`
	By     string `json:"by,omitempty"`
	At     string `json:"at,omitempty"`
}
