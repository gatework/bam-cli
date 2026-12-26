package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gatework/bam-cli/internal/workflow"

	"github.com/spf13/cobra"
)

type forwardItem struct {
	task    domainTask
	row     domainTaskResult
	plan    changeResult
	session *session
	parent  *forwardItem
	done    bool
}

func (item *forwardItem) prepare(cmd *cobra.Command, o *options, api *session, p preset) error {
	opts := *o
	opts.apply = false
	opts.task = &item.row
	opts.deferDeployment = true
	p.replace = item.task.Force
	item.session = api
	o.forwardOutput.metadata = api.forward
	if err := p.set(cmd, &opts, api, item.task.Name); err != nil {
		return err
	}
	item.plan, _ = item.row.Result.(changeResult)
	return nil
}

func runForwardGroup(cmd *cobra.Command, o *options, c *commandSession, p preset, tasks []domainTask) error {
	ctx := cmd.Context()
	items := make([]forwardItem, len(tasks))
	var phase dnsBatchPhase
	for i, t := range tasks {
		item := &items[i]
		item.task = t
		item.row = domainTaskResult{Task: i + 1, Action: t.Action, Name: t.Name, CNAMEFrom: t.CNAMEFrom, State: "not_started"}
		name, err := domain(t.Name, false)
		if err == nil {
			item.task.Name = name
			item.row.Name = name
			err = c.run(ctx, func(api *session) error { return item.prepare(cmd, o, api, p) })
		}
		if err != nil {
			if t.CNAMEGroup {
				return fmt.Errorf("CNAME 域名 %s 的变更预检失败：%w", t.Name, err)
			}
			item.done = true
			item.row.State = taskState(nil, err)
			item.row.Error = displayError(err)
		} else if !o.apply {
			item.done = true
			item.row.State = item.plan.State
			item.row.Result = item.plan
		}
	}
	review, blocked := forwardPreview(items)
	if blocked {
		return o.emitBatchResults(cmd, review, nil)
	}
	digest, err := o.reviewBatch(cmd, tasks, review)
	if err != nil {
		return err
	}
	linkForwardParents(items)
	if !o.apply {
		markRebuiltParents(items)
	}
	for wave := forwardWave(items); len(wave) > 0 && ctx.Err() == nil; wave = forwardWave(items) {
		err := c.run(ctx, func(api *session) error { return executeForwardWave(cmd, o, api, p, items, wave) })
		if err != nil {
			for _, i := range wave {
				if !items[i].done {
					items[i].done = true
					items[i].row.Error = displayError(err)
				}
			}
			phase.blocked = true
			break
		}
	}
	rows := make([]domainTaskResult, len(items))
	for i, item := range items {
		rows[i] = item.row
		rows[i].PlanDigest = digest
		if item.row.Error != "" || item.row.State == "not_started" {
			phase.blocked = true
		}
	}
	phase.finish(cmd, o, c, rows, false)
	if err := o.emitBatchResults(cmd, rows, ctx.Err()); err != nil {
		return err
	}
	return o.batchPreviewHint(cmd, rows, digest)
}

func forwardPreview(items []forwardItem) ([]domainTaskResult, bool) {
	rows := make([]domainTaskResult, len(items))
	blocked := false
	for i, item := range items {
		rows[i] = item.row
		if item.row.Error != "" {
			blocked = true
			continue
		}
		rows[i].State = item.plan.State
	}
	return rows, blocked
}

// Link to the closest ancestor in this batch. Unlisted DNS labels can be skipped.
func linkForwardParents(items []forwardItem) {
	byName := make(map[string]*forwardItem, len(items))
	for i := range items {
		byName[items[i].task.Name] = &items[i]
	}
	for i := range items {
		name := items[i].task.Name
		for {
			_, suffix, ok := strings.Cut(name, ".")
			if !ok || !strings.Contains(suffix, ".") {
				break
			}
			if parent := byName[suffix]; parent != nil {
				items[i].parent = parent
				break
			}
			name = suffix
		}
	}
}

// A child must resolve its parent again after the parent's write.
func forwardWave(items []forwardItem) []int {
	var wave []int
	for i := range items {
		item := &items[i]
		if item.done {
			continue
		}
		ready := true
		for parent := item.parent; parent != nil; parent = parent.parent {
			if !parent.done {
				ready = false
				break
			}
		}
		if ready {
			wave = append(wave, i)
		}
	}
	return wave
}

func executeForwardWave(cmd *cobra.Command, o *options, api *session, p preset, items []forwardItem, wave []int) error {
	type job struct {
		index int
		steps []step
	}
	var jobs []job
	for _, i := range wave {
		item := &items[i]
		if err := item.refresh(cmd, o, api, p); err != nil {
			return err
		}
		if item.done {
			continue
		}
		for j := range item.plan.Steps {
			item.plan.Steps[j].State = "not_started"
		}
		for _, steps := range workflow.GroupViews(item.plan.Steps) {
			jobs = append(jobs, job{i, steps})
		}
	}
	if len(jobs) > 0 {
		o.forwardOutput.stage("写入 BAM")
	}
	failures := make([]error, len(jobs))
	err := workflow.RunParallel(cmd.Context(), len(jobs), func(j int) error { failures[j] = workflow.ApplySteps(cmd.Context(), jobs[j].steps, nil); return nil })
	for j, job := range jobs {
		if failures[j] != nil {
			row := &items[job.index].row
			row.Error = strings.TrimSpace(row.Error + "\n" + displayError(failures[j]))
		}
	}
	for _, i := range wave {
		item := &items[i]
		if item.done {
			continue
		}
		item.done = true
		if item.plan.State == "planned" {
			item.plan.State = "complete"
		}
		if item.row.Error != "" || err != nil && !stepsComplete(item.plan.Steps) {
			item.plan.State = workflow.FailureState(item.plan.Steps)
		}
		item.row.Result = item.plan
		item.row.State = item.plan.State
	}
	return err
}

func stepsComplete(steps []step) bool {
	for _, s := range steps {
		if s.State != "complete" {
			return false
		}
	}
	return true
}

func (item *forwardItem) refresh(cmd *cobra.Command, o *options, api *session, p preset) error {
	for parent := item.parent; parent != nil; parent = parent.parent {
		if parent.row.Error != "" {
			item.done = true
			item.row.Error = "父区域变更未完成"
			return nil
		}
	}
	if item.parent != nil || item.session != api {
		prior := item.plan
		if err := item.prepare(cmd, o, api, p); err != nil {
			return err
		}
		if item.parent == nil && item.plan.fingerprint != prior.fingerprint {
			return errPlanChanged
		}
		if item.plan.PlanDigest != "" && item.plan.PlanDigest != prior.PlanDigest {
			return fmt.Errorf("区域 %s 的删除范围已变化，请重新预览", item.task.Name)
		}
	}
	return nil
}

func markRebuiltParents(items []forwardItem) {
	rebuilt := map[string][]int64{}
	for _, parent := range items {
		for _, step := range parent.plan.Steps {
			if step.Action == "delete_zone" {
				rebuilt[parent.task.Name] = append(rebuilt[parent.task.Name], step.ViewID)
			}
		}
	}
	for i := range items {
		item := &items[i]
		if item.row.Error != "" {
			continue
		}
		affected := map[int64]bool{}
		for parent := item.parent; parent != nil; parent = parent.parent {
			for _, id := range rebuilt[parent.task.Name] {
				affected[id] = true
			}
		}
		for _, id := range item.plan.Views {
			if affected[id] {
				item.plan.RecheckViews = append(item.plan.RecheckViews, id)
			}
		}
		if len(item.plan.RecheckViews) == 0 {
			continue
		}
		item.plan.Steps = slices.DeleteFunc(item.plan.Steps, func(s step) bool { return affected[s.ViewID] })
		item.plan.State = "planned"
		item.row.State = "planned"
		item.row.Result = item.plan
	}
}
