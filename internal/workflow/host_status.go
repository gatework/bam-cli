package workflow

import (
	"context"
	"errors"

	"github.com/gatework/bam/deployment"
)

// HostStatus is the last local observation. Verified covers the address and
// associations only. DNS deployment is independent of those checks.
type HostStatus struct {
	ID          string             `json:"execution_id"`
	PlanDigest  string             `json:"plan_digest"`
	Address     HostIP             `json:"address"`
	Allocation  HostWrite          `json:"allocation"`
	Records     []HostRecordStatus `json:"records"`
	Deployments []Deployment       `json:"deployments,omitempty"`
	Verified    bool               `json:"verified"`
	ReviewState string             `json:"review_state"`
}

// HostRecordStatus omits earlier associations, TTL and raw request data.
type HostRecordStatus struct {
	ViewID   int64     `json:"view_id"`
	ZoneID   int64     `json:"zone_id"`
	RecordID int64     `json:"record_id,omitempty"`
	Write    HostWrite `json:"write"`
}

// ReadHostStatus opens only an existing attempt, verifies the environment and
// original preflight, then projects the bounded receipts without contacting BAM.
func ReadHostStatus(ctx context.Context, root, id, scope string) (HostStatus, error) {
	st, err := openHostStore(root, true)
	if err != nil {
		return HostStatus{}, err
	}
	r, err := readHostRun(ctx, st, id, scope)
	if err != nil {
		return HostStatus{}, err
	}
	status := HostStatus{ID: id, PlanDigest: r.PlanDigest, Address: r.Address, Allocation: r.Allocation, Verified: r.Verified}
	for _, v := range r.Records {
		status.Records = append(status.Records, HostRecordStatus{ViewID: v.ViewID, ZoneID: v.ZoneID, RecordID: v.RecordID, Write: v.Write})
	}
	// Report duplicated task IDs as unconfirmed, as the execution path does.
	_, conflict := deploymentTasks(r.Deployments)
	review := conflict != nil || r.unresolvedDeployment()
	for _, d := range r.Deployments {
		if d.TaskID > 0 {
			task := deployment.Task{ID: d.TaskID, State: deployment.State(d.State)}
			if _, unknown := errors.AsType[*deployment.StateError](taskError(task)); unknown {
				d.State = string(deployment.StateUnknown)
			}
		} else {
			switch d.State {
			case "planned", "write_intent", "not_started", "pending", "rejected", "unconfirmed":
			default:
				d.State = "unconfirmed"
			}
		}
		review = review || d.TaskID <= 0 || d.State != string(deployment.StateCompleted) || d.WaitUnconfirmed
		status.Deployments = append(status.Deployments, Deployment{ServerID: d.ServerID, TaskID: d.TaskID, WorkflowID: d.WorkflowID, State: d.State, WaitUnconfirmed: d.WaitUnconfirmed})
	}
	switch {
	case !r.Verified:
		status.ReviewState = "review_resume"
	case review:
		status.ReviewState = "review_deployments"
	default:
		status.ReviewState = "none"
	}
	return status, nil
}
