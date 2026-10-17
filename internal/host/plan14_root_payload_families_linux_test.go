package host

import "testing"

func TestPlan14RootPayloadReadFamilies(t *testing.T) {
	t.Run("generation-payload", TestPlan14GenerationPayloadCompleteness)
	t.Run("installation-requirements", TestPlan14InventoryRequirementsRegistration)
	t.Run("kernel-descriptors", TestPlan14GenerationKernelOwnDescriptors)
	t.Run("kernel-deleted-files", TestPlan14GenerationKernelReferences)
	t.Run("retained-file-inodes", TestPlan14GenerationKernelRetainedFiles)
	t.Run("inventory-process-recovery", TestPlan14InventoryProcessCrash)
}

func TestPlan14RegistryCannotSelectRollbackOrUnpin(t *testing.T) {
	t.Run("pending-current-exact-retirement", TestPlan14GenerationRetirementReleasesExactPin)
	t.Run("retirement-root-binding", TestPlan14GenerationRetirementRootBinding)
	t.Run("root-history-denials-readiness", TestPlan14RootHistoryProductionPass)
}
