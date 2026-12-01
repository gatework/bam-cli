package cli

import (
	"context"
	"errors"
	"iter"
	"slices"

	"github.com/gatework/bam-cli/internal/workflow"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
)

type step = workflow.Step

type changeResult struct {
	RecheckViews      []int64 `json:"recheck_views,omitempty"`
	Views             []int64 `json:"view_ids,omitempty"`
	dnsRecord         *dnsRecordSummary
	preview           changePreview
	Binding           *addressLookup     `json:"binding,omitempty"`
	State             string             `json:"state"`
	Steps             []step             `json:"steps"`
	Targets           []deploymentTarget `json:"deployment_targets,omitempty"`
	DeploymentGroup   int                `json:"deployment_group,omitempty"`
	DeploymentBlocked bool               `json:"deployment_blocked,omitempty"`
	Servers           []int64            `json:"deployment_servers,omitempty"`
	Deployments       []deploymentResult `json:"deployments,omitempty"`
}

func isFixedBinding(steps []step) bool {
	return len(steps) == 1 && steps[0].Action == "fix_reservation"
}

func (o *options) writeFlags(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.BoolVar(&o.dryRun, "dry-run", false, "预览变更和部署目标，跳过实际执行")
	flags.BoolVar(&o.deploy, "deploy", false, "显式提交部署（配置已一致时也提交）")
	_ = flags.MarkHidden("deploy")
	flags.BoolVar(&o.noDeploy, "no-deploy", false, "仅写入 BAM，跳过自动部署")
	flags.BoolVar(&o.wait, "wait", false, "等待部署任务结束")
	flags.StringVar(&o.comment, "comment", "", "BAM 变更备注")
	cmd.MarkFlagsMutuallyExclusive("deploy", "no-deploy")
	cmd.MarkFlagsMutuallyExclusive("wait", "no-deploy")
}

func (o *options) writeOptions() []bam.WriteOption {
	if o.comment == "" {
		return nil
	}
	return []bam.WriteOption{bam.WithChangeControlComment(o.comment)}
}

func (o *options) applyDNS(cmd *cobra.Command, api *session, steps ...step) error {
	return o.applyChange(cmd, api, deployment.DNS, api.dnsDeploymentTargets, steps)
}

func (o *options) applyDHCP(cmd *cobra.Command, api *session, scope dhcpScope, steps ...step) error {
	return o.applyChange(cmd, api, deployment.DHCPv4, func(ctx context.Context) ([]deploymentTarget, error) {
		return api.dhcpDeploymentTargets(ctx, scope)
	}, steps)
}

func (o *options) applyChange(cmd *cobra.Command, api *session, service deployment.Service,
	targets func(context.Context) ([]deploymentTarget, error), steps []step,
) error {
	ctx := cmd.Context()
	result := changeResult{State: "unchanged", Steps: steps, dnsRecord: o.dnsRecord, Views: o.dnsViews, preview: o.preview}
	deploy := !o.noDeploy
	if o.wait && !deploy {
		return invalid("--wait 不能与 --no-deploy 同时使用")
	}
	if len(steps) == 0 && !o.deploy {
		return emit(cmd, o, result)
	}
	if deploy {
		servers, err := targets(ctx)
		if err != nil {
			return err
		}
		result.Targets = servers
		for _, target := range servers {
			result.Servers = append(result.Servers, target.ServerID)
		}
	}
	return o.executeChange(cmd, api, service, result)
}

func (o *options) executeChange(cmd *cobra.Command, api *session, service deployment.Service, result changeResult) error {
	steps := result.Steps
	ctx := cmd.Context()
	if len(steps) == 0 && !o.deploy {
		return emit(cmd, o, result)
	}
	if o.dryRun {
		for i := range steps {
			steps[i].State = "planned"
		}
		result.State = "planned"
		return emit(cmd, o, result)
	}
	result.State = "complete"
	fixedBinding := isFixedBinding(steps)
	for i := range steps {
		steps[i].State = "not_started"
	}
	var err error
	if o.parallelViews {
		if o.forwardOutput != nil {
			o.forwardOutput.stage("写入 BAM")
		}
		groups := workflow.GroupViews(steps)
		err = workflow.RunParallel(ctx, len(groups), func(i int) error { return workflow.ApplySteps(ctx, groups[i], nil) })
	} else {
		err = workflow.ApplySteps(ctx, steps, func(s step) {
			if !fixedBinding && o.dnsRecord == nil {
				o.progress(cmd, "正在%s%s", actionLabel(s.Action), stepScope(s))
			}
		})
	}
	if err != nil {
		result.State = workflow.FailureState(steps)
		return errors.Join(emit(cmd, o, result), err)
	}
	if !o.noDeploy && !o.deferDeployment {
		return o.finishDeployment(cmd, api, service, result, fixedBinding)
	}
	return emit(cmd, o, result)
}

func (o *options) finishDeployment(cmd *cobra.Command, api *session, service deployment.Service, result changeResult, fixedBinding bool) error {
	if o.forwardOutput != nil {
		o.forwardOutput.stage("提交 DNS 部署")
	} else if !fixedBinding && o.dnsRecord == nil || o.wait {
		o.progress(cmd, "正在提交 %s 部署", service)
	}
	var err error
	result.Deployments, err = api.deploy(cmd.Context(), service, result.Targets, o.wait, o.writeOptions())
	if err != nil {
		result.State = "partial"
	} else if !o.wait {
		result.State = "submitted"
	}
	return deploymentOutcome(emit(cmd, o, result), err, o.json)
}

func collect[T any](seq iter.Seq2[T, error]) ([]T, error) {
	data := []T{}
	for item, err := range seq {
		if err != nil {
			return nil, err
		}
		data = append(data, item)
	}
	return data, nil
}

func identify[T any](items []T, predicate func(T) bool) (T, error) {
	var value T
	count := 0
	for _, item := range items {
		if predicate(item) {
			value = item
			count++
		}
	}
	switch count {
	case 1:
		return value, nil
	case 0:
		return value, bam.ErrNotFound
	default:
		return value, bam.ErrAmbiguous
	}
}

func deleteStep(action string, id int64, run func(context.Context) error) step {
	return step{Action: action, ObjectID: id, Apply: func(ctx context.Context) (any, error) { return nil, run(ctx) }}
}

func optionsWith(o *options, extras ...bam.WriteOption) []bam.WriteOption {
	return slices.Concat(o.writeOptions(), extras)
}
