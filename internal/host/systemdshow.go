package host

import "github.com/carlosframework/platform/internal/systemdshow"

func systemdShowList(value string) ([]string, error) {
	return systemdshow.List(value)
}
