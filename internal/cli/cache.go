package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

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
		if single {
			if err != nil {
				return err
			}
			return run(names[0], o)
		}
		return o.runDomainBatch(cmd, domainTasks("flush", names), nil, func(task domainTask, taskOpts *options) error {
			if err != nil {
				return err
			}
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
	if _, err := cacheTargets(settings.ProxyHosts); err != nil {
		return nil, invalid("ssh.proxy_hosts 中含有无效的代理地址")
	}
	unique, err := cacheTargets(hosts)
	if err != nil {
		return nil, err
	}
	password, err := o.cachePassword(cmd, settings)
	if err != nil {
		return nil, err
	}
	return func(name string, taskOpts *options) error {
		return taskOpts.flushHosts(cmd, cache.Request{Name: name, SSH: settings, DryRun: dryRun}, password, unique)
	}, nil
}

func cacheTargets(hosts []string) ([]string, error) {
	var unique []string
	seen := map[string]bool{}
	for _, host := range hosts {
		target, err := cache.Target(host)
		if err != nil {
			return nil, usageError{err}
		}
		address := target.Address(22)
		if !seen[address] {
			unique = append(unique, address)
			seen[address] = true
		}
	}
	return unique, nil
}

func (o *options) flushHosts(cmd *cobra.Command, request cache.Request, password secret.Secret, hosts []string) error {
	ctx := cmd.Context()
	results := make([]cache.Result, 0, len(hosts))
	completed, failed := 0, 0
	for _, host := range hosts {
		name := cacheHostName(request.SSH.HostNames, host)
		if ctx.Err() != nil {
			results = append(results, cache.Result{Host: host, HostName: name, State: "not_started"})
			continue
		}
		request.Host = host
		o.progress(cmd, "正在检查 BDDS 的 HA 状态 · %s", cacheHostLabel(host, name))
		result := cache.RunHost(ctx, request, password)
		result.HostName = name
		results = append(results, result)
		switch result.State {
		case "flushed", "planned":
			completed++
		case "skipped":
		default:
			failed++
		}
	}
	err := ctx.Err()
	if err == nil && (failed > 0 || completed == 0) {
		err = errors.New("缓存操作未全部完成，请查看各服务器的结果")
	}
	if o.json || o.capture != nil {
		return errors.Join(emit(cmd, o, results), err)
	}
	return deploymentOutcome(writeCacheReport(cmd.OutOrStdout(), request, results), err, false)
}

func (o *options) cachePassword(cmd *cobra.Command, settings config.SSH) (secret.Secret, error) {
	password := secret.New(os.Getenv("BAM_SSH_PASSWORD"))
	if password.Empty() {
		password = settings.Password.Secret
		if password.Empty() && o.batchPassword != nil {
			password = *o.batchPassword
		}
	}
	err := cache.ValidateAuthentication(settings, password)
	if err == nil {
		return password, nil
	}
	input, inputOK := cmd.InOrStdin().(*os.File)
	output, outputOK := cmd.ErrOrStderr().(*os.File)
	if settings.Username == "" || o.json || o.quiet || !inputOK || !outputOK ||
		!term.IsTerminal(int(input.Fd())) || !term.IsTerminal(int(output.Fd())) {
		return password, usageError{err}
	}
	value, err := readCachePassword(input, output)
	if err != nil {
		return password, err
	}
	password = secret.New(value)
	if err := cache.ValidateAuthentication(settings, password); err != nil {
		return password, usageError{err}
	}
	if o.batchPassword != nil {
		*o.batchPassword = password
	}
	return password, nil
}

func readCachePassword(input, output *os.File) (_ string, err error) {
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
	t := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{input, output}, "")
	value, err := t.ReadPassword("BDDS SSH 密码：")
	if errors.Is(err, io.EOF) {
		return "", context.Canceled
	}
	if err != nil {
		return "", errors.New("无法读取 SSH 密码")
	}
	return value, nil
}
