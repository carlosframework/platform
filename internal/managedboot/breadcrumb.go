package managedboot

// Breadcrumb codes are the only words a managed box's console output can
// contribute to diagnostics. They match the provider adapter's sanitizer
// list exactly and never carry values.
const (
	CodeSeedVerified    = "seed_verified"
	CodeEnrolPending    = "enrol_pending"
	CodeEnrolFailed     = "enrol_failed"
	CodeStableVerified  = "stable_verified"
	CodeJoining         = "joining"
	CodeBootstrapFailed = "bootstrap_failed"
)

// BreadcrumbPrefix starts every breadcrumb line.
const BreadcrumbPrefix = "CARLOS_BOOT:"

// Breadcrumb is the console line for code.
func Breadcrumb(code string) string { return BreadcrumbPrefix + code }
