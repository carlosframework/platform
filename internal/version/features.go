package version

// FeatureIngressProxyV2 is the feature a build reports once its edge parses
// PROXY protocol v2 from a load balancer (edge PPv2 spec §7.3). A box armed
// for PROXY protocol refuses to activate a build that does not report it.
const FeatureIngressProxyV2 = "ingress-proxy-v2"

// Features is what `carlos version --json` reports this build can do, for a
// box deciding whether it may activate the build. A feature, once listed,
// stays listed in every later build.
var Features = []string{FeatureIngressProxyV2}
