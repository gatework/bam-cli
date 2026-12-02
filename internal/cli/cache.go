package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"github.com/muesli/cancelreader"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/gatework/bam-cli/internal/cache"
	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/netops/secret"
)

func cacheCommands(o *options) *cobra.Command {
	root := &cobra.Command{Use: "cache", Short: "刷新 DNS 缓存"}
	root.AddCommand(flushCommand(o))
	return root
}

func flushCommand(o *options) *cobra.Command {
	var hosts []string
	var file string
	var timeout time.Duration
	var dryRun bool
	flush := &cobra.Command{Use: "flush <fqdn>...", Short: "刷新一个或多个指定域名的 DNS 缓存"}
	flush.RunE = func(cmd *cobra.Command, args []string) error {
		names, err := domainInputs(args, file)
		if err != nil {
			return err
		}
		single := file == "" && len(names) == 1
		if single {
			name, err := domain(names[0], false)
			if err != nil {
				return err
			}
			names[0] = name
		}
		settings, _, err := load(cmd, o)
		if err != nil {
			return err
		}
		if cmd.Flags().Changed("host-timeout") {
			if timeout <= 0 {
				return invalid("单台服务器的超时必须大于零")
			}
			settings.SSH.HostTimeout = timeout
		}
		run, err := o.cacheOperation(cmd, settings.SSH, hosts, dryRun)
		if err != nil {
			return err
		}
		if single {
			return run(names[0], o)
		}
		return o.runDomainBatch(cmd, domainTasks("flush", names), nil, func(task domainTask, taskOpts *options) error {
			return run(task.Name, taskOpts)
		})
	}
	flush.Long = "刷新指定域名在 BDDS 上的 DNS 缓存。默认使用配置中的服务器。每个域名单独检查 HA 状态并记录结果。"
	flush.Example = helpExamples(
		helpExample{"bam flush app.example.com", "刷新单个域名"},
		helpExample{"bam flush app.example.com api.example.com", "刷新多个域名"},
		helpExample{"bam flush --file domains.txt --dry-run", "预检域名清单"},
	)
	flags := flush.Flags()
	flags.StringVarP(&file, "file", "f", "", "从文本文件读取域名，每行一个，支持空行和 # 注释")
	flags.StringArrayVar(&hosts, "server", nil, "指定缓存服务器，支持主机名、IP 或主机:端口，可多次指定")
	flags.DurationVar(&timeout, "host-timeout", 0, "单台服务器在每个域名上的总超时，包含 SSH 连接与命令执行")
	flags.BoolVar(&dryRun, "dry-run", false, "仅检查 HA 状态和目标范围")
	return flush
}

func (o *options) cacheOperation(cmd *cobra.Command, settings config.SSH, hosts []string, dryRun bool) (func(string, *options) error, error) {
	if len(hosts) == 0 {
		hosts = settings.Hosts
	}
	if len(hosts) == 0 {
		return nil, invalid("请用 --server 或 ssh.hosts 指定至少一台服务器")
	}
	targets, err := cacheTargets(settings, hosts)
	if err != nil {
		return nil, err
	}
	password, err := o.cachePassword(cmd, settings)
	if err != nil {
		return nil, err
	}
	return func(name string, taskOpts *options) error {
		request := cache.Request{
			Name: name, DryRun: dryRun, Username: settings.Username,
			IdentityFile: settings.IdentityFile, HostTimeout: settings.HostTimeout,
		}
		return taskOpts.flushHosts(cmd, request, password, targets)
	}, nil
}

type cacheHost struct {
	address    string
	name       string
	knownHosts string
	isProxy    bool
}

func cacheTargets(settings config.SSH, hosts []string) ([]cacheHost, error) {
	proxies := make(map[string]bool, len(settings.ProxyHosts))
	for _, host := range settings.ProxyHosts {
		target, err := cache.Target(host)
		if err != nil {
			return nil, invalid("ssh.proxy_hosts 中含有无效的代理地址")
		}
		proxies[target.Address(22)] = true
	}

	unique := make([]cacheHost, 0, len(hosts))
	seen := make(map[string]bool, len(hosts))
	for _, raw := range hosts {
		target, err := cache.Target(raw)
		if err != nil {
			return nil, usageError{err}
		}
		address := target.Address(22)
		if seen[address] {
			continue
		}
		seen[address] = true
		host := cacheHost{
			address: address, name: cacheHostName(settings.HostNames, address),
			knownHosts: settings.KnownHosts, isProxy: proxies[address],
		}
		if host.isProxy {
			host.knownHosts = settings.ProxyKnownHosts
		}
		unique = append(unique, host)
	}
	return unique, nil
}

func (o *options) flushHosts(cmd *cobra.Command, request cache.Request, password secret.Secret, hosts []cacheHost) error {
	ctx := cmd.Context()
	results := make([]cache.Result, 0, len(hosts))
	for _, host := range hosts {
		if ctx.Err() != nil {
			results = append(results, cache.Result{Host: host.address, HostName: host.name, State: "not_started"})
			continue
		}
		request.Host = host.address
		request.KnownHosts = host.knownHosts
		request.IsProxy = host.isProxy
		o.progress(cmd, "正在检查 BDDS 的 HA 状态 · %s", cacheHostLabel(host.address, host.name))
		result := cache.RunHost(ctx, request, password)
		result.HostName = host.name
		results = append(results, result)
	}
	counts := countCacheResults(results)
	if o.capture != nil && counts.complete() {
		// The batch handles its own interruption after recording this completed domain.
		return emit(cmd, o, results)
	}
	err := ctx.Err()
	if err == nil && !counts.complete() {
		err = errors.New("缓存操作未全部完成，请查看各服务器的结果")
	}
	if o.json || o.capture != nil {
		return errors.Join(emit(cmd, o, results), err)
	}
	return deploymentOutcome(writeCacheReport(cmd.OutOrStdout(), request, results, counts), err, false)
}

func (o *options) cachePassword(cmd *cobra.Command, settings config.SSH) (secret.Secret, error) {
	password := secret.New(os.Getenv("BAM_SSH_PASSWORD"))
	if password.Empty() {
		password = settings.Password.Secret
		if password.Empty() && o.batchPassword != nil {
			password = *o.batchPassword
		}
	}
	err := cache.ValidateAuthentication(settings.Username, settings.IdentityFile, password)
	if err == nil {
		return password, nil
	}
	input, inputOK := cmd.InOrStdin().(*os.File)
	output, outputOK := cmd.ErrOrStderr().(*os.File)
	if settings.Username == "" || o.json || o.quiet || !inputOK || !outputOK ||
		!term.IsTerminal(int(input.Fd())) || !term.IsTerminal(int(output.Fd())) {
		return password, usageError{err}
	}
	value, err := readCachePassword(cmd.Context(), input, output)
	if err != nil {
		return password, err
	}
	password = secret.New(value)
	if err := cache.ValidateAuthentication(settings.Username, settings.IdentityFile, password); err != nil {
		return password, usageError{err}
	}
	if o.batchPassword != nil {
		*o.batchPassword = password
	}
	return password, nil
}

func readCachePassword(ctx context.Context, input, output *os.File) (_ string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	fd := int(input.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", errors.New("无法打开终端以输入 SSH 密码")
	}
	defer func() {
		if restoreErr := term.Restore(fd, state); restoreErr != nil {
			err = errors.Join(err, errors.New("无法恢复终端设置"))
		}
	}()
	return readPasswordLine(ctx, input, output)
}

func readPasswordLine(ctx context.Context, input *os.File, output io.Writer) (_ string, err error) {
	reader, err := cancelreader.NewReader(passwordTerminal{input})
	if err != nil {
		return "", errors.New("无法打开终端以输入 SSH 密码")
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		reader.Cancel()
		close(done)
	})
	defer func() {
		if !stop() {
			<-done
		}
		if closeErr := reader.Close(); closeErr != nil {
			err = errors.Join(err, errors.New("无法关闭终端输入"))
		}
	}()
	t := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{reader, output}, "")
	value, err := t.ReadPassword("BDDS SSH 密码：")
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if errors.Is(err, io.EOF) {
		return "", context.Canceled
	}
	if err != nil {
		return "", errors.New("无法读取 SSH 密码")
	}
	return value, nil
}

type passwordTerminal struct{ *os.File }

// cancelreader uses select for /dev/tty on Darwin because kqueue can report a
// readable terminal with no input. The shell can pass that device as /dev/stdin.
func (passwordTerminal) Name() string { return "/dev/tty" }
