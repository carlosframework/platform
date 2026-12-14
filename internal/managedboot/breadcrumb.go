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

// Steps name where a failed boot stopped, printed as a breadcrumb just
// before its code, for an operator reading the raw console output. The
// provider adapter's list does not hold them, so it drops them and the
// console never sees one. Like a code, a step is a fixed word and never
// carries a value.
const (
	StepInput     = "step_input"
	StepPrepare   = "step_prepare"
	StepEnrol     = "step_enrol"
	StepInstall   = "step_install"
	StepScrub     = "step_scrub"
	StepKey       = "step_key"
	StepUnits     = "step_units"
	StepStoreDoor = "step_store_door"
	StepRelease   = "step_release"
	StepBootstrap = "step_bootstrap"
	StepFinish    = "step_finish"
)

// BreadcrumbPrefix starts every breadcrumb line.
const BreadcrumbPrefix = "CARLOS_BOOT:"

// Breadcrumb is the console line for code.
func Breadcrumb(code string) string { return BreadcrumbPrefix + code }
