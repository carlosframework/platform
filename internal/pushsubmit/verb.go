package pushsubmit

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"

)

// Forwarder hands a stamped request to the pusher and returns its answer:
// the status, the decoded answer and its Retry-After. An error is a dial
// or transport failure, or an answer that is not the pusher's shape.
type Forwarder interface {
	Send(ctx context.Context, req SendRequest) (status int, ans Answer, retryAfter string, err error)
}

// refusals are the platform codes the verb passes back from the pusher,
// by the status each comes with. Any other non-200 answer (a pusher from
// before /v1/send, a crash page, a code this agent does not know) is
// PUSHER_UNAVAILABLE.
var refusals = map[int]map[string]bool{
	http.StatusBadRequest:         {CodeBadRequest: true, CodePayloadTooLarge: true},
	http.StatusForbidden:          {CodeTopicNotAllowed: true, CodeEnvironmentNotArmed: true},
	http.StatusTooManyRequests:    {CodeRate: true},
	http.StatusServiceUnavailable: {CodePusherUnavailable: true, CodeAPNsUnavailable: true},
}

// globalInflight bounds the pushes in the agent across every socket
// (MaxInFlight).
var globalInflight = make(chan struct{}, MaxInFlight)

// Stamp is the route that owns a control socket: the account, app and host
// every request on it is stamped with. The activator builds it from the
// route (release.RouteAccount for the account), so this package imports
// neither.
type Stamp struct {
	Account, App, Host string
}

// Mount adds POST /v1/push (design §4). stamp is the route that owns this
// control socket: it is fixed here, and the request is stamped with it,
// never with anything the body says. tokenReader is read on every request
// (the env file can change under a running instance); an empty or
// unreadable token refuses everything. paused is the agent's read of the
// app's pause (nil: never paused): a paused app is answered 429 PAUSED
// before its body is read.
//
// In order: the bearer, the pause, the per-socket and global in-flight
// bounds, the body (at most MaxBody) and its shape (Validate), the stamp,
// the forward. Only the pusher's own shapes pass back.
func Mount(mux *http.ServeMux, stamp Stamp, tokenReader func() (string, error), fwd Forwarder, paused func(acct, app string) bool) {
	account, app, host := stamp.Account, stamp.App, stamp.Host
	inflight := make(chan struct{}, MaxInFlightPerSocket)
	mux.HandleFunc("POST /v1/push", func(w http.ResponseWriter, r *http.Request) {
		// The bearer, by the existing verbs' rule: an empty or unreadable
		// token is 401 whatever the request carries, and the compare is
		// constant-time over SHA-256.
		want, err := tokenReader()
		if err != nil || want == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		exp := sha256.Sum256([]byte("Bearer " + want))
		if subtle.ConstantTimeCompare(got[:], exp[:]) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// A paused app sends nothing: say so before the body is read.
		if paused != nil && paused(account, app) {
			answer(w, http.StatusTooManyRequests, Answer{Code: CodePaused}, RetryPaused)
			return
		}
		select {
		case inflight <- struct{}{}:
			defer func() { <-inflight }()
		default:
			answer(w, http.StatusTooManyRequests, Answer{Code: CodeRate}, RetryRate)
			return
		}
		select {
		case globalInflight <- struct{}{}:
			defer func() { <-globalInflight }()
		default:
			answer(w, http.StatusServiceUnavailable, Answer{Code: CodePusherUnavailable}, RetryPusherUnavailable)
			return
		}
		var req Request
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBody)).Decode(&req); err != nil {
			answer(w, http.StatusBadRequest, Answer{Code: CodeBadRequest}, "")
			return
		}
		payload, code := req.Validate()
		if code != "" {
			answer(w, http.StatusBadRequest, Answer{Code: code}, "")
			return
		}
		// The pusher is sent the compacted payload: what Apple gets.
		req.Payload = payload
		status, ans, retryAfter, err := fwd.Send(r.Context(), SendRequest{Account: account, App: app, Host: host, Request: req})
		if err != nil || !pusherShape(status, ans) {
			answer(w, http.StatusServiceUnavailable, Answer{Code: CodePusherUnavailable}, RetryPusherUnavailable)
			return
		}
		if status == http.StatusOK {
			// Apple's answer, and only its fields.
			ans = Answer{Status: ans.Status, APNsID: ans.APNsID, Reason: ans.Reason, Timestamp: ans.Timestamp}
			retryAfter = ""
		} else {
			ans = Answer{Code: ans.Code}
			retryAfter = retryAfterFor(status, ans.Code, retryAfter)
		}
		answer(w, status, ans, retryAfter)
	})
}

// pusherShape reports whether (status, ans) is one of the pusher's
// answers: a 200 carrying Apple's status, or a known code with its status.
func pusherShape(status int, ans Answer) bool {
	if status == http.StatusOK {
		return ans.Status >= 100 && ans.Status <= 599 && ans.Code == ""
	}
	return refusals[status][ans.Code]
}

// retryAfterFor is the Retry-After the verb sends with a refusal: the
// pusher's when it is whole seconds, else the code's own (design §4.2:
// every 429 and 503 carries one), and none on any other status.
func retryAfterFor(status int, code, given string) string {
	if status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable {
		return ""
	}
	if given != "" && len(given) <= 6 && strings.Trim(given, "0123456789") == "" {
		return given
	}
	switch code {
	case CodeRate:
		return RetryRate
	case CodeAPNsUnavailable:
		return RetryAPNsUnavailable
	}
	return RetryPusherUnavailable
}

// answer writes ans as JSON with status, and Retry-After when one is set.
func answer(w http.ResponseWriter, status int, ans Answer, retryAfter string) {
	w.Header().Set("Content-Type", "application/json")
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(ans)
}
