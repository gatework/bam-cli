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
	var wait, dryRun bool
	run := func(cmd *cobra.Command, args []string) error {
		request, err := parseDeployRequest(cmd, args[0], network, ids)
		if err != nil {
			return err
		}
		return o.operation(func(cmd *cobra.Command, _ []string, api *session) error {
			targets, err := request.targets(cmd.Context(), api)
			if err != nil {
				return err
			}
			if dryRun {
				rows := make([]deploymentResult, len(targets))
				for i, target := range targets {
					rows[i] = target.Result("planned")
				}
				return emit(cmd, o, rows)
			}
			rows, err := api.deploy(cmd.Context(), request.service, targets, wait, nil)
			return deploymentOutcome(emit(cmd, o, rows), err, o.json)
		})(cmd, args)
	}
	root := &cobra.Command{Use: "deploy [dns|dhcp]", Short: "查询部署任务，或手动补交部署"}
	root.Args = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return nil
		}
		return argsCount(1)(cmd, args)
	}
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return cmd.Help()
		}
		return run(cmd, args)
	}
	submit := command("submit <dns|dhcp>", "为每台选定服务器提交完整服务部署", 1, run)
	root.Example = helpExamples(
		helpExample{"bam deploy dhcp --network 192.0.2.0/24 --dry-run", "核对负责该网段的部署节点"},
		helpExample{"bam deploy dhcp --server-id 42 --wait", "在指定设备部署完整 DHCPv4 服务"},
		helpExample{"bam deploy status 42", "查询部署状态"},
		helpExample{"bam deploy wait 42", "等待部署结束"},
	)
	for _, route := range []*cobra.Command{root, submit} {
		route.Flags().Int64SliceVar(&ids, "server-id", nil, "指定部署服务器 ID，可用 bam bdds 查看，可多次传入")
		route.Flags().StringVar(&network, "network", "", "按 IPv4 网段选择设备，部署该设备的完整 DHCPv4 服务")
		route.Flags().BoolVar(&dryRun, "dry-run", false, "预览将部署的服务器")
		route.Flags().BoolVar(&wait, "wait", false, "等待部署任务结束")
		route.MarkFlagsMutuallyExclusive("server-id", "network")
	}
	root.AddCommand(submit)
	root.AddCommand(taskCommand(o, "status"), taskCommand(o, "wait"))
	return root
}

func taskCommand(o *options, action string) *cobra.Command {
	return command(action+" <task-id>", "按任务 ID 查看或等待部署", 1, o.operation(func(cmd *cobra.Command, args []string, api *session) error {
		id, err := idArg(args[0])
		if err != nil {
			return err
		}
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
}
