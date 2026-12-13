//go:build darwin

// A negative fixture of TestBoxOpenersUseLoadedKeys: a file of
// internal/appconfig that a linux build leaves out, writing a key field of
// a value it got from elsewhere. It spells neither the type nor any guarded
// function: only the field's name is there to find.
package appconfig

func kgDarwinClear(get func() any) {
	k := get()
	k.kem = nil
}
