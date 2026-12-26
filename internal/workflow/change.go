// Package workflow plans and executes BlueCat changes and records their outcomes.
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/gatework/bam"
)

// Step binds a planned change to its outcome and optional execution.
type Step struct {
	Before       any                                `json:"-"`
	Destructive  bool                               `json:"destructive,omitempty"`
	Action       string                             `json:"action"`
	ZoneID       int64                              `json:"zone_id,omitempty"`
	ParentZoneID int64                              `json:"parent_zone_id,omitempty"`
	TargetID     int64                              `json:"target_id,omitempty"`
	ViewID       int64                              `json:"view_id,omitempty"`
	ObjectID     int64                              `json:"object_id,omitempty"`
	State        string                             `json:"state"`
	Detail       any                                `json:"detail,omitempty"`
	WorkflowID   int64                              `json:"workflow_id,omitempty"`
	Result       any                                `json:"result,omitempty"`
	Apply        func(context.Context) (any, error) `json:"-"`
}

func workflowID(err error) int64 {
	if _, verification := errors.AsType[VerificationError](err); verification {
		return 0
	}
	accepted, ok := errors.AsType[*bam.AcceptedError](err)
	if !ok {
		return 0
	}
	var item bam.Resource
	if err := accepted.Resource.Decode(&item); err == nil && item.Type == "WorkflowRequest" && item.ID > 0 {
		return item.ID
	}
	return 0
}

// VerificationError identifies a resource check that failed before or after a write.
type VerificationError struct {
	Err         error
	BeforeWrite bool
}

func (e VerificationError) Error() string { return e.Err.Error() }
func (e VerificationError) Unwrap() error { return e.Err }

func operationState(err error) string {
	if check, ok := errors.AsType[VerificationError](err); ok {
		if check.BeforeWrite {
			return "not_started"
		}
		return "unconfirmed"
	}
	if _, ok := errors.AsType[*bam.AcceptedError](err); ok {
		return "pending"
	}
	if apiError, ok := errors.AsType[*bam.APIError](err); ok && apiError.StatusCode >= 400 && apiError.StatusCode < 500 {
		return "rejected"
	}
	return "unconfirmed"
}

// PreflightViews prepares every selected view before releasing any steps for execution.
func PreflightViews(ctx context.Context, views []int64, parallel bool, plan func(int, int64) ([]Step, error)) ([]Step, error) {
	batches := make([][]Step, len(views))
	prepare := func(i int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		steps, err := plan(i, views[i])
		if err != nil {
			return err
		}
		for j := range steps {
			steps[j].ViewID = views[i]
		}
		batches[i] = steps
		return nil
	}
	if parallel {
		if err := RunParallel(ctx, len(views), prepare); err != nil {
			return nil, err
		}
	} else {
		for i := range views {
			if err := prepare(i); err != nil {
				return nil, err
			}
		}
	}
	return slices.Concat(batches...), nil
}

// StepError identifies the failed action while preserving the appliance error.
type StepError struct {
	Action string
	Err    error
}

func (e *StepError) Error() string { return fmt.Sprintf("%s: %v", e.Action, e.Err) }
func (e *StepError) Unwrap() error { return e.Err }

// RunParallel runs groups of up to five operations, finishing the current group before returning an error.
func RunParallel(ctx context.Context, count int, run func(int) error) error {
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

// GroupViews returns consecutive steps owned by each planned view.
func GroupViews(steps []Step) [][]Step {
	var groups [][]Step
	for len(steps) > 0 {
		end := slices.IndexFunc(steps, func(s Step) bool { return s.ViewID != steps[0].ViewID })
		if end < 0 {
			end = len(steps)
		}
		groups = append(groups, steps[:end])
		steps = steps[end:]
	}
	return groups
}

// ApplySteps records each attempted mutation and stops at the first error.
func ApplySteps(ctx context.Context, steps []Step, started func(Step)) error {
	for j := range steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		s := &steps[j]
		if started != nil {
			started(*s)
		}
		value, err := s.Apply(ctx)
		s.Result = value
		if err != nil {
			s.State = operationState(err)
			s.WorkflowID = workflowID(err)
			return &StepError{Action: s.Action, Err: err}
		}
		s.State = "complete"
	}
	return nil
}

// FailureState summarizes the operations whose execution was attempted.
func FailureState(steps []Step) string {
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
