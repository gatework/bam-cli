package cli

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/bam/deployment"
	ncli "github.com/gatework/netops/v2/cli"
)

type deployRequest struct {
	service deployment.Service
	servers []int64
	network netip.Prefix
}

func parseDeployRequest(cmd *cobra.Command, service, network string, ids []int64) (deployRequest, error) {
	request := deployRequest{servers: ids}
	switch service {
	case "dns":
		request.service = deployment.DNS
	case "dhcp":
		request.service = deployment.DHCPv4
	default:
		return request, invalid("请选择部署服务 dns 或 dhcp，或使用 status / wait 查询任务")
	}
	if cmd.Flags().Changed("network") {
		if request.service != deployment.DHCPv4 {
			return request, invalid("--network 仅适用于 DHCP 部署")
		}
		prefix, err := prefix4(network)
		if err != nil {
			return request, err
		}
		request.network = prefix
	}
	if cmd.Flags().Changed("server-id") && (len(ids) == 0 || slices.ContainsFunc(ids, func(id int64) bool { return id <= 0 })) {
		return request, invalid("--server-id 需要正整数设备 ID")
	}
	if request.service == deployment.DHCPv4 && !request.network.IsValid() && len(ids) == 0 {
		return request, invalid("DHCP 部署需要 --network <网段CIDR> 或 --server-id <设备ID>")
	}
	return request, nil
}

func (r deployRequest) targets(ctx context.Context, api *session) ([]deploymentTarget, error) {
	if len(r.servers) > 0 {
		return api.deploymentTargets(ctx, r.servers, nil)
	}
	if r.service == deployment.DNS {
		return api.dnsDeploymentTargets(ctx)
	}
	network, err := api.networkByCIDR(ctx, r.network)
	if err != nil {
		return nil, dhcpTargetError{cidr: r.network.String(), err: err}
	}
	return api.dhcpDeploymentTargets(ctx, networkScope(network))
}

func deployCommands(o *options) *cobra.Command {
	var ids []int64
	var network string
	root := &cobra.Command{
		Use: "deploy <dns|dhcp>", Short: "部署完整服务，或查询和等待部署任务",
		Long: "默认只列出目标服务器。加 --apply 后按服务器部署完整服务，可能同时发布其他待部署变更。",
	}
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			flags := cmd.Flags()
			if o.json || flags.Changed("apply") || flags.Changed("wait") || flags.Changed("network") || flags.Changed("server-id") {
				return ncli.WithIssue(invalid("请指定部署服务，例如 bam deploy dns 或 bam deploy dhcp --network <网段CIDR>"), "service", "required")
			}
			return cmd.Help()
		}
		if len(args) != 1 {
			return invalid("请指定 dns 或 dhcp，查询任务请用 bam deploy status <任务ID>")
		}
		request, err := parseDeployRequest(cmd, args[0], network, ids)
		if err != nil {
			return err
		}
		return o.operation(func(cmd *cobra.Command, _ []string, api *session) error {
			return o.runDeployment(cmd, api, request)
		})(cmd, args)
	}
	root.ValidArgsFunction = func(_ *cobra.Command, args []string, _ string) ([]cobra.Completion, cobra.ShellCompDirective) {
		if len(args) != 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return []cobra.Completion{"dns", "dhcp"}, cobra.ShellCompDirectiveNoFileComp
	}
	root.Example = helpExamples(
		helpExample{"bam deploy dns", "预览 DNS 部署目标"},
		helpExample{"bam deploy dhcp --network 192.0.2.0/24", "核对网段所属服务器"},
		helpExample{"bam deploy dhcp --server-id 42 --apply --wait", "部署 DHCPv4 并等待结果"},
		helpExample{"bam deploy status 42", "查询部署状态"},
		helpExample{"bam deploy wait 42", "等待部署结束"},
	)
	flags := root.Flags()
	flags.Int64SliceVar(&ids, "server-id", nil, "指定服务器 ID，可重复使用。运行 bam bdds 查看设备")
	flags.StringVar(&network, "network", "", "按 IPv4 网段选择 DHCP 服务器")
	flags.BoolVar(&o.apply, "apply", false, "提交完整服务部署，默认仅预览")
	flags.BoolVar(&o.wait, "wait", false, "提交后等待部署结束，需要 --apply")
	root.MarkFlagsMutuallyExclusive("server-id", "network")
	root.AddCommand(taskCommand(o, "status"), taskCommand(o, "wait"))
	return root
}

func (o *options) runDeployment(cmd *cobra.Command, api *session, request deployRequest) error {
	targets, err := request.targets(cmd.Context(), api)
	if err != nil {
		return err
	}
	if !o.apply {
		if !o.json {
			fmt.Fprintf(cmd.OutOrStdout(), "环境  %s · %s · 配置 %d\n", api.settings.Environment, consoleText(api.settings.BAM.URL), api.settings.BAM.ConfigurationID)
		}
		rows := make([]deploymentResult, len(targets))
		for i, target := range targets {
			rows[i] = target.Result("planned")
		}
		if err := emit(cmd, o, rows); err != nil || o.json {
			return err
		}
		_, err := fmt.Fprintln(cmd.OutOrStdout(), "尚未部署。确认后加 --apply 提交完整服务部署，可能同时发布其他待部署变更。")
		return err
	}
	rows, err := api.deploy(cmd.Context(), request.service, targets, o.wait, nil)
	return deploymentOutcome(emit(cmd, o, rows), err, o.json)
}

func taskCommand(o *options, action string) *cobra.Command {
	description := "按任务 ID 查询部署状态"
	if action == "wait" {
		description = "按任务 ID 等待部署完成"
	}
	var id int64
	cmd := command(action+" <任务ID>", description, 1, o.operation(func(cmd *cobra.Command, args []string, api *session) error {
		tasks := deployment.New(api.client).Tasks()
		if action == "status" {
			task, err := tasks.Get(cmd.Context(), id)
			if err != nil {
				return err
			}
			return emit(cmd, o, task)
		}
		task, err := tasks.Wait(cmd.Context(), id, deployment.WaitOptions{Timeout: 5 * time.Minute})
		if task.ID == 0 {
			return fmt.Errorf("部署任务 %d 尚未取得状态：%w", id, err)
		}
		return errors.Join(emit(cmd, o, task), err)
	}))
	cmd.PreRunE = func(_ *cobra.Command, args []string) error {
		var err error
		id, err = idArg(args[0])
		return err
	}
	return cmd
}
