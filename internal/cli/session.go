package cli

import (
	"context"
	"errors"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/appliance"
	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/bam/configuration"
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
	forward    bool
	settings   config.Settings
	api        *session
	connection *appliance.Connection
}

func (c *commandSession) run(ctx context.Context, run func(*session) error) error {
	if c.connection != nil && c.connection.Expired() {
		if err := c.close(ctx); err != nil {
			return err
		}
	}
	if c.api == nil {
		conn, err := appliance.Open(ctx, c.settings.BAM)
		if _, ok := errors.AsType[appliance.ConfigError](err); ok {
			return usageError{err}
		}
		if err != nil {
			return err
		}
		c.connection = conn
		c.api = &session{client: conn.Client, settings: c.settings}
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
	client, conn := c.api.client, c.connection
	c.api, c.connection = nil, nil
	if conn == nil {
		client.CloseIdleConnections()
		return nil
	}
	return conn.Close(ctx)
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
	dns := api.settings.DNS
	viewIDs := make(map[int64]bool, len(dns.PrimaryInterfaces)+1)
	if dns.DefaultView > 0 {
		viewIDs[dns.DefaultView] = true
	}
	for _, ids := range dns.ViewGroups {
		for _, id := range ids {
			viewIDs[id] = true
		}
	}
	for id := range dns.PrimaryInterfaces {
		viewIDs[id] = true
	}
	for id := range viewIDs {
		if err := api.verifyView(ctx, id); err != nil {
			return err
		}
	}
	return api.checkReferences(ctx)
}
