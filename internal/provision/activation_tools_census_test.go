package provision

// The activation transport accepts only its phase's exact control keys.
// It rejects tenant instance keys even when their payload is root-signed.
func plan14ActivationToolsWriteCensusInventory() []censusEntry {
	return append(plan14P3WriteCensusInventory(), censusEntry{
		"internal/claimactivation/runner.go", "checkedStore.Put", "nonrecord", "def:Put,sel:Put", "26c6e1f7cb2a057ef8b19deb30bc18fd62fe08f81ff48fd4022bdfc3dd22d6b0",
	}, censusEntry{
		"internal/host/activation_console_report_linux.go", "publishActivationConsoleReport", "nonrecord", "sel:Put", "f33733cab3dfbeede384906fdfb4649305dbaa27f756964df2abccdab8408cbb",
	})
}
