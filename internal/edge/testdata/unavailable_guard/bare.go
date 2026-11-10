package edge

import "net/http"

func zzBare(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	http.Error(w, "busy", http.StatusServiceUnavailable)
}

func zzBareHeader(w http.ResponseWriter) {
	w.WriteHeader(503)
}
