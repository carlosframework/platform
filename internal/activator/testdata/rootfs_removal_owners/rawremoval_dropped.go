// A raw removal no longer detected: refused.
package instancectl

var rawRemovals = map[string]map[string]bool{
	"os":                    {"Remove": true},
	"syscall":               {"Unlink": true, "Unlinkat": true, "Rmdir": true},
	"golang.org/x/sys/unix": {"Unlink": true, "Unlinkat": true, "Rmdir": true},
	"github.com/carlosframework/platform/internal/safefile": {"Remove": true},
}
