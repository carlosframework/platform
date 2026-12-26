//go:build !unix

package hostfiles

import (
	"context"
	"os"
)

// SurveyAt needs the publisher's walk: see errNoPublish.
func SurveyAt(ctx context.Context, dir *os.File, skip func(rel string, isDir bool) bool) (Survey, error) {
	return Survey{}, errNoPublish
}
