package edge

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"strconv"
	"sync/atomic"
)

// Every 503 the edge and the activator write goes through Unavailable,
// UnavailableHeader or (no Retry-After, one caller) UnavailableNoRetry (#421 finding 1: a just-joined member's 503 reached a
// client with no Retry-After, and nothing in the answer said which box or
// which path wrote it). TestEvery503GoesThroughUnavailable refuses any
// other 503 in internal/edge and internal/activator.
//
// Each answer carries:
//   - Retry-After, whole seconds, at least one (not UnavailableNoRetry);
//   - X-Carlos-Answer, the call site's fixed short name (unique per call
//     site, checked by the same test), so a probe can name the path;
//   - X-Carlos-Box, this box's tag: the first 12 hex digits of the SHA-256
//     of its label (WithBoxLabel). Stable per box, and not the label: an
//     operator who knows the labels can match it, a visitor learns nothing
//     about them. Absent when the edge was given no label.
//
// A status copied from an upstream response (the app's, or a peer edge's
// answer passed back through a forward) is not ours and is left alone. An
// app's own copy of these two headers never reaches a client
// (stripPlatformAnswers), and a customer's box can't send turnedOffAnswer
// (boxRefusal).

const (
	answerHeader = "X-Carlos-Answer"
	boxTagHeader = "X-Carlos-Box"
	// turnedOffAnswer is the turned-off page's name (plandisabled.go). The
	// console reads it to confirm that an app is off.
	turnedOffAnswer = "plan-disabled"
)

var (
	answerSite = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	answerTag  = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

// answerBoxTag is this process's box tag, set by WithBoxLabel.
var answerBoxTag atomic.Pointer[string]

func setAnswerBox(label string) {
	if label == "" {
		return
	}
	sum := sha256.Sum256([]byte(label))
	tag := hex.EncodeToString(sum[:])[:12]
	answerBoxTag.Store(&tag)
}

// Unavailable answers 503 with body as http.Error does, after the headers
// above. site is the call site's fixed name; retryAfter is in seconds and
// is raised to one.
func Unavailable(w http.ResponseWriter, site, body string, retryAfter int) {
	unavailableHeaders(w, site, retryAfter)
	http.Error(w, body, http.StatusServiceUnavailable)
}

// UnavailableHeader writes the 503 status line with the headers above and
// no body, for a caller that sets its own content type first and writes its
// own body after.
func UnavailableHeader(w http.ResponseWriter, site string, retryAfter int) {
	unavailableHeaders(w, site, retryAfter)
	w.WriteHeader(http.StatusServiceUnavailable)
}

// UnavailableNoRetry is UnavailableHeader with no Retry-After, for the one
// answer where waiting changes nothing (the plans turned-off page,
// plandisabled.go). It still names its site and box.
func UnavailableNoRetry(w http.ResponseWriter, site string) {
	answerHeaders(w, site)
	w.Header().Del("Retry-After")
	w.WriteHeader(http.StatusServiceUnavailable)
}

func unavailableHeaders(w http.ResponseWriter, site string, retryAfter int) {
	answerHeaders(w, site)
	w.Header().Set("Retry-After", strconv.Itoa(max(retryAfter, 1)))
}

func answerHeaders(w http.ResponseWriter, site string) {
	if !answerSite.MatchString(site) {
		site = "unnamed"
	}
	h := w.Header()
	h.Set(answerHeader, site)
	if tag := answerBoxTag.Load(); tag != nil {
		h.Set(boxTagHeader, *tag)
	}
}
