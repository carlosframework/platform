package edge

import "net/http"

func zzIndirect(w http.ResponseWriter) {
	write := w.WriteHeader
	code := http.StatusServiceUnavailable
	write(code)
}

func zzIndirectError(w http.ResponseWriter) {
	fail := http.Error
	fail(w, "busy", 503)
}

func zzParenCall(w http.ResponseWriter) {
	(w.WriteHeader)(http.StatusServiceUnavailable)
}

func zzMethodExpr(w http.ResponseWriter) {
	code := http.StatusServiceUnavailable
	http.ResponseWriter.WriteHeader(w, code)
}
