package cli

import (
	"context"
	"encoding/hex"
	"strings"

	"github.com/spf13/cobra"

	ncli "github.com/gatework/netops/v2/cli"
)

func (o *options) validateMode(cmd *cobra.Command) error {
	flags := cmd.Flags()
	for _, name := range []string{"config", "environment"} {
		if value, _ := flags.GetString(name); flags.Changed(name) && strings.TrimSpace(value) == "" {
			return ncli.WithIssue(invalid("--"+name+" 不能为空"), name, "required")
		}
	}
	if flags.Changed("timeout") {
		if o.timeout <= 0 {
			return ncli.WithIssue(invalid("--timeout 必须大于零"), "timeout", "invalid_value")
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), o.timeout)
		cmd.SetContext(ctx)
		o.cancel = cancel
	}
	o.noInput = o.noInput || o.public || o.json || o.quiet
	if o.json {
		o.quiet = true
	}
	if cmd.Name() == "change" {
		return nil
	}
	apply, _ := flags.GetBool("apply")
	deploy, _ := flags.GetBool("deploy")
	wait, _ := flags.GetBool("wait")
	if wait && (!apply || (!deploy && cmd.Name() != "deploy")) {
		message := "--wait 需要 --apply 和 --deploy"
		if cmd.Name() == "deploy" {
			message = "等待部署需要 --apply --wait"
		}
		return ncli.WithIssue(invalid(message), "wait", "conflict")
	}
	if flags.Changed("confirm") {
		if _, err := hex.DecodeString(o.confirm); !apply || len(o.confirm) != 64 || err != nil {
			return ncli.WithIssue(invalid("--confirm 需要 --apply 和预览给出的完整摘要"), "confirm", "invalid_value")
		}
	}
	if o.offline && (apply || deploy || cmd.Flags().Changed("file")) {
		return ncli.WithIssue(invalid("--offline 仅用于查询"), "offline", "conflict")
	}
	return nil
}
