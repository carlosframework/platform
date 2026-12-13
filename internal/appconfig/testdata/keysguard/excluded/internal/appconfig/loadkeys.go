//go:build darwin

// A negative fixture of TestBoxOpenersUseLoadedKeys: a file of
// internal/appconfig that a linux build leaves out. It takes Keys from the
// loader by type inference, so it never spells the type, and clears a field.
package appconfig

func kgDarwinStrip(getenv func(string) string) {
	k, _ := LoadKeys(getenv)
	k.kem = nil
	_ = k
}
