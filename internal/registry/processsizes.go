package registry

import "strings"

// ParseProcessSizes reads a process_sizes column (Route.ProcessSizes):
// name=size pairs joined by ",". It is nil for "" and for text that is not
// that shape (an empty pair, a pair without exactly one "=", an empty name
// or size, a name twice), so a reader never acts on part of a column. It
// checks the shape only. The column is written by the agent and the
// registry validates nothing, so a consumer (the worker launch and the
// status readers, #1743) must check each size with cgroup.FleetSize, and
// each name against the release's workers, before acting on it.
func ParseProcessSizes(col string) map[string]string {
	if col == "" {
		return nil
	}
	pairs := strings.Split(col, ",")
	out := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		name, size, ok := strings.Cut(pair, "=")
		if !ok || name == "" || size == "" || strings.Contains(size, "=") {
			return nil
		}
		if _, dup := out[name]; dup {
			return nil
		}
		out[name] = size
	}
	return out
}

// ProcessSize is worker's size in the row's process_sizes column: ok false
// when the column names none for it, or does not parse.
func (t Route) ProcessSize(worker string) (size string, ok bool) {
	size, ok = ParseProcessSizes(t.ProcessSizes)[worker]
	return size, ok
}
