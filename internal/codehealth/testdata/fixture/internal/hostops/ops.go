// Package hostops only shares internal/host's prefix: not counted.
package hostops

import "context"

func Run() context.Context { return context.Background() }
