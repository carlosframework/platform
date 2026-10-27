// The inventory's fixture (plan3_groups_test.go). Refused before their
// groups start: a release name, a worker name, the baseline's
// StartRootfsWorker declared on another owner (the baseline does not
// cover it), a local func literal and a local type inside a function. Not
// refused: names that only contain an inventory word inside a longer word
// (releaseOptions, WorkerReportedVersion), a seam of group A and a binary
// name.
package activator

type Service struct{}

func runRelease() {}

type rootfsWorkerState struct{}

func (s *Service) StartRootfsWorker() {}

func (s *Service) wake() {
	runReleaseStep := func() {}
	type releaseOpRecord struct{}
	_ = runReleaseStep
}

type releaseOptions struct{}

func (s *Service) WorkerReportedVersion() {}

func startCmdUnit() {}

func releaseBuild() {}
