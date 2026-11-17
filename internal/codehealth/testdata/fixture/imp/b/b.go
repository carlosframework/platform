package b

import rel "fixture.test/internal/release"

// Imported under another name, and in two files: one importer.
func V() int { return rel.V() }
