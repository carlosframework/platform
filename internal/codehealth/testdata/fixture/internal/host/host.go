package host

import "context"

// Read under both configurations, counted once.
func Run() context.Context { return context.Background() }

func todo() context.Context { return context.TODO() }
