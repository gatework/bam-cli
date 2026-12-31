package workflow

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/gatework/bam/deployment"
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

func TestDeployRecordedIntentFailureStopsBeforeSend(t *testing.T) {
	t.Parallel()
	denied := errors.New("receipt storage full")
	var states []string
	record := func(d Deployment) error {
		states = append(states, d.State)
		if d.State == "write_intent" {
			return denied
		}
		return nil
	}
	// A call to the transport would dereference a nil client.
	got, err := DeployRecorded(t.Context(), nil, deployment.DNS, []Target{{ServerID: 91}}, false, nil, record)
	if !errors.Is(err, denied) || len(got) != 1 || got[0].State != "not_started" || !slices.Equal(states, []string{"write_intent", "not_started"}) {
		t.Fatalf("err=%v, deployments=%+v, persisted=%v", err, got, states)
	}
}
