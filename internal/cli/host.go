package cli

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/netops/bootstrap"
)

type hostInput struct {
	network, ip string
	next, ptr   bool
	flags       workflow.HostOptions
}

func hostCommands(o *options) *cobra.Command {
	root := &cobra.Command{Use: "host", Short: "分配静态 IPv4 并在指定视图关联 Host 记录"}
	var input hostInput
	add := command("add <域名>", "预检主机上线，显式写入后回读核验", 1, func(cmd *cobra.Command, args []string) error {
		req, err := input.request(cmd, args[0])
		if err != nil {
			return err
		}
		return o.dnsOperation("", func(c *cobra.Command, _ []string, api *session, views selectedViews) error {
			req.Views = views.ids
			return o.runHost(c, api, req, "", input.flags)
		})(cmd, args)
	})
	o.dnsFlags(add, false, true)
	add.Flags().StringVar(&input.network, "network", "", "标准 IPv4 网段 CIDR")
	add.Flags().StringVar(&input.ip, "ip", "", "指定静态 IPv4 地址")
	add.Flags().BoolVar(&input.next, "next", false, "复用唯一已关联的静态地址，否则由 BAM 分配一次")
	add.Flags().BoolVar(&input.ptr, "ptr", false, "仅为新建 Host 启用 PTR")
	add.MarkFlagsMutuallyExclusive("ip", "next")
	add.MarkFlagsOneRequired("ip", "next")
	add.MarkFlagsOneRequired("view", "view-group")
	_ = add.MarkFlagRequired("network")
	var confirmed string
	resume := command("resume <执行 ID>", "回读执行回执并补齐缺失的视图", 1, o.operation(func(cmd *cobra.Command, args []string, api *session) error {
		if args[0] == "" {
			return invalid("请指定执行 ID")
		}
		flags := input.flags
		if cmd.Flags().Changed("confirmed-ip") {
			ip, err := ipv4(confirmed)
			if err != nil {
				return err
			}
			flags.ConfirmedIP = ip
		}
		return o.runHost(cmd, api, workflow.HostRequest{}, args[0], flags)
	}))
	resume.Flags().StringVar(&confirmed, "confirmed-ip", "", "仅在 --next 结果不明时核对已人工确认的静态 IPv4，不会重新分配")
	for _, cmd := range []*cobra.Command{add, resume} {
		cmd.Flags().BoolVar(&input.flags.Apply, "apply", false, "执行变更，默认仅预览")
		cmd.Flags().BoolVar(&input.flags.Deploy, "deploy", false, "核验后逐台完整部署 DNS，可能同时发布其他待部署变更")
		cmd.Flags().BoolVar(&input.flags.Wait, "wait", false, "与 --apply --deploy 一起使用，等待部署结果")
		root.AddCommand(cmd)
	}
	return root
}

func (in hostInput) request(cmd *cobra.Command, name string) (workflow.HostRequest, error) {
	var req workflow.HostRequest
	var err error
	req.Name, err = domain(name, false)
	if err != nil {
		return req, err
	}
	req.Network, err = prefix4(in.network)
	if err != nil {
		return req, err
	}
	if req.Network.Bits() > 30 {
		return req, invalid("网段没有可用主机地址")
	}
	if !in.next {
		req.IP, err = ipv4(in.ip)
		if err != nil {
			return req, err
		}
		if !usableHost(req, req.IP, nil) {
			return req, invalid("地址必须属于网段且不能是网络或广播地址")
		}
	}
	if cmd.Flags().Changed("next") && !in.next {
		return req, invalid("请选择 --ip 或 --next")
	}
	req.PTR = in.ptr
	return req, nil
}

type hostReport struct {
	workflow.HostRun
	Preview bool   `json:"preview"`
	Notice  string `json:"notice,omitempty"`
}

func (o *options) runHost(cmd *cobra.Command, api *session, req workflow.HostRequest, resume string, flags workflow.HostOptions) error {
	if flags.Wait && !(flags.Apply && flags.Deploy) {
		return invalid("--wait 需要 --apply 和 --deploy")
	}
	_, env, err := queryDatabase(cmd)
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	layout := bootstrap.Env{App: "bam", Home: home, Environ: bootstrap.Environ(os.Environ())}
	dir := layout.ToolDir(env)
	if dir == "" {
		return errors.New("无法确定 BAM 执行回执目录")
	}
	origin, err := url.Parse(api.settings.BAM.URL)
	if err != nil {
		return errors.New("BAM 地址无效")
	}
	req.Scope, err = scopeFingerprint([]any{env, strings.ToLower(origin.Scheme + "://" + origin.Host), api.settings.BAM.ConfigurationID})
	if err != nil {
		return err
	}
	run, runErr := workflow.RunHost(cmd.Context(), filepath.Join(dir, "hosts"), req, resume, flags, &hostService{api: api}, deployment.New(api.client))
	if runErr != nil && run.ID == "" {
		return runErr
	}
	report := hostReport{HostRun: run, Preview: !flags.Apply}
	if flags.Deploy {
		report.Notice = "逐台完整部署 DNS，可能同时发布其他待部署变更，无法仅凭本次操作列举其余内容。"
	}
	if o.json || o.capture != nil {
		return errors.Join(runErr, emit(cmd, o, report))
	}
	out := cmd.OutOrStdout()
	if report.Preview {
		fmt.Fprintln(out, "预览，未写入 BAM")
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
	if report.Notice != "" {
		fmt.Fprintln(out, report.Notice)
	}
	for _, d := range run.Deployments {
		fmt.Fprintf(out, "服务器 %d  DNS  任务 %d  %s\n", d.ServerID, d.TaskID, consoleText(d.State))
	}
	if run.Verified {
		fmt.Fprintln(out, "已核验静态地址和全部 Host 关联")
	}
	return runErr
}
