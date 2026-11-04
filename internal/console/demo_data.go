package console

import "net/http"

// Approved by delegation: Luna copy pass, 2026-11-03 (R22).
func init() {
	demoCopy["DEMO-DATA"] = "Demo data stays on its assigned server and has no backup. The demo cannot be moved, copied or imported. If that server loses the data, it cannot be restored."
}

func demoDataRefusal() *doorRefusal {
	return &doorRefusal{Status: http.StatusConflict, Msg: demoCopy["DEMO-DATA"]}
}
