package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"strconv"
	"sync"

	"github.com/spf13/cobra"

	ncli "github.com/gatework/netops/cli"
	"github.com/gatework/netops/term"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/dns"
	"github.com/gatework/bam/ipam"
	"github.com/gatework/netops/secret"
)

type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

func invalid(message string) error { return usageError{errors.New(message)} }

type options struct {
	parallelViews                               bool
	scope                                       dnsScope
	preview                                     changePreview
	forwardOutput                               *forwardOutput
	poolOutput                                  *poolOutput
	dnsViews                                    []int64
	dnsRecord                                   *dnsRecordSummary
	path, format                                string
	example, deferDeployment                    bool
	json, quiet, dryRun, deploy, noDeploy, wait bool
	comment                                     string
	capture                                     func(any)
	observe                                     func(any)
	public                                      bool
	batchPassword                               *secret.Secret
	detail, clientMatches, recordLookupJSON     bool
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
	stdout := &checkedOutput{out: out}
	output := term.NewCommandOutput(stdout)
	defer output.Finish(&exitCode)
	root.SetOut(output)
	root.SetErr(stderr)
	configureChineseHelp(root)
	cmd, err := root.ExecuteContextC(ctx)
	ncli.ConfigureFailure(output, cmd, args, err)
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		fmt.Fprintln(stderr, "bam：操作已取消")
		return term.ExitInterrupted
	}
	if writeErr := stdout.Err(); writeErr != nil {
		fmt.Fprintln(stderr, "bam：写入标准输出失败：", writeErr)
		return term.ExitError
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

// Some Cobra help paths return success after a failed write. Retain the first
// error so the process exit status still reflects incomplete output.
type checkedOutput struct {
	mu  sync.Mutex
	out io.Writer
	err error
}

func (w *checkedOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return 0, w.err
	}
	if w.out == nil {
		w.err = io.ErrClosedPipe
		return 0, w.err
	}
	n, err := w.out.Write(p)
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	w.err = err
	return n, err
}

func (w *checkedOutput) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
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
	version := "devel"
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "(devel)" {
		version = info.Main.Version
	}
	root := &cobra.Command{
		Use: "bam <域名> [域名...]", Short: "管理 BlueCat DNS、DHCP 和 IPAM",
		Version: version, SilenceUsage: true, SilenceErrors: true,
	}
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		if err := opts.selectOutput(cmd); err != nil {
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
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	flags := root.PersistentFlags()
	flags.Bool("live", false, "从 BAM 读取当前资料并保存到环境库")
	flags.String("environment", "", "设备数据所属环境")
	flags.StringVar(&opts.path, "config", "", "指定配置文件")
	flags.BoolVar(&opts.json, "json", false, "输出单个 JSON 结果，供脚本解析")
	flags.StringVar(&opts.format, "format", "", "输出格式（text、json）")
	flags.BoolVar(&opts.quiet, "quiet", false, "隐藏执行进度和交互提示")
	root.AddCommand(configCommands(opts), dnsCommands(opts), ipamCommands(opts), dhcpCommands(opts), deployCommands(opts), flushCommand(opts), forwardCommand(opts), batchCommand(opts), ipLookupCommand(opts, "ip"))
	root.AddCommand(hostCommands(opts), reviewedChangeCommand(opts), ipAssignCommand(opts), poolCommand(opts), bddsCommand(opts))
	root.AddGroup(&cobra.Group{ID: "query", Title: "查询"}, &cobra.Group{ID: "change", Title: "变更"}, &cobra.Group{ID: "tools", Title: "辅助命令"})
	for _, cmd := range root.Commands() {
		switch cmd.Name() {
		case "ip", "dhcp-pool", "bdds":
			cmd.GroupID = "query"
		case "host", "ip-assign", "dns", "forward", "flush", "batch":
			cmd.GroupID = "change"
		case "dhcp", "ipam":
			cmd.Hidden = true
		default:
			cmd.GroupID = "tools"
		}
	}
	root.Flags().BoolVar(&opts.example, "example", false, "显示常用命令示例")
	configureLookup(root, opts)
	root.Example = helpExamples(
		helpExample{"bam example.com api.example.com", "查询一个或多个域名的配置"},
		helpExample{"bam ip 192.0.2.20", "查看 IP 分配状态"},
		helpExample{"bam ip 00:11:22:33:44:55", "查找 MAC 关联的 IP"},
		helpExample{"bam bdds", "查看 BDDS 服务器、地址和接口 ID"},
		helpExample{"bam ip-assign 192.0.2.20", "固化当前地址绑定"},
		helpExample{"bam dns app.example.com 192.0.2.20 192.0.2.21", "配置多值 A"},
		helpExample{"bam dns alias.example.com --cname app.example.com", "配置 CNAME"},
		helpExample{"bam dhcp-pool 192.0.2.0/24", "查看 DHCP 地址池"},
		helpExample{"bam dhcp-pool add 192.0.2.0/24", "开通 DHCP 地址池"},
		helpExample{"bam flush example.com api.example.com", "刷新域名缓存"},
		helpExample{"bam forward example.com", "配置国内转发"},
		helpExample{"bam forward example.com --profile global", "配置国际转发"},
		helpExample{"bam batch changes.yml --dry-run", "预检批量任务"},
		helpExample{"bam deploy status 42", "查询部署结果"},
	)
	configureGroups(root)
	bindSavedQueries(root, opts)
	return root
}

func configureGroups(group *cobra.Command) {
	if !group.HasSubCommands() {
		return
	}
	if group.RunE == nil {
		group.Args = argsCount(0)
		group.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
	}
	for _, child := range group.Commands() {
		configureGroups(child)
	}
}

func command(use, short string, argc int, run commandFunc) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: argsCount(argc), RunE: run}
}

func emit(cmd *cobra.Command, opts *options, item any) error {
	if opts.observe != nil {
		opts.observe(item)
	}
	if opts.poolOutput != nil {
		opts.poolOutput.clear()
	}
	if opts.capture != nil {
		opts.capture(item)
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
			return opts.poolOutput.writeResult(out, result, opts.detail, opts.noDeploy)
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
	if !o.quiet {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", args...)
	}
}

func load(cmd *cobra.Command, o *options) (config.Settings, string, error) {
	settings, path, err := config.Load(cmd.Context(), o.path)
	if err != nil {
		return settings, path, usageError{err}
	}
	return settings, path, nil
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
	root.AddCommand(zones(o), records(o), presets(o, false), presets(o, true), blacklist(o), cacheCommands(o))
	for _, cmd := range root.Commands() {
		cmd.Hidden = true
	}
	root.AddCommand(dnsLookupCommand(o))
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
