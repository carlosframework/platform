// A remover exception added: refused.
package instancectl

var rootfsRemoverExceptions = map[string]string{
	"writeJITDropIn":       "removeJITDropIn",
	"removeRootfsGenFiles": "removeRootfsFiles",
}
