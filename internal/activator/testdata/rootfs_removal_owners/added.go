// The removal guard's raw removal owners with one added: refused ("x").
package instancectl

var (
	rootfsRemovalOwners = map[string]bool{
		"startRootfs": true, "startRootfsCmd": true, "stopRootfs": true, "cleanCmdExe": true,
		"handleSweep": true, "sweepGenLeftover": true,
	}
	rawRemovalOwners = map[string]bool{
		"removeRootfsExe": true, "removeWorkerFiles": true, "removeRootfsGenFiles": true, "removeJITDropIn": true,
		"removeGenFiles": true, "removeSharedKeyDir": true, "removeEntry": true, "removeTree": true,
		"removeCmdExe": true, "ensureExeAs": true, "replaceLink": true,
		"writeFileExcl": true, "BuildProbeImage": true, "bindControlSocket": true,
		"prepareExecGate": true, "clearLaunch": true,
		"x": true,
	}
)
