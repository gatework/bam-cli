package cli

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/netops/v2/bootstrap"
	ncli "github.com/gatework/netops/v2/cli"
)

func hostCommands(o *options) *cobra.Command {
	var ptr bool
	root := command("host <域名> <IPv4或网段CIDR>", "分配静态 IPv4 并关联 Host 记录", 2,
		func(cmd *cobra.Command, args []string) error {
			req, err := hostRequest(args[0], args[1], ptr)
			if err != nil {
				return err
			}
			return o.dnsOperation(defaultViewGroup, func(c *cobra.Command, _ []string, api *session, views selectedViews) error {
				if req.IP.IsValid() {
					network, err := api.networkByIP(c.Context(), req.IP)
					if err != nil {
						return fmt.Errorf("无法确定 IPv4 所属的唯一网段：%w", err)
					}
					req.Network, err = prefix4(network.Range)
					if err != nil {
						return err
					}
					if !usableHost(req, req.IP, network.Gateway) {
						return invalid("主机地址不能是网关、网络地址或广播地址")
					}
				}
				req.Views = views.ids
				return o.runHost(c, api, req, "", o.hostOptions())
			})(cmd, args)
		})
	root.Long = "给出 IPv4 时自动查找唯一所属网段。给出网段时优先复用已有静态地址，否则分配一次。\n" +
		"先预检全部视图并在本机保存计划，写入后回读核验。中断后请用 bam host status 查看本地回执，bam host resume 在线核对。"
	o.dnsFlags(root, false, true)
	root.Flags().BoolVar(&ptr, "ptr", false, "仅为新建 Host 启用 PTR")
	root.Example = helpExamples(
		helpExample{"bam host app.example.com 192.0.2.2", "预览指定地址的关联"},
		helpExample{"bam host app.example.com 192.0.2.0/24", "预览从网段选择地址"},
		helpExample{"bam host app.example.com 192.0.2.2 --apply --deploy", "保存、核验并部署 DNS"},
	)
	var confirmed string
	resume := command("resume <执行ID>", "回读中断任务，按回执补齐缺失的视图", 1, func(cmd *cobra.Command, args []string) error {
		if args[0] == "" {
			return invalid("请指定执行 ID")
		}
		flags := o.hostOptions()
		if cmd.Flags().Changed("confirmed-ip") {
			ip, err := ipv4(confirmed)
			if err != nil {
				return ncli.WithIssue(err, "confirmed-ip", "invalid_value")
			}
			flags.ConfirmedIP = ip
		}
		return o.operation(func(cmd *cobra.Command, args []string, api *session) error {
			return o.runHost(cmd, api, workflow.HostRequest{}, args[0], flags)
		})(cmd, args)
	})
	resume.Flags().StringVar(&confirmed, "confirmed-ip", "", "分配结果不明时核对人工确认的静态 IPv4，不会重新分配")
	for _, cmd := range []*cobra.Command{root, resume} {
		cmd.Flags().BoolVar(&o.apply, "apply", false, "保存并核验，默认仅预览")
		cmd.Flags().BoolVar(&o.deploy, "deploy", false, "核验后完整部署 DNS，单独使用只预览部署目标")
		cmd.Flags().BoolVar(&o.wait, "wait", false, "与 --apply --deploy 一起使用，等待部署结果")
	}
	status := command("status <执行ID>", "离线核对本地 Host 回执、各视图与部署进度", 1, o.hostStatus)
	ncli.SetCommandScope(status, "offline_read", "sensitive")
	root.AddCommand(resume, status)
	return root
}

func (o *options) hostOptions() workflow.HostOptions {
	return workflow.HostOptions{Apply: o.apply, Deploy: o.deploy, Wait: o.wait}
}

func hostRequest(name, address string, ptr bool) (workflow.HostRequest, error) {
	req := workflow.HostRequest{PTR: ptr}
	var err error
	req.Name, err = domain(name, false)
	if err != nil {
		return req, ncli.WithIssue(err, "domain", "invalid_value")
	}
	if strings.Contains(address, "/") {
		req.Network, err = prefix4(address)
		if err == nil && req.Network.Bits() > 30 {
			err = invalid("网段没有可用主机地址")
		}
	} else {
		req.IP, err = ipv4(address)
	}
	if err != nil {
		return req, ncli.WithIssue(err, "address", "invalid_value")
	}
	return req, nil
}

type hostReport struct {
	workflow.HostRun
	Preview bool   `json:"preview"`
	Notice  string `json:"notice,omitempty"`
}

func (o *options) runHost(cmd *cobra.Command, api *session, req workflow.HostRequest, resume string, flags workflow.HostOptions) error {
	_, env, err := o.queryDatabase(cmd)
	if err != nil {
		return err
	}
	dir, scope, err := hostLedger(api.settings, env)
	if err != nil {
		return err
	}
	req.Scope = scope
	run, runErr := workflow.RunHost(cmd.Context(), dir, req, resume, flags, &hostService{api: api}, deployment.New(api.client))
	if runErr != nil && run.ID == "" {
		return runErr
	}
	report := hostReport{HostRun: run, Preview: !flags.Apply}
	if flags.Deploy && len(run.Deployments) > 0 {
		report.Notice = "逐台完整部署 DNS，可能同时发布其他待部署变更，无法仅凭本次操作列举其余内容。"
	}
	if o.json {
		return errors.Join(runErr, emit(cmd, o, report))
	}
	out := cmd.OutOrStdout()
	if report.Preview {
		fmt.Fprintf(out, "环境  %s · %s · 配置 %d\n", env, consoleText(api.settings.BAM.URL), api.settings.BAM.ConfigurationID)
		fmt.Fprintln(out, "预览，未写入 BAM")
	}
	if run.PlanDigest != "" {
		fmt.Fprintln(out, "计划摘要", run.PlanDigest)
	}
	if run.ID != "" {
		fmt.Fprintln(out, "执行 ID", run.ID)
	}
	fmt.Fprintln(out, run.Request.Name, run.Request.Network, "网络 ID", run.NetworkID, "地址分配", run.Allocation.State)
	if run.Address.IP.IsValid() {
		fmt.Fprintln(out, "IPv4", run.Address.IP, "ID", run.Address.ID)
	}
	for _, v := range run.Records {
		fmt.Fprintf(out, "视图 %d  区域 %d  Host %d  %s  PTR %t  %s\n", v.ViewID, v.ZoneID, v.RecordID, v.Action, v.PTR, v.Write.State)
	}
	if report.Notice != "" && !report.Preview {
		fmt.Fprintln(out, report.Notice)
	}
	for _, d := range run.Deployments {
		fmt.Fprintf(out, "服务器 %d  DNS  任务 %d  %s\n", d.ServerID, d.TaskID, consoleText(d.State))
	}
	if run.Verified {
		fmt.Fprintln(out, "已核验静态地址和全部 Host 关联")
		if run.ID == "" {
			fmt.Fprintln(out, "配置已一致，未写入或部署。补交部署请用原执行 ID 恢复，或运行 bam deploy dns 预览。")
			return nil
		}
	}
	if report.Preview && runErr == nil {
		return o.previewHint(cmd, "")
	}
	return runErr
}

func hostLedger(settings config.Settings, env string) (string, string, error) {
	home, _ := os.UserHomeDir()
	layout := bootstrap.Env{App: "bam", Home: home, Environ: bootstrap.Environ(os.Environ())}
	dir, err := changeDirectory(layout, env, true)
	if err != nil {
		return "", "", err
	}
	origin, err := url.Parse(settings.BAM.URL)
	if err != nil {
		return "", "", errors.New("BAM 地址无效")
	}
	scope, err := scopeFingerprint([]any{env, strings.ToLower(origin.Scheme + "://" + origin.Host), settings.BAM.ConfigurationID})
	if err != nil {
		return "", "", err
	}

	return dir, scope, nil
}

func (o *options) hostStatus(cmd *cobra.Command, args []string) error {
	if !executionReference.MatchString(args[0]) {
		return ncli.WithIssue(invalid("需要 32 位小写十六进制执行 ID"), "execution_id", "invalid_value")
	}
	settings, _, err := load(cmd, o)
	if err != nil {
		return err
	}
	dir, scope, err := hostLedger(settings, o.environment.name)
	if err != nil {
		return err
	}
	status, err := workflow.ReadHostStatus(cmd.Context(), dir, args[0], scope)
	if err != nil {
		return err
	}
	if o.json {
		return emit(cmd, o, status)
	}
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "本地回执 %s · 未连接 BAM\n", status.ID)
	switch status.ReviewState {
	case "review_resume":
		fmt.Fprintf(out, "关联尚未全部核验。获授权后在线预检 bam host resume %s\n", status.ID)
	case "review_deployments":
		fmt.Fprintln(out, "关联已核验。请逐台核对部署任务或告警，勿重复提交。")
	default:
		fmt.Fprintln(out, "关联已核验。本次记录中无待复核部署。")
	}
	fmt.Fprintln(out, "计划摘要", status.PlanDigest)
	fmt.Fprintln(out, "地址分配", status.Allocation.State, status.Address.IP)
	for _, v := range status.Records {
		fmt.Fprintf(out, "视图 %d  区域 %d  Host %d  %s\n", v.ViewID, v.ZoneID, v.RecordID, v.Write.State)
	}
	for _, d := range status.Deployments {
		fmt.Fprintf(out, "服务器 %d  DNS  任务 %d  %s\n", d.ServerID, d.TaskID, d.State)
	}
	return nil
}
