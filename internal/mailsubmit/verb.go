package mailsubmit

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Forwarder hands a stamped request to the mailer and returns its answer:
// the status, the decoded answer and its Retry-After. An error is a dial
// or transport failure, or an answer that is not the mailer's shape.
type Forwarder interface {
	Send(ctx context.Context, req SendRequest) (status int, ans Answer, retryAfter string, err error)
}

// passThrough are the statuses the verb copies from the mailer. Anything
// else (a mailer from before /v1/send, a crash page) is MAILER_UNAVAILABLE.
var passThrough = map[int]bool{
	http.StatusOK: true, http.StatusBadRequest: true, http.StatusForbidden: true,
	http.StatusTooManyRequests: true, http.StatusServiceUnavailable: true,
}

// globalInflight bounds the messages in the agent across every socket
// (MaxInFlight).
var globalInflight = make(chan struct{}, MaxInFlight)

// Mount adds POST /v1/mail. rt is the route that owns this control socket:
// it is fixed here, and the request is stamped with it, never with anything
// the body says. tokenReader is read on every request (the env file can
// change under a running instance); an empty or unreadable token refuses
// everything. switched is the agent's read of the route's app's switch
// (nil: off): an app that is not switched is answered 403 SUBMISSION_OFF
// before its body is read (Fable P2-9), as the mailer would answer it.
func Mount(mux *http.ServeMux, rt registry.Route, tokenReader func() (string, error), fwd Forwarder, switched func(account, app string) bool) {
	account, app, host := release.RouteAccount(rt), rt.App, rt.Host
	inflight := make(chan struct{}, MaxInFlightPerSocket)
	mux.HandleFunc("POST /v1/mail", func(w http.ResponseWriter, r *http.Request) {
		// 1. The bearer, by the existing verbs' rule (instanceupdates,
		// schedule): an empty or unreadable token is 401 whatever the
		// request carries, and the compare is constant-time over SHA-256.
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
		// An app that is not switched sends nothing through here: say so
		// before the body is read.
		if switched == nil || !switched(account, app) {
			answer(w, http.StatusForbidden, Answer{Code: CodeSubmissionOff}, "")
			return
		}
		// At most MaxInFlightPerSocket messages from this socket at once,
		// and MaxInFlight from every socket, the body read included.
		select {
		case inflight <- struct{}{}:
			defer func() { <-inflight }()
		default:
			answer(w, http.StatusTooManyRequests, Answer{Code: CodeRate}, "1")
			return
		}
		select {
		case globalInflight <- struct{}{}:
			defer func() { <-globalInflight }()
		default:
			answer(w, http.StatusServiceUnavailable, Answer{Code: CodeMailerUnavailable}, "")
			return
		}
		// 2. The envelope's shape and size.
		env, raw, ok := readEnvelope(w, r)
		if !ok {
			answer(w, http.StatusBadRequest, Answer{Code: CodeBadRequest}, "")
			return
		}
		req := SendRequest{Account: account, App: app, Host: host, From: env.From, To: env.To, Raw: raw}
		status, ans, retryAfter, err := fwd.Send(r.Context(), req)
		if err != nil || !passThrough[status] || (status == http.StatusOK && ans.MessageID == "") || (status != http.StatusOK && ans.Code == "") {
			answer(w, http.StatusServiceUnavailable, Answer{Code: CodeMailerUnavailable}, "")
			return
		}
		answer(w, status, ans, retryAfter)
	})
}

// readEnvelope decodes and checks the body: at most MaxBody bytes, the
// JSON shape, base64 raw of at most MaxRaw decoded bytes, 1 to
// MaxRecipients non-empty recipients, and a non-empty from.
func readEnvelope(w http.ResponseWriter, r *http.Request) (Envelope, []byte, bool) {
	var env Envelope
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBody)).Decode(&env); err != nil {
		return env, nil, false
	}
	if strings.TrimSpace(env.From) == "" || len(env.To) == 0 || len(env.To) > MaxRecipients {
		return env, nil, false
	}
	for _, to := range env.To {
		if strings.TrimSpace(to) == "" {
			return env, nil, false
		}
	}
	if base64.StdEncoding.DecodedLen(len(env.Raw)) > MaxRaw+2 {
		return env, nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(env.Raw)
	if err != nil || len(raw) == 0 || len(raw) > MaxRaw {
		return env, nil, false
	}
	return env, raw, true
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
