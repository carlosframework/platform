package edge

import "net/http"

func zzSiteVar(w http.ResponseWriter, site string) {
	Unavailable(w, site, "busy", 2)
}

func zzSiteBad(w http.ResponseWriter) {
	UnavailableHeader(w, "Bad Site", 2)
}

func zzSiteDup(w http.ResponseWriter) {
	Unavailable(w, "wake-failed", "busy", 2)
}
