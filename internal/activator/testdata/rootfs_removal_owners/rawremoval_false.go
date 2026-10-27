// A raw removal switched off by a false value: refused as lost.
package instancectl

var rawRemovals = map[string]map[string]bool{
	"os":                    {"Remove": true, "RemoveAll": true},
	"syscall":               {"Unlink": true, "Unlinkat": true, "Rmdir": false},
	"golang.org/x/sys/unix": {"Unlink": true, "Unlinkat": true, "Rmdir": true},
	"github.com/carlosframework/platform/internal/safefile": {"Remove": true},
}
