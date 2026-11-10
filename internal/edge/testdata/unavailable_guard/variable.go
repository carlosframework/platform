package edge

import "net/http"

func zzVariable(w http.ResponseWriter, code int) {
	w.WriteHeader(code)
}
