package workflow

import (
	"context"
	"errors"
	"testing"
)

func TestHostDeploymentCancelledBeforeSend(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var saved []Deployment
	e := hostExecution{
		run: HostRun{Deployments: []Deployment{{ServerID: 91, State: "planned"}}},
		save: func(_ context.Context, r HostRun) error {
			saved = append(saved, r.Deployments[0])
			cancel()
			return nil
		},
	}
	if err := e.deploy(ctx); !errors.Is(err, context.Canceled) || len(saved) != 2 {
		t.Fatalf("got %v, receipts %+v", err, saved)
	}
	if saved[0].State != "write_intent" || !(HostRun{Deployments: saved[:1]}).unresolvedDeployment() {
		t.Fatal("a write intent alone cannot establish that the task was never sent")
	}
	if saved[1].State != "not_started" || e.run.unresolvedDeployment() {
		t.Fatal("cancellation before submission must allow a later resume")
	}
}
