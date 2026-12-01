package workflow

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
)

// Target identifies the deployment server.
type Target struct {
	ServerID   int64  `json:"server_id"`
	ServerName string `json:"server_name,omitempty"`
	ServerIP   string `json:"server_ip,omitempty"`
}

// Result builds the initial receipt for a server.
func (target Target) Result(state string) Deployment {
	return Deployment{ServerID: target.ServerID, ServerName: target.ServerName, ServerIP: target.ServerIP, State: state}
}

// Deployment records submission and any subsequent wait for confirmation.
type Deployment struct {
	ServerID        int64  `json:"server_id"`
	WorkflowID      int64  `json:"workflow_id,omitempty"`
	TaskID          int64  `json:"task_id,omitempty"`
	State           string `json:"state"`
	Message         string `json:"message,omitempty"`
	ServerName      string `json:"server_name,omitempty"`
	ServerIP        string `json:"server_ip,omitempty"`
	HTTPStatus      int    `json:"http_status,omitempty"`
	WaitUnconfirmed bool   `json:"wait_unconfirmed,omitempty"`
}

// Deploy submits each server once and optionally waits for its terminal task state.
func Deploy(ctx context.Context, client *deployment.Client, service deployment.Service, servers []Target, wait bool, options []bam.WriteOption) ([]Deployment, error) {
	results, failure := submitDeployments(ctx, client, service, servers, wait, options)
	if wait {
		deadline, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		for i, result := range results {
			if result.TaskID <= 0 {
				continue
			}
			task, err := client.Tasks().Wait(deadline, result.TaskID, deployment.WaitOptions{})
			if task.State != "" {
				results[i].State = string(task.State)
				results[i].Message = task.Message
			}
			if err != nil {
				_, terminal := errors.AsType[*deployment.FailureError](err)
				results[i].WaitUnconfirmed = !terminal
				failure = errors.Join(failure, fmt.Errorf("部署任务 %d：%w", result.TaskID, err))
			}
		}
	}
	return results, failure
}

func submitDeployments(ctx context.Context, client *deployment.Client, service deployment.Service, servers []Target, wait bool, options []bam.WriteOption) ([]Deployment, error) {
	maxConcurrentDeployments := 1
	if service == deployment.DNS {
		maxConcurrentDeployments = 5
	}
	results := make([]Deployment, len(servers))
	failures := make([]error, len(servers))
	for first := 0; first < len(servers); first += maxConcurrentDeployments {
		var workers sync.WaitGroup
		for i := first; i < min(first+maxConcurrentDeployments, len(servers)); i++ {
			workers.Go(func() {
				results[i], failures[i] = submitDeployment(ctx, client, service, servers[i], wait, options)
			})
		}
		workers.Wait()
	}
	return results, errors.Join(failures...)
}

func submitDeployment(ctx context.Context, client *deployment.Client, service deployment.Service, target Target, wait bool, options []bam.WriteOption) (Deployment, error) {
	result := target.Result("not_started")
	if err := ctx.Err(); err != nil {
		return result, err
	}
	task, err := client.ForServer(target.ServerID).Full(ctx, service, options...)
	result.TaskID, result.State, result.Message = task.ID, string(task.State), task.Message
	if err != nil {
		result.State = operationState(err)
		result.WorkflowID = workflowID(err)
		if apiErr, ok := errors.AsType[*bam.APIError](err); ok {
			result.HTTPStatus = apiErr.StatusCode
		}
		return result, err
	}
	err = checkDeploymentSubmission(&result, wait)
	return result, err
}

func checkDeploymentSubmission(result *Deployment, wait bool) error {
	if result.TaskID > 0 {
		switch deployment.State(result.State) { //nolint:exhaustive // Other states require verification.
		case deployment.StateCompleted, deployment.StateCompletedWithWarnings, deployment.StateQueued,
			deployment.StatePending, deployment.StateRunning, deployment.StateCancelling:
			return nil
		case deployment.StateFailed, deployment.StateCancelled:
			return &deployment.FailureError{Task: deployment.Task{ID: result.TaskID, State: deployment.State(result.State), Message: result.Message}}
		}
		if wait {
			return nil
		}
	}
	result.State = "unconfirmed"
	return errors.New("BAM 未返回可确认的部署任务状态")
}
