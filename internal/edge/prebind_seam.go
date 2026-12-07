package edge

import "github.com/carlosframework/platform/internal/release"

// wrapDeploymentStore, when set, wraps the deployment store the edge opens
// from its environment (enableStaticFromEnv), before anything is handed it.
// TEST SEAM: nil in production. The child-process test of the road to the
// bind (#1734) holds every store read through it, from process start.
var wrapDeploymentStore func(release.Store) release.Store
