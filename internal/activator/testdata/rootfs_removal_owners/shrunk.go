// The removal guard after a change that only tightened it, as the claims
// cleanup may leave it: allowances taken away, a detector added, the
// one-look proof unchanged. TestRootfsRemovalOwnersUnchanged accepts it.
package instancectl

var (
	rootfsRemovers = map[string]bool{
		"removeRootfsFiles": true, "removeRootfsExe": true, "removeWorkerFiles": true,
		"removeRootfsGenFiles": true, "removeJITDropIn": true, "removeNewThing": true,
	}
	rootfsProofs = map[string]bool{
		"removeRootfsUnitFiles": true, "removeRootfsUnitFilesOnce": true,
	}
	rootfsRemovalOwners = map[string]bool{
		"startRootfs": true, "startRootfsCmd": true, "stopRootfs": true, "cleanCmdExe": true,
		"handleSweep": true, "sweepGenLeftover": true,
	}
	rootfsRemoverExceptions = map[string]string{}
	preStartCallers         = map[string]bool{"startRootfs": true, "startRootfsCmd": true}
	rawRemovalOwners        = map[string]bool{
		"removeRootfsExe": true, "removeWorkerFiles": true, "removeRootfsGenFiles": true, "removeJITDropIn": true,
		"removeGenFiles": true, "removeSharedKeyDir": true, "removeEntry": true, "removeTree": true,
		"removeCmdExe": true, "ensureExeAs": true, "replaceLink": true,
		"writeFileExcl": true, "BuildProbeImage": true, "bindControlSocket": true,
		"x": false,
	}
	rawRemovals = map[string]map[string]bool{
		"os":                    {"Remove": true, "RemoveAll": true, "Truncate": true},
		"syscall":               {"Unlink": true, "Unlinkat": true, "Rmdir": true},
		"golang.org/x/sys/unix": {"Unlink": true, "Unlinkat": true, "Rmdir": true},
		"github.com/carlosframework/platform/internal/safefile": {"Remove": true},
	}
	localRawRemovals = map[string]bool{"removeEntry": true, "removeTree": true, "removePlainGenDropIn": true}
)

const onceProof = "removeRootfsUnitFilesOnce"
