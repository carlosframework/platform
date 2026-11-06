# Demo moved capability claims. Base: 25ca6faf. Independent review pending; no review rounds run.
# Census reports only three source envelopes, with no changed read units.
# Unit notes below are comments because census-propose refuses claims for units outside its change list.
# internal/host/edgesfile.go:edgesFileCapabilities	Remove runtime moved capability from frozen startup capabilities. No new read.
# internal/host/edgesfile.go:withDemoMovedCapability	Recompute moved capability from the configured demo domain, read-mode change index, armed watch and armed reader on each publication pass. Reads existing process configuration and atomic readiness flags; no new filesystem, registry or network read.
# internal/host/edgesfile.go:edgesFileLoop	Call withDemoMovedCapability on each publication pass so late reader arming is advertised. Existing read sites and publication destination are unchanged.
# internal/edge/demo_moved.go:Edge.DemoMovedReady	Require the static release public key and valid demo domain without requiring edge apps-domain configuration. No new read.
# internal/edge/demo_moved.go:Edge.loadDemoMoved	Validate already signature-verified notices with MovedEdgeDomains. Existing registry read, release-key verification and monotonicity checks remain; no new read.
# internal/democlaim/moved.go:MovedEdgeDomains	Require an exact one-label source under the configured demo domain and a valid lowercase DNS target outside that domain with at least three labels. The release signature authorizes the target; console MovedDomains validation remains unchanged. No new read.
