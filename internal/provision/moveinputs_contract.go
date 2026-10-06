package provision

// MoveInputs pins the inputs checked by the moves owner before admission.
type MoveInputs struct {
	BundleETags map[string]string `json:"bundle_etags,omitempty"`
	OverlayETag string            `json:"overlay_etag,omitempty"`
	Release     string            `json:"release,omitempty"`
	FilesPlain  string            `json:"files_plain,omitempty"`
	EnvReport   string            `json:"env_report,omitempty"`
}
