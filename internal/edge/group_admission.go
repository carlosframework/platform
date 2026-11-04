package edge

import (
	"github.com/carlosframework/platform/internal/registry"
	"net/http"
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
	if phase, ok := a.(interface{ TenantAdmissionStarting() bool }); ok && !phase.TenantAdmissionStarting() {
		AdmissionUnavailableResponse(w, r)
	} else {
		AdmissionResponse(w, r)
	}
	return true
}
func AdmissionResponse(w http.ResponseWriter, r *http.Request) {
	admissionResponse(w, r, "This service is starting. Try again later.")
}
func AdmissionUnavailableResponse(w http.ResponseWriter, r *http.Request) {
	admissionResponse(w, r, "This service is unavailable. Try again later.")
}
func admissionResponse(w http.ResponseWriter, r *http.Request, body string) {
	w.Header().Del(holderHeader)
	w.Header().Set("Retry-After", "10")
	w.Header().Set("Cache-Control", "no-store")
	MarkAnswered(r)
	http.Error(w, body, http.StatusServiceUnavailable)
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
