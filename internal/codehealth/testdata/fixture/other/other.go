// Package other is not the root package and not internal/host: nothing
// here counts.
package other

import (
	"context"
	"log"
)

func Run() context.Context {
	log.Fatal("not the root package")
	return context.Background()
}
