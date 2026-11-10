package edge

import "net/http"

var zzClosureHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(503)
})

var zzClosureError, zzClosureOther = func(w http.ResponseWriter) {
	http.Error(w, "busy", http.StatusServiceUnavailable)
}, 1
