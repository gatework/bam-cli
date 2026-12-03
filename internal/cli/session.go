package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/bam/configuration"
	"github.com/gatework/netops/bootstrap"
	"github.com/gatework/netops/secret"
)

type session struct {
	forward  *forwardMetadata
	client   *bam.Client
	settings config.Settings
}

type apiFunc func(*cobra.Command, []string, *session) error

func (o *options) operation(run apiFunc) commandFunc {
	return func(cmd *cobra.Command, args []string) error {
		settings, _, err := load(cmd, o)
		if err != nil {
			return err
		}
		return withSession(cmd, settings, func(api *session) error { return run(cmd, args, api) })
	}
}

func withSession(cmd *cobra.Command, settings config.Settings, run func(*session) error) (err error) {
	connection := commandSession{settings: settings}
	defer func() { err = errors.Join(err, connection.close(cmd.Context())) }()
	return connection.run(cmd.Context(), run)
}

type commandSession struct {
	forward         bool
	settings        config.Settings
	api             *session
	passwordSession bool
	expiresAt       time.Time
}

func (c *commandSession) run(ctx context.Context, run func(*session) error) error {
	if c.api != nil && !c.expiresAt.IsZero() && !time.Now().Before(c.expiresAt) {
		if err := c.close(ctx); err != nil {
			return err
		}
	}
	if c.api == nil {
		if env, pinned := bootstrap.PinnedCredentials(ctx); pinned && env["BAM_USERNAME"] != "" {
			c.settings.BAM.Username = env["BAM_USERNAME"]
		}
		client, password, err := openClient(ctx, c.settings.BAM)
		if err != nil {
			return err
		}
		if !password.Empty() {
			login, err := client.Login(ctx, c.settings.BAM.Username, password.Reveal())
			if err != nil {
				client.CloseIdleConnections()
				return err
			}
			c.passwordSession = true
			c.expiresAt = login.ExpiresAt
		}
		c.api = &session{client: client, settings: c.settings}
		if c.forward {
			c.api.forward = newForwardMetadata()
		}
	}
	return run(c.api)
}

func (c *commandSession) close(ctx context.Context) error {
	if c.api == nil {
		return nil
	}
	client := c.api.client
	c.api = nil
	defer client.CloseIdleConnections()
	if c.passwordSession {
		c.passwordSession = false
		c.expiresAt = time.Time{}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := client.Logout(cleanup); err != nil {
			apiErr, ok := errors.AsType[*bam.APIError](err)
			if !ok || apiErr.StatusCode != http.StatusUnauthorized {
				return errors.New("BAM 登录会话关闭失败")
			}
		}
	}
	return nil
}

func openClient(ctx context.Context, settings config.BAM) (*bam.Client, secret.Secret, error) {
	if settings.URL == "" || settings.ConfigurationID <= 0 {
		return nil, secret.Secret{}, invalid("请设置 bam.url 和 bam.configuration_id")
	}
	options, password, err := authentication(ctx, settings)
	if err != nil {
		return nil, secret.Secret{}, err
	}
	transport := http.DefaultTransport
	if settings.CAFile != "" {
		pem, err := os.ReadFile(settings.CAFile)
		if err != nil {
			return nil, secret.Secret{}, invalid("无法读取 bam.ca_file 指定的证书文件")
		}
		roots, err := x509.SystemCertPool()
		if err != nil || !roots.AppendCertsFromPEM(pem) {
			return nil, secret.Secret{}, invalid("BAM CA 证书无效")
		}
		base, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			return nil, secret.Secret{}, errors.New("当前 HTTP 客户端无法加载自定义 CA 证书")
		}
		tlsTransport := base.Clone()
		tlsTransport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		transport = tlsTransport
	}
	options = append(options, bam.WithHTTPClient(&http.Client{Transport: stagedTagTransport{transport}}))
	client, err := bam.New(settings.URL, options...)
	return client, password, err
}

func authentication(ctx context.Context, settings config.BAM) ([]bam.Option, secret.Secret, error) {
	getenv := os.Getenv
	if values, pinned := bootstrap.PinnedCredentials(ctx); pinned {
		settings.Password.Secret = secret.Secret{}
		getenv = func(key string) string { return values[key] }
		if name := getenv("BAM_USERNAME"); name != "" {
			settings.Username = name
		}
	}
	password, token, bearer := getenv("BAM_PASSWORD"), getenv("BAM_API_TOKEN"), getenv("BAM_BEARER_TOKEN")
	count := 0
	for _, value := range []string{password, token, bearer} {
		if value != "" {
			count++
		}
	}
	if count == 0 && !settings.Password.Empty() {
		password = settings.Password.Reveal()
		count = 1
	}
	switch {
	case count == 0:
		return nil, secret.Secret{}, invalid("缺少 BAM 凭据。请配置 bam.password，或设置 BAM_PASSWORD、BAM_API_TOKEN、BAM_BEARER_TOKEN 之一。ssh.password 仅用于 BDDS 登录")
	case count > 1:
		return nil, secret.Secret{}, invalid("检测到多种 BAM 凭据，请只保留 BAM_PASSWORD、BAM_API_TOKEN 或 BAM_BEARER_TOKEN 中的一项")
	case bearer != "":
		return []bam.Option{bam.WithBearerToken(bearer)}, secret.Secret{}, nil
	case settings.Username == "":
		return nil, secret.Secret{}, invalid("使用密码或 API 令牌时，请在 bam.yml 中设置 bam.username")
	case token != "":
		return []bam.Option{bam.WithBasicAuth(settings.Username, token)}, secret.Secret{}, nil
	default:
		return nil, secret.New(password), nil
	}
}

func configCommands(o *options) *cobra.Command {
	var live bool
	root := &cobra.Command{Use: "config", Short: "查看和校验生效配置"}
	root.AddCommand(command("show", "查看生效配置，凭据字段已隐藏", 0, func(cmd *cobra.Command, _ []string) error {
		settings, path, err := load(cmd, o)
		if err != nil {
			return err
		}
		return emit(cmd, o, map[string]any{"path": path, "settings": settings})
	}))
	check := command("check", "校验配置文件", 0, func(cmd *cobra.Command, _ []string) error {
		settings, path, err := load(cmd, o)
		if err != nil {
			return err
		}
		if live {
			err = withSession(cmd, settings, func(api *session) error { return api.checkTargets(cmd.Context()) })
			if err != nil {
				return err
			}
		}
		return emit(cmd, o, map[string]any{"path": path, "live": live, "state": "valid"})
	})
	check.Flags().BoolVar(&live, "live", false, "通过只读 API 请求核对远端资源")
	root.AddCommand(check)
	return root
}

func (api *session) checkTargets(ctx context.Context) error {
	if _, err := configuration.New(api.client).Configurations().Get(ctx, api.settings.BAM.ConfigurationID); err != nil {
		return err
	}
	configured := api.settings.DNS
	views := map[int64]bool{}
	if configured.DefaultView > 0 {
		views[configured.DefaultView] = true
	}
	for _, ids := range configured.ViewGroups {
		for _, id := range ids {
			views[id] = true
		}
	}
	for id := range configured.PrimaryInterfaces {
		views[id] = true
	}
	for id := range views {
		if err := api.verifyView(ctx, id); err != nil {
			return err
		}
	}
	return api.checkReferences(ctx)
}
