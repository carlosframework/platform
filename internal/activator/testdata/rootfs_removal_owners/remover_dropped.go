// A rootfs remover no longer tracked: refused.
package instancectl

var rootfsRemovers = map[string]bool{
	"removeRootfsFiles": true, "removeRootfsExe": true, "removeWorkerFiles": true,
	"removeRootfsGenFiles": true,
}
