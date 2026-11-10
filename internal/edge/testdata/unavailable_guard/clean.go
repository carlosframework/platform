package edge

import "net/http"

func zzClean(w http.ResponseWriter, code int) {
	if code == http.StatusServiceUnavailable {
		Unavailable(w, "zz-clean", "busy", 2)
		return
	}
	http.Error(w, "gone", http.StatusGone)
	w.WriteHeader(http.StatusNoContent)
}
