package workflow

import (
	"context"
	"errors"
	"time"

	"github.com/gatework/bam/deployment"
)

func (r HostRun) unresolvedDeployment() bool {
	for _, d := range r.Deployments {
		if d.TaskID > 0 {
			continue
		}
		if d.TaskID < 0 || d.WorkflowID != 0 {
			return true
		}
		switch d.State {
		case "planned", "not_started", "rejected":
			// No submission was sent, or BAM explicitly rejected it.
		default:
			return true
		}
	}
	return false
}

func (e *hostExecution) resolveTargets(ctx context.Context) error {
	targets, err := e.api.Targets(ctx, e.run)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return errors.New("bam: no authoritative DNS servers")
	}
	if len(e.run.Deployments) == 0 {
		for _, id := range targets {
			e.run.Deployments = append(e.run.Deployments, Deployment{ServerID: id, State: "planned"})
		}
		return nil
	}
	if len(targets) != len(e.run.Deployments) {
		return errors.New("bam: deployment targets changed")
	}
	for i, id := range targets {
		if id != e.run.Deployments[i].ServerID {
			return errors.New("bam: deployment target changed")
		}
	}
	return nil
}

func (e *hostExecution) deploy(ctx context.Context) error {
	results := e.run.Deployments
	if _, err := deploymentTasks(results); err != nil {
		return err
	}
	if e.run.unresolvedDeployment() {
		return errors.New("bam: deployment outcome unknown, refusing to resubmit")
	}
	for i := range results {
		if results[i].TaskID > 0 {
			task := deployment.Task{ID: results[i].TaskID, State: deployment.State(results[i].State)}
			if err := taskError(task); err != nil {
				if _, unknown := errors.AsType[*deployment.StateError](err); !unknown || !e.options.Wait {
					return err
				}
				// An unconfirmed earlier submission cannot authorize another dispatch.
				if err := waitDeploymentsOnce(ctx, e.tasks, results, i); err != nil {
					return errors.Join(err, e.persistDeployments(ctx))
				}
				if err := e.persistDeployments(ctx); err != nil {
					return err
				}
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		results[i].State = "write_intent"
		if err := e.save(ctx, e.run); err != nil {
			return err
		}
		target := Target{ServerID: results[i].ServerID}
		result, err := submitDeployment(ctx, e.tasks, deployment.DNS, target, e.options.Wait, nil)
		results[i] = result
		_, duplicate := deploymentTasks(results)
		if err = errors.Join(err, duplicate, e.persistDeployments(ctx)); err != nil {
			return err
		}
	}
	pending, err := deploymentTasks(results)
	if err != nil || !e.options.Wait {
		return err
	}
	deadline, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	err = waitDeployments(deadline, e.tasks.Tasks(), deployment.DNS, results, pending)
	return errors.Join(err, e.persistDeployments(ctx))
}

func waitDeploymentsOnce(ctx context.Context, tasks *deployment.Client, results []Deployment, i int) error {
	deadline, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return waitDeployments(deadline, tasks.Tasks(), deployment.DNS, results, []int{i})
}

func (e *hostExecution) persistDeployments(ctx context.Context) error {
	for i := range e.run.Deployments {
		d := &e.run.Deployments[i]
		d.Message = ""
		if d.terminal() {
			d.WaitUnconfirmed = false
		}
	}
	return e.save(ctx, e.run)
}
