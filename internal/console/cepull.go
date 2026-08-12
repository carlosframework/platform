// Cost Explorer: the real-AWS half of the billPass seam (economicspass.go).
// A deployment with no billing IAM grant, or one whose AWS config simply
// doesn't resolve (no box role, no ~/.aws/credentials — plenty of dev/test
// environments), must not have that surface as a recurring error: the spec's
// posture is "a deployment that never pulled shows manual entry, not an
// error" (economicsview.go's loadRecentBills carries the same posture for a
// missing bill object). realCECosts is where that posture is enforced: a
// construction or query failure is logged exactly ONCE per process
// (s.ceWarnOnce) and then s.ceDisabled latches true, so every later billPass
// tick returns the same cached failure immediately — no repeated AWS calls,
// no repeated log spam, hourly, forever.
package console

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/costexplorer"
	cetypes "github.com/aws/aws-sdk-go-v2/service/costexplorer/types"
)

// resolveCECosts is billPass's entry point into the seam: the test/fake
// s.ceCosts function when a test set one, otherwise the real, lazily-built,
// process-cached Cost Explorer client. Guarded by sync.Once/a plain bool
// rather than a mutex because billPass only ever runs from
// StartEconomicsPass's single-goroutine hourly ticker (economicspass.go) —
// there is no concurrent caller for these fields to race against.
func (s *Server) resolveCECosts(ctx context.Context, start, end time.Time) (map[string]float64, error) {
	if s.ceCosts != nil {
		return s.ceCosts(ctx, start, end)
	}
	return s.realCECosts(ctx, start, end)
}

// realCECosts builds the Cost Explorer client once (s.ceClientOnce) and
// reuses it for the life of the process. Any failure — building the AWS
// config, or the GetCostAndUsage call itself (AccessDenied is the expected
// shape for a deployment that never granted billing IAM) — latches
// s.ceDisabled so every subsequent call fails fast without touching AWS
// again, and logs exactly once via s.ceWarnOnce.
func (s *Server) realCECosts(ctx context.Context, start, end time.Time) (map[string]float64, error) {
	if s.ceDisabled {
		return nil, fmt.Errorf("console: cost explorer disabled for this process")
	}
	s.ceClientOnce.Do(func() {
		cfg, err := awsconfig.LoadDefaultConfig(ctx)
		if err != nil {
			s.disableCE(fmt.Errorf("console: cost explorer: load aws config: %w", err))
			return
		}
		s.ceClient = costexplorer.NewFromConfig(cfg)
	})
	if s.ceDisabled {
		return nil, fmt.Errorf("console: cost explorer disabled for this process")
	}

	out, err := s.ceClient.GetCostAndUsage(ctx, &costexplorer.GetCostAndUsageInput{
		Granularity: cetypes.GranularityMonthly,
		Metrics:     []string{"UnblendedCost"},
		GroupBy: []cetypes.GroupDefinition{
			{Type: cetypes.GroupDefinitionTypeDimension, Key: aws.String("SERVICE")},
		},
		TimePeriod: &cetypes.DateInterval{
			Start: aws.String(start.Format("2006-01-02")),
			End:   aws.String(end.Format("2006-01-02")),
		},
	})
	if err != nil {
		s.disableCE(fmt.Errorf("console: cost explorer: get cost and usage: %w", err))
		return nil, err
	}

	costs := map[string]float64{}
	for _, res := range out.ResultsByTime {
		for _, g := range res.Groups {
			if len(g.Keys) == 0 {
				continue
			}
			mv, ok := g.Metrics["UnblendedCost"]
			if !ok || mv.Amount == nil {
				continue
			}
			amt, perr := strconv.ParseFloat(*mv.Amount, 64)
			if perr != nil {
				log.Printf("console: cost explorer: %s: unparseable amount %q: %v", g.Keys[0], *mv.Amount, perr)
				continue
			}
			costs[g.Keys[0]] += amt
		}
	}
	return costs, nil
}

// disableCE logs err exactly once for the process (s.ceWarnOnce) and
// latches s.ceDisabled — called on both the construction-failure and the
// query-failure path, so either shape of "billing IAM isn't set up here"
// ends the same way: one log line, then silent manual mode.
func (s *Server) disableCE(err error) {
	s.ceDisabled = true
	s.ceWarnOnce.Do(func() {
		log.Printf("%v — bill pulls disabled for this process; manual bill entry only", err)
	})
}
