package edge

import "net/http"

const zzBusy = http.StatusServiceUnavailable

func zzNamedConst(w http.ResponseWriter) {
	w.WriteHeader(zzBusy)
}
