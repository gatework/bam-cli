// Package appliance constructs isolated BAM connections.
package appliance

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/secret"
)

// Connection owns one authenticated client and its private HTTP connection pool.
// A command closes it after all users have returned.
type Connection struct {
	Client          *bam.Client
	closePool       func()
	passwordSession bool
	expiresAt       time.Time
}

// ConfigError distinguishes a local configuration failure from a failed login.
type ConfigError struct{ error }

func (e ConfigError) Unwrap() error { return e.error }

// Open selects credentials once. Passwords are used only for the initial login.
func Open(ctx context.Context, settings config.BAM) (*Connection, error) {
	if settings.URL == "" || settings.ConfigurationID <= 0 {
		return nil, ConfigError{errors.New("请设置 bam.url 和 bam.configuration_id")}
	}
	getenv := os.Getenv
	if values, pinned := bootstrap.PinnedCredentials(ctx); pinned {
		getenv = func(key string) string { return values[key] }
		if name := getenv("BAM_USERNAME"); name != "" {
			settings.Username = name
		}
	}
	options, password, err := authentication(settings, getenv)
	if err != nil {
		return nil, ConfigError{err}
	}
	conn, err := newConnection(settings, options)
	if err != nil {
		return nil, ConfigError{err}
	}
	if !password.Empty() {
		login, err := conn.Client.Login(ctx, settings.Username, password.Reveal())
		if err != nil {
			conn.closePool()
			return nil, err
		}
		conn.passwordSession = true
		conn.expiresAt = login.ExpiresAt
	}
	return conn, nil
}

func newConnection(settings config.BAM, options []bam.Option) (*Connection, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("当前 HTTP 客户端无法加载自定义 CA 证书")
	}
	tlsTransport := base.Clone()
	if settings.CAFile != "" {
		pem, err := os.ReadFile(settings.CAFile)
		if err != nil {
			return nil, errors.New("无法读取 bam.ca_file 指定的证书文件")
		}
		roots, err := x509.SystemCertPool()
		if err != nil || !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("BAM CA 证书无效")
		}
		tlsTransport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	options = append(options, bam.WithHTTPClient(&http.Client{Transport: tlsTransport}))
	client, err := bam.New(settings.URL, options...)
	if err != nil {
		tlsTransport.CloseIdleConnections()
		return nil, err
	}
	return &Connection{Client: client, closePool: tlsTransport.CloseIdleConnections}, nil
}

// Expired indicates whether a fresh login is needed before the next task.
func (c *Connection) Expired() bool {
	return !c.expiresAt.IsZero() && !time.Now().Before(c.expiresAt)
}

// Close releases the pool even when a bounded logout fails after cancellation.
func (c *Connection) Close(ctx context.Context) error {
	defer c.closePool()
	if !c.passwordSession {
		return nil
	}
	c.passwordSession = false
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := c.Client.Logout(cleanup); err != nil {
		apiErr, ok := errors.AsType[*bam.APIError](err)
		if !ok || apiErr.StatusCode != http.StatusUnauthorized {
			return errors.New("BAM 登录会话关闭失败")
		}
	}
	return nil
}

func authentication(settings config.BAM, getenv func(string) string) ([]bam.Option, secret.Secret, error) {
	password, token, bearer := getenv("BAM_PASSWORD"), getenv("BAM_API_TOKEN"), getenv("BAM_BEARER_TOKEN")
	count := 0
	for _, value := range []string{password, token, bearer} {
		if value != "" {
			count++
		}
	}
	switch {
	case count == 0:
		return nil, secret.Secret{}, errors.New("缺少 BAM 凭据。请设置 BAM_PASSWORD、BAM_API_TOKEN、BAM_BEARER_TOKEN 之一")
	case count > 1:
		return nil, secret.Secret{}, errors.New("检测到多种 BAM 凭据，请只保留 BAM_PASSWORD、BAM_API_TOKEN 或 BAM_BEARER_TOKEN 中的一项")
	case bearer != "":
		return []bam.Option{bam.WithBearerToken(bearer)}, secret.Secret{}, nil
	case settings.Username == "":
		return nil, secret.Secret{}, errors.New("使用密码或 API 令牌时，请在 bam.yml 中设置 bam.username")
	case token != "":
		return []bam.Option{bam.WithBasicAuth(settings.Username, token)}, secret.Secret{}, nil
	default:
		return nil, secret.New(password), nil
	}
}
