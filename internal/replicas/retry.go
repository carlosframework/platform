package replicas

// RetryAllowed judges dispatch evidence, independently of body replayability.
// Once any response reached the client, no request may be repeated.
func RetryAllowed(method string, dispatched, responseStarted bool) bool {
	return !responseStarted && (!dispatched || method == "GET" || method == "HEAD")
}
