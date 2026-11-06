package console

import "net/http"

// Approved by delegation: Luna copy pass, 2026-11-03 (R22).
func init() {
	demoCopy["DEMO-DATA"] = "Only a verified claim can move a demo's data into a permanent app. Generic move, copy and import tools cannot do this. Demos have no backup."
}

func demoDataRefusal() *doorRefusal {
	return &doorRefusal{Status: http.StatusConflict, Msg: demoCopy["DEMO-DATA"]}
}
