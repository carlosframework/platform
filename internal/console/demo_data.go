package console

import "net/http"

// DRAFT pending copy review. Extend the shared copy map without changing
// the Task 3 policy implementation while it is under review.
func init() {
	demoCopy["DEMO-DATA"] = "Demo data stays on its assigned server and has no backup. This demo cannot be moved, copied or imported. If its local data is lost, it cannot be restored."
}

func demoDataRefusal() *doorRefusal {
	return &doorRefusal{http.StatusConflict, demoCopy["DEMO-DATA"]}
}
