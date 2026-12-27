package cli

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/lease"
)

type releaseStore struct {
	lease.Store
	deadline time.Time
	canceled error
	failure  error
	calls    int
}

func (s *releaseStore) Update(ctx context.Context, _ string, _ func(lease.Lease, bool) (lease.Lease, bool, error)) error {
	s.deadline, _ = ctx.Deadline()
	s.canceled = ctx.Err()
	s.calls++
	return s.failure
}

func TestReleaseStagedPreservesErrorsAfterCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	leaseErr := errors.New("release failed")
	store := &releaseStore{failure: leaseErr}
	manager := lease.NewManager(store, nil)
	locked := lease.Set{Leases: []lease.Lease{{Device: "192.0.2.1"}}}
	start := time.Now()
	result := func() (err error) {
		defer releaseStaged(ctx, manager, locked, &err)
		return ctx.Err()
	}()
	if !errors.Is(result, leaseErr) || !errors.Is(result, context.Canceled) {
		t.Fatalf("combined result = %v", result)
	}
	if store.calls != 1 || store.canceled != nil {
		t.Fatalf("cleanup calls = %d, canceled = %v", store.calls, store.canceled)
	}
	if store.deadline.Before(start.Add(apply.DefaultPersistTimeout)) || store.deadline.After(time.Now().Add(apply.DefaultPersistTimeout)) {
		t.Fatalf("cleanup deadline = %v", store.deadline)
	}
}
