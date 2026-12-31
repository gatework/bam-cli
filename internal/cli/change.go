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
	ExecutionID       string `json:"execution_id,omitempty"`
	journal           *viewJournal
	Environment       string `json:"environment,omitempty"`
	Configuration     int64  `json:"configuration_id,omitempty"`
	Server            string `json:"server,omitempty"`
	PlanDigest        string `json:"plan_digest,omitempty"`
	fingerprint       string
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
	flags.BoolVar(&o.apply, "apply", false, "保存到 BAM，省略时仅预览")
	flags.BoolVar(&o.deploy, "deploy", false, "同时部署完整服务，单独使用只预览目标")
	flags.BoolVar(&o.wait, "wait", false, "等待部署完成，需要 --apply --deploy")
	flags.StringVar(&o.confirm, "confirm", "", "确认破坏性变更的预览摘要")
	flags.StringVar(&o.comment, "comment", "", "BAM 变更备注")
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
	result := changeResult{Environment: api.settings.Environment, Server: api.settings.BAM.URL, Configuration: api.settings.BAM.ConfigurationID, State: "unchanged", Steps: steps, dnsRecord: o.dnsRecord, Views: o.dnsViews, preview: o.preview}
	if len(steps) > 0 && o.deploy {
		servers, err := targets(ctx)
		if err != nil {
			return err
		}
		result.Targets = servers
		for _, target := range servers {
			result.Servers = append(result.Servers, target.ServerID)
		}
	}
	if err := o.review(cmd, api, &result); err != nil {
		return err
	}
	return o.executeChange(cmd, api, service, result)
}

func (o *options) executeChange(cmd *cobra.Command, api *session, service deployment.Service, result changeResult) error {
	steps := result.Steps
	ctx := cmd.Context()
	if len(steps) == 0 {
		return emit(cmd, o, result)
	}
	if !o.apply {
		for i := range steps {
			steps[i].State = "planned"
		}
		result.State = "planned"
		if err := emit(cmd, o, result); err != nil {
			return err
		}
		return o.previewHint(cmd, result.PlanDigest)
	}
	result.State = "complete"
	fixedBinding := isFixedBinding(steps)
	for i := range steps {
		steps[i].State = "not_started"
	}
	var journal *viewJournal
	var err error
	if len(result.Views) > 1 {
		journal, err = startViews(ctx, &result)
		if err != nil {
			return err
		}
		o.progress(cmd, "多视图回执  bam receipt %s", result.ExecutionID)
	}
	if o.parallelViews {
		if o.forwardOutput != nil {
			o.forwardOutput.stage("写入 BAM")
		}
		groups := workflow.GroupViews(steps)
		err = workflow.RunParallel(ctx, len(groups), func(i int) error { return journal.apply(ctx, groups[i], nil) })
	} else {
		err = journal.apply(ctx, steps, func(s step) {
			if !fixedBinding && o.dnsRecord == nil {
				o.progress(cmd, "正在%s%s", actionLabel(s.Action), stepScope(s))
			}
		})
	}
	if err != nil {
		result.State = workflow.FailureState(steps)
		return errors.Join(emit(cmd, o, result), err)
	}
	if o.deploy && !o.deferDeployment {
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
	if result.journal == nil {
		result.Deployments, err = api.deploy(cmd.Context(), service, result.Targets, o.wait, o.writeOptions())
	} else {
		result.Deployments, err = api.deployViews(cmd.Context(), result.Targets, o.wait, o, []*viewJournal{result.journal})
	}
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

func deleteStep(action string, id int64, before any, run func(context.Context) error) step {
	return step{Action: action, ObjectID: id, Before: before, Apply: func(ctx context.Context) (any, error) { return nil, run(ctx) }}
}

func optionsWith(o *options, extras ...bam.WriteOption) []bam.WriteOption {
	return slices.Concat(o.writeOptions(), extras)
}
