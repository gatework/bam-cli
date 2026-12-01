package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dns"
)

type forwardMetadata struct {
	views      map[int64]dns.View
	interfaces map[int64]deployment.Interface
	resolvers  []deployment.Interface
	targets    []deploymentTarget
}

func newForwardMetadata() *forwardMetadata {
	return &forwardMetadata{views: make(map[int64]dns.View), interfaces: make(map[int64]deployment.Interface)}
}

func (m *forwardMetadata) label(id int64) string {
	return (domainLookup{ViewName: m.views[id].Name, ViewID: id}).viewLabel()
}

// Each worker owns one view. Finish outstanding BAM requests before reporting errors.
func forwardParallel(ctx context.Context, count int, run func(int) error) error {
	for first := 0; first < count; first += 5 {
		if err := ctx.Err(); err != nil {
			return err
		}
		size := min(5, count-first)
		failures := make([]error, size)
		var wg sync.WaitGroup
		for i := range size {
			wg.Go(func() { failures[i] = run(first + i) })
		}
		wg.Wait()
		if err := errors.Join(failures...); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func applyForwardViews(ctx context.Context, result *changeResult) error {
	groups := forwardViewSteps(result.Steps)
	err := forwardParallel(ctx, len(groups), func(i int) error { return applyForwardSteps(ctx, groups[i]) })
	if err != nil {
		result.State = forwardFailureState(result.Steps)
	}
	return err
}

func forwardViewSteps(steps []step) [][]step {
	var groups [][]step
	for len(steps) > 0 {
		end := slices.IndexFunc(steps, func(s step) bool { return s.ViewID != steps[0].ViewID })
		if end < 0 {
			end = len(steps)
		}
		groups = append(groups, steps[:end])
		steps = steps[end:]
	}
	return groups
}

func applyForwardSteps(ctx context.Context, steps []step) error {
	for j := range steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		s := &steps[j]
		value, err := s.apply(ctx)
		s.Result = value
		if err != nil {
			s.State = operationState(err)
			s.WorkflowID = workflowID(err)
			return fmt.Errorf("%s失败：%w", actionLabel(s.Action), err)
		}
		s.State = "complete"
	}
	return nil
}

func forwardFailureState(steps []step) string {
	state := "not_started"
	for _, s := range steps {
		if s.State == "complete" {
			return "partial"
		}
		if s.State == "not_started" {
			continue
		}
		if state != "not_started" && state != s.State {
			return "partial"
		}
		state = s.State
	}
	return state
}
