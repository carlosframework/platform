package appconfig

// stripKEM edits a loaded Keys field by field outside LoadKeys. The guard
// must name the write of Keys.kem.
func stripKEM(k Keys) Keys { k.kem = nil; return k }
