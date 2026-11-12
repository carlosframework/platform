package edge

import (
	"net/http"

	"github.com/carlosframework/platform/internal/registry"
)

type HAAdmission interface{ TenantAdmitted() bool }

func (e *Edge) admissionRefuses(w http.ResponseWriter, r *http.Request, rt registry.Route) bool {
	a := e.tenantAdmission()
	if a == nil || a.TenantAdmitted() {
		return false
	}
	if scope, ok := a.(interface{ TenantAdmissionExempt(registry.Route) bool }); ok && scope.TenantAdmissionExempt(rt) {
		return false
	}
	// #511 R27: a fleet tunnel stream on a box whose shutdown has begun
	// (its tunnel drain) is refused unprocessed rather than answered: no
	// app has read it, and the hub sends it to another copy. Off a fleet
	// tunnel, or before the drain, the answer is as ever.
	if RefuseBeforeApp(r, false) {
		return true
	}
	if phase, ok := a.(interface{ TenantAdmissionStarting() bool }); ok && !phase.TenantAdmissionStarting() {
		AdmissionUnavailableResponse(w, r)
	} else {
		AdmissionResponse(w, r)
	}
	return true
}
func AdmissionResponse(w http.ResponseWriter, r *http.Request) {
	admissionResponse(w, r, "admission-starting", "This service is starting. Try again later.")
}
func AdmissionUnavailableResponse(w http.ResponseWriter, r *http.Request) {
	admissionResponse(w, r, "admission-closed", "This service is unavailable. Try again later.")
}
func admissionResponse(w http.ResponseWriter, r *http.Request, site, body string) {
	w.Header().Del(holderHeader)
	w.Header().Set("Cache-Control", "no-store")
	MarkAnswered(r)
	Unavailable(w, site, body, 10)
}
func (e *Edge) closeTenantAdmission() {
	a := e.tenantAdmission()
	if a, ok := a.(interface{ CloseTenantAdmission() }); ok {
		a.CloseTenantAdmission()
	}
}

func WithHAAdmission(a HAAdmission) RunOption { return func(e *Edge) { e.admission = a } }
func (e *Edge) tenantAdmission() HAAdmission {
	if e.admission != nil {
		return e.admission
	}
	a, _ := e.act.(HAAdmission)
	return a
}
