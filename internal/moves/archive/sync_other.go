//go:build !linux

package archive

// defaultSyncWorkers: one at a time elsewhere. The platform's boxes are
// Linux; this fallback only keeps darwin and windows builds whole and
// correct.
const defaultSyncWorkers = 1
