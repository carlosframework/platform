package schedule

import "github.com/carlosframework/platform/internal/timerspec"

type CronExpr = timerspec.CronExpr

func ParseCron(s string) (*CronExpr, error) { return timerspec.ParseCron(s) }
