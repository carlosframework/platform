//go:build !linux

package devbox

import (
	"context"
	"net/http"
)

func checkSocket(context.Context, string, string, uint32) (string, *refusal) {
	return "", refuse(http.StatusBadRequest, CodeSocketUnsupported)
}
