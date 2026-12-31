package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	return DeployRecorded(ctx, client, service, servers, wait, options, nil)
}

// DeployRecorded records dispatch intents before submission and persists
// each acknowledgement separately, including during multi-server waits.
func DeployRecorded(ctx context.Context, client *deployment.Client, service deployment.Service, servers []Target, wait bool, options []bam.WriteOption, record func(Deployment) error) (results []Deployment, failure error) {
	results, failure = submitDeployments(ctx, client, service, servers, wait, options, record)
	if record != nil {
		defer func() {
			for _, r := range results {
				failure = errors.Join(failure, record(r))
			}
		}()
	}
	pending, receiptErr := deploymentTasks(results)
	failure = errors.Join(failure, receiptErr)
	if !wait {
		return results, failure
	}
	deadline, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return results, errors.Join(failure, waitDeployments(deadline, client.Tasks(), service, results, pending))
}

// BAM task IDs are global. A repeated ID cannot confirm separate server submissions.
func deploymentTasks(results []Deployment) ([]int, error) {
	counts := make(map[int64]int, len(results))
	for _, r := range results {
		if r.TaskID > 0 {
			counts[r.TaskID]++
		}
	}
	var pending []int
	var conflict bool
	for i := range results {
		r := &results[i]
		if r.TaskID <= 0 {
			continue
		}
		if counts[r.TaskID] > 1 {
			r.State = "unconfirmed"
			r.Message = fmt.Sprintf("多台服务器返回了同一部署任务 %d，请核对各节点的部署历史", r.TaskID)
			conflict = true
		} else if !r.terminal() {
			pending = append(pending, i)
		}
	}
	if conflict {
		return pending, errors.New("部署任务 ID 重复，无法确认所属服务器")
	}
	return pending, nil
}

// Give every outstanding task an observation per round. A busy server must not
// consume the whole deadline before other servers' terminal receipts are read.
func waitDeployments(ctx context.Context, tasks deployment.Tasks, service deployment.Service, results []Deployment, pending []int) error {
	failures := make([]error, len(results))
	for len(pending) > 0 {
		err := runDeploymentTargets(ctx, len(pending), 5, func(j int) {
			i := pending[j]
			r := &results[i]
			task, err := tasks.Get(ctx, r.TaskID)
			if err == nil {
				err = r.observe(task, service)
			}
			if err == nil {
				err = taskError(task)
			}
			if err != nil {
				r.WaitUnconfirmed = !r.terminal()
				failures[i] = fmt.Errorf("部署任务 %d：%w", r.TaskID, err)
			}
		})
		pending = slices.DeleteFunc(pending, func(i int) bool { return failures[i] != nil || results[i].terminal() })
		if len(pending) == 0 {
			break
		}
		if err == nil {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(time.Second):
			}
		}
		if err != nil {
			for _, i := range pending {
				results[i].WaitUnconfirmed = true
				failures[i] = fmt.Errorf("部署任务 %d：%w", results[i].TaskID, err)
			}
			break
		}
	}
	return errors.Join(failures...)
}

// Only a full deployment of the requested service can confirm this operation.
// BAM may omit the service. Keep the previous receipt if a reply describes a different task.
func (r *Deployment) observe(task deployment.Task, service deployment.Service) error {
	if task.Type != deployment.KindFull || task.Service != "" && task.Service != service {
		return fmt.Errorf("BAM 返回的任务 %d 与请求的 %s 完整部署不符", task.ID, service)
	}
	r.TaskID, r.State, r.Message = task.ID, string(task.State), task.Message
	return nil
}

func (r *Deployment) terminal() bool {
	switch deployment.State(r.State) { //nolint:exhaustive // Only terminal states end observation.
	case deployment.StateCompleted, deployment.StateCompletedWithWarnings, deployment.StateFailed, deployment.StateCancelled:
		return true
	default:
		return false
	}
}

func taskError(task deployment.Task) error {
	_, err := task.Outcome()
	return err
}

func submitDeployments(ctx context.Context, client *deployment.Client, service deployment.Service, servers []Target, wait bool, options []bam.WriteOption, record func(Deployment) error) ([]Deployment, error) {
	maxConcurrentDeployments := 1
	if service == deployment.DNS {
		maxConcurrentDeployments = 5
	}
	results := make([]Deployment, len(servers))
	failures := make([]error, len(servers))
	for i, target := range servers {
		results[i] = target.Result("not_started")
	}
	err := runDeploymentTargets(ctx, len(servers), maxConcurrentDeployments, func(i int) {
		if record != nil {
			if err := record(servers[i].Result("write_intent")); err != nil {
				failures[i] = err
				return
			}
		}
		results[i], failures[i] = submitDeployment(ctx, client, service, servers[i], wait, options)
		if record != nil {
			failures[i] = errors.Join(failures[i], record(results[i]))
		}
	})
	return results, errors.Join(err, errors.Join(failures...))
}

// Each server has its own receipt. Start the next as soon as a slot is free.
func runDeploymentTargets(ctx context.Context, count, limit int, run func(int)) error {
	var workers sync.WaitGroup
	work := make(chan int)
	for range min(limit, count) {
		workers.Go(func() {
			for i := range work {
				run(i)
			}
		})
	}
dispatch:
	for i := range count {
		select {
		case <-ctx.Done():
			break dispatch
		case work <- i:
		}
	}
	close(work)
	workers.Wait()
	return ctx.Err()
}

func submitDeployment(ctx context.Context, client *deployment.Client, service deployment.Service, target Target, wait bool, options []bam.WriteOption) (Deployment, error) {
	result := target.Result("not_started")
	if err := ctx.Err(); err != nil {
		return result, err
	}
	task, err := client.ForServer(target.ServerID).Full(ctx, service, options...)
	if err == nil {
		err = result.observe(task, service)
		if err != nil {
			result.Message = err.Error()
		}
	}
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
		task := deployment.Task{ID: result.TaskID, State: deployment.State(result.State), Message: result.Message}
		err := taskError(task)
		if _, unknown := errors.AsType[*deployment.StateError](err); !unknown {
			return err
		}
		if wait {
			return nil
		}
	}
	result.State = "unconfirmed"
	return errors.New("BAM 未返回可确认的部署任务状态")
}
