package host

import "github.com/carlosframework/platform/internal/demobuild"

func CheckDemoToolchain(dir string, lock demobuild.Lock) error {
	_, err := demobuild.CheckBundle(dir, lock)
	return err
}
