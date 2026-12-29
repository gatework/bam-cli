// Package command provides the shared process entry point for bam.
package command

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	ncli "github.com/gatework/netops/v2/cli"

	"github.com/gatework/bam-cli/internal/cache"
	"github.com/gatework/bam-cli/internal/cli"
)

// WorkerArgument is the reserved self-exec route for the BAM host cache.
const WorkerArgument = cache.WorkerArgument

// Main runs one BAM invocation, including its private worker protocol.
func Main(args []string) int {
	if len(args) == 1 && args[0] == cache.WorkerArgument {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return cache.RunWorker(ctx, os.Stdin, os.Stdout)
	}
	return ncli.RunAppProcessArgs("bam", args, Commands, nil, func(ctx context.Context) int {
		return cli.Run(ctx, args, os.Stdout, os.Stderr)
	})
}

// Commands exposes a fresh tree for offline discovery without starting the application.
func Commands() *cobra.Command {
	root := cli.OperatorCommands()
	return root
}
