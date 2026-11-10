package edge

import "net/http"

func zzWriteCode(w http.ResponseWriter, code int) {
	w.WriteHeader(code)
}

var _ = zzWriteCode

func zzHanded(w http.ResponseWriter) {
	zzWriteCode(w, http.StatusServiceUnavailable)
}
