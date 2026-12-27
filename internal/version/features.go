package version

// FeatureIngressProxyV2 is the feature a build reports once its edge parses
// PROXY protocol v2 from a load balancer (edge PPv2 spec §7.3). A box armed
// for PROXY protocol refuses to activate a build that does not report it.
const FeatureIngressProxyV2 = "ingress-proxy-v2"

// FeatureReplicaGenerations1 is the feature a build reports once it reads
// and writes region HA storage generations (the same name as the edges
// file capability). A box whose storage-generations switch is or has ever
// been on refuses to activate a build that does not report it: an older
// build would take a generations lock as an ordinary HA lock and serve
// stale data.
const FeatureReplicaGenerations1 = "replica-generations-1"

// FeatureReplicaGenerationsSingle1 is the feature a build reports once a
// fixed box that serves its region's HA instances alone can run them in
// storage generations (CARLOS_HA_GENERATIONS=single). A box whose switch is
// or has ever been single refuses to activate a build that does not report
// it: an older build reads single as off there, refuses every generations
// lock, and leaves those instances with no box to run on.
const FeatureReplicaGenerationsSingle1 = "replica-generations-single-1"

// Features is what `carlos version --json` reports this build can do, for a
// box deciding whether it may activate the build. A feature, once listed,
// stays listed in every later build.
var Features = []string{FeatureIngressProxyV2, FeatureReplicaGenerations1, FeatureReplicaGenerationsSingle1}
