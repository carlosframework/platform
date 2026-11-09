package publicrelease

import (
	"fmt"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func RunscAssetName(platform string) string { return RunscMemberAssetName(platform, "runsc") }

func RunscMemberAssetName(platform, member string) string {
	return execsandbox.RunscMemberAssetName(platform, member)
}

// RunscReleasePin derives the target set from verified release sums. It uses
// the embedded lock's member paths, but none of its hashes: the target release
// may carry a newer pin than this console. Partial sets are never optional.
func RunscReleasePin(platform string, sums map[string]string) (execsandbox.RunscPin, bool, error) {
	schema, err := execsandbox.RunscFor(platform)
	if err != nil {
		return execsandbox.RunscPin{}, false, err
	}
	pin := execsandbox.RunscPin{}
	found := 0
	for _, f := range schema.Files {
		sha, ok := sums[RunscMemberAssetName(platform, f.Path)]
		if ok {
			found++
		}
		pin.Files = append(pin.Files, execsandbox.RunscFile{Path: f.Path, SHA256: sha})
		if f.Path == "runsc" {
			pin.SHA256 = sha
		}
	}
	if found == 0 {
		return execsandbox.RunscPin{}, false, nil
	}
	if pin.SetID() == "" {
		return execsandbox.RunscPin{}, false, fmt.Errorf("%s: incomplete or invalid runtime set in signed checksums", platform)
	}
	return pin, true, nil
}
