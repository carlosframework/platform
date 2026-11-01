package hostfiles

import (
	"sort"

	"github.com/carlosframework/platform/internal/layout/pubclass"
)

// RawAfterSealed lists, sorted, the live items of m for which
// pubclass.IsRawSecretItem holds (Platform with PlatformItems, Entries with
// FilesDirEntries), when m holds CutoverItem. A sealed publisher drops
// every raw secret item in its first commit (DropRawSecrets), so any such
// item was written after the cutover, by a box on an older release. A
// manifest without CutoverItem answers nil.
//
// It reads only m: no request. A tombstoned entry is not live; a platform
// item is live while the map holds it (StagePlatformDelete removes it).
func RawAfterSealed(m Manifest) []string {
	if _, ok := m.Platform[CutoverItem]; !ok {
		return nil
	}
	var out []string
	for name, e := range m.Platform {
		if !e.Deleted && pubclass.IsRawSecretItem(pubclass.PlatformItems(), name) {
			out = append(out, name)
		}
	}
	for name, e := range m.Entries {
		if !e.Deleted && pubclass.IsRawSecretItem(pubclass.FilesDirEntries(), name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
