package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/dns"
	"github.com/gatework/bam/ipam"
	ncli "github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/patrol"
	"github.com/gatework/netops/v2/secret"
	"github.com/gatework/netops/v2/term"
)

type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

func invalid(message string) error { return usageError{errors.New(message)} }

type options struct {
	environment                      commandEnvironment
	parallelViews                    bool
	scope                            dnsScope
	preview                          changePreview
	forwardOutput                    *forwardOutput
	poolOutput                       *poolOutput
	dnsViews                         []int64
	dnsRecord                        *dnsRecordSummary
	path, format                     string
	deferDeployment                  bool
	json, quiet, apply, deploy, wait bool
	offline, noInput                 bool
	timeout                          time.Duration
	cancel                           context.CancelFunc
	confirm                          string
	comment                          string
	task                             *domainTaskResult
	expectedPlan                     string
	observation                      *queryObservation
	public                           bool
	batchPassword                    *secret.Secret
	detail, clientMatches            bool
}

type commandFunc func(*cobra.Command, []string) error

// Run executes one command and returns its process status.
func Run(ctx context.Context, args []string, out, stderr io.Writer) int {
	return runWithInput(ctx, args, out, stderr, nil, false)
}

func runWithInput(ctx context.Context, args []string, out, stderr io.Writer, in io.Reader, public bool) (exitCode int) {
	opts := options{public: public}
	root := newRoot(&opts) //nolint:contextcheck // Cobra delivers the context to deferred handlers via ExecuteContext.
	root.SetArgs(args)
	if in != nil {
		root.SetIn(in)
	}
	stdout := ncli.CheckedWriter(out)
	output := term.NewCommandOutput(stdout)
	defer output.Finish(&exitCode)
	root.SetOut(output)
	root.SetErr(stderr)
	cmd, err := executeCLI(ctx, root)
	if opts.cancel != nil {
		defer opts.cancel()
	}
	ncli.ConfigureFailure(output, cmd, args, err)
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		fmt.Fprintln(stderr, "bam：操作已取消")
		return term.ExitInterrupted
	}
	if writeErr := stdout.Err(); writeErr != nil {
		fmt.Fprintln(stderr, "bam：写入标准输出失败：", writeErr)
		return term.ExitError
	}
	if code, ok := patrol.ExitCode(err); ok {
		return code
	}
	if err != nil {
		code := term.ExitError
		if _, ok := errors.AsType[usageError](err); ok || errors.Is(err, ncli.ErrUsage) {
			code = term.ExitUsage
		}
		message := output.Diagnostic(code, displayError(err))
		if message != "" {
			_, _ = fmt.Fprintln(stderr, "bam：", message)
		}
		return code
	}
	return term.ExitOK
}

func (o *options) selectOutput(cmd *cobra.Command) error {
	if !cmd.Flags().Changed("format") {
		return nil
	}
	if cmd.Flags().Changed("json") && o.json != (o.format == "json") {
		return ncli.WithIssue(invalid("--format 与 --json 冲突"), "format", "conflict")
	}
	switch o.format {
	case "json":
		return cmd.Flags().Set("json", "true")
	case "text":
		return nil
	default:
		return invalid(fmt.Sprintf("不支持的输出格式 %q", o.format))
	}
}

func newRoot(opts *options) *cobra.Command {
	root := &cobra.Command{
		Use: "bam", Short: "管理 BlueCat 的 DNS、DHCP 和 IP 地址",
		SilenceUsage: true, SilenceErrors: true,
	}
	// Cobra's built-in version shortcut bypasses output selection and writes text.
	version := root.Flags().BoolP("version", "v", false, "显示版本")
	root.Args = argsCount(0)
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if !*version {
			return groupHelp(cmd, args)
		}
		if opts.json {
			ncli.SetResultSchema(cmd, "bam.version.v1")
			return ncli.WriteCommandResult(cmd, map[string]string{"version": ncli.Version()}, nil)
		}
		return term.Printf(cmd.OutOrStdout(), "bam 版本 %s\n", ncli.Version())
	}
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		if err := opts.selectOutput(cmd); err != nil {
			return err
		}
		if (cmd.Name() == "patrol" || cmd.Name() == "review") && cmd.Flags().Changed("config") {
			return invalid("巡检使用环境配置，请用 --environment 选择环境")
		}
		if err := opts.validateMode(cmd); err != nil {
			return err
		}
		if err := cmd.ValidateRequiredFlags(); err != nil {
			return usageError{err}
		}
		if err := cmd.ValidateFlagGroups(); err != nil {
			return usageError{err}
		}
		flags := cmd.Flags()
		return opts.scope.validate(flags.Changed("view"), flags.Changed("view-group"))
	}
	root.SetFlagErrorFunc(commandFlagError)
	flags := root.PersistentFlags()
	flags.BoolVar(&opts.noInput, "no-input", false, "不读取交互输入")
	flags.DurationVar(&opts.timeout, "timeout", 0, "整条命令的超时，例如 30s 或 2m")
	flags.String("environment", "", "设备数据所属环境")
	flags.StringVar(&opts.path, "config", "", "指定配置文件")
	flags.BoolVar(&opts.json, "json", false, "输出单个 JSON 结果，供脚本解析")
	flags.StringVar(&opts.format, "format", "", "输出格式（text、json）")
	flags.BoolVar(&opts.quiet, "quiet", false, "隐藏执行进度和交互提示")
	forward := forwardCommand(opts)
	forward.AddCommand(presetGetCommand(opts, true))
	root.AddCommand(
		dnsCommands(opts), ipCommand(opts), ipAssignCommand(opts), hostCommands(opts), poolCommand(opts),
		forward, flushCommand(opts), bddsCommand(opts), deployCommands(opts),
		ipamCommands(opts), dhcpCommands(opts), batchCommand(opts), receiptCommand(opts),
		reviewedChangeCommand(opts), configCommands(opts), patrol.Command("bam", ReadPatrol), patrol.ReviewCommand("bam", ReadPatrol),
	)
	root.AddGroup(
		&cobra.Group{ID: "daily", Title: "常用操作"},
		&cobra.Group{ID: "tools", Title: "更多功能"},
	)
	for _, cmd := range root.Commands() {
		switch cmd.Name() {
		case "patrol", "review", "dns", "ip", "ip-assign", "host", "dhcp-pool", "dns-forward", "dns-flush", "bdds", "deploy":
			cmd.GroupID = "daily"
		default:
			cmd.GroupID = "tools"
		}
	}
	root.Example = helpExamples(
		helpExample{"bam patrol", "离线核对关注清单及 DNS 记录变化"},
		helpExample{"bam dns app.example.com", "查询域名"},
		helpExample{"bam dns app.example.com 192.0.2.2", "预览 A 记录"},
		helpExample{"bam dns www.example.com app.example.com", "预览 CNAME"},
		helpExample{"bam ip 192.0.2.2", "查询地址分配"},
		helpExample{"bam ip-assign 192.0.2.2", "预览固化当前 MAC"},
		helpExample{"bam dhcp-pool 192.0.2.0/24", "查看 DHCP 地址池"},
		helpExample{"bam host app.example.com 192.0.2.0/24", "预览主机上线"},
	)
	configureGroups(root)
	bindSavedQueries(root, opts)
	return root
}

func commandFlagError(cmd *cobra.Command, err error) error {
	unknown, ok := errors.AsType[*pflag.NotExistError](err)
	if !ok {
		return usageError{err}
	}
	name := unknown.GetSpecifiedName()
	if name != "dry-run" && name != "no-deploy" {
		return usageError{err}
	}
	switch cmd.Name() {
	case "deploy":
		return ncli.WithIssue(invalid("部署命令默认仅预览目标。请去掉 --"+name+"，预览时不要传 --apply"), name, "preview_by_default")
	case "dns-flush":
		return ncli.WithIssue(invalid("缓存刷新默认仅预检。请去掉 --"+name+"，仅在执行刷新时加 --apply"), name, "preview_by_default")
	}
	if cmd.Flags().Lookup("deploy") == nil || cmd.Flags().Lookup("apply") == nil {
		return ncli.WithIssue(invalid("未知选项 --"+name+"。查询无需此选项，普通变更默认预览。运行 bam help 查看执行方式"), name, "preview_by_default")
	}
	if name == "dry-run" {
		return ncli.WithIssue(invalid("已移除 --dry-run，变更默认预览。加 --apply 保存，加 --apply --deploy 保存并部署"), name, "preview_by_default")
	}
	return ncli.WithIssue(invalid("已移除 --no-deploy，仅保存请使用 --apply"), name, "use_apply")
}

func groupHelp(cmd *cobra.Command, _ []string) error {
	if jsonOutput, _ := cmd.Flags().GetBool("json"); jsonOutput {
		return ncli.WithIssue(invalid(fmt.Sprintf("请指定子命令。运行 %s --help 查看可用命令", cmd.CommandPath())), "command", "required")
	}
	return cmd.Help()
}

func configureGroups(group *cobra.Command) {
	if !group.HasSubCommands() {
		return
	}
	if group.RunE == nil {
		// The help handler is not a business operation. Keep discovery in
		// sync with the CLI's required-subcommand check below.
		if group.Annotations == nil {
			group.Annotations = make(map[string]string)
		}
		group.Annotations["gatework.dev/help-group"] = "true"
		group.Args = argsCount(0)
		group.RunE = groupHelp
	}
	for _, child := range group.Commands() {
		configureGroups(child)
	}
}

func command(use, short string, argc int, run commandFunc) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: argsCount(argc), RunE: run}
}

func emit(cmd *cobra.Command, opts *options, item any) error {
	if opts.observation != nil {
		if err := opts.observation.record(item); err != nil || opts.json {
			return err
		}
	}
	if opts.poolOutput != nil {
		opts.poolOutput.clear()
	}
	if opts.task != nil {
		opts.task.Result = item
		return nil
	}
	out := cmd.OutOrStdout()
	if opts.json {
		return ncli.WriteCommandResult(cmd, item, nil)
	}

	switch result := item.(type) {
	case addressLookup:
		return writeAddressLookup(out, result)
	case []bddsServerRow:
		return writeBDDS(out, result, opts.detail)
	case []ipam.Address:
		return writeAddresses(out, result)
	case ipam.Network:
		return writeNetworks(out, []ipam.Network{result})
	case []ipam.Network:
		return writeNetworks(out, result)
	case poolStatus:
		return writePoolStatus(out, result)
	case dhcp.Range:
		return writeRanges(out, []dhcp.Range{result})
	case []dhcp.Range:
		return writeRanges(out, result)
	case changeResult:
		if result.preview != nil {
			return opts.writePreview(out, result)
		}
		if opts.poolOutput != nil {
			return opts.poolOutput.writeResult(out, result, opts.detail, !opts.deploy)
		}
		return writeChangeReport(out, result)
	case []deploymentResult:
		return writeDeployments(out, result)
	case deployment.Task:
		return writeDeploymentTask(out, result)
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(item)
}

func (o *options) progress(cmd *cobra.Command, format string, args ...any) {
	if o.poolOutput != nil {
		o.poolOutput.stage(fmt.Sprintf(format, args...))
		return
	}
	if !o.quiet && !o.json && newTerminalProgress(cmd, false).terminal != nil {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", args...)
	}
}

func idArg(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, invalid("资源 ID 必须是正整数")
	}
	return id, nil
}

func changed[T any](cmd *cobra.Command, field string, value T) bam.Field[T] {
	if cmd.Flags().Changed(field) {
		return bam.Set(value)
	}
	return bam.Field[T]{}
}

func dnsCommands(o *options) *cobra.Command {
	root := dnsSetCommand(o)
	root.AddCommand(dnsLookupCommand(o), zones(o), records(o), overrideCommands(o), blacklist(o))
	return root
}

func (api *session) verifyView(ctx context.Context, id int64) error {
	_, err := api.viewByID(ctx, id)
	return err
}

func (api *session) viewByID(ctx context.Context, id int64) (dns.View, error) {
	if api.forward != nil {
		if v, ok := api.forward.views[id]; ok {
			return v, nil
		}
	}
	v, err := api.readViewByID(ctx, id)
	if api.forward != nil && err == nil {
		api.forward.views[id] = v
	}
	return v, err
}

func (api *session) readViewByID(ctx context.Context, id int64) (dns.View, error) {
	view, err := dns.New(api.client).GlobalViews().Get(ctx, id)
	if err != nil {
		return dns.View{}, err
	}
	if view.ID != id || view.Configuration.ID != api.settings.BAM.ConfigurationID {
		return dns.View{}, errors.New("视图不属于配置指定的 BAM Configuration")
	}
	return view, nil
}
