package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
)

func TestUnknownHostSubmissionBlocksNextTarget(t *testing.T) {
	t.Parallel()
	var first, next, reads atomic.Int32
	var recorded atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		task := deployment.Task{ID: 71, Type: deployment.KindFull, State: deployment.StateUnknown}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v2/servers/11/deployments":
			first.Add(1)
		case "GET /api/v2/deployments/71":
			if !recorded.Load() {
				t.Error("observed before saving task ID")
			}
			if reads.Add(1) > 1 {
				task.State = deployment.StateCompletedWithWarnings
			}
		case "POST /api/v2/servers/12/deployments":
			next.Add(1)
			task.ID = 72
			task.State = deployment.StateCompleted
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/hal+json")
		_ = json.NewEncoder(w).Encode(task)
	}))
	t.Cleanup(server.Close)
	c, err := bam.New(server.URL, bam.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	e := hostExecution{tasks: deployment.New(c), options: HostOptions{Wait: true}, run: HostRun{Deployments: []Deployment{{ServerID: 11, State: "planned"}, {ServerID: 12, State: "planned"}}}, save: func(_ context.Context, r HostRun) error {
		if r.Deployments[0].TaskID == 71 {
			recorded.Store(true)
		}
		return nil
	}}
	if err = e.deploy(t.Context()); err == nil || first.Load() != 1 || next.Load() != 0 || reads.Load() != 1 || !e.run.Deployments[0].WaitUnconfirmed {
		t.Fatalf("unknown first response: %v, %v, next=%d", err, e.run.Deployments, next.Load())
	}
	if err = e.deploy(t.Context()); err != nil || first.Load() != 1 || next.Load() != 1 || reads.Load() != 2 || e.run.Deployments[0].WaitUnconfirmed {
		t.Fatalf("resume: %v, %v", err, e.run.Deployments)
	}
}
